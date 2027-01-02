package agents

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Host connects a run to application policy. Supply it on Controls for every
// run and resume. Sessions with a Host stop on ambiguous model outcomes.
// Callbacks run synchronously and should return promptly.
type Host struct {
	// Handoffs enables a serial transfer tool. Reattach the same policy on resume.
	Handoffs *HandoffPolicy `json:"-"`
	// Before may return ErrPaused, another error, a correction, or nil to proceed.
	// It is called again on resume. The transport still owns the last check
	// at the actual network send or external write.
	Before func(context.Context, Action) (*Correction, error)
	// Project supplies transient messages for the initial agent. Changing
	// the projection rebuilds native context from the turn's portable history.
	// A transfer starts a separate view and never calls the source projection.
	Project func(context.Context, Turn) ([]Message, error)
	// Stream can stop a preview or an accepted decision. Committed is a
	// post-commit notification and cannot roll back the result.
	Stream func(StreamEvent) error
}

// ActionKind identifies a point at which the host can stop dispatch.
type ActionKind string

const (
	BeforeModel  ActionKind = "before_model"
	BeforeTools  ActionKind = "before_tools"
	BeforeCommit ActionKind = "before_commit"
)

// Action is a snapshot. Calls contains the next group only. Answer is set
// only at BeforeCommit. Treat both as private application data.
type Action struct {
	// Target is empty until the first confirmed transfer.
	Target string
	// Turn is set only at BeforeModel and never includes a private continuation.
	Turn             *Turn
	Kind             ActionKind
	RunID, AttemptID string
	Step             int
	Calls            []Call
	Answer           string
}

// Correction is scoped to one run. Redelivering the same ID and text is safe.
type Correction struct{ ID, Text string }

type StreamKind string

const (
	Delta     StreamKind = "delta"
	Accepted  StreamKind = "accepted"
	Committed StreamKind = "committed"
)

// StreamEvent.Text is provisional on Delta and final on Committed. Accepted
// records the decision without copying tool arguments or private reasoning.
type StreamEvent struct {
	Kind             StreamKind
	RunID, AttemptID string
	Step             int
	Text             string
}

var (
	ErrPaused        = errors.New("agents: waiting for the host")
	ErrHostRequired  = errors.New("agents: restore the original host policy")
	ErrInputConflict = errors.New("agents: invalid or conflicting correction")
	ErrAfterCommit   = errors.New("agents: notification failed after commit")
)

type policy uint8

const (
	hosted policy = 1 << iota
	authorized
	projected
)

func (h *Host) policy() policy {
	if h == nil {
		return 0
	}
	p := hosted
	if h.Before != nil {
		p |= authorized
	}
	if h.Project != nil {
		p |= projected
	}
	return p
}

func (x *execution) attemptID(step int) string {
	return fmt.Sprintf("%s:model:%d", x.RunID, step)
}

func (x *execution) stream(kind StreamKind, text string) error {
	h := x.control.Host
	if h == nil || h.Stream == nil {
		return nil
	}
	n := x.Result.Steps
	return h.Stream(StreamEvent{Kind: kind, RunID: x.RunID, AttemptID: x.attemptID(n), Step: n, Text: text})
}

// guard applies a correction before its original action can have effects.
func (x *execution) guard(ctx context.Context, kind ActionKind, n int, calls []Call, turn *Turn) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	h := x.control.Host
	if h == nil || h.Before == nil {
		return false, nil
	}
	if turn != nil {
		snapshot := turn.snapshot()
		turn = &snapshot
	}
	var target string
	if tr := x.Result.lastTransfer(); tr != nil {
		target = tr.Target
	}
	correction, err := h.Before(ctx, Action{Target: target, Turn: turn, Kind: kind, RunID: x.RunID, AttemptID: x.attemptID(n), Step: n, Calls: slices.Clone(calls), Answer: x.Answer})
	if err != nil || ctx.Err() != nil {
		return false, errors.Join(err, ctx.Err())
	}
	if correction == nil {
		return false, nil
	}
	if strings.TrimSpace(correction.ID) == "" || strings.TrimSpace(correction.Text) == "" {
		return false, ErrInputConflict
	}
	for _, in := range x.Result.Inputs {
		if in.ID == correction.ID {
			if in.Text != correction.Text {
				return false, ErrInputConflict
			}
			return false, nil
		}
	}
	if kind != BeforeModel && x.Result.Steps >= x.MaxSteps {
		return false, ErrStepLimit
	}
	x.Result.Inputs = append(x.Result.Inputs, Input{ID: correction.ID, Text: correction.Text, AfterReceipts: len(x.Result.Receipts)})
	return x.acceptInput(n, "")
}

func (c Controls) committed(r Result, id string) error {
	if c.Host == nil || c.Host.Stream == nil {
		return nil
	}
	if err := c.Host.Stream(StreamEvent{Kind: Committed, RunID: id, AttemptID: fmt.Sprintf("%s:model:%d", id, r.Steps), Step: r.Steps, Text: r.Text}); err != nil {
		return errors.Join(ErrAfterCommit, err)
	}
	return nil
}

