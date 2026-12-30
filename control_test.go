package agents_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func batch(ids ...string) agents.Step {
	var s agents.Step
	for _, id := range ids {
		s.Calls = append(s.Calls, agents.Call{ID: id, Name: "write", Input: id})
	}
	return s
}

func TestControlSequence(t *testing.T) {
	steer, follow := make(chan string, 1), make(chan string, 1)
	follow <- "summarize"
	var events []agents.EventKind
	var dispatched []string
	n := 0
	a := agents.Agent{Model: func(ctx context.Context, turn agents.Turn) (agents.Step, error) {
		n++
		switch n {
		case 1:
			if len(turn.Inputs) != 0 {
				t.Fatal("early follow-up")
			}
			return batch("save", "publish"), nil
		case 2:
			if len(turn.Receipts) != 1 || turn.Receipts[0].Call.ID != "save" || len(turn.Inputs) != 1 ||
				turn.Inputs[0] != (agents.Input{Text: "keep private", AfterReceipts: 1}) {
				t.Fatalf("wrong correction: %+v", turn)
			}
			turn.Inputs[0].Text = "mutated snapshot"
			return agents.Step{Text: "private copy saved"}, nil
		case 3:
			if len(turn.Inputs) != 2 || turn.Inputs[0].Text != "keep private" || turn.Inputs[1] != (agents.Input{Text: "summarize", AfterReceipts: 1, AfterAnswer: "private copy saved"}) {
				t.Fatalf("missing answer: %+v", turn.Inputs)
			}
			return agents.Step{Text: "saved one private copy"}, nil
		default:
			t.Fatal("extra request")
			return agents.Step{}, nil
		}
	}, Execute: func(_ context.Context, c agents.Call) (string, error) {
		dispatched = append(dispatched, c.ID)
		steer <- "keep private"
		return "saved", nil
	}}
	got, err := a.RunWith(t.Context(), "save and publish", agents.Controls{Steer: steer, FollowUp: follow, OnEvent: func(e agents.Event) {
		events = append(events, e.Kind)
		if e.Kind == agents.ToolSkipped && e.CallID != "publish" {
			t.Fatalf("skipped %q", e.CallID)
		}
		if e.Kind == agents.RunFinished && (e.Outcome != agents.Completed || e.Step != 3) {
			t.Fatalf("unexpected terminal: %+v", e)
		}
	}})
	want := []agents.EventKind{agents.ModelStarted, agents.ToolRequested, agents.ToolConfirmed, agents.Steered, agents.ToolSkipped,
		agents.ModelStarted, agents.Answered, agents.FollowedUp, agents.ModelStarted, agents.Answered, agents.RunFinished}
	if err != nil || got.Text != "saved one private copy" || len(got.Receipts) != 1 || !slices.Equal(dispatched, []string{"save"}) || !slices.Equal(events, want) {
		t.Fatalf("run=%+v err=%v calls=%v events=%v", got, err, dispatched, events)
	}
}

func TestSteerWhileModelBusy(t *testing.T) {
	for _, name := range []string{"answer", "calls"} {
		t.Run(name, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			steer := make(chan string, 1)
			go func() { <-started; steer <- "change target"; close(release) }()
			a := agents.Agent{Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Inputs) == 0 {
					close(started)
					<-release
					if name == "answer" {
						return agents.Step{Text: "outdated"}, nil
					}
					return batch("a", "b"), nil
				}
				if turn.Inputs[0].Text != "change target" || turn.Inputs[0].AfterAnswer != "" {
					t.Fatal("bad input")
				}
				return agents.Step{Text: "revised"}, nil
			}, Execute: func(context.Context, agents.Call) (string, error) { t.Fatal("stale action"); return "", nil }}
			result, err := a.RunWith(t.Context(), "first", agents.Controls{Steer: steer})
			if err != nil || result.Text != "revised" || len(result.Receipts) != 0 {
				t.Fatalf("%+v, %v", result, err)
			}
		})
	}
}

func TestRejectWholeBatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		step agents.Step
		err  error
	}{
		{"duplicate", batch("a", "a"), agents.ErrDuplicateCall},
		{"missing ID", batch("a", " "), agents.ErrInvalidStep},
		{"over budget", batch("a", "b", "c"), agents.ErrCallLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := agents.Agent{MaxCalls: 2, Model: func(context.Context, agents.Turn) (agents.Step, error) { return tc.step, nil },
				Execute: func(context.Context, agents.Call) (string, error) { t.Fatal("partial dispatch"); return "", nil }}
			result, err := a.Run(t.Context(), "test")
			if !errors.Is(err, tc.err) || len(result.Receipts) != 0 {
				t.Fatalf("%+v, %v", result, err)
			}
		})
	}
}

