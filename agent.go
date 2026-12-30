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
	// ErrConfig reports a missing model or an invalid budget.
	ErrConfig = errors.New("agents: missing model or negative budget")
	// ErrInvalidStep indicates an empty, ambiguous or unidentified decision.
	ErrInvalidStep = errors.New("agents: expected a final answer or identified tool calls")
	// ErrDuplicateCall prevents dispatching the same ID twice in one run.
	ErrDuplicateCall = errors.New("agents: repeated tool call ID")
	// ErrStepLimit prevents a call that would leave no step for its result.
	ErrStepLimit = errors.New("agents: no model step left after the proposed tool call")
	// ErrCallLimit prevents admitting a batch beyond the remaining call budget.
	ErrCallLimit = errors.New("agents: tool call limit reached")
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
	// MaxCalls limits admitted calls across the whole run, including skipped calls. Zero means 32.
	MaxCalls int
}

// Turn is a snapshot of the prompt and confirmed receipts, in execution order.
type Turn struct {
	Prompt string
	// Inputs contains accepted corrections and follow-ups in order.
	Inputs   []Input
	Receipts []Receipt
	// Continuation is private model history for the next decision.
	// It is scoped to this Run and is never included in Result.
	Continuation any `json:"-"`
}

// Step holds either a nonblank final answer or a nonempty batch of tool requests.
type Step struct {
	Text  string
	Calls []Call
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
	// Steps counts model decisions started, including failed requests.
	Steps int
	// Inputs preserves earlier answers and the messages the run consumed.
	Inputs      []Input
	Text        string
	Receipts    []Receipt
	Unconfirmed *Call
}

// Run alternates model decisions and tool calls without additional input.
// It never retries a callback. Both callbacks must honor ctx.
func (a Agent) Run(ctx context.Context, prompt string) (Result, error) {
	return a.RunWith(ctx, prompt, Controls{})
}

// RunWith runs the same loop with ordered events, steering and follow-ups.
// A correction supersedes an unfinished answer and skips undispatched calls.
// An executor that has started retains responsibility for its outcome.
// All inputs share the same step budget, call budget and call ID namespace.
func (a Agent) RunWith(ctx context.Context, prompt string, control Controls) (Result, error) {
	result, err := a.loop(ctx, prompt, control)
	control.finish(result, err)
	return result, err
}

func (a Agent) loop(ctx context.Context, prompt string, control Controls) (Result, error) {
	var result Result
	if a.Model == nil || a.MaxSteps < 0 || a.MaxCalls < 0 {
		return result, ErrConfig
	}
	if a.MaxSteps == 0 {
		a.MaxSteps = 8
	}
	if a.MaxCalls == 0 {
		a.MaxCalls = 32
	}

	var continuation any
	seen := make(map[string]bool)
	for number := 1; ; number++ {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		control.take(ctx, &result, number, "")
		if err := ctx.Err(); err != nil {
			return result, err
		}
		result.Steps = number
		control.emit(ModelStarted, number, Call{})
		if err := ctx.Err(); err != nil {
			return result, err
		}
		step, err := a.Model(ctx, Turn{
			Prompt:       prompt,
			Receipts:     slices.Clone(result.Receipts),
			Inputs:       slices.Clone(result.Inputs),
			Continuation: continuation,
		})
		if err != nil {
			return result, err
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}

		if len(step.Calls) == 0 {
			if strings.TrimSpace(step.Text) == "" {
				return result, ErrInvalidStep
			}
			if number < a.MaxSteps && control.take(ctx, &result, number, "") {
				// Do not carry the superseded answer into the corrected request.
				continue
			}
			control.emit(Answered, number, Call{})
			if err := ctx.Err(); err != nil {
				return result, err
			}
			if number < a.MaxSteps && control.take(ctx, &result, number, step.Text) {
				continuation = step.Continuation
				continue
			}
			result.Text = step.Text
			return result, nil
		}

		if step.Text != "" {
			return result, ErrInvalidStep
		}
		if number == a.MaxSteps {
			return result, ErrStepLimit
		}
		if len(step.Calls) > a.MaxCalls-len(seen) {
			return result, ErrCallLimit
		}
		continuation = step.Continuation
		if err := a.dispatch(ctx, control, &result, seen, step.Calls); err != nil {
			return result, err
		}
	}
}

// dispatch validates the complete batch before its first effect. A correction
// closes the remaining calls as skipped, so only confirmed effects become receipts.
func (a Agent) dispatch(ctx context.Context, control Controls, result *Result, seen map[string]bool, proposed []Call) error {
	calls := slices.Clone(proposed)
	for _, call := range calls {
		if strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Name) == "" {
			return ErrInvalidStep
		}
		if seen[call.ID] {
			return ErrDuplicateCall
		}
		seen[call.ID] = true
	}
	number := result.Steps
	for i, call := range calls {
		if err := ctx.Err(); err != nil {
			control.skip(number, calls[i:])
			return err
		}
		if control.take(ctx, result, number, "") {
			control.skip(number, calls[i:])
			break
		}
		if a.Execute == nil {
			control.emit(ToolDenied, number, call)
			control.skip(number, calls[i+1:])
			return ErrDenied
		}
		control.emit(ToolRequested, number, call)
		if err := ctx.Err(); err != nil {
			control.skip(number, calls[i:])
			return err
		}
		if control.take(ctx, result, number, "") {
			control.skip(number, calls[i:])
			break
		}
		output, err := a.Execute(ctx, call)
		if err != nil {
			if errors.Is(err, ErrDenied) {
				control.emit(ToolDenied, number, call)
			} else {
				result.Unconfirmed = &call
				control.emit(ToolUnconfirmed, number, call)
			}
			control.skip(number, calls[i+1:])
			return err
		}
		result.Receipts = append(result.Receipts, Receipt{Call: call, Output: output})
		control.emit(ToolConfirmed, number, call)
	}
	return nil
}
