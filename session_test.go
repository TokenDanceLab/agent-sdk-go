package agents_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func answerAgent(text string) agents.Agent {
	return agents.Agent{Model: func(_ context.Context, _ agents.Turn) (agents.Step, error) { return agents.Step{Text: text}, nil }}
}

func submit(t *testing.T, s *agents.Session, question, answer string) uint64 {
	t.Helper()
	r, err := s.Run(t.Context(), answerAgent(answer), question)
	if err != nil || r.Text != answer {
		t.Fatalf("%+v %v", r, err)
	}
	return s.Head()
}

func TestSessionTreeAndRepeatedCompaction(t *testing.T) {
	var s agents.Session
	root := submit(t, &s, "root", "one")
	left := submit(t, &s, "private branch", "left")
	if err := s.Checkout(root); err != nil {
		t.Fatal(err)
	}
	right := submit(t, &s, "other", "two")
	if s.Entries()[right-1].Parent != root {
		t.Fatal("wrong parent")
	}
	calls := 0
	summarize := func(_ context.Context, c agents.Conversation) (string, error) {
		calls++
		if len(c.Exchanges) != 1 || c.Exchanges[0].Question != []string{"root", "other"}[calls-1] || c.Summary != []string{"", "S1"}[calls-1] {
			t.Fatalf("unexpected history %+v", c)
		}
		c.Exchanges[0].Answer = "changed"
		return fmt.Sprint("S", calls), nil
	}
	if err := s.Compact(t.Context(), 1, summarize); err != nil {
		t.Fatal(err)
	}
	submit(t, &s, "last", "three")
	if err := s.Compact(t.Context(), 1, summarize); err != nil {
		t.Fatal(err)
	}
	tip := s.Head()
	c := s.Context()
	if c.Summary != "S2" || !slices.Equal(c.Exchanges, []agents.Exchange{{Question: "last", Answer: "three"}}) {
		t.Fatalf("%+v", c)
	}
	c.Exchanges[0].Answer = "tainted"
	if err := s.Checkout(left); err != nil {
		t.Fatal(err)
	}
	if got := s.Context(); got.Summary != "" || len(got.Exchanges) != 2 || got.Exchanges[1].Answer != "left" || got.Exchanges[0].Answer != "one" {
		t.Fatalf("leak %+v", got)
	}
	if err := s.Checkout(tip); err != nil {
		t.Fatal(err)
	}
	if s.Context().Exchanges[0].Answer != "three" {
		t.Fatal("mutable history")
	}
	if err := s.Checkout(999); !errors.Is(err, agents.ErrEntry) || s.Head() != tip {
		t.Fatal("invalid checkout moved head")
	}
}

