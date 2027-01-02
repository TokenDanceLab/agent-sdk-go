package agents

import (
	"context"
	"errors"
	"sync"
)

// Usage is a cumulative provider snapshot for one request. A nil Usage
// means unknown. A zero-valued Usage is a known zero. Partial marks an
// incomplete snapshot. Input includes cache reads and cache writes.
// Output includes reasoning tokens. Never add those subsets twice.
type Usage struct {
	InputTokens, OutputTokens                          int64
	CacheReadTokens, CacheWriteTokens, ReasoningTokens int64
	Partial                                            bool
}

// ModelReport holds only provider identifiers, finish reason and counters.
// Do not put raw responses, credentials or private reasoning here.
type ModelReport struct {
	RequestID, Model, FinishReason string
	Usage                          *Usage
}

// ModelStatus describes delivery separately from known usage.
type ModelStatus string

const (
	ModelUnknown   ModelStatus = "unknown"
	ModelNotSent   ModelStatus = "not_sent"
	ModelConfirmed ModelStatus = "confirmed"
	ModelFailed    ModelStatus = "failed"
)

// Attempt records one call to Model. ID is stable for reconciliation.
// Report.RequestID is the provider's identifier, when available.
type Attempt struct {
	ID       string
	Step     int
	Status   ModelStatus
	Stage    string
	Canceled bool
	Report   ModelReport
}

// ModelResolution is a destination-verified outcome for an interrupted
// attempt. Only ModelConfirmed takes a Step. Continuation is never restored.
type ModelResolution struct {
	Status ModelStatus
	Step   Step
	Report ModelReport
}

var (
	ErrNotSent         = errors.New("agents: model request was not sent")
	ErrModelFailed     = errors.New("agents: model request definitively failed")
	ErrModelUnresolved = errors.New("agents: verify the pending model request")
	ErrInvalidUsage    = errors.New("agents: invalid token counts")
	ErrModelClosed     = errors.New("agents: model callback has returned")
)

func (r ModelReport) clone() ModelReport {
	if r.Usage != nil {
		u := *r.Usage
		r.Usage = &u
	}
	return r
}

func (r *ModelReport) merge(next ModelReport) error {
	if u := next.Usage; u != nil {
		if min(u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.ReasoningTokens) < 0 {
			return ErrInvalidUsage
		}
		if !u.Partial && (u.ReasoningTokens > u.OutputTokens || u.CacheReadTokens > u.InputTokens || u.CacheWriteTokens > u.InputTokens-u.CacheReadTokens) {
			return ErrInvalidUsage
		}
		r.Usage = next.clone().Usage
	}
	if next.RequestID != "" {
		r.RequestID = next.RequestID
	}
	if next.Model != "" {
		r.Model = next.Model
	}
	if next.FinishReason != "" {
		r.FinishReason = next.FinishReason
	}
	return nil
}

type attemptKey struct{}
type reporter struct {
	mu  sync.Mutex
	id  string
	run *execution
	err error
}

// AttemptID returns the stable ID inside Model, or an empty string outside it.
func AttemptID(ctx context.Context) string {
	m, _ := ctx.Value(attemptKey{}).(*reporter)
	if m == nil {
		return ""
	}
	return m.id
}

// ReportModel updates the current attempt. Usage replaces the previous
// snapshot. Empty identifiers and nil usage preserve earlier values.
// Outside an agent loop this is a no-op.
func ReportModel(ctx context.Context, report ModelReport) error {
	return updateModel(ctx, true, func(x *execution, r *Attempt) error {
		if err := r.Report.merge(report); err != nil {
			return err
		}
		if x.Policy != 0 {
			return x.save()
		}
		return nil
	})
}

// EmitText forwards a preview to the host without adding it to the journal.
// Propagate a returned error to the caller and stop reading the stream.
func EmitText(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if text == "" {
		return nil
	}
	return updateModel(ctx, false, func(x *execution, r *Attempt) error {
		if r.Stage != "stream" {
			r.Stage = "stream"
			// Persist delivery evidence before a preview can reach the host.
			if x.Policy != 0 {
				if err := x.save(); err != nil {
					return err
				}
			}
		}
		return x.stream(Delta, text)
	})
}

func updateModel(ctx context.Context, finalReport bool, f func(*execution, *Attempt) error) error {
	m, _ := ctx.Value(attemptKey{}).(*reporter)
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run == nil {
		return ErrModelClosed
	}
	if m.err != nil && !finalReport {
		return m.err
	}
	if m.run.session != nil && m.run.session.broken {
		return ErrClosed
	}
	if failure := f(m.run, m.run.latest()); failure != nil {
		if m.err == nil {
			m.err = failure
		} else {
			m.err = errors.Join(m.err, failure)
		}
		return failure
	}
	return nil
}

func (r *checkpoint) latest() *Attempt { return &r.Result.Attempts[len(r.Result.Attempts)-1] }

func (m *reporter) close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.run = nil
	return m.err
}

type modelOutcome struct {
	step       Step
	err        error
	nextErr    error
	refused    bool
	hookFailed bool
}

