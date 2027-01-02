package agents

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync"
)

// A Session holds a tree of completed turns and at most one unfinished turn.
// Its zero value is ready to use. Mutations fail with ErrBusy if a callback
// or another goroutine is already changing the session.
type Session struct {
	writer  sync.Mutex
	mu      sync.RWMutex
	store   SessionStore
	closed  bool
	broken  bool
	entries []Entry
	cursor  cursor
	window  Window
}

var (
	ErrBusy        = errors.New("agents: session in use")
	ErrClosed      = errors.New("agents: session closed or requires reopening")
	ErrPending     = errors.New("agents: finish or discard the pending turn first")
	ErrUnresolved  = errors.New("agents: reconcile the pending tool calls first")
	ErrNoPending   = errors.New("agents: no pending turn")
	ErrEntry       = errors.New("agents: unknown session entry")
	ErrSessionData = errors.New("agents: invalid session data")
)

// Entry is either a completed turn or a summary covering the path through
// Through. IDs start at one. Parent zero is the empty root.
type Entry struct {
	ID, Parent    uint64
	RunID, Prompt string
	Result        Result
	Summary       string
	Through       uint64
}

// Pending describes an interrupted turn. RunID scopes each call ID to
// one operation. Result.Unconfirmed lists the first unresolved operation.
type Pending struct {
	// OpenAttempt requires ResolveModel before a hosted session can continue.
	OpenAttempt   string `json:",omitempty"`
	RunID, Prompt string
	Result        Result
}

// Close releases the journal. It cannot interrupt an active run.
func (s *Session) Close() error {
	if !s.writer.TryLock() {
		return ErrBusy
	}
	defer s.writer.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.store != nil {
		return s.store.Close()
	}
	return nil
}

// Head returns the selected entry, or zero at the root.
func (s *Session) Head() uint64 { s.mu.RLock(); defer s.mu.RUnlock(); return s.cursor.Head }

// Entries returns all branches in creation order, with independent receipts.
func (s *Session) Entries() []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries := slices.Clone(s.entries)
	for i := range entries {
		entries[i].Result = cloneResult(entries[i].Result)
	}
	return entries
}

// Checkout selects an entry. The next completed turn becomes its child.
// Checkout(0) starts a new branch with empty context.
func (s *Session) Checkout(id uint64) error {
	if err := s.lock(); err != nil {
		return err
	}
	defer s.writer.Unlock()
	if s.cursor.Run != nil {
		return ErrPending
	}
	if id > uint64(len(s.entries)) {
		return ErrEntry
	}
	return s.commit(id, nil, nil)
}

// Pending returns a snapshot of the unfinished turn or nil. Calls that
// were in flight at the last save are treated as uncertain.
func (s *Session) Pending() *Pending {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r := s.cursor.Run.clone()
	if r == nil {
		return nil
	}
	r.interrupt()
	return &r.Pending
}

// Run starts a turn without extra input or notifications.
func (s *Session) Run(ctx context.Context, a Agent, prompt string) (Result, error) {
	return s.RunWith(ctx, a, prompt, Controls{})
}

// RunWith starts a new turn on the selected branch.
func (s *Session) RunWith(ctx context.Context, a Agent, prompt string, c Controls) (Result, error) {
	return s.run(ctx, a, prompt, c, false)
}

// Resume continues the saved turn using current permissions and remaining
// budgets. Resolve uncertain tool effects first. Hosted runs also require
// a verified model outcome. A v1 journal has no model attempt ID. If an
// interrupted v1 decision is ambiguous, verify it externally before
// resuming without a Host or discarding the turn.
func (s *Session) Resume(ctx context.Context, a Agent, c Controls) (Result, error) {
	return s.run(ctx, a, "", c, true)
}

func (s *Session) run(ctx context.Context, a Agent, prompt string, c Controls, resume bool) (res Result, err error) {
	if err = s.lock(); err != nil {
		c.finishLockFailure(ctx, err)
		return
	}
	defer s.writer.Unlock()
	var runID string
	res, runID, err = s.advance(ctx, a, prompt, c, resume)
	c.finishRun(ctx, runID, res, err)
	return
}

