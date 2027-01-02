package agents

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// SessionStore owns one exclusive journal. Load returns the cursor and
// entries in insertion order. Commit atomically replaces the cursor and
// appends one entry when entry is non-nil. Values are opaque to the store.
type SessionStore interface {
	Load() (cursor []byte, entries [][]byte, err error)
	Commit(cursor, entry []byte) error
	Close() error
}

type cursor struct {
	Version int
	Head    uint64
	Run     *checkpoint
}

type checkpoint struct {
	HandoffTool string    `json:",omitempty"`
	Intent      *Transfer `json:",omitempty"`
	ReplayCheck bool
	Policy      policy
	Answer      string
	Pending
	MaxSteps, MaxCalls int
	Seen               []string
	Waiting            []Call
	InFlight           int
}

func cloneResult(r Result) Result {
	r.Transfers = slices.Clone(r.Transfers)
	for i := range r.Transfers {
		r.Transfers[i].Skipped = slices.Clone(r.Transfers[i].Skipped)
	}
	r.Attempts = slices.Clone(r.Attempts)
	for i := range r.Attempts {
		r.Attempts[i].Report = r.Attempts[i].Report.clone()
	}
	r.Inputs = slices.Clone(r.Inputs)
	r.Receipts = slices.Clone(r.Receipts)
	r.AdditionalUnconfirmed = slices.Clone(r.AdditionalUnconfirmed)
	if r.Unconfirmed != nil {
		c := *r.Unconfirmed
		r.Unconfirmed = &c
	}
	return r
}

// A process may stop at any point after saving an intent.
func (r *checkpoint) interrupt() {
	if r.InFlight == 0 {
		return
	}
	for _, c := range r.Waiting[:r.InFlight] {
		r.Result.uncertain(c)
	}
	r.Waiting = r.Waiting[r.InFlight:]
	if r.Intent != nil {
		r.Waiting = nil
	}
	r.InFlight = 0
}

func (r *checkpoint) clone() *checkpoint {
	if r == nil {
		return nil
	}
	x := *r
	if r.Intent != nil {
		intent := *r.Intent
		intent.Skipped = slices.Clone(intent.Skipped)
		x.Intent = &intent
	}
	x.Result = cloneResult(r.Result)
	x.Seen = slices.Clone(r.Seen)
	x.Waiting = slices.Clone(r.Waiting)
	return &x
}

// OpenSession restores a journal and takes ownership of its store, even on
// error. Use sessionfile.Open for a file, or new(agents.Session) in memory.
func OpenSession(store SessionStore) (*Session, error) {
	if store == nil {
		return nil, ErrConfig
	}
	s := &Session{store: store}
	if err := s.load(); err != nil {
		return nil, errors.Join(err, store.Close())
	}
	return s, nil
}

func (s *Session) load() error {
	head, rows, err := s.store.Load()
	if err != nil {
		return err
	}
	if head == nil && len(rows) == 0 {
		return nil
	}
	if json.Unmarshal(head, &s.cursor) != nil || (s.cursor.Version < 1 || s.cursor.Version > 4) || s.cursor.Head > uint64(len(rows)) {
		return ErrSessionData
	}
	for i, b := range rows {
		var e Entry
		if json.Unmarshal(b, &e) != nil || e.ID != uint64(i+1) || e.Parent >= e.ID {
			return ErrSessionData
		}
		if e.Through != 0 {
			if e.Summary == "" || e.Through > e.Parent || !s.ancestor(e.Parent, e.Through) {
				return ErrSessionData
			}
		} else if e.RunID == "" || e.Result.Text == "" {
			return ErrSessionData
		}
		if !e.Result.validTransfers() || (len(e.Result.Transfers) > 0 && s.cursor.Version < 3) ||
			!validReceipts(e.Result.Receipts) || (hasV4Receipts(e.Result.Receipts) && s.cursor.Version < 4) {
			return ErrSessionData
		}
		s.entries = append(s.entries, e)
	}
	if r := s.cursor.Run; r != nil {
		if !r.valid() || (r.HandoffTool != "" && s.cursor.Version < 3) || (hasV4Receipts(r.Result.Receipts) && s.cursor.Version < 4) {
			return ErrSessionData
		}
		r.interrupt()
	}
	return nil
}

func (s *Session) ancestor(at, want uint64) bool {
	for at > want {
		at = s.entries[at-1].Parent
	}
	return at == want
}