func TestBatchFailureLeavesFollowUpPending(t *testing.T) {
	lost := errors.New("missing receipt")
	for _, tc := range []struct {
		name    string
		err     error
		outcome agents.Outcome
	}{
		{"denied", agents.ErrDenied, agents.Denied}, {"unknown", lost, agents.Unconfirmed}, {"cancelled", context.Canceled, agents.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			q := make(chan string, 1)
			q <- "later"
			var calls []string
			var terminals []agents.Outcome
			a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) { return batch("a", "b", "c"), nil },
				Execute: func(_ context.Context, c agents.Call) (string, error) {
					calls = append(calls, c.ID)
					if c.ID == "a" {
						return "saved", nil
					}
					if tc.err == context.Canceled {
						cancel()
						return "also saved", nil
					}
					return "", tc.err
				}}
			result, err := a.RunWith(ctx, "test", agents.Controls{FollowUp: q, OnEvent: func(e agents.Event) {
				if e.Kind == agents.RunFinished {
					terminals = append(terminals, e.Outcome)
				}
			}})
			want := 1
			if tc.err == context.Canceled {
				want = 2
			}
			if !errors.Is(err, tc.err) || !slices.Equal(terminals, []agents.Outcome{tc.outcome}) || !slices.Equal(calls, []string{"a", "b"}) || len(q) != 1 || len(result.Receipts) != want {
				t.Fatalf("result=%+v err=%v terminal=%v calls=%v pending=%d", result, err, terminals, calls, len(q))
			}
			if (result.Unconfirmed != nil) != (tc.err == lost) || result.Unconfirmed != nil && result.Unconfirmed.ID != "b" {
				t.Fatalf("unexpected uncertain call %+v", result.Unconfirmed)
			}
		})
	}
}

func TestBudgetAndClosedChannels(t *testing.T) {
	steer := make(chan string, 2)
	steer <- " "
	steer <- "choose B"
	close(steer)
	follow := make(chan string, 2)
	follow <- "more"
	follow <- "pending"
	close(follow)
	n := 0
	a := agents.Agent{MaxSteps: 2, Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
		n++
		if len(t.Inputs) == 0 || t.Inputs[0].Text != "choose B" {
			return agents.Step{}, errors.New("missing initial correction")
		}
		return agents.Step{Text: fmt.Sprint(n)}, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r, err := a.RunWith(ctx, "x", agents.Controls{Steer: steer, FollowUp: follow})
	if err != nil || r.Text != "2" || n != 2 || len(follow) != 1 || len(r.Inputs) != 2 || r.Inputs[1].AfterAnswer != "1" {
		t.Fatalf("got %+v, %v pending %d", r, err, len(follow))
	}
}

func TestCancelAtDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var events []agents.EventKind
	a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) { return batch("a", "b"), nil },
		Execute: func(context.Context, agents.Call) (string, error) { t.Fatal("unexpected side effect"); return "", nil }}
	got, err := a.RunWith(ctx, "x", agents.Controls{OnEvent: func(e agents.Event) {
		events = append(events, e.Kind)
		if e.Kind == agents.ToolRequested {
			cancel()
		}
	}})
	want := []agents.EventKind{agents.ModelStarted, agents.ToolRequested, agents.ToolSkipped, agents.ToolSkipped, agents.RunFinished}
	if !errors.Is(err, context.Canceled) || got.Unconfirmed != nil || !slices.Equal(events, want) {
		t.Fatalf("%+v err=%v events=%v", got, err, events)
	}
}

