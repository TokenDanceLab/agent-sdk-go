package agents_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func readAgent(ids ...string) agents.Agent {
	var calls []agents.Call
	for _, id := range ids {
		calls = append(calls, agents.Call{ID: id, Name: "stock", Input: id})
	}
	return agents.Agent{
		Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
			if len(t.Receipts) == 0 && len(t.Inputs) == 0 {
				return agents.Step{Calls: calls}, nil
			}
			return agents.Step{Text: "done"}, nil
		},
		MaxParallelReads:  2,
		IsIndependentRead: func(c agents.Call) bool { return c.Name == "stock" },
	}
}

func TestParallelReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := readAgent("a", "b", "c", "d", "e")
		var active atomic.Int32
		finished := make(chan string, 5)
		a.Execute = func(_ context.Context, c agents.Call) (string, error) {
			n := active.Add(1)
			if n > 2 {
				t.Errorf("too many simultaneous reads: %d", n)
			}
			defer active.Add(-1)
			// Virtual time makes b finish before a without relying on CPU speed.
			if c.ID == "a" {
				time.Sleep(2 * time.Second)
			} else {
				time.Sleep(time.Second)
			}
			finished <- c.ID
			return "stock-" + c.ID, nil
		}
		var events []string
		r, err := a.RunWith(t.Context(), "stock", agents.Controls{OnEvent: func(e agents.Event) {
			if e.Kind == agents.ToolConfirmed {
				events = append(events, e.CallID)
			}
		}})
		want := []string{"a", "b", "c", "d", "e"}
		if err != nil || r.Text != "done" || active.Load() != 0 ||
			len(r.Receipts) != 5 || <-finished != "b" || !slices.Equal(events, want) {
			t.Fatalf("events=%v result=%+v err=%v", events, r, err)
		}
		for i, id := range want {
			if got := r.Receipts[i]; got.Call.ID != id || got.Output != "stock-"+id {
				t.Fatalf("receipt %d: %+v", i, got)
			}
		}
	})
}

func TestReadSchedulingRequiresFullOptIn(t *testing.T) {
	for _, name := range []string{"default", "one", "unclassified", "mixed", "negative", "duplicate", "over budget"} {
		t.Run(name, func(t *testing.T) {
			a := readAgent("one", "two", "three")
			var want error
			switch name {
			case "default":
				a.MaxParallelReads = 0
			case "one":
				a.MaxParallelReads = 1
			case "unclassified":
				a.IsIndependentRead = nil
			case "mixed":
				reads := a.Model
				a.Model = func(ctx context.Context, turn agents.Turn) (agents.Step, error) {
					s, err := reads(ctx, turn)
					if len(s.Calls) > 0 {
						s.Calls[2].Name = "save"
					}
					return s, err
				}
			case "negative":
				a.MaxParallelReads = -1
				want = agents.ErrConfig
			case "duplicate":
				a = readAgent("one", "two", "one")
				want = agents.ErrDuplicateCall
			case "over budget":
				a.MaxCalls = 2
				want = agents.ErrCallLimit
			}
			var entered atomic.Int32
			a.Execute = func(_ context.Context, c agents.Call) (string, error) { entered.Add(1); return c.Input, nil }
			var order []string
			r, err := a.RunWith(t.Context(), "check", agents.Controls{OnEvent: func(e agents.Event) {
				if e.CallID != "" {
					order = append(order, string(e.Kind)+":"+e.CallID)
				}
			}})
			if want != nil {
				if !errors.Is(err, want) || entered.Load() != 0 || len(order) != 0 {
					t.Fatalf("order=%v result=%+v err=%v", order, r, err)
				}
				return
			}
			if err != nil || entered.Load() != 3 || !slices.Equal(order, []string{
				"tool_requested:one", "tool_confirmed:one", "tool_requested:two", "tool_confirmed:two", "tool_requested:three", "tool_confirmed:three",
			}) {
				t.Fatalf("order=%v result=%+v err=%v", order, r, err)
			}
		})
	}
}

func TestCorrectionDuringReads(t *testing.T) {
	a := readAgent("a", "b", "c", "d")
	steer := make(chan string, 1)
	a.Execute = func(_ context.Context, c agents.Call) (string, error) {
		switch c.ID {
		case "a":
			steer <- "enough"
		case "b":
		default:
			t.Errorf("unexpected read %s", c.ID)
		}
		return c.ID, nil
	}
	var skipped []string
	r, err := a.RunWith(t.Context(), "read", agents.Controls{Steer: steer, OnEvent: func(e agents.Event) {
		if e.Kind == agents.ToolSkipped {
			skipped = append(skipped, e.CallID)
		}
	}})
	if err != nil || r.Text != "done" || len(r.Receipts) != 2 || !slices.Equal(skipped, []string{"c", "d"}) ||
		!slices.Equal(r.Inputs, []agents.Input{{Text: "enough", AfterReceipts: 2}}) {
		t.Fatalf("result=%+v skipped=%v err=%v", r, skipped, err)
	}
}

