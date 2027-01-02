package agents_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/TokenDanceLab/agent-sdk-go"
	"io"
	"reflect"
	"slices"
	"testing"
)

func transferBatch() agents.Step {
	return agents.Step{Calls: []agents.Call{
		{ID: "give", Name: "transfer", Input: "private-argument"},
		{ID: "stale", Name: "oldAction", Input: "not authorized now"},
	}, Continuation: "old-provider-state"}
}

func routing(target agents.Agent) *agents.Host {
	return &agents.Host{Handoffs: &agents.HandoffPolicy{
		Tool: "transfer",
		Plan: func(context.Context, agents.Call) (agents.Handoff, error) {
			return agents.Handoff{Target: "reviewer", Prompt: "review public item"}, nil
		},
		Resolve: func(_ context.Context, id string) (agents.Agent, error) {
			if id != "reviewer" {
				return agents.Agent{}, agents.ErrTargetUnavailable
			}
			return target, nil
		},
	}}
}

func TestTransferStopsBatchAndCutsContext(t *testing.T) {
	var s agents.Session
	ctx := t.Context()
	if _, err := s.Run(ctx, answerAgent("old-history"), "old-question"); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact(ctx, 0, func(context.Context, agents.Conversation) (string, error) { return "old-summary", nil }); err != nil {
		t.Fatal(err)
	}
	oldHead := s.Head()
	var calls, skipped []string
	var modelIDs []string
	steer := make(chan string, 1)
	steer <- "old-steer"
	source := agents.Agent{MaxSteps: 4, MaxCalls: 4, MaxParallelReads: 4, IsIndependentRead: func(agents.Call) bool { return true },
		Model: func(ctx context.Context, turn agents.Turn) (agents.Step, error) {
			modelIDs = append(modelIDs, agents.AttemptID(ctx))
			switch len(modelIDs) {
			case 1:
				return agents.Step{Calls: []agents.Call{{ID: "ask", Name: "consult"}}}, nil
			case 2:
				if len(turn.Receipts) != 1 || turn.Receipts[0].Output != "old-consult" {
					t.Fatal(turn)
				}
				return transferBatch(), nil
			default:
				return agents.Step{}, errors.New("source ran again")
			}
		},
		Execute: func(ctx context.Context, c agents.Call) (string, error) {
			calls = append(calls, c.Name)
			return "old-" + c.Name, nil
		}}
	target := agents.Agent{Model: func(ctx context.Context, turn agents.Turn) (agents.Step, error) {
		modelIDs = append(modelIDs, agents.AttemptID(ctx))
		if turn.Prompt != "review public item" || turn.History.Bytes() != 0 || len(turn.Messages) != 0 || turn.Continuation != nil {
			t.Fatal(turn)
		}
		if len(turn.Receipts) == 0 {
			if len(turn.Inputs) != 0 {
				t.Fatal(turn)
			}
			return agents.Step{Calls: []agents.Call{{ID: "new", Name: "inspect"}}}, nil
		}
		if len(turn.Receipts) != 1 || turn.Receipts[0].Output != "ok" || len(turn.Inputs) != 1 || turn.Inputs[0].AfterReceipts != 1 || turn.Inputs[0].Text != "check again" {
			t.Fatal(turn)
		}
		return agents.Step{Text: "reviewed"}, nil
	}, Execute: func(_ context.Context, c agents.Call) (string, error) {
		calls = append(calls, c.Name)
		steer <- "check again"
		return "ok", nil
	}}
	h := routing(target)
	h.Project = func(context.Context, agents.Turn) ([]agents.Message, error) {
		return []agents.Message{{Role: "user", Content: []agents.Block{{Kind: agents.TextBlock, Text: "old-projection"}}}}, nil
	}
	got, err := s.RunWith(ctx, source, "old-prompt", agents.Controls{Host: h, Steer: steer, OnEvent: func(e agents.Event) {
		if e.Kind == agents.ToolSkipped {
			skipped = append(skipped, e.CallID)
		}
	}})
	if err != nil || got.Text != "reviewed" || got.Steps != 4 || len(got.Transfers) != 1 || len(got.Receipts) != 3 || len(got.Inputs) != 2 || got.Inputs[1].AfterReceipts != 3 || !slices.Equal(calls, []string{"consult", "transfer", "inspect"}) || !slices.Equal(skipped, []string{"stale"}) {
		t.Fatalf("result=%+v calls=%v skip=%v err=%v", got, calls, skipped, err)
	}
	tr := got.Transfers[0]
	if tr.CallID != "give" || tr.Target != "reviewer" || tr.AfterReceipts != 2 || tr.AfterInputs != 1 || tr.Step != 2 || !slices.Equal(tr.Skipped, skipped) {
		t.Fatal(tr)
	}
	tr.Skipped[0] = "mutated"
	entries := s.Entries()
	last := entries[len(entries)-1]
	if last.Prompt != "old-prompt" || last.Result.Transfers[0].Skipped[0] != "stale" {
		t.Fatal(last)
	}
	for i, id := range modelIDs {
		if id != fmt.Sprintf("%s:model:%d", last.RunID, i+1) {
			t.Fatal(modelIDs)
		}
	}
	want := agents.Conversation{Exchanges: []agents.Exchange{{Question: "review public item\nCorrection: check again", Answer: "reviewed"}}}
	if !reflect.DeepEqual(s.Context(), want) {
		t.Fatal(s.Context())
	}
	if err := s.Compact(ctx, 0, func(_ context.Context, c agents.Conversation) (string, error) {
		if !reflect.DeepEqual(c, want) {
			t.Fatal(c)
		}
		return "new-summary", nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkout(oldHead); err != nil || s.Context().Summary != "old-summary" {
		t.Fatal(err, s.Context())
	}
}

func TestResultCurrentView(t *testing.T) {
	// Without transfers, CurrentView returns independent copies spanning the full Result.
	plain := agents.Result{
		Receipts: []agents.Receipt{{Call: agents.Call{ID: "1", Name: "read"}, Output: "v1"}},
		Inputs:   []agents.Input{{Text: "steer", AfterReceipts: 1}},
	}
	v0 := plain.CurrentView()
	if v0.Target != "" || v0.Prompt != "" || len(v0.Receipts) != 1 || len(v0.Inputs) != 1 || v0.Inputs[0].AfterReceipts != 1 {
		t.Fatalf("unexpected plain view: %+v", v0)
	}
	v0.Receipts[0].Output = "mutated"
	v0.Inputs[0].Text = "mutated"
	if plain.Receipts[0].Output != "v1" || plain.Inputs[0].Text != "steer" {
		t.Fatalf("CurrentView aliased Result slices: %+v", plain)
	}

	// After repeated handoffs, CurrentView starts at the last transfer with relative offsets.
	chained := agents.Result{
		Transfers: []agents.Transfer{
			{Handoff: agents.Handoff{Target: "first", Prompt: "p1"}, AfterReceipts: 1, AfterInputs: 1},
			{Handoff: agents.Handoff{Target: "second", Prompt: "p2"}, AfterReceipts: 3, AfterInputs: 2},
		},
		Receipts: []agents.Receipt{
			{Call: agents.Call{ID: "t1", Name: "transfer"}},
			{Call: agents.Call{ID: "r1", Name: "read"}},
			{Call: agents.Call{ID: "t2", Name: "transfer"}},
			{Call: agents.Call{ID: "r2", Name: "read"}, Output: "final-read"},
		},
		Inputs: []agents.Input{
			{Text: "early", AfterReceipts: 0},
			{Text: "mid", AfterReceipts: 2},
			{Text: "late", AfterReceipts: 4},
		},
	}
	v1 := chained.CurrentView()
	if v1.Target != "second" || v1.Prompt != "p2" || len(v1.Receipts) != 1 || v1.Receipts[0].Output != "final-read" ||
		len(v1.Inputs) != 1 || v1.Inputs[0].Text != "late" || v1.Inputs[0].AfterReceipts != 1 {
		t.Fatalf("unexpected chained view: %+v", v1)
	}
	// Original Result audit stays untouched.
	if chained.Inputs[2].AfterReceipts != 4 {
		t.Fatalf("Result.Inputs mutated: %+v", chained.Inputs)
	}

	// Canceled recipient before its first receipt: zero receipts, relative offset 0.
	canceled := agents.Result{
		Transfers: []agents.Transfer{{Handoff: agents.Handoff{Target: "reviewer", Prompt: "check"}, AfterReceipts: 1, AfterInputs: 0}},
		Receipts:  []agents.Receipt{{Call: agents.Call{ID: "t1", Name: "transfer"}}},
		Inputs:    []agents.Input{{Text: "follow-up", AfterAnswer: "ready", AfterReceipts: 1}},
	}
	v2 := canceled.CurrentView()
	if v2.Target != "reviewer" || len(v2.Receipts) != 0 || len(v2.Inputs) != 1 || v2.Inputs[0].AfterReceipts != 0 {
		t.Fatalf("unexpected canceled view: %+v", v2)
	}

	// Out-of-bounds synthetic offsets clamp safely without panicking.
	malformed := agents.Result{
		Transfers: []agents.Transfer{{Handoff: agents.Handoff{Target: "x", Prompt: "p"}, AfterReceipts: 99, AfterInputs: 99}},
	}
	v3 := malformed.CurrentView()
	if v3.Target != "x" || len(v3.Receipts) != 0 || len(v3.Inputs) != 0 {
		t.Fatalf("unexpected clamped view: %+v", v3)
	}
}

func TestTransferSharesBudgetAndCallIDs(t *testing.T) {
	for _, tc := range []struct {
		name         string
		steps, calls int
		want         error
		id           string
		executed     int
	}{
		{"cannot fit transfer", 1, 5, agents.ErrStepLimit, "new", 0},
		{"whole batch admission", 3, 1, agents.ErrCallLimit, "new", 0},
		{"skipped ID stays used", 3, 4, agents.ErrDuplicateCall, "stale", 1},
		{"skipped call counts", 3, 2, agents.ErrCallLimit, "new", 1},
		{"no extra step", 2, 4, agents.ErrStepLimit, "new", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			source := agents.Agent{MaxSteps: tc.steps, MaxCalls: tc.calls, Model: func(context.Context, agents.Turn) (agents.Step, error) { return transferBatch(), nil }, Execute: func(context.Context, agents.Call) (string, error) { n++; return "", nil }}
			target := agents.Agent{MaxSteps: 100, MaxCalls: 100, Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: tc.id, Name: "new"}}}, nil
			}}
			r, err := source.RunWith(t.Context(), "private", agents.Controls{Host: routing(target)})
			if !errors.Is(err, tc.want) || n != tc.executed {
				t.Fatal(r, err, n)
			}
		})
	}
}

