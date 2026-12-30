package providers

import (
	"context"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
	a "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
)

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
	if e.Instructions != "" {
		base.System = []a.TextBlockParam{{Text: e.Instructions}}
	}
	if len(e.tools) > 0 {
		base.ToolChoice.OfAuto = &a.ToolChoiceAutoParam{DisableParallelToolUse: a.Bool(true)}
	}
	for _, t := range e.tools {
		base.Tools = append(base.Tools, a.ToolUnionParam{OfTool: &a.ToolParam{
			Name: t.name, Description: a.String(t.description), InputSchema: param.Override[a.ToolInputSchemaParam](t.schema),
		}})
	}
	return func(ctx context.Context, t agents.Turn) (agents.Step, error) {
		req := base
		if len(t.Receipts) == 0 {
			req.Messages = []a.MessageParam{a.NewUserMessage(a.NewTextBlock(t.Prompt))}
		} else {
			history, last, err := resume[a.MessageParam](t)
			if err != nil {
				return agents.Step{}, err
			}
			req.Messages = append(history, a.NewUserMessage(a.NewToolResultBlock(last.Call.ID, last.Output, false)))
		}
		var msg *a.Message
		if e.OnText == nil {
			res, err := service.New(ctx, req)
			if err != nil {
				return agents.Step{}, publicError(err)
			}
			msg = res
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
		var call *agents.Call
		for _, block := range msg.Content {
			switch block.Type {
			case "text":
				text.WriteString(block.Text)
			case "thinking", "redacted_thinking": // Preserved for the next decision only.
			case "tool_use":
				if call != nil {
					return agents.Step{}, ErrResponse
				}
				call = &agents.Call{ID: block.ID, Name: block.Name, Input: string(block.Input)}
			default:
				return agents.Step{}, ErrResponse
			}
		}
		if msg.StopReason == "tool_use" && call != nil {
			return agents.Step{Call: call, Continuation: append(req.Messages, msg.ToParam())}, nil
		}
		if msg.StopReason == "end_turn" && call == nil {
			return agents.Step{Text: text.String()}, nil
		}
		return agents.Step{}, ErrResponse
	}
}
