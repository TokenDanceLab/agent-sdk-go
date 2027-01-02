package providers

import (
	"context"
	"errors"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
	a "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
)

func messageEffort(e Effort) a.OutputConfigEffort {
	switch e {
	case EffortLow:
		return a.OutputConfigEffortLow
	case EffortMedium:
		return a.OutputConfigEffortMedium
	case EffortHigh:
		return a.OutputConfigEffortHigh
	case EffortXHigh:
		return a.OutputConfigEffortXhigh
	case EffortMax:
		return a.OutputConfigEffortMax
	}
	return ""
}

func (e endpoint) messages(key string) agents.Model {
	// The Messages service supplies the v1 path segment itself.
	opts := []option.RequestOption{
		option.WithBaseURL(strings.TrimSuffix(e.BaseURL, "/v1")),
		option.WithHTTPClient(e.client()), option.WithMaxRetries(0),
	}
	if key != "" {
		opts = append(opts, option.WithAPIKey(key))
	}
	service := a.NewMessageService(opts...)
	base := a.MessageNewParams{Model: a.Model(e.Model), MaxTokens: e.MaxOutputTokens}
	if base.MaxTokens == 0 {
		base.MaxTokens = 1024
	}
	switch e.Effort {
	case EffortNone:
		disabled := a.NewThinkingConfigDisabledParam()
		base.Thinking = a.ThinkingConfigParamUnion{OfDisabled: &disabled}
	case EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax:
		base.OutputConfig.Effort = messageEffort(e.Effort)
	}
	if e.Instructions != "" {
		base.System = []a.TextBlockParam{{Text: e.Instructions}}
	}
	if len(e.tools) > 0 {
		base.ToolChoice.OfAuto = &a.ToolChoiceAutoParam{DisableParallelToolUse: a.Bool(!e.AllowMultipleCalls)}
	}
	for _, t := range e.tools {
		base.Tools = append(base.Tools, a.ToolUnionParam{OfTool: &a.ToolParam{
			Name: t.name, Description: a.String(t.description), InputSchema: param.Override[a.ToolInputSchemaParam](t.schema),
		}})
	}
	return func(ctx context.Context, t agents.Turn) (agents.Step, error) {
		req := base
		var initial []a.MessageParam
		if t.Continuation == nil {
			var err error
			initial, err = messageContent(t.Messages)
			if err != nil {
				return agents.Step{}, errors.Join(agents.ErrNotSent, err)
			}
			initialMessages(t, func(text string) { initial = append(initial, a.NewUserMessage(a.NewTextBlock(text))) }, func(text string) { initial = append(initial, a.NewAssistantMessage(a.NewTextBlock(text))) })
		}
		messages, replies, inputs, err := begin(t, initial)
		if err != nil {
			return agents.Step{}, err
		}
		var blocks []a.ContentBlockParamUnion
		for _, reply := range replies {
			blocks = append(blocks, a.NewToolResultBlock(reply.id, reply.output, reply.skipped || reply.isError))
		}
		for _, input := range inputs {
			blocks = append(blocks, a.NewTextBlock(input.Text))
		}
		if len(blocks) > 0 {
			messages = append(messages, a.NewUserMessage(blocks...))
		}
		req.Messages = messages
		var msg *a.Message
		var counts tokenCounts
		if e.OnText == nil {
			res, err := service.New(ctx, req)
			if err != nil {
				return agents.Step{}, publicError(err)
			}
			msg = res
			if msg != nil {
				if err := counts.reportMessage(ctx, msg, true); err != nil {
					return agents.Step{}, err
				}
			}
		} else {
			s := service.NewStreaming(ctx, req)
			defer s.Close()
			var acc a.Message
			started, open := false, false
			for s.Next() {
				event := s.Current()
				switch event.Type {
				case "message_start":
					if started {
						return agents.Step{}, ErrResponse
					}
					if err := counts.reportMessage(ctx, &event.Message, false); err != nil {
						return agents.Step{}, err
					}
					started = true
				case "content_block_start":
					if !started || open || event.Index != int64(len(acc.Content)) {
						return agents.Step{}, ErrResponse
					}
					open = true
				case "content_block_delta", "content_block_stop":
					if !open || event.Index != int64(len(acc.Content)-1) {
						return agents.Step{}, ErrResponse
					}
					if event.Type == "content_block_stop" {
						open = false
					}
				case "message_delta":
					if !started || open {
						return agents.Step{}, ErrResponse
					}
					if err := counts.reportMessageDelta(ctx, &event); err != nil {
						return agents.Step{}, err
					}
				case "message_stop":
					if !started || open {
						return agents.Step{}, ErrResponse
					}
					msg = &acc
				case "ping":
					continue
				default:
					return agents.Step{}, ErrResponse
				}
				if msg != nil {
					break
				}
				if acc.Accumulate(event) != nil {
					return agents.Step{}, ErrResponse
				}
				if event.Type == "content_block_delta" && event.Delta.Type == "text_delta" {
					if err := e.emit(ctx, event.Delta.Text); err != nil {
						return agents.Step{}, err
					}
				}
			}
			if err := s.Err(); err != nil {
				return agents.Step{}, publicError(err)
			}
		}
		if msg == nil || msg.Role != "assistant" {
			return agents.Step{}, ErrResponse
		}
		var text strings.Builder
		var calls []agents.Call
		for _, block := range msg.Content {
			switch block.Type {
			case "text":
				text.WriteString(block.Text)
			case "thinking", "redacted_thinking": // Preserved for the next decision only.
			case "tool_use":
				calls = append(calls, agents.Call{ID: block.ID, Name: block.Name, Input: string(block.Input)})
			default:
				return agents.Step{}, ErrResponse
			}
		}
		if (msg.StopReason == "tool_use" && len(calls) > 0) || (msg.StopReason == "end_turn" && len(calls) == 0) {
			return decision(t, append(req.Messages, msg.ToParam()), text.String(), calls), nil
		}
		return agents.Step{}, ErrResponse
	}
}