func TestTransferInterruption(t *testing.T) {
	for _, mode := range []string{"denied", "plan refused", "cancel before", "cancel after", "unknown", "lost before commit", "lost after commit"} {
		t.Run(mode, func(t *testing.T) {
			store := new(faultStore)
			s, err := agents.OpenSession(store)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls []string
			source := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) { return transferBatch(), nil },
				Execute: func(ctx context.Context, c agents.Call) (string, error) {
					calls = append(calls, c.Name)
					switch mode {
					case "denied":
						return "", agents.ErrDenied
					case "unknown":
						return "", io.ErrUnexpectedEOF
					case "cancel after":
						cancel()
					case "lost before commit", "lost after commit":
						store.fail = true
						store.applied = mode == "lost after commit"
					}
					return "private-result", nil
				}}
			h := routing(answerAgent("done"))
			if mode == "plan refused" || mode == "cancel before" {
				h.Handoffs.Plan = func(context.Context, agents.Call) (agents.Handoff, error) {
					if mode == "cancel before" {
						cancel()
					}
					return agents.Handoff{}, agents.ErrDenied
				}
			}
			_, err = s.RunWith(ctx, source, "private", agents.Controls{Host: h})
			switch mode {
			case "denied", "plan refused", "cancel before":
				if !errors.Is(err, agents.ErrDenied) && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				if len(calls) > 0 && mode != "denied" || len(calls) > 1 || len(s.Pending().Result.Transfers) != 0 {
					t.Fatal(calls)
				}
				return
			case "cancel after":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case "unknown":
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatal(err)
				}
			default:
				if !errors.Is(err, errStorage) {
					t.Fatal(err)
				}
			}
			s.Close()
			store.fail = false
			s, err = agents.OpenSession(store)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if mode == "unknown" || mode == "lost before commit" {
				p := s.Pending()
				if _, err := s.Resume(t.Context(), source, agents.Controls{Host: h}); !errors.Is(err, agents.ErrUnresolved) {
					t.Fatal(err)
				}
				if err := s.Resolve(p.RunID, agents.Receipt{Call: transferBatch().Calls[1]}); !errors.Is(err, agents.ErrUnresolved) {
					t.Fatal(err)
				}
				if err := s.Resolve(p.RunID, agents.Receipt{Call: transferBatch().Calls[0], Output: "verified"}); err != nil {
					t.Fatal(err)
				}
			}
			if got := s.Pending(); got == nil || len(got.Result.Transfers) != 1 || len(got.Result.Inputs) != 0 {
				t.Fatal(got)
			}
			if _, err = s.Resume(t.Context(), source, agents.Controls{}); !errors.Is(err, agents.ErrHostRequired) {
				t.Fatal(err)
			}
			missing := routing(agents.Agent{})
			if _, err = s.Resume(t.Context(), source, agents.Controls{Host: missing}); !errors.Is(err, agents.ErrTargetUnavailable) {
				t.Fatal(err)
			}
			r, err := s.Resume(t.Context(), source, agents.Controls{Host: h})
			if err != nil || r.Text != "done" || r.Steps != 2 || !slices.Equal(calls, []string{"transfer"}) {
				t.Fatal(r, calls, err)
			}
		})
	}
}

