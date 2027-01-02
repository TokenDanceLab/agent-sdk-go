package agents

import (
	"context"
	"errors"
	"strings"
)

// Controls belongs to one run. The host owns the channels and their buffers.
// RunWith never waits for input or closes a channel. Only independent reads
// can run concurrently within a run.
// Use context cancellation to stop the run. Buffered inputs left after
// return remain available to the host.
type Controls struct {
	// Host opts into dispatch guards, model delivery tracking and projection.
	Host *Host
	// Steer supplies corrections before the next decision or tool dispatch.
	Steer <-chan string
	// FollowUp supplies new work after a natural answer.
	FollowUp <-chan string
	// OnEvent runs synchronously in order. Return promptly and do not panic.
	OnEvent func(Event)
	// Hooks attaches runtime-only callbacks to this run. They are never
	// persisted and do not change Host policy. Nil adds no work.
	Hooks *Hooks
}

// Input records a consumed user message. AfterAnswer is empty for a correction.
// A follow-up preserves the answer that preceded it. AfterReceipts is the
// number of preceding receipts in the containing [Turn] or [Result].
type Input struct {
	ID            string `json:",omitempty"`
	Text          string
	AfterAnswer   string
	AfterReceipts int
}

// EventKind identifies a transition in a run.
type EventKind string

const (
	ModelStarted    EventKind = "model_started"
	Steered         EventKind = "steered"
	FollowedUp      EventKind = "followed_up"
	ToolRequested   EventKind = "tool_requested"
	ToolConfirmed   EventKind = "tool_confirmed"
	ToolErrored     EventKind = "tool_errored"
	ToolSkipped     EventKind = "tool_skipped"
	ToolDenied      EventKind = "tool_denied"
	ToolUnconfirmed EventKind = "tool_unconfirmed"
	Answered        EventKind = "answered"
	RunFinished     EventKind = "run_finished"
)

// Outcome classifies a run's terminal event. The returned error carries details.
type Outcome string

const (
	Paused       Outcome = "paused"
	Completed    Outcome = "completed"
	Canceled     Outcome = "canceled"
	Failed       Outcome = "failed"
	Denied       Outcome = "denied"
	Unconfirmed  Outcome = "unconfirmed"
	LimitReached Outcome = "limit_reached"
)

// Event is a metadata-only notification. Step counts model decisions from
// one, or zero before the first decision. Outcome is set only on RunFinished.
// IDs and names come from the model and should be treated as untrusted.
type Event struct {
	Kind    EventKind
	Step    int
	CallID  string
	Tool    string
	Outcome Outcome
}

func (c Controls) emit(kind EventKind, step int, call Call) {
	if c.OnEvent != nil {
		c.OnEvent(Event{Kind: kind, Step: step, CallID: call.ID, Tool: call.Name})
	}
}

func (c Controls) finish(r Result, err error) {
	if c.OnEvent == nil {
		return
	}
	var outcome Outcome
	switch {
	case errors.Is(err, ErrAfterCommit):
		outcome = Completed
	case errors.Is(err, ErrPaused):
		outcome = Paused
	case r.Unconfirmed != nil || errors.Is(err, ErrModelUnresolved):
		outcome = Unconfirmed
	case err == nil:
		outcome = Completed
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		outcome = Canceled
	case errors.Is(err, ErrDenied):
		outcome = Denied
	case errors.Is(err, ErrStepLimit) || errors.Is(err, ErrCallLimit):
		outcome = LimitReached
	default:
		outcome = Failed
	}
	c.OnEvent(Event{Kind: RunFinished, Step: r.Steps, Outcome: outcome})
}

// take consumes at most one nonblank message. A closed channel behaves
// like an empty one once its buffered values are exhausted.
func (c Controls) take(ctx context.Context, r *Result, answer string) bool {
	ch := c.Steer
	if answer != "" {
		ch = c.FollowUp
	}
	if ch == nil {
		return false
	}
	// Skip blanks already waiting without letting a busy producer starve
	// the next model decision.
	for range max(1, len(ch)) {
		if ctx.Err() != nil {
			return false
		}
		select {
		case text, ok := <-ch:
			if !ok {
				return false
			}
			if strings.TrimSpace(text) == "" {
				continue
			}
			r.Inputs = append(r.Inputs, Input{Text: text, AfterAnswer: answer, AfterReceipts: len(r.Receipts)})

			return true
		default:
			return false
		}
	}
	return false
}

func (c Controls) skip(n int, calls []Call) {
	for _, call := range calls {
		c.emit(ToolSkipped, n, call)
	}
}
