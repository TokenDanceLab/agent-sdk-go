// Package agents runs a bounded tool loop with a caller-supplied model and executor.
//
// An Agent asks the model for one decision at a time. The host checks every
// tool call. A successful call becomes a receipt for the next decision.
// Use a [Session] to retain state across runs. Its zero value lives in
// memory. For process recovery, supply an exclusive [SessionStore] to
// [OpenSession] or open a local journal with sessionfile.Open. On error,
// inspect [Result] and reconcile uncertain effects before retrying.
//
// The providers subpackage connects to Chat Completions, Responses and
// Messages endpoints. A custom Model can run entirely offline.
package agents

import (
	"context"
	"crypto/rand"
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
	// Return Recoverable when an authorized call had no effect and the model can
	// correct its input within the remaining budget. A nil error confirms the
	// call regardless of the output text. For a handoff, return nil only after
	// the target accepts the transfer.
	Execute func(context.Context, Call) (string, error)
	// MaxSteps counts model decisions, including the final answer. Zero means eight.
	MaxSteps int
	// MaxCalls limits admitted calls across the whole run, including skipped calls. Zero means 32.
	MaxCalls int
	// MaxParallelReads bounds simultaneous reads per run. Zero or one is serial.
	MaxParallelReads int
	// MaxToolOutputBytes bounds the UTF-8 byte length of one tool result projected
	// to the model. Zero leaves tool outputs unbounded. Full outputs remain on
	// Receipt.Output for reconciliation.
	MaxToolOutputBytes int
	// IsIndependentRead must opt in every call in a batch for parallel execution.
	// Only classify independent, side-effect-free calls with a concurrency-safe
	// executor. This check must be pure. Execute still authorizes each call.
	IsIndependentRead func(Call) bool
}

