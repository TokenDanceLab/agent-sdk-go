package agents_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func TestPanicIsNotCompletion(t *testing.T) {
	for _, n := range []int{1, 2} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			var s agents.Session
			a := readAgent([]string{"a", "b"}[:n]...)
			a.Execute = func(context.Context, agents.Call) (string, error) { panic("crash") }
			func() {
				defer func() {
					if recover() != "crash" {
						t.Error("missing panic")
					}
				}()
				s.RunWith(t.Context(), a, "check", agents.Controls{OnEvent: func(e agents.Event) {
					if e.Kind == agents.RunFinished {
						t.Error("false completion", e)
					}
				}})
			}()
			p := s.Pending()
			if p == nil || len(p.Unresolved()) != n {
				t.Fatal(p)
			}
			if err := s.Discard(p.RunID); !errors.Is(err, agents.ErrUnresolved) {
				t.Fatal("discarded uncertainty")
			}
			if err := s.Discard(p.RunID, p.Unresolved()...); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecoveredBatchStaysSerial(t *testing.T) {
	var s agents.Session
	a := readAgent("write", "b", "c")
	a.IsIndependentRead = func(c agents.Call) bool { return c.ID != "write" }
	a.Execute = func(context.Context, agents.Call) (string, error) { return "ok", nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := s.RunWith(ctx, a, "check", agents.Controls{OnEvent: func(e agents.Event) {
		if e.Kind == agents.ToolConfirmed {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var order []string
	res, err := s.Resume(t.Context(), a, agents.Controls{OnEvent: func(e agents.Event) {
		if e.CallID != "" {
			order = append(order, e.CallID)
		}
	}})
	if err != nil || !slices.Equal(order, []string{"b", "b", "c", "c"}) || len(res.Receipts) != 3 {
		t.Fatal(order, res, err)
	}
}

func TestRecoveryRequestIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, second  string
		read, allowed bool
	}{
		{"changed order", `{ "y":2, "x":9007199254740992 }`, false, false},
		{"precise numbers", `{"x":9007199254740993,"y":2}`, false, true},
		{"refresh", `{"x":9007199254740992,"y":2}`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s agents.Session
			writes := 0
			a := agents.Agent{Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
				if len(t.Receipts) == 2 {
					return agents.Step{Text: "done"}, nil
				}
				if t.Recovered {
					return agents.Step{Calls: []agents.Call{{ID: "new", Name: "check", Input: tc.second}}}, nil
				}
				if len(t.Receipts) > 0 {
					return agents.Step{}, errors.New("interrupted")
				}
				return agents.Step{Calls: []agents.Call{{ID: "old", Name: "check", Input: `{"x":9007199254740992,"y":2}`}}}, nil
			}, IsIndependentRead: func(agents.Call) bool { return tc.read }, Execute: func(context.Context, agents.Call) (string, error) { writes++; return "ok", nil }}
			if _, err := s.Run(t.Context(), a, "check"); err == nil {
				t.Fatal("no interruption")
			}
			_, err := s.Resume(t.Context(), a, agents.Controls{})
			if tc.allowed {
				if err != nil || writes != 2 {
					t.Fatal(writes, err)
				}
			} else if !errors.Is(err, agents.ErrDuplicateCall) || writes != 1 {
				t.Fatal(writes, err)
			}
		})
	}
}

// An application store may lose the acknowledgement of an atomic commit.
// Both the pre-commit and post-commit state must be safe to reopen.
type faultStore struct {
	cursor        []byte
	entries       [][]byte
	fail, applied bool
}

func (f *faultStore) Load() ([]byte, [][]byte, error) { return f.cursor, f.entries, nil }
func (f *faultStore) Close() error                    { return nil }

var errStorage = errors.New("journal failure")

func (f *faultStore) Commit(head, entry []byte) error {
	if !f.fail || f.applied {
		f.cursor = head
		if entry != nil {
			f.entries = append(f.entries, entry)
		}
	}
	if f.fail {
		return errStorage
	}
	return nil
}

func TestCommitFailure(t *testing.T) {
	for _, applied := range []bool{false, true} {
		t.Run(fmt.Sprint(applied), func(t *testing.T) {
			journal := &faultStore{applied: applied}
			s, err := agents.OpenSession(journal)
			if err != nil {
				t.Fatal(err)
			}
			a := readAgent("one")
			writes := 0
			a.Execute = func(context.Context, agents.Call) (string, error) { writes++; journal.fail = true; return "saved", nil }
			_, err = s.Run(t.Context(), a, "check")
			if !errors.Is(err, errStorage) || s.Head() != 0 {
				t.Fatal(err)
			}
			journal.fail = false
			if _, err := s.Resume(t.Context(), a, agents.Controls{}); !errors.Is(err, agents.ErrClosed) {
				t.Fatal("wrote stale state", err)
			}
			s.Close()
			s, err = agents.OpenSession(journal)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Resume(t.Context(), a, agents.Controls{})
			if applied {
				if err != nil || got.Text != "done" {
					t.Fatal(err)
				}
			} else if !errors.Is(err, agents.ErrUnresolved) {
				t.Fatal(err)
			}
			if writes != 1 {
				t.Fatal("duplicated write")
			}
		})
	}
}

func TestRejectContradictoryCheckpoint(t *testing.T) {
	store := new(faultStore)
	s, err := agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	a := readAgent("one")
	a.Execute = func(context.Context, agents.Call) (string, error) { return "ok", nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := s.RunWith(ctx, a, "check", agents.Controls{OnEvent: func(e agents.Event) {
		if e.Kind == agents.ToolConfirmed {
			cancel()
		}
	}}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s.Close()
	var state map[string]any
	if err := json.Unmarshal(store.cursor, &state); err != nil {
		t.Fatal(err)
	}
	run := state["Run"].(map[string]any)
	run["Waiting"] = []agents.Call{{ID: "one", Name: "write"}}
	store.cursor, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = agents.OpenSession(store); !errors.Is(err, agents.ErrSessionData) {
		t.Fatal("accepted contradictory journal", err)
	}
}