func TestReadFailuresKeepSiblingReceipts(t *testing.T) {
	a := readAgent("a", "b", "c", "d", "e")
	a.MaxParallelReads = 4
	first, second := errors.New("lost A"), errors.New("lost D")
	a.Execute = func(_ context.Context, c agents.Call) (string, error) {
		switch c.ID {
		case "a":
			return "", first
		case "b":
			return "", agents.ErrDenied
		case "c":
			return "confirmed", nil
		case "d":
			return "", second
		default:
			t.Errorf("unexpected dispatch %s", c.ID)
			return "", nil
		}
	}
	var kinds []agents.EventKind
	var end agents.Outcome
	r, err := a.RunWith(t.Context(), "read", agents.Controls{OnEvent: func(e agents.Event) {
		if e.Kind != agents.ToolRequested {
			kinds = append(kinds, e.Kind)
		}
		end = e.Outcome
	}})
	if !errors.Is(err, first) || !errors.Is(err, second) || !errors.Is(err, agents.ErrDenied) || r.Steps != 1 ||
		len(r.Receipts) != 1 || r.Receipts[0].Call.ID != "c" || r.Receipts[0].Output != "confirmed" ||
		r.Unconfirmed == nil || r.Unconfirmed.ID != "a" || len(r.AdditionalUnconfirmed) != 1 || r.AdditionalUnconfirmed[0].ID != "d" ||
		end != agents.Unconfirmed || !slices.Equal(kinds, []agents.EventKind{agents.ModelStarted, agents.ToolUnconfirmed, agents.ToolDenied, agents.ToolConfirmed, agents.ToolUnconfirmed, agents.ToolSkipped, agents.RunFinished}) {
		t.Fatalf("result=%+v events=%v outcome=%s err=%v", r, kinds, end, err)
	}
}

func TestReadCancellation(t *testing.T) {
	for _, when := range []string{"preparing", "running"} {
		t.Run(when, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			a := readAgent("a", "b", "c")
			started := make(chan struct{})
			var entered atomic.Int32
			a.Execute = func(ctx context.Context, c agents.Call) (string, error) {
				entered.Add(1)
				switch c.ID {
				case "a":
					select {
					case <-started:
						cancel()
					case <-ctx.Done():
						t.Error("second read never started")
					}
					return "confirmed", nil
				case "b":
					close(started)
					<-ctx.Done()
					return "", ctx.Err()
				default:
					t.Error("dispatched after cancellation")
					return "", agents.ErrDenied
				}
			}
			var skipped []string
			var outcome agents.Outcome
			r, err := a.RunWith(ctx, "read", agents.Controls{OnEvent: func(e agents.Event) {
				if when == "preparing" && e.Kind == agents.ToolRequested && e.CallID == "b" {
					cancel()
				}
				if e.Kind == agents.ToolSkipped {
					skipped = append(skipped, e.CallID)
				}
				outcome = e.Outcome
			}})
			if !errors.Is(err, context.Canceled) || r.Steps != 1 {
				t.Fatalf("%+v, %v", r, err)
			}
			if when == "preparing" {
				if entered.Load() != 0 || outcome != agents.Canceled || !slices.Equal(skipped, []string{"a", "b", "c"}) {
					t.Fatalf("executions=%d outcome=%v skipped=%v", entered.Load(), outcome, skipped)
				}
				return
			}
			if entered.Load() != 2 || outcome != agents.Unconfirmed || !slices.Equal(skipped, []string{"c"}) ||
				len(r.Receipts) != 1 || r.Receipts[0].Call.ID != "a" || r.Unconfirmed == nil || r.Unconfirmed.ID != "b" {
				t.Fatalf("result=%+v outcome=%v skipped=%v", r, outcome, skipped)
			}
		})
	}
}

func TestReadPanicReturnsToCaller(t *testing.T) {
	a := readAgent("a", "b")
	failure := errors.New("broken reader")
	var finished atomic.Bool
	a.Execute = func(_ context.Context, c agents.Call) (string, error) {
		if c.ID == "a" {
			panic(failure)
		}
		finished.Store(true)
		return "ok", nil
	}
	defer func() {
		if got := recover(); got != failure || !finished.Load() {
			t.Fatalf("panic=%v sibling finished=%v", got, finished.Load())
		}
	}()
	_, _ = a.Run(t.Context(), "stock")
}