// Turn is the current agent's view of the prompt and confirmed receipts.
// After a handoff, Inputs and Receipts start at the latest [Transfer].
// Each Input.AfterReceipts counts receipts in this Turn.
type Turn struct {
	// Messages is a transient host projection. It is never persisted.
	Messages []Message `json:"-"`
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

// Receipt binds a tool outcome to the exact request that produced it.
// Output holds the full authoritative output for reconciliation, or the safe
// error message when Status is ReceiptError. ModelOutput is set only when the
// model received a bounded representation different from Output.
type Receipt struct {
	Call        Call
	Output      string
	Status      ReceiptStatus `json:",omitempty"`
	ModelOutput string        `json:",omitempty"`
}

// ModelView returns ModelOutput when bounded, otherwise Output.
func (r Receipt) ModelView() string {
	if r.ModelOutput != "" {
		return r.ModelOutput
	}
	return r.Output
}

// Result retains confirmed receipts even on error. Text is final on success
// and when only a post-commit notification failed (ErrAfterCommit).
// Reconcile Unconfirmed and AdditionalUnconfirmed before retrying.
// Inputs and Receipts cover the entire run, including earlier agents.
// Use [Result.CurrentView] or the last [Transfer] to inspect the current
// agent's records.
type Result struct {
	// Transfers records each confirmed change of control in execution order.
	Transfers []Transfer `json:",omitempty"`
	// Attempts records model delivery separately from the final answer.
	Attempts []Attempt `json:",omitempty"`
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
	x := execution{checkpoint: &checkpoint{Pending: Pending{Prompt: prompt, RunID: rand.Text()}}, control: c}
	err := a.defaults()
	if err == nil {
		x.MaxSteps, x.MaxCalls = a.MaxSteps, a.MaxCalls
		x.Policy = c.Host.policy()
		err = a.loop(ctx, &x)
		if err == nil {
			err = c.committed(x.Result, x.RunID)
		}
	}
	runID := ""
	if x.started {
		runID = x.RunID
	}
	c.finishRun(ctx, runID, x.Result, err)
	return x.Result, err
}

func (a *Agent) defaults() error {
	if a.Model == nil || a.MaxSteps < 0 || a.MaxCalls < 0 || a.MaxParallelReads < 0 || a.MaxToolOutputBytes < 0 {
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
	control        Controls
	session        *Session
	history        Conversation
	resuming       bool
	observerFailed bool
	projection     []Message
	started        bool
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
	return x.acceptInput(step, answer)
}

func (x *execution) acceptInput(step int, answer string) (bool, error) {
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

// The model and tool executors share a single checkpoint. A restored answer
// or tool batch is consumed directly, without calling Model or replaying deltas.
func (a Agent) loop(ctx context.Context, x *execution) error {
	var continuation any
	if err := x.configureHandoffs(); err != nil {
		return err
	}
	bound := len(x.Result.Transfers)
	if bound != 0 {
		var err error
		a, err = x.bind(ctx)
		if err != nil {
			return err
		}
	}
	if x.Policy != 0 {
		if err := x.save(); err != nil {
			return err
		}
	}
	if len(x.Waiting) > 0 {
		if x.ReplayCheck {
			for _, call := range x.Waiting {
				if a.reissuesWrite(x, call) {
					return ErrDuplicateCall
				}
			}
			x.ReplayCheck = false
		}
		pending := a
		pending.MaxParallelReads = 1
		if err := pending.dispatch(ctx, x); err != nil {
			return err
		}
	}
	if x.Answer != "" {
		if accepted, err := x.final(ctx); err != nil || accepted {
			return err
		}
	}
	for n := x.Result.Steps + 1; n <= a.MaxSteps; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		x.started = true
		if bound != len(x.Result.Transfers) {
			var err error
			a, err = x.bind(ctx)
			if err != nil {
				return err
			}
			continuation = nil
			bound = len(x.Result.Transfers)
		}
		if _, err := x.take(ctx, n, ""); err != nil {
			return err
		}
		t, err := x.prepare(ctx, n, continuation)
		if err != nil {
			return err
		}
		continuation = t.Continuation
		step, err := a.request(ctx, x, n, t)
		if err != nil {
			return err
		}
		if len(x.Waiting) != 0 {
			continuation = step.Continuation
			if err := a.dispatch(ctx, x); err != nil {
				return err
			}
			continue
		}
		if n < a.MaxSteps {
			if took, err := x.take(ctx, n, ""); err != nil {
				return err
			} else if took {
				continue
			}
		}
		x.control.emit(Answered, n, Call{})
		if err := ctx.Err(); err != nil {
			return err
		}
		if n < a.MaxSteps {
			if took, err := x.take(ctx, n, step.Text); err != nil {
				return err
			} else if took {
				continuation = step.Continuation
				continue
			}
		}
		if accepted, err := x.final(ctx); err != nil || accepted {
			return err
		}
	}
	return ErrStepLimit
}

func (x *execution) final(ctx context.Context) (bool, error) {
	if took, err := x.guard(ctx, BeforeCommit, x.Result.Steps, nil, nil); err != nil || took {
		return false, err
	}
	if x.Result.Steps < x.MaxSteps {
		if took, err := x.take(ctx, x.Result.Steps, ""); err != nil || took {
			return false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	x.Result.Text = x.Answer
	return true, nil
}

func (r *checkpoint) acceptDecision(step Step) error {
	if len(step.Calls) == 0 {
		if strings.TrimSpace(step.Text) == "" {
			return ErrInvalidStep
		}
		r.Answer = step.Text
		return nil
	}
	if step.Text != "" {
		return ErrInvalidStep
	}
	if r.Result.Steps >= r.MaxSteps {
		return ErrStepLimit
	}
	if len(step.Calls) > r.MaxCalls-len(r.Seen) {
		return ErrCallLimit
	}
	seen := make(map[string]bool, len(r.Seen)+len(step.Calls))
	for _, id := range r.Seen {
		seen[id] = true
	}
	for _, call := range step.Calls {
		if strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Name) == "" {
			return ErrInvalidStep
		}
		if seen[call.ID] {
			return ErrDuplicateCall
		}
		seen[call.ID] = true
	}
	for _, call := range step.Calls {
		r.Seen = append(r.Seen, call.ID)
	}
	r.Waiting = slices.Clone(step.Calls)
	return nil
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
	start, inputs := 0, x.Result.Inputs
	if tr := x.Result.lastTransfer(); tr != nil {
		start, inputs = tr.AfterReceipts, inputs[tr.AfterInputs:]
	}
	for _, in := range inputs {
		if in.AfterAnswer != "" {
			start = in.AfterReceipts
		}
	}
	key := inputKey(call.Input)
	for i, prior := range x.Result.Receipts {
		if i >= start && prior.Status != ReceiptError && prior.Call.Name == call.Name && inputKey(prior.Call.Input) == key {
			return true
		}
	}
	return false
}