func TestRepeatedHandoffStartsANewView(t *testing.T) {
	var steps []string
	var operations []string
	var approvals []string
	agent := func(name, next string) agents.Agent {
		return agents.Agent{Model: func(_ context.Context, t1 agents.Turn) (agents.Step, error) {
			steps = append(steps, name)
			if len(t1.Receipts) != 0 || len(t1.Inputs) != 0 || t1.Continuation != nil || t1.Prompt != name {
				t.Fatal(name, t1)
			}
			if next == "" {
				return agents.Step{Text: "complete"}, nil
			}
			return agents.Step{Continuation: name, Calls: []agents.Call{{ID: name, Name: "transfer", Input: next}}}, nil
		}, Execute: func(ctx context.Context, c agents.Call) (string, error) {
			operations = append(operations, agents.OperationID(ctx))
			return name + "-only", nil
		}}
	}
	h := &agents.Host{Handoffs: &agents.HandoffPolicy{
		Tool: "transfer", Plan: func(_ context.Context, c agents.Call) (agents.Handoff, error) {
			return agents.Handoff{Target: c.Input, Prompt: c.Input}, nil
		},
		Resolve: func(_ context.Context, id string) (agents.Agent, error) {
			if id == "second" {
				return agent(id, "first"), nil
			}
			return agent(id, ""), nil
		},
	}, Before: func(_ context.Context, a agents.Action) (*agents.Correction, error) {
		if a.Kind == agents.BeforeModel {
			approvals = append(approvals, a.Target)
		}
		return nil, nil
	}}
	var s agents.Session
	r, err := s.RunWith(t.Context(), agent("first", "second"), "first", agents.Controls{Host: h})
	if err != nil || r.Steps != 3 || len(r.Transfers) != 2 || !slices.Equal(steps, []string{"first", "second", "first"}) || !slices.Equal(approvals, []string{"", "second", "first"}) {
		t.Fatal(r, steps, approvals, err)
	}
	run := s.Entries()[0].RunID
	if !slices.Equal(operations, []string{run + "/first", run + "/second"}) {
		t.Fatal(operations)
	}
}