func TestWindowAtomicity(t *testing.T) {
	var s agents.Session
	submit(t, &s, "aaaa", "bbbb")
	head := submit(t, &s, "cccc", "dddd")
	cause := errors.New("summary failed")
	for _, tc := range []struct {
		text      string
		err, want error
	}{{"too many bytes", nil, agents.ErrWindow}, {"  ", nil, agents.ErrWindow}, {"bad", cause, cause}} {
		err := s.SetWindow(agents.Window{MaxBytes: 11, Keep: 1, Summarize: func(context.Context, agents.Conversation) (string, error) { return tc.text, tc.err }})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Run(t.Context(), answerAgent("bad"), "bad"); !errors.Is(err, tc.want) || s.Head() != head || s.Pending() != nil {
			t.Fatal(err, s.Head())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := s.Compact(ctx, 1, func(context.Context, agents.Conversation) (string, error) {
		if err := s.Checkout(0); !errors.Is(err, agents.ErrBusy) {
			t.Error("concurrent write", err)
		}
		cancel()
		return "late", nil
	}); !errors.Is(err, context.Canceled) || s.Head() != head {
		t.Fatal("committed late summary", err)
	}
	if err := s.SetWindow(agents.Window{MaxBytes: 11, Keep: 1, Summarize: func(_ context.Context, c agents.Conversation) (string, error) { return "abc", nil }}); err != nil {
		t.Fatal(err)
	}
	a := agents.Agent{Model: func(_ context.Context, t1 agents.Turn) (agents.Step, error) {
		if t1.History.Bytes() != 11 || t1.History.Summary != "abc" || len(t1.History.Exchanges) != 1 {
			t.Fatal(t1.History)
		}
		t1.History.Exchanges[0].Question = "bad"
		return agents.Step{Text: "ok"}, nil
	}}
	if _, err := s.Run(t.Context(), a, "ready"); err != nil {
		t.Fatal(err)
	}
	if s.Context().Exchanges[0].Question != "cccc" {
		t.Fatal("model mutated history")
	}
}

func TestSessionFollowUpStaysInOneEntry(t *testing.T) {
	var s agents.Session
	ch := make(chan string, 1)
	ch <- "again"
	if _, err := s.RunWith(t.Context(), answerAgent("answer"), "initial", agents.Controls{FollowUp: ch}); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact(t.Context(), 1, func(context.Context, agents.Conversation) (string, error) { t.Fatal("split a turn"); return "", nil }); err != nil {
		t.Fatal(err)
	}
	if len(s.Context().Exchanges) != 2 || len(s.Entries()) != 1 {
		t.Fatal(s.Context())
	}
}

func TestResumeGroup(t *testing.T) {
	var s agents.Session
	a := readAgent("a", "b", "c")
	a.Execute = func(_ context.Context, c agents.Call) (string, error) {
		if c.ID == "b" {
			return "B", nil
		}
		return "", errors.New("lost")
	}
	r, err := s.Run(t.Context(), a, "read")
	if err == nil || r.Unconfirmed == nil || r.Unconfirmed.ID != "a" || len(r.Receipts) != 1 {
		t.Fatal(r, err)
	}
	p := s.Pending()
	if _, err = s.Resume(t.Context(), a, agents.Controls{}); !errors.Is(err, agents.ErrUnresolved) {
		t.Error(err)
	}
	if _, err = s.Run(t.Context(), a, "another"); !errors.Is(err, agents.ErrPending) {
		t.Error(err)
	}
	if err = s.Checkout(0); !errors.Is(err, agents.ErrPending) {
		t.Error(err)
	}
	if err = s.Resolve(p.RunID, agents.Receipt{Call: agents.Call{ID: "other"}}); !errors.Is(err, agents.ErrUnresolved) {
		t.Error(err)
	}
	if err = s.Resolve(p.RunID, agents.Receipt{Call: *p.Result.Unconfirmed, Output: "A"}); err != nil {
		t.Fatal(err)
	}
	r, err = s.Resume(t.Context(), a, agents.Controls{})
	if err != nil || len(r.Receipts) != 2 || r.Receipts[0].Output != "A" || r.Receipts[1].Output != "B" {
		t.Fatal(r, err)
	}
	r.Receipts[0].Output = "changed"
	snap := s.Entries()
	snap[0].Result.Receipts[0].Output = "again"
	if s.Entries()[0].Result.Receipts[0].Output != "A" {
		t.Fatal("mutable receipts")
	}
}

func TestResumeGuards(t *testing.T) {
	for _, tc := range []struct {
		name               string
		maxSteps, maxCalls int
		id, input          string
		want               error
	}{
		{"steps", 2, 3, "b", "b", agents.ErrStepLimit},
		{"calls", 4, 1, "b", "b", agents.ErrCallLimit},
		{"id", 4, 3, "a", "b", agents.ErrDuplicateCall},
		{"reissued", 4, 3, "b", "a", agents.ErrDuplicateCall},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s agents.Session
			calls := 0
			a := agents.Agent{MaxSteps: tc.maxSteps, MaxCalls: tc.maxCalls, Model: func(_ context.Context, x agents.Turn) (agents.Step, error) {
				if len(x.Receipts) > 0 {
					return agents.Step{}, errors.New("transport")
				}
				return batch("a"), nil
			}, Execute: func(ctx context.Context, c agents.Call) (string, error) {
				calls++
				if !strings.HasSuffix(agents.OperationID(ctx), "/a") {
					t.Error("operation ID")
				}
				return "done", nil
			}}
			if _, err := s.Run(t.Context(), a, "x"); err == nil {
				t.Fatal("missing failure")
			}
			a.MaxCalls = 50
			a.MaxSteps = 50
			a.Model = func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: tc.id, Name: "write", Input: tc.input}}}, nil
			}
			if _, err := s.Resume(t.Context(), a, agents.Controls{}); !errors.Is(err, tc.want) || calls != 1 {
				t.Error(err, calls)
			}
			if err := s.Discard("unrelated"); !errors.Is(err, agents.ErrNoPending) {
				t.Error(err)
			}
			if err := s.Discard(s.Pending().RunID); err != nil || s.Pending() != nil {
				t.Error(err)
			}
		})
	}
}
