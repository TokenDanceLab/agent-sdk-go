package providers

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"mime"
	"strings"
	"unicode/utf8"

	"github.com/TokenDanceLab/agent-sdk-go"
	a "github.com/anthropics/anthropic-sdk-go"
	oa "github.com/openai/openai-go/v3"
	r "github.com/openai/openai-go/v3/responses"
)

// Check declared formats only. The provider resolves the reference and
// checks its actual contents and model-specific limits.
func supportsAttachment(protocol Protocol, b agents.Block) bool {
	format := b.MediaType
	if format != "" {
		var err error
		format, _, err = mime.ParseMediaType(format)
		if err != nil {
			return false
		}
	}
	if b.Kind == agents.ImageBlock {
		switch format {
		case "", "image/jpeg", "image/png", "image/gif", "image/webp":
			return protocol != ChatCompletions || b.URL != ""
		}
		return false
	}
	if format == "" || format == "application/pdf" {
		return protocol != ChatCompletions || b.FileID != ""
	}
	if protocol == Messages {
		return b.FileID != "" && format == "text/plain"
	}
	if protocol != Responses {
		return false
	}
	switch format {
	case "application/json", "application/msword", "application/vnd.ms-excel", "application/vnd.ms-powerpoint",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"application/vnd.openxmlformats-officedocument.presentationml.presentation":
		return true
	}
	return strings.HasPrefix(format, "text/")
}

// A provider can also be called directly, outside Agent. Check the entire
// projection before constructing the request. Historical calls are data and
// do not have to be enabled for the current decision.
func checkContent(protocol Protocol, messages []agents.Message) error {
	if err := agents.ValidateMessages(messages); err != nil {
		return fmt.Errorf("%w: %w", ErrConfig, err)
	}
	for _, m := range messages {
		for _, b := range m.Content {
			switch b.Kind {
			case agents.ImageBlock, agents.FileBlock:
				if !supportsAttachment(protocol, b) {
					return fmt.Errorf("%w: unsupported %s reference or format for %s", ErrConfig, b.Kind, protocol)
				}
			case agents.CallBlock:
				input := jsontext.Value(b.Call.Input)
				if !toolName.MatchString(b.Call.Name) || input.Kind() != '{' || !input.IsValid() {
					return fmt.Errorf("%w: expected a function name and JSON object", ErrConfig)
				}
			case agents.ResultBlock:
				if !utf8.ValidString(b.Receipt.Output) || !utf8.ValidString(b.Receipt.ModelOutput) {
					return fmt.Errorf("%w: invalid tool output", ErrConfig)
				}
			}
		}
	}
	return nil
}

func chatContent(dst []oa.ChatCompletionMessageParamUnion, messages []agents.Message) ([]oa.ChatCompletionMessageParamUnion, error) {
	if err := checkContent(ChatCompletions, messages); err != nil {
		return nil, err
	}
	for _, m := range messages {
		switch m.Role {
		case "user":
			var parts []oa.ChatCompletionContentPartUnionParam
			for _, b := range m.Content {
				switch b.Kind {
				case agents.TextBlock:
					parts = append(parts, oa.TextContentPart(b.Text))
				case agents.ImageBlock:
					parts = append(parts, oa.ImageContentPart(oa.ChatCompletionContentPartImageImageURLParam{URL: b.URL}))
				case agents.FileBlock:
					parts = append(parts, oa.FileContentPart(oa.ChatCompletionContentPartFileFileParam{FileID: oa.String(b.FileID)}))
				}
			}
			dst = append(dst, oa.UserMessage(parts))
		case "assistant":
			var msg oa.ChatCompletionAssistantMessageParam
			for _, b := range m.Content {
				if b.Kind == agents.TextBlock {
					if len(msg.ToolCalls) > 0 {
						return nil, fmt.Errorf("%w: chat assistant text must precede calls", ErrConfig)
					}
					msg.Content.OfArrayOfContentParts = append(msg.Content.OfArrayOfContentParts,
						oa.ChatCompletionAssistantMessageParamContentArrayOfContentPartUnion{OfText: &oa.ChatCompletionContentPartTextParam{Text: b.Text}})
					continue
				}
				c := b.Call
				msg.ToolCalls = append(msg.ToolCalls, oa.ChatCompletionMessageToolCallUnionParam{
					OfFunction: &oa.ChatCompletionMessageFunctionToolCallParam{
						ID: c.ID, Function: oa.ChatCompletionMessageFunctionToolCallFunctionParam{Name: c.Name, Arguments: c.Input},
					},
				})
			}
			dst = append(dst, oa.ChatCompletionMessageParamUnion{OfAssistant: &msg})
		case "tool":
			for _, b := range m.Content {
				dst = append(dst, oa.ToolMessage(formatToolOutput(*b.Receipt), b.Receipt.Call.ID))
			}
		}
	}
	return dst, nil
}

