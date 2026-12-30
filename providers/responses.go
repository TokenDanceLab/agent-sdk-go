package providers

import (
	"context"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
	oa "github.com/openai/openai-go/v3"
	r "github.com/openai/openai-go/v3/responses"
)

func (e endpoint) responses(key string) agents.Model {
	service := r.NewResponseService(e.openAIOptions(key)...)
	base := r.ResponseNewParams{Model: e.Model, Store: oa.Bool(false), Include: []r.ResponseIncludable{"reasoning.encrypted_content"}}
	if e.Instructions != "" {
		base.Instructions = oa.String(e.Instructions)
	}
	if e.MaxOutputTokens > 0 {
		base.MaxOutputTokens = oa.Int(e.MaxOutputTokens)
	}
	if len(e.tools) > 0 {
		base.ParallelToolCalls = oa.Bool(e.AllowMultipleCalls)
	}
	for _, t := range e.tools {
		base.Tools = append(base.Tools, r.ToolUnionParam{OfFunction: &r.FunctionToolParam{
			Name: t.name, Description: oa.String(t.description), Parameters: t.schema, Strict: oa.Bool(false),
		}})
	}
	return func(ctx context.Context, t agents.Turn) (agents.Step, error) {
		req := base
		var initial []r.ResponseInputItemUnionParam
		if t.Continuation == nil {
			initialMessages(t, func(text string) { initial = append(initial, r.ResponseInputItemParamOfMessage(text, "user")) }, func(text string) { initial = append(initial, r.ResponseInputItemParamOfMessage(text, "assistant")) })
		}
		input, replies, inputs, err := begin(t, initial)
		if err != nil {
			return agents.Step{}, err
		}
		for _, reply := range replies {
			output := r.ResponseInputItemParamOfFunctionCallOutput(reply.output)
			output.OfFunctionCallOutput.CallID = oa.String(reply.id)
			input = append(input, output)
		}
		for _, message := range inputs {
			input = append(input, r.ResponseInputItemParamOfMessage(message.Text, "user"))
		}
		req.Input.OfInputItemList = input
		var out *r.Response
		if e.OnText == nil {
			res, err := service.New(ctx, req)
			if err != nil {
				return agents.Step{}, publicError(err)
			}
			out = res
		} else {
			s := service.NewStreaming(ctx, req)
			defer s.Close()
			for s.Next() {
				event := s.Current()
				switch event.Type {
				case "response.output_text.delta":
					if err := e.emit(ctx, event.Delta); err != nil {
						return agents.Step{}, err
					}
				case "error", "response.failed", "response.incomplete", "response.cancelled":
					return agents.Step{}, ErrResponse
				case "response.completed":
					// Only the terminal response contains the authoritative output items.
					out = &event.Response
				}
				if out != nil {
					break
				}
			}
			if err := s.Err(); err != nil {
				return agents.Step{}, publicError(err)
			}
		}
		if out == nil || out.Status != "completed" || out.Error.Message != "" {
			return agents.Step{}, ErrResponse
		}
		var text strings.Builder
		var calls []agents.Call
		for _, item := range out.Output {
			if item.Status != "" && item.Status != "completed" {
				return agents.Step{}, ErrResponse
			}
			var next r.ResponseInputItemUnionParam
			switch item.Type {
			case "reasoning":
				reasoning := item.AsReasoning().ToParam()
				next.OfReasoning = &reasoning
			case "message":
				for _, part := range item.Content {
					if part.Type != "output_text" {
						return agents.Step{}, ErrResponse
					}
					text.WriteString(part.Text)
				}
				msg := item.AsMessage().ToParam()
				next.OfOutputMessage = &msg
			case "function_call":
				f := item.AsFunctionCall()
				calls = append(calls, agents.Call{ID: f.CallID, Name: f.Name, Input: f.Arguments})
				p := f.ToParam()
				next.OfFunctionCall = &p
			default:
				return agents.Step{}, ErrResponse
			}
			input = append(input, next)
		}
		return decision(t, input, text.String(), calls), nil
	}
}