// snapshot omits opaque provider data. Model callbacks alone own continuations.
func (t Turn) snapshot() Turn {
	t.History = t.History.clone()
	t.Inputs = slices.Clone(t.Inputs)
	t.Receipts = slices.Clone(t.Receipts)
	t.Messages = cloneMessages(t.Messages)
	t.Continuation = nil
	return t
}

func (x *execution) prepare(ctx context.Context, n int, continuation any) (Turn, error) {
	prompt, receipts := x.Prompt, x.Result.Receipts
	tr := x.Result.lastTransfer()
	if tr != nil {
		prompt = tr.Prompt
		receipts = receipts[tr.AfterReceipts:]
	}
	t := Turn{Prompt: prompt, History: x.history.clone(), Recovered: x.resuming && continuation == nil,
		Receipts: slices.Clone(receipts), Inputs: x.visibleInputs(), Continuation: continuation}
	h := x.control.Host
	if h == nil {
		return t, nil
	}
	// A source projection belongs to the sender, never to a recipient.
	project := h.Project
	if tr != nil {
		project = nil
	}
	// Reproject after an intervention. A repeated correction ID is a no-op.
	for passes := 0; ; passes++ {
		if err := ctx.Err(); err != nil {
			return Turn{}, err
		}
		if project != nil {
			t.Messages = nil
			msgs, err := project(ctx, t.snapshot())
			if err != nil {
				return Turn{}, err
			}
			if err := ValidateMessages(msgs); err != nil {
				return Turn{}, err
			}
			t.Messages = cloneMessages(msgs)
			if t.Continuation != nil && !reflect.DeepEqual(x.projection, t.Messages) {
				t.Continuation = nil
				t.Recovered = true
			}
		}
		changed, err := x.guard(ctx, BeforeModel, n, nil, &t)
		// A correction queued while the host was projecting or approving
		// the turn must go through the same checks before the first send.
		if err == nil && !changed && (project != nil || h.Before != nil) {
			changed, err = x.take(ctx, n, "")
		}
		if err != nil {
			return Turn{}, err
		}
		if !changed {
			break
		}
		// A continuously updating host must not consume unbounded work in a
		// single model step. Both corrections are already in the checkpoint.
		if passes > 0 {
			return Turn{}, ErrPaused
		}
		t.Inputs = x.visibleInputs()
	}
	x.projection = cloneMessages(t.Messages)
	return t, nil
}

func (a Agent) request(ctx context.Context, x *execution, n int, t Turn) (Step, error) {
	x.control.emit(ModelStarted, n, Call{})
	if err := ctx.Err(); err != nil {
		return Step{}, err
	}
	id := x.attemptID(n)
	x.Result.Steps = n
	x.Result.Attempts = append(x.Result.Attempts, Attempt{ID: id, Step: n, Status: ModelUnknown, Stage: "dispatch"})
	if x.Policy != 0 && x.session != nil {
		x.OpenAttempt = id
	}
	if err := x.save(); err != nil {
		return Step{}, err
	}
	if err := ctx.Err(); err != nil {
		return Step{}, x.failAttempt(errors.Join(ErrNotSent, err))
	}
	out := a.invoke(ctx, x, t)
	if out.refused {
		err := joinCtxErr(ctx, out.err)
		attempt := x.latest()
		attempt.Canceled = errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		attempt.Status = ModelNotSent
		attempt.Report.Usage = &Usage{}
		x.OpenAttempt = ""
		if x.session != nil && x.session.broken {
			return Step{}, err
		}
		if saveErr := x.save(); saveErr != nil {
			return Step{}, errors.Join(err, saveErr)
		}
		return Step{}, err
	}
	if out.nextErr != nil {
		classify := joinCtxErr(ctx, out.nextErr)
		return Step{}, x.finishAttempt(classify, joinCtxErr(ctx, out.err))
	}
	if out.hookFailed {
		return Step{}, x.failHookAttempt(joinCtxErr(ctx, out.err))
	}
	if out.err != nil {
		err := joinCtxErr(ctx, out.err)
		return Step{}, x.finishAttempt(err, err)
	}
	step := out.step
	x.latest().Stage = "response"
	if x.resuming {
		for _, call := range step.Calls {
			if a.reissuesWrite(x, call) {
				return Step{}, x.failAttempt(errors.Join(ErrModelFailed, ErrDuplicateCall))
			}
		}
	}
	if err := x.acceptDecision(step); err != nil {
		return Step{}, x.failAttempt(errors.Join(ErrModelFailed, err))
	}
	x.latest().Status = ModelConfirmed
	x.latest().Canceled = ctx.Err() != nil
	x.OpenAttempt = ""
	if err := x.save(); err != nil {
		return Step{}, err
	}
	if err := ctx.Err(); err != nil {
		return Step{}, err
	}
	if err := x.stream(Accepted, ""); err != nil {
		return Step{}, err
	}
	return step, ctx.Err()
}
