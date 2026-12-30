// Package agents runs a bounded tool loop with a caller-supplied model and executor.
//
// An Agent asks the model for one decision at a time. The host checks every
// tool call. A successful call becomes a receipt for the next decision.
// Use a Session to retain state across runs. On error check the receipts
// and all unconfirmed calls in Result before retrying any operation.
//
// The providers subpackage connects to Chat Completions, Responses and
// Messages endpoints. A custom Model can run entirely offline.
package agents

import (
	"context"
	"encoding/json/jsontext"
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
	// MaxParallelReads bounds simultaneous reads per run. Zero or one is serial.
	MaxParallelReads int
	// IsIndependentRead must opt in every call in a batch for parallel execution.
	// Only classify independent, side-effect-free calls with a concurrency-safe
	// executor. This check must be pure. Execute still authorizes each call.
	IsIndependentRead func(Call) bool
}

// Turn is a snapshot of the prompt and confirmed receipts, in request order.
type Turn struct {
	// History contains only the selected branch's prior messages and summary.
	History Conversation
	// Recovered indicates receipts restored without a private continuation.
	Recovered bool
	Prompt    string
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
// Reconcile Unconfirmed and AdditionalUnconfirmed before retrying.
type Result struct {
	// Steps counts model decisions started, including failed requests.
	Steps int
	// Inputs preserves earlier answers and the messages the run consumed.
	Inputs      []Input
	Text        string
	Receipts    []Receipt
	Unconfirmed *Call // First uncertain call in request order.
	// AdditionalUnconfirmed lists any further uncertain calls in request order.
	AdditionalUnconfirmed []Call `json:",omitempty"`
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
func (a Agent) RunWith(ctx context.Context, prompt string, c Controls) (Result, error) {
	x := execution{checkpoint: &checkpoint{Pending: Pending{Prompt: prompt}}, control: c}
	err := a.defaults()
	if err == nil {
		err = a.loop(ctx, &x)
	}
	c.finish(x.Result, err)
	return x.Result, err
}

func (a *Agent) defaults() error {
	if a.Model == nil || a.MaxSteps < 0 || a.MaxCalls < 0 || a.MaxParallelReads < 0 {
		return ErrConfig
	}
	if a.MaxSteps == 0 {
		a.MaxSteps = 8
	}
	if a.MaxCalls == 0 {
		a.MaxCalls = 32
	}
	return nil
}

type execution struct {
	*checkpoint
	control  Controls
	session  *Session
	history  Conversation
	resuming bool
}

func (x *execution) save() error {
	if x.session == nil {
		return nil
	}
	return x.session.commit(x.session.cursor.Head, x.checkpoint, nil)
}

func (x *execution) take(ctx context.Context, step int, answer string) (bool, error) {
	if !x.control.take(ctx, &x.Result, answer) {
		return false, nil
	}
	x.Answer = ""
	waiting := x.Waiting
	x.Waiting = nil
	if err := x.save(); err != nil {
		return false, err
	}
	kind := Steered
	if answer != "" {
		kind = FollowedUp
		x.resuming = false
	}
	x.control.emit(kind, step, Call{})
	x.control.skip(step, waiting)
	return true, nil
}

func (a Agent) loop(ctx context.Context, x *execution) error {
	var continuation any
	seen := make(map[string]bool, len(x.Seen))
	for _, id := range x.Seen {
		seen[id] = true
	}
	if len(x.Waiting) > 0 {
		// A stored suffix may belong to a mixed batch whose write is done.
		pending := a
		pending.MaxParallelReads = 1
		if err := pending.dispatch(ctx, x); err != nil {
			return err
		}
	}
	for number := x.Result.Steps + 1; number <= a.MaxSteps; number++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := x.take(ctx, number, ""); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		x.Result.Steps = number
		if err := x.save(); err != nil {
			return err
		}
		x.control.emit(ModelStarted, number, Call{})
		if err := ctx.Err(); err != nil {
			return err
		}
		step, err := a.Model(ctx, Turn{
			Prompt:       x.Prompt,
			History:      x.history.clone(),
			Recovered:    x.resuming && continuation == nil,
			Receipts:     slices.Clone(x.Result.Receipts),
			Inputs:       slices.Clone(x.Result.Inputs),
			Continuation: continuation,
		})
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(step.Calls) == 0 {
			if strings.TrimSpace(step.Text) == "" {
				return ErrInvalidStep
			}
			if number < a.MaxSteps {
				if took, err := x.take(ctx, number, ""); err != nil {
					return err
				} else if took {
					continue
				}
			}
			if x.session != nil {
				x.Answer = step.Text
				if err := x.save(); err != nil {
					return err
				}
			}
			x.control.emit(Answered, number, Call{})
			if err := ctx.Err(); err != nil {
				return err
			}
			if number < a.MaxSteps {
				if took, err := x.take(ctx, number, step.Text); err != nil {
					return err
				} else if took {
					continuation = step.Continuation
					continue
				}
			}
			x.Result.Text = step.Text
			return nil
		}
		if step.Text != "" {
			return ErrInvalidStep
		}
		if number == a.MaxSteps {
			return ErrStepLimit
		}
		if len(step.Calls) > a.MaxCalls-len(seen) {
			return ErrCallLimit
		}
		for _, call := range step.Calls {
			if strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Name) == "" {
				return ErrInvalidStep
			}
			if x.resuming && a.reissuesWrite(x, call) {
				return ErrDuplicateCall
			}
			if seen[call.ID] {
				return ErrDuplicateCall
			}
			seen[call.ID] = true
		}
		if x.session != nil {
			for _, call := range step.Calls {
				x.Seen = append(x.Seen, call.ID)
			}
		}
		x.Waiting = slices.Clone(step.Calls)
		if err := x.save(); err != nil {
			return err
		}
		continuation = step.Continuation
		if err := a.dispatch(ctx, x); err != nil {
			return err
		}
	}
	return ErrStepLimit
}

// Match replayed requests even when a provider rewrites JSON whitespace or
// object order. Preserve number spelling and non-JSON inputs exactly.
func inputKey(input string) string {
	v := jsontext.Value(input)
	if v.Format(jsontext.ReorderRawObjects(true)) != nil {
		return input
	}
	return string(v)
}

func (a Agent) reissuesWrite(x *execution, call Call) bool {
	if a.IsIndependentRead != nil && a.IsIndependentRead(call) {
		return false
	}
	start := 0
	for _, in := range x.Result.Inputs {
		if in.AfterAnswer != "" {
			start = in.AfterReceipts
		}
	}
	key := inputKey(call.Input)
	for i, prior := range x.Result.Receipts {
		if i >= start && prior.Call.Name == call.Name && inputKey(prior.Call.Input) == key {
			return true
		}
	}
	return false
}