func TestCorrectionDuringTransferPlan(t *testing.T) {
	steer := make(chan string, 1)
	h := routing(agents.Agent{})
	h.Handoffs.Plan = func(context.Context, agents.Call) (agents.Handoff, error) {
		steer <- "stay here"
		return agents.Handoff{Target: "other", Prompt: "other"}, nil
	}
	a := agents.Agent{Model: func(_ context.Context, in agents.Turn) (agents.Step, error) {
		if len(in.Inputs) > 0 {
			return agents.Step{Text: in.Inputs[0].Text}, nil
		}
		return transferBatch(), nil
	}, Execute: func(context.Context, agents.Call) (string, error) { t.Fatal("stale transfer"); return "", nil }}
	r, err := a.RunWith(t.Context(), "start", agents.Controls{Host: h, Steer: steer})
	if err != nil || r.Text != "stay here" || len(r.Transfers) != 0 {
		t.Fatal(r, err)
	}
}

func TestRejectContradictoryTransfer(t *testing.T) {
	for _, fault := range []string{"lost intent", "missing receipt boundary", "retired call in queue"} {
		t.Run(fault, func(t *testing.T) {
			store := new(faultStore)
			s, err := agents.OpenSession(store)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) { return transferBatch(), nil }, Execute: func(context.Context, agents.Call) (string, error) {
				if fault == "lost intent" {
					store.fail = true
				}
				cancel()
				return "ack", nil
			}}
			if _, err = s.RunWith(ctx, a, "private", agents.Controls{Host: routing(answerAgent("ok"))}); err == nil {
				t.Fatal("expected interruption")
			}
			s.Close()
			var state map[string]any
			if err := json.Unmarshal(store.cursor, &state); err != nil {
				t.Fatal(err)
			}
			run := state["Run"].(map[string]any)
			switch fault {
			case "lost intent":
				delete(run, "Intent")
			case "missing receipt boundary":
				delete(run["Result"].(map[string]any), "Transfers")
			case "retired call in queue":
				run["Waiting"] = transferBatch().Calls[1:]
			}
			store.cursor, err = json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := agents.OpenSession(store); !errors.Is(err, agents.ErrSessionData) {
				t.Fatal("accepted contradictory transfer", err)
			}
		})
	}
}
