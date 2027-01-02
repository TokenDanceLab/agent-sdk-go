package providers

import (
	"context"
	"errors"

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
	if e.Effort != "" {
		base.ReasoningEffort = openAIEffort(e.Effort)
	}
	if len(e.tools) > 0 {
		base.ParallelToolCalls = oa.Bool(e.AllowMultipleCalls)
	}
	for _, t := range e.tools {
		base.Tools = append(base.Tools, oa.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: t.name, Description: oa.String(t.description), Parameters: t.schema,
		}))
	}
	return func(ctx context.Context, t agents.Turn) (agents.Step, error) {
		req := base
		var initial []oa.ChatCompletionMessageParamUnion
		if t.Continuation == nil {
			if e.Instructions != "" {
				initial = append(initial, oa.SystemMessage(e.Instructions))
			}
			var err error
			initial, err = chatContent(initial, t.Messages)
			if err != nil {
				return agents.Step{}, errors.Join(agents.ErrNotSent, err)
			}
			initialMessages(t, func(text string) { initial = append(initial, oa.UserMessage(text)) }, func(text string) { initial = append(initial, oa.AssistantMessage(text)) })
		}
		messages, replies, inputs, err := begin(t, initial)
		if err != nil {
			return agents.Step{}, err
		}
		for _, reply := range replies {
			messages = append(messages, oa.ToolMessage(reply.wireText(), reply.id))
		}
		for _, input := range inputs {
			messages = append(messages, oa.UserMessage(input.Text))
		}
		req.Messages = messages
		var result *oa.ChatCompletion
		var counts tokenCounts
		if e.OnText == nil {
			r, err := service.New(ctx, req)
			if err != nil {
				return agents.Step{}, publicError(err)
			}
			result = r
			if r != nil {
				var finish string
				if len(r.Choices) == 1 {
					finish = r.Choices[0].FinishReason
				}
				if err := counts.reportChat(ctx, r.ID, r.Model, finish, &r.Usage, true); err != nil {
					return agents.Step{}, err
				}
			}
		} else {
			req.StreamOptions.IncludeUsage = oa.Bool(true)
			stream := service.NewStreaming(ctx, req)
			defer stream.Close()
			var acc oa.ChatCompletionAccumulator
			finished := false
			var terminalFinish string
			for stream.Next() {
				chunk := stream.Current()
				var finish string
				if len(chunk.Choices) == 1 {
					finish = chunk.Choices[0].FinishReason
				}
				if chunk.ID != acc.ID || chunk.Model != acc.Model || finish != "" || chunk.JSON.Usage.Valid() {
					final := finished || finish != ""
					if err := counts.reportChat(ctx, chunk.ID, chunk.Model, finish, &chunk.Usage, final); err != nil {
						return agents.Step{}, err
					}
				}
				if finished {
					if chunk.JSON.Usage.Valid() &&
						(len(chunk.Choices) == 0 || len(chunk.Choices) == 1 && usageSummary(chunk.Choices[0], terminalFinish)) {
						continue
					}
					return agents.Step{}, ErrResponse
				}
				if len(chunk.Choices) != 1 || chunk.Choices[0].Index != 0 {
					return agents.Step{}, ErrResponse
				}
				choice := chunk.Choices[0]
				calls := choice.Delta.ToolCalls
				for _, delta := range calls {
					if delta.Index < 0 || (!e.AllowMultipleCalls && delta.Index != 0) {
						return agents.Step{}, ErrResponse
					}
				}
				if (!e.AllowMultipleCalls && len(calls) > 1) || !acc.AddChunk(chunk) {
					return agents.Step{}, ErrResponse
				}
				if err := e.emit(ctx, choice.Delta.Content); err != nil {
					return agents.Step{}, err
				}
				if finish != "" {
					finished, terminalFinish = true, finish
				}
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
			return decision(t, append(req.Messages, m.ToParam()), m.Content, nil), nil
		}
		// A tool request can carry an assistant preamble. Retain it in the
		// provider history and let only a later stop decision supply final text.
		if c.FinishReason != "tool_calls" || len(m.ToolCalls) == 0 ||
			(m.Content != "" && m.Role != "assistant") {
			return agents.Step{}, ErrResponse
		}
		calls := make([]agents.Call, 0, len(m.ToolCalls))
		for _, call := range m.ToolCalls {
			if call.Type != "function" {
				return agents.Step{}, ErrResponse
			}
			calls = append(calls, agents.Call{ID: call.ID, Name: call.Function.Name, Input: call.Function.Arguments})
		}
		return decision(t, append(req.Messages, m.ToParam()), "", calls), nil
	}
}

// usageSummary reports whether a choice on a post-finish frame only restates
// the terminal choice for a usage summary, without carrying new content.
func usageSummary(choice oa.ChatCompletionChunkChoice, finish string) bool {
	d := choice.Delta
	return choice.Index == 0 && (choice.FinishReason == "" || choice.FinishReason == finish) &&
		d.Content == "" && d.Refusal == "" && len(d.ToolCalls) == 0 &&
		d.FunctionCall.Name == "" && d.FunctionCall.Arguments == ""
}