func responseContent(messages []agents.Message) ([]r.ResponseInputItemUnionParam, error) {
	if err := checkContent(Responses, messages); err != nil {
		return nil, err
	}
	var dst []r.ResponseInputItemUnionParam
	for _, m := range messages {
		var parts r.ResponseInputMessageContentListParam
		for _, b := range m.Content {
			switch b.Kind {
			case agents.TextBlock:
				if m.Role == "assistant" {
					dst = append(dst, r.ResponseInputItemParamOfMessage(b.Text, "assistant"))
				} else {
					parts = append(parts, r.ResponseInputContentParamOfInputText(b.Text))
				}
			case agents.ImageBlock:
				image := r.ResponseInputContentParamOfInputImage("auto")
				if b.URL != "" {
					image.OfInputImage.ImageURL = oa.String(b.URL)
				} else {
					image.OfInputImage.FileID = oa.String(b.FileID)
				}
				parts = append(parts, image)
			case agents.FileBlock:
				var file r.ResponseInputFileParam
				if b.URL != "" {
					file.FileURL = oa.String(b.URL)
				} else {
					file.FileID = oa.String(b.FileID)
				}
				parts = append(parts, r.ResponseInputContentUnionParam{OfInputFile: &file})
			case agents.CallBlock:
				c := b.Call
				dst = append(dst, r.ResponseInputItemParamOfFunctionCall(c.Input, c.ID, c.Name))
			case agents.ResultBlock:
				output := r.ResponseInputItemParamOfFunctionCallOutput(formatToolOutput(*b.Receipt))
				output.OfFunctionCallOutput.CallID = oa.String(b.Receipt.Call.ID)
				dst = append(dst, output)
			}
		}
		if len(parts) > 0 {
			dst = append(dst, r.ResponseInputItemParamOfMessage(parts, "user"))
		}
	}
	return dst, nil
}

func messageContent(messages []agents.Message) ([]a.MessageParam, error) {
	if err := checkContent(Messages, messages); err != nil {
		return nil, err
	}
	var dst []a.MessageParam
	for i, m := range messages {
		var parts []a.ContentBlockParamUnion
		for _, b := range m.Content {
			var part a.ContentBlockParamUnion
			switch b.Kind {
			case agents.TextBlock:
				part = a.NewTextBlock(b.Text)
			case agents.ImageBlock:
				if b.URL != "" {
					part = a.NewImageBlock(a.URLImageSourceParam{URL: b.URL})
				} else {
					part = a.NewImageBlock(a.FileImageSourceParam{FileID: b.FileID})
				}
			case agents.FileBlock:
				if b.URL != "" {
					part = a.NewDocumentBlock(a.URLPDFSourceParam{URL: b.URL})
				} else {
					part = a.NewDocumentBlock(a.FileDocumentSourceParam{FileID: b.FileID})
				}
			case agents.CallBlock:
				c := b.Call
				part = a.NewToolUseBlock(c.ID, json.RawMessage(c.Input), c.Name)
			case agents.ResultBlock:
				view := b.Receipt.ModelView()
				part = a.NewToolResultBlock(b.Receipt.Call.ID, view, b.Receipt.Status == agents.ReceiptError)
				if view == "" {
					part.OfToolResult.Content = nil
				}
			}
			parts = append(parts, part)
		}
		switch {
		case m.Role == "assistant":
			dst = append(dst, a.NewAssistantMessage(parts...))
		case m.Role == "tool" && i > 0 && messages[i-1].Role == "tool":
			// Parallel results must share the user message after tool_use.
			last := &dst[len(dst)-1]
			last.Content = append(last.Content, parts...)
		default:
			dst = append(dst, a.NewUserMessage(parts...))
		}
	}
	return dst, nil
}