func (s *Session) advance(ctx context.Context, a Agent, prompt string, c Controls, resume bool) (res Result, runID string, err error) {
	if err = a.defaults(); err != nil {
		return
	}
	if err = ctx.Err(); err != nil {
		return
	}
	r := s.cursor.Run.clone()
	if resume {
		if r == nil {
			return Result{}, "", ErrNoPending
		}
		runID = r.RunID
		if r.OpenAttempt != "" {
			return r.Result, runID, ErrModelUnresolved
		}
		if r.Policy&c.Host.policy() != r.Policy {
			return r.Result, runID, ErrHostRequired
		}
		if r.InFlight > 0 || r.Result.Unconfirmed != nil {
			return s.Pending().Result, runID, ErrUnresolved
		}
		if r.Answer == "" && len(r.Result.Transfers) == 0 && s.window.MaxBytes > 0 && s.Context().Bytes() > s.window.MaxBytes {
			return r.Result, runID, ErrWindow
		}
		a.MaxSteps = min(a.MaxSteps, r.MaxSteps)
		if r.Answer != "" {
			a.MaxSteps = max(a.MaxSteps, r.Result.Steps)
		}
		a.MaxCalls = min(a.MaxCalls, r.MaxCalls)
		if r.Answer == "" && r.Result.Steps >= a.MaxSteps {
			return r.Result, runID, ErrStepLimit
		}
		if len(r.Seen) > a.MaxCalls {
			return r.Result, runID, ErrCallLimit
		}
	} else {
		if r != nil {
			return Result{}, "", ErrPending
		}
		if err = s.fit(ctx); err != nil {
			return
		}
		r = &checkpoint{Pending: Pending{RunID: rand.Text(), Prompt: prompt}}
		runID = r.RunID
	}
	if resume && r.Policy == 0 && c.Host != nil {
		switch {
		case len(r.Result.Attempts) == 0:
			// v1 saved the step count before calling Model. A receipt proves
			// the first decision, but v1 did not record which later step
			// produced a receipt. Never manufacture an attempt ID.
			firstCallKnown := r.Result.Steps == 1 && len(r.Result.Receipts) != 0
			if r.Result.Steps > 0 && !firstCallKnown && r.Answer == "" && len(r.Waiting) == 0 {
				return r.Result, runID, ErrModelUnresolved
			}
		case r.latest().Status == ModelUnknown:
			r.Policy = c.Host.policy()
			r.OpenAttempt = r.latest().ID
			if err := s.commit(s.cursor.Head, r, nil); err != nil {
				return r.Result, runID, err
			}
			return r.Result, runID, ErrModelUnresolved
		}
	}
	r.Policy = c.Host.policy()
	r.MaxSteps, r.MaxCalls = a.MaxSteps, a.MaxCalls
	x := execution{checkpoint: r, session: s, control: c, history: s.Context(), resuming: resume}
	err = a.loop(ctx, &x)
	res = r.Result
	if err == nil {
		e := Entry{RunID: r.RunID, Prompt: r.Prompt, Result: cloneResult(res)}
		if err = s.commit(s.cursor.Head, nil, &e); err != nil {
			res.Text = ""
		} else {
			err = c.committed(res, r.RunID)
		}
	}
	if !resume && !x.started {
		runID = ""
	}
	return res, runID, err
}

// Unresolved returns the calls to check at their destinations, in order.
func (p Pending) Unresolved() []Call {
	if p.Result.Unconfirmed == nil {
		return nil
	}
	return append([]Call{*p.Result.Unconfirmed}, p.Result.AdditionalUnconfirmed...)
}

// Discard explicitly ends a pending turn without replaying anything.
// If there were uncertain effects, supply the exact calls after verifying
// they had no effect. To keep verified outputs, call Resolve instead.
func (s *Session) Discard(runID string, verifiedNoEffect ...Call) error {
	if err := s.lock(); err != nil {
		return err
	}
	defer s.writer.Unlock()
	p := s.Pending()
	if p == nil || p.RunID != runID {
		return ErrNoPending
	}
	if p.OpenAttempt != "" {
		return ErrModelUnresolved
	}
	if !slices.Equal(p.Unresolved(), verifiedNoEffect) {
		return ErrUnresolved
	}
	return s.commit(s.cursor.Head, nil, nil)
}

// Resolve records verified receipts for all unknown calls, in request
// order. The caller must verify the exact operation at its destination.
func (s *Session) Resolve(runID string, receipts ...Receipt) error {
	if err := s.lock(); err != nil {
		return err
	}
	defer s.writer.Unlock()
	r := s.cursor.Run.clone()
	if r == nil || r.RunID != runID {
		return ErrNoPending
	}
	r.interrupt()
	unknown := r.Unresolved()
	if len(unknown) == 0 || len(receipts) != len(unknown) {
		return ErrUnresolved
	}
	for i, item := range receipts {
		if item.Call != unknown[i] || !validReceiptStatus(item.Status) {
			return ErrUnresolved
		}
	}
	r.Result.Receipts = append(r.Result.Receipts, receipts...)
	// Parallel completions may have arrived on either side of an uncertain call.
	order := map[string]int{}
	for i, id := range r.Seen {
		order[id] = i
	}
	slices.SortFunc(r.Result.Receipts, func(a, b Receipt) int { return order[a.Call.ID] - order[b.Call.ID] })
	r.Result.Unconfirmed = nil
	r.Result.AdditionalUnconfirmed = nil
	if r.Intent != nil {
		r.confirmHandoff()
	}
	return s.commit(s.cursor.Head, r, nil)
}