// Mutations hold writer. Readers see only committed snapshots.
func (s *Session) commit(head uint64, run *checkpoint, entry *Entry) error {
	c := cursor{Version: 2, Head: head, Run: run.clone()}
	// Old readers must not ignore a visibility boundary after a handoff or
	// mistake a recoverable error or bounded receipt for an unbounded success.
	if s.cursor.Version >= 4 || (run != nil && hasV4Receipts(run.Result.Receipts)) || (entry != nil && hasV4Receipts(entry.Result.Receipts)) {
		c.Version = 4
	} else if s.cursor.Version == 3 || (run != nil && run.HandoffTool != "") {
		c.Version = 3
	}
	if entry != nil {
		entry.ID = uint64(len(s.entries)) + 1
		entry.Parent = head
		c.Head = entry.ID
	}
	if s.store != nil {
		raw, err := json.Marshal(c)
		if err != nil {
			return fmt.Errorf("encode cursor: %w", err)
		}
		var data []byte
		if entry != nil {
			data, err = json.Marshal(entry)
			if err != nil {
				return err
			}
		}
		if err = s.store.Commit(raw, data); err != nil {
			s.broken = true
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursor = c
	if entry != nil {
		s.entries = append(s.entries, *entry)
	}
	return nil
}

func (s *Session) lock() error {
	if !s.writer.TryLock() {
		return ErrBusy
	}
	if s.closed || s.broken {
		s.writer.Unlock()
		return ErrClosed
	}
	return nil
}

// Admission consumes IDs even when a correction skips an operation. Every
// stored live call must belong to that set in exactly one state.
func (r *checkpoint) valid() bool {
	if r.RunID == "" || r.MaxSteps < 1 || r.MaxCalls < 1 || r.Result.Steps < 0 || r.Result.Steps > r.MaxSteps || len(r.Seen) > r.MaxCalls || r.InFlight < 0 || r.InFlight > len(r.Waiting) {
		return false
	}
	if (r.Result.Unconfirmed == nil && len(r.Result.AdditionalUnconfirmed) > 0) || (r.Answer != "" && (len(r.Waiting) > 0 || r.Result.Unconfirmed != nil)) {
		return false
	}
	if !r.validHandoffs() || !validReceipts(r.Result.Receipts) {
		return false
	}
	last := 0
	for _, a := range r.Result.Attempts {
		if a.Step <= last || a.Step > r.Result.Steps || a.ID != fmt.Sprintf("%s:model:%d", r.RunID, a.Step) {
			return false
		}
		last = a.Step
	}
	if r.Policy & ^(hosted|authorized|projected) != 0 {
		return false
	}
	if r.Policy != 0 && last > 0 && r.latest().Status == ModelUnknown && r.OpenAttempt == "" {
		return false
	}
	if r.OpenAttempt != "" && (r.Policy == 0 || len(r.Result.Attempts) == 0 || r.latest().ID != r.OpenAttempt || r.latest().Status != ModelUnknown || r.Answer != "" || len(r.Waiting) > 0 || r.Result.Unconfirmed != nil) {
		return false
	}
	ids := make(map[string]bool, len(r.Seen))
	for _, id := range r.Seen {
		if strings.TrimSpace(id) == "" || ids[id] {
			return false
		}
		ids[id] = true
	}
	takeID := func(id string) bool {
		if !ids[id] {
			return false
		}
		delete(ids, id)
		return true
	}
	for _, tr := range r.Result.Transfers {
		for _, id := range tr.Skipped {
			if !takeID(id) {
				return false
			}
		}
	}
	if r.Intent != nil && r.InFlight == 0 {
		for _, id := range r.Intent.Skipped {
			if !takeID(id) {
				return false
			}
		}
	}
	take := func(c Call) bool {
		return strings.TrimSpace(c.Name) != "" && takeID(c.ID)
	}
	for _, item := range r.Result.Receipts {
		if !take(item.Call) {
			return false
		}
	}
	for _, c := range r.Unresolved() {
		if !take(c) {
			return false
		}
	}
	for _, c := range r.Waiting {
		if !take(c) {
			return false
		}
	}
	at := 0
	for _, in := range r.Result.Inputs {
		if in.AfterReceipts < at || in.AfterReceipts > len(r.Result.Receipts) {
			return false
		}
		at = in.AfterReceipts
	}
	return true
}