// The caller can change direction while a write is blocked. The first
// acknowledgement survives, even when the remaining operation is skipped.
func TestCorrectionDuringWrite(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	steer := make(chan string, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-started:
			steer <- "stop after draft"
			close(release)
		}
	}()
	draft := filepath.Join(t.TempDir(), "draft.txt")
	agent := agents.Agent{Model: func(ctx context.Context, in agents.Turn) (agents.Step, error) {
		if len(in.Receipts) == 0 {
			return batch("draft", "publish"), nil
		}
		if len(in.Inputs) != 1 || in.Inputs[0].Text != "stop after draft" {
			t.Fatal("correction lost")
		}
		return agents.Step{Text: "saved"}, nil
	}, Execute: func(ctx context.Context, c agents.Call) (string, error) {
		if c.ID != "draft" {
			t.Fatal("unexpected publish")
		}
		if err := os.WriteFile(draft, []byte("acknowledged"), 0600); err != nil {
			return "", err
		}
		close(started)
		select {
		case <-release:
			return "ok", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}}
	result, err := agent.RunWith(ctx, "write", agents.Controls{Steer: steer})
	saved, readErr := os.ReadFile(draft)
	if err != nil || readErr != nil || string(saved) != "acknowledged" || len(result.Receipts) != 1 || result.Receipts[0].Call.ID != "draft" || result.Steps != 2 {
		t.Fatalf("Run = %+v, %v; file error %v", result, err, readErr)
	}
}

func TestControlTerminalStates(t *testing.T) {
	for _, tc := range []struct {
		name  string
		max   int
		want  agents.Outcome
		model agents.Model
	}{
		{"invalid", 0, agents.Failed, nil},
		{"budget", 1, agents.LimitReached, func(context.Context, agents.Turn) (agents.Step, error) { return batch("a"), nil }},
		{"refused", 2, agents.Denied, func(context.Context, agents.Turn) (agents.Step, error) { return batch("a"), nil }},
		{"ok", 1, agents.Completed, func(context.Context, agents.Turn) (agents.Step, error) { return agents.Step{Text: "ok"}, nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []agents.Event
			q := make(chan string, 1)
			q <- "not yet"
			a := agents.Agent{MaxSteps: tc.max, Model: tc.model}
			result, err := a.RunWith(t.Context(), "x", agents.Controls{FollowUp: q, OnEvent: func(e agents.Event) { events = append(events, e) }})
			if (err == nil) != (tc.want == agents.Completed) || len(events) == 0 || len(q) != 1 {
				t.Fatalf("err=%v, events=%v, pending=%d", err, events, len(q))
			}
			for i, event := range events {
				if event.Kind == agents.RunFinished && i != len(events)-1 {
					t.Fatalf("early terminal: %v", events)
				}
			}
			if end := events[len(events)-1]; end.Kind != agents.RunFinished || end.Outcome != tc.want || end.Step != result.Steps {
				t.Errorf("terminal %+v, result %+v", end, result)
			}
		})
	}
}

func TestSteeringCanReplaceAnUnsentAction(t *testing.T) {
	steer := make(chan string, 1)
	agent := agents.Agent{
		Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
			if len(t.Inputs) > 0 {
				return agents.Step{Text: t.Inputs[0].Text}, nil
			}
			return batch("save"), nil
		},
		Execute: func(context.Context, agents.Call) (string, error) { t.Fatal("superseded action ran"); return "", nil },
	}
	result, err := agent.RunWith(t.Context(), "save", agents.Controls{Steer: steer, OnEvent: func(e agents.Event) {
		if e.Kind == agents.ToolRequested {
			steer <- "preview"
		}
	}})
	if err != nil || result.Steps != 2 || result.Text != "preview" || len(result.Receipts) != 0 {
		t.Fatalf("%+v, %v", result, err)
	}
}

func TestFollowUpSharesBudgetAndCallIDs(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		limit    int
		want     error
	}{
		{"reuse", "a", 3, agents.ErrDuplicateCall},
		{"over limit", "b", 1, agents.ErrCallLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			follow := make(chan string, 1)
			follow <- "again"
			calls := 0
			a := agents.Agent{MaxCalls: tc.limit,
				Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
					if len(turn.Inputs) > 0 {
						return batch(tc.id), nil
					}
					if len(turn.Receipts) > 0 {
						return agents.Step{Text: "done"}, nil
					}
					return batch("a"), nil
				},
				Execute: func(context.Context, agents.Call) (string, error) { calls++; return "saved", nil },
			}
			got, err := a.RunWith(t.Context(), "save", agents.Controls{FollowUp: follow})
			if !errors.Is(err, tc.want) || calls != 1 || len(got.Inputs) != 1 || got.Inputs[0].AfterAnswer != "done" || len(got.Receipts) != 1 || got.Text != "" {
				t.Fatalf("%+v, %v, dispatches=%d", got, err, calls)
			}
		})
	}
}
