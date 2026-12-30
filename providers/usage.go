package providers

import (
	"context"
	"math"

	"github.com/TokenDanceLab/agent-sdk-go"
	a "github.com/anthropics/anthropic-sdk-go"
	oa "github.com/openai/openai-go/v3"
	r "github.com/openai/openai-go/v3/responses"
)

// Each wire count is cumulative. A later frame can omit a count or explicitly
// replace it with zero. Keep presence separate from the value until reporting.
type tokenCount struct {
	value int64
	known bool
}

func (c *tokenCount) set(value int64, present bool) {
	if present {
		c.value, c.known = value, true
	}
}

type tokenCounts struct {
	input, output, read, write, reasoning tokenCount
}

func (c *tokenCounts) reportChat(ctx context.Context, id, model, finish string, u *oa.CompletionUsage, final bool) error {
	c.input.set(u.PromptTokens, u.JSON.PromptTokens.Valid())
	c.output.set(u.CompletionTokens, u.JSON.CompletionTokens.Valid())
	c.read.set(u.PromptTokensDetails.CachedTokens, u.PromptTokensDetails.JSON.CachedTokens.Valid())
	c.write.set(u.PromptTokensDetails.CacheWriteTokens, u.PromptTokensDetails.JSON.CacheWriteTokens.Valid())
	c.reasoning.set(u.CompletionTokensDetails.ReasoningTokens, u.CompletionTokensDetails.JSON.ReasoningTokens.Valid())
	return c.report(ctx, id, model, finish, final && u.JSON.CompletionTokens.Valid())
}

func (c *tokenCounts) reportResponse(ctx context.Context, res *r.Response, finish string) error {
	u := &res.Usage
	c.input.set(u.InputTokens, u.JSON.InputTokens.Valid())
	c.output.set(u.OutputTokens, u.JSON.OutputTokens.Valid())
	c.read.set(u.InputTokensDetails.CachedTokens, u.InputTokensDetails.JSON.CachedTokens.Valid())
	c.write.set(u.InputTokensDetails.CacheWriteTokens, u.InputTokensDetails.JSON.CacheWriteTokens.Valid())
	c.reasoning.set(u.OutputTokensDetails.ReasoningTokens, u.OutputTokensDetails.JSON.ReasoningTokens.Valid())
	return c.report(ctx, res.ID, res.Model, finish, finish != "" && u.JSON.OutputTokens.Valid())
}

func (c *tokenCounts) reportMessage(ctx context.Context, msg *a.Message, final bool) error {
	u := &msg.Usage
	c.input.set(u.InputTokens, u.JSON.InputTokens.Valid())
	c.output.set(u.OutputTokens, u.JSON.OutputTokens.Valid())
	c.read.set(u.CacheReadInputTokens, u.JSON.CacheReadInputTokens.Valid())
	c.write.set(u.CacheCreationInputTokens, u.JSON.CacheCreationInputTokens.Valid())
	c.reasoning.set(u.OutputTokensDetails.ThinkingTokens, u.OutputTokensDetails.JSON.ThinkingTokens.Valid())
	return c.reportMessageCounts(ctx, msg.ID, string(msg.Model), string(msg.StopReason), final)
}

func (c *tokenCounts) reportMessageDelta(ctx context.Context, event *a.MessageStreamEventUnion) error {
	u := &event.Usage
	c.input.set(u.InputTokens, u.JSON.InputTokens.Valid())
	c.output.set(u.OutputTokens, u.JSON.OutputTokens.Valid())
	c.read.set(u.CacheReadInputTokens, u.JSON.CacheReadInputTokens.Valid())
	c.write.set(u.CacheCreationInputTokens, u.JSON.CacheCreationInputTokens.Valid())
	c.reasoning.set(u.OutputTokensDetails.ThinkingTokens, u.OutputTokensDetails.JSON.ThinkingTokens.Valid())
	finish := string(event.Delta.StopReason)
	return c.reportMessageCounts(ctx, "", "", finish, finish != "" && u.JSON.OutputTokens.Valid())
}

func (c tokenCounts) report(ctx context.Context, id, model, finish string, final bool) error {
	report := agents.ModelReport{RequestID: id, Model: model, FinishReason: finish}
	if c != (tokenCounts{}) {
		report.Usage = &agents.Usage{
			InputTokens: c.input.value, OutputTokens: c.output.value,
			CacheReadTokens: c.read.value, CacheWriteTokens: c.write.value,
			ReasoningTokens: c.reasoning.value,
			Partial:         !final || !c.input.known || !c.output.known,
		}
	}
	return agents.ReportModel(ctx, report)
}

// Messages reports uncached input separately. Normalize on a copy so
// cumulative stream frames can replace counters without double counting.
func (c tokenCounts) reportMessageCounts(ctx context.Context, id, model, finish string, final bool) error {
	for _, part := range []int64{c.read.value, c.write.value} {
		if part < 0 || c.input.value > math.MaxInt64-part {
			return agents.ErrInvalidUsage
		}
		c.input.value += part
	}
	return c.report(ctx, id, model, finish, final)
}