func (a Agent) invoke(ctx context.Context, x *execution, t Turn) (out modelOutcome) {
	m := &reporter{id: x.latest().ID, run: x}
	defer func() {
		if failure := m.close(); failure != nil {
			x.observerFailed = true
			if out.err == nil {
				out.err = failure
			} else if !errors.Is(out.err, failure) {
				out.err = errors.Join(out.err, failure)
			}
		}
	}()
	ctx = context.WithValue(ctx, attemptKey{}, m)
	h := x.control.Hooks
	if h == nil || h.AroundModel == nil {
		out.step, out.err = a.Model(ctx, t)
		if out.err != nil {
			out.nextErr = out.err
		}
		return out
	}
	call := ModelCall{RunID: x.RunID, AttemptID: m.id, Step: x.latest().Step, Turn: t.snapshot()}
	called := 0
	var nextErr error
	next := func(nctx context.Context) (Step, error) {
		called++
		if called > 1 {
			return Step{}, ErrHook
		}
		// AttemptID and the reporter stay bound to this attempt even when the
		// hook passes a context that does not derive from the run context.
		step, err := a.Model(context.WithValue(nctx, attemptKey{}, m), t)
		nextErr = err
		return step, err
	}
	step, hookErr := h.AroundModel(ctx, call, next)
	switch {
	case called == 0:
		out.refused = true
		if hookErr == nil {
			hookErr = ErrHook
		}
		out.err = hookErr
	case nextErr != nil:
		out.nextErr = nextErr
		out.err = joinHookErr(nextErr, hookErr)
	case hookErr != nil:
		out.hookFailed = true
		out.err = hookErr
	default:
		out.step = step
	}
	return out
}

// A model name can be known before dispatch. Response metadata, partial
// counts and streamed text are incompatible with a claim of non-delivery.
func (r ModelReport) allowsNotSent() bool {
	return r.RequestID == "" && r.FinishReason == "" && (r.Usage == nil || *r.Usage == (Usage{}))
}

func (a Attempt) allowsNotSent() bool {
	return a.Stage == "dispatch" && a.Report.allowsNotSent()
}

func (x *execution) failAttempt(err error) error {
	return x.finishAttempt(err, err)
}

func (x *execution) finishAttempt(classify, err error) error {
	attempt := x.latest()
	attempt.Canceled = errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	switch {
	case x.observerFailed:
		// Observer errors do not prove anything about network delivery.
	case errors.Is(classify, ErrNotSent) && attempt.allowsNotSent():
		attempt.Status = ModelNotSent
		attempt.Report.Usage = &Usage{}
	case errors.Is(classify, ErrModelFailed):
		attempt.Status = ModelFailed
	}
	if attempt.Status != ModelUnknown {
		x.OpenAttempt = ""
	}
	if x.session != nil && x.session.broken {
		return err
	}
	if saveErr := x.save(); saveErr != nil {
		return errors.Join(err, saveErr)
	}
	if x.OpenAttempt != "" {
		return errors.Join(ErrModelUnresolved, err)
	}
	return err
}

// failHookAttempt records that a model request succeeded but the hook failed.
// The effect may have been charged, so the attempt is failed unless an observer
// failure already made delivery ambiguous.
func (x *execution) failHookAttempt(err error) error {
	attempt := x.latest()
	attempt.Canceled = errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	if !x.observerFailed {
		attempt.Status = ModelFailed
		x.OpenAttempt = ""
	}
	if x.session != nil && x.session.broken {
		return err
	}
	if saveErr := x.save(); saveErr != nil {
		return errors.Join(err, saveErr)
	}
	if x.OpenAttempt != "" {
		return errors.Join(ErrModelUnresolved, err)
	}
	return err
}

// ResolveModel attaches a verified decision or a known delivery failure to
// the original attempt. It never calls a model, streams text or invokes tools.
func (s *Session) ResolveModel(id string, outcome ModelResolution) error {
	if err := s.lock(); err != nil {
		return err
	}
	defer s.writer.Unlock()
	r := s.cursor.Run.clone()
	if r == nil || id == "" || r.OpenAttempt != id {
		return ErrModelUnresolved
	}
	m := r.latest()
	if outcome.Report.RequestID != "" && m.Report.RequestID != "" && outcome.Report.RequestID != m.Report.RequestID {
		return ErrModelUnresolved
	}
	// Check both snapshots before a proposed zero can replace recorded usage.
	if outcome.Status == ModelNotSent && (!m.allowsNotSent() || !outcome.Report.allowsNotSent()) {
		return ErrModelUnresolved
	}
	if err := m.Report.merge(outcome.Report); err != nil {
		return err
	}
	switch outcome.Status {
	case ModelConfirmed:
		r.ReplayCheck = len(outcome.Step.Calls) > 0
		if err := r.acceptDecision(outcome.Step); err != nil {
			return err
		}
	case ModelFailed, ModelNotSent:
		if outcome.Step.Text != "" || len(outcome.Step.Calls) > 0 {
			return ErrInvalidStep
		}
		if outcome.Status == ModelNotSent {
			m.Report.Usage = &Usage{}
		}
	default:
		return ErrModelUnresolved
	}
	r.OpenAttempt = ""
	m.Status = outcome.Status
	m.Stage = "resolved"
	return s.commit(s.cursor.Head, r, nil)
}
