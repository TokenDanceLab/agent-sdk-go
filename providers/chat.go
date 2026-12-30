package providers

import (
	"context"

	"github.com/TokenDanceLab/agent-sdk-go"
	oa "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"
)

func (e endpoint) chat(key string) agents.Model {
	service := oa.NewChatCompletionService(e.openAIOptions(key)...)
	base := oa.ChatCompletionNewParams{Model: e.Model}
	if e.MaxOutputTokens != 0 {
		base.MaxCompletionTokens = oa.Int(e.MaxOutputTokens)
	}
	if len(e.tools) > 0 {
		base.ParallelToolCalls = oa.Bool(false)
	}
	for _, t := range e.tools {
		base.Tools = append(base.Tools, oa.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: t.name, Description: oa.String(t.description), Parameters: t.schema,
		}))
	}
	return func(ctx context.Context, t agents.Turn) (agents.Step, error) {
		req := base
		if len(t.Receipts) == 0 {
			if e.Instructions != "" {
				req.Messages = append(req.Messages, oa.SystemMessage(e.Instructions))
			}
			req.Messages = append(req.Messages, oa.UserMessage(t.Prompt))
		} else {
			history, last, err := resume[oa.ChatCompletionMessageParamUnion](t)
			if err != nil {
				return agents.Step{}, err
			}
			req.Messages = append(history, oa.ToolMessage(last.Output, last.Call.ID))
		}
		var result *oa.ChatCompletion
		if e.OnText == nil {
			r, err := service.New(ctx, req)
			if err != nil {
				return agents.Step{}, publicError(err)
			}
			result = r
		} else {
			stream := service.NewStreaming(ctx, req)
			defer stream.Close()
			var acc oa.ChatCompletionAccumulator
			finished := false
			for stream.Next() {
				chunk := stream.Current()
				if len(chunk.Choices) == 0 && finished && chunk.JSON.Usage.Valid() {
					continue
				}
				if finished || len(chunk.Choices) != 1 || chunk.Choices[0].Index != 0 {
					return agents.Step{}, ErrResponse
				}
				choice := chunk.Choices[0]
				calls := choice.Delta.ToolCalls
				if len(calls) > 1 || (len(calls) == 1 && calls[0].Index != 0) || !acc.AddChunk(chunk) {
					return agents.Step{}, ErrResponse
				}
				if err := e.emit(ctx, choice.Delta.Content); err != nil {
					return agents.Step{}, err
				}
				finished = choice.FinishReason != ""
			}
			if err := stream.Err(); err != nil {
				return agents.Step{}, publicError(err)
			}
			if !finished {
				return agents.Step{}, ErrResponse
			}
			result = &acc.ChatCompletion
		}
		if result == nil || len(result.Choices) != 1 || result.Choices[0].Index != 0 {
			return agents.Step{}, ErrResponse
		}
		c := result.Choices[0]
		m := c.Message
		if m.Refusal != "" || (m.Role != "" && m.Role != "assistant") {
			return agents.Step{}, ErrResponse
		}
		if c.FinishReason == "stop" && len(m.ToolCalls) == 0 {
			return agents.Step{Text: m.Content}, nil
		}
		// A tool request can carry an assistant preamble. Retain it in the
		// provider history and let only a later stop decision supply final text.
		if c.FinishReason != "tool_calls" || len(m.ToolCalls) != 1 || m.ToolCalls[0].Type != "function" ||
			(m.Content != "" && m.Role != "assistant") {
			return agents.Step{}, ErrResponse
		}
		call := m.ToolCalls[0]
		return agents.Step{
			Call:         &agents.Call{ID: call.ID, Name: call.Function.Name, Input: call.Function.Arguments},
			Continuation: append(req.Messages, m.ToParam()),
		}, nil
	}
}
