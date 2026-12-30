// Package agents runs a bounded tool loop with a caller-supplied model and executor.
//
// An Agent asks the model for one decision at a time. The host checks every
// tool call. A successful call becomes a receipt for the next decision.
// Run state stays in memory. If Run returns an error, check Result.Unconfirmed
// and earlier receipts before retrying any operation.
//
// The providers subpackage connects to Chat Completions, Responses and
// Messages endpoints. A custom Model can run entirely offline.
package agents

import (
	"context"
	"errors"
	"slices"
	"strings"
)

var (
	// ErrConfig reports a missing model or an invalid step budget.
	ErrConfig = errors.New("agents: missing model or negative step limit")
	// ErrInvalidStep indicates an empty, ambiguous or unidentified decision.
	ErrInvalidStep = errors.New("agents: expected a final answer or one identified tool call")
	// ErrDuplicateCall prevents dispatching the same ID twice in one run.
	ErrDuplicateCall = errors.New("agents: repeated tool call ID")
	// ErrStepLimit prevents a call that would leave no step for its result.
	ErrStepLimit = errors.New("agents: no model step left after the proposed tool call")
	// ErrDenied signals that the host refused a call before it had any effect.
	ErrDenied = errors.New("agents: tool call denied")
)

// Model chooses the next step from a snapshot of the current turn.
type Model func(context.Context, Turn) (Step, error)

// Agent holds configuration. Each Run has its own history and call IDs.
// Sharing an Agent across goroutines requires concurrency-safe callbacks.
type Agent struct {
	// Model returns one decision. The caller supplies any provider configuration.
	Model Model
	// Execute checks the current authority and dispatches one call. Nil denies
	// every call. Return ErrDenied only when the call never took effect.
	Execute func(context.Context, Call) (string, error)
	// MaxSteps counts model decisions, including the final answer. Zero means eight.
	MaxSteps int
}

// Turn is a snapshot of the prompt and confirmed receipts, in execution order.
type Turn struct {
	Prompt   string
	Receipts []Receipt
	// Continuation is private model state from the preceding confirmed call.
	// It is scoped to this Run and is never included in Result.
	Continuation any `json:"-"`
}

// Step holds either a nonblank final answer or a single tool request.
type Step struct {
	Text string
	Call *Call
	// Continuation can carry provider-specific items to the next decision.
	Continuation any `json:"-"`
}

// Call is a request from the model. The host defines the input format and
// validates the name and input. The ID must be unique within a run.
type Call struct {
	ID    string
	Name  string
	Input string
}

// Receipt binds a confirmed tool output to the exact request that produced it.
type Receipt struct {
	Call   Call
	Output string
}

// Result retains confirmed receipts even on error. Text is final only on success.
// If Unconfirmed is set, reconcile that operation before attempting another run.
type Result struct {
	Text        string
	Receipts    []Receipt
	Unconfirmed *Call
}

// Run alternates model decisions and tool calls. It never retries a callback.
// Cancellation is cooperative. Both callbacks must honor ctx.
func (a Agent) Run(ctx context.Context, prompt string) (Result, error) {
	var result Result
	if a.Model == nil || a.MaxSteps < 0 {
		return result, ErrConfig
	}
	if a.MaxSteps == 0 {
		a.MaxSteps = 8
	}
	var continuation any
	seen := make(map[string]bool)
	for remaining := a.MaxSteps; ; remaining-- {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		step, err := a.Model(ctx, Turn{
			Prompt:       prompt,
			Receipts:     slices.Clone(result.Receipts),
			Continuation: continuation,
		})
		if err != nil {
			return result, err
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if step.Call == nil {
			if strings.TrimSpace(step.Text) == "" {
				return result, ErrInvalidStep
			}
			result.Text = step.Text
			return result, nil
		}

		call := *step.Call
		if step.Text != "" || strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Name) == "" {
			return result, ErrInvalidStep
		}
		if seen[call.ID] {
			return result, ErrDuplicateCall
		}
		// An action on the last step would leave no chance to read its result.
		if remaining == 1 {
			return result, ErrStepLimit
		}
		if a.Execute == nil {
			return result, ErrDenied
		}

		seen[call.ID] = true
		output, err := a.Execute(ctx, call)
		if err != nil {
			if !errors.Is(err, ErrDenied) {
				result.Unconfirmed = &call
			}
			return result, err
		}
		continuation = step.Continuation
		result.Receipts = append(result.Receipts, Receipt{Call: call, Output: output})
	}
}
