package agents_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func request(id string) agents.Step {
	return agents.Step{Calls: []agents.Call{{ID: id, Name: "reserve", Input: "desk"}}}
}

func TestRunKeepsOrderedReceiptsAndIsolatesSnapshots(t *testing.T) {
	a := agents.Agent{
		MaxSteps: 3,
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			if turn.Prompt != "book" {
				t.Fatal("lost original prompt")
			}
			switch len(turn.Receipts) {
			case 0:
				return request("a"), nil
			case 1:
				turn.Receipts[0].Output = "changed"
				return request("b"), nil
			default:
				return agents.Step{Text: turn.Receipts[0].Output + ", " + turn.Receipts[1].Output}, nil
			}
		},
		Execute: func(_ context.Context, call agents.Call) (string, error) {
			return "ticket-" + call.ID, nil
		},
	}
	got, err := a.Run(context.Background(), "book")
	want := agents.Result{Steps: 3, Text: "ticket-a, ticket-b", Receipts: []agents.Receipt{
		{Call: request("a").Calls[0], Output: "ticket-a"},
		{Call: request("b").Calls[0], Output: "ticket-b"},
	}}
	if len(got.Attempts) != 3 {
		t.Fatalf("attempts: %+v", got.Attempts)
	}
	for i, a := range got.Attempts {
		if a.Step != i+1 || a.Status != agents.ModelConfirmed || a.Report.Usage != nil {
			t.Fatal(a)
		}
	}
	got.Attempts = nil
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Run = %+v, %v", got, err)
	}
}

func TestRefuseBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		step  agents.Step
		limit int
		want  error
	}{
		{"empty", agents.Step{}, 0, agents.ErrInvalidStep},
		{"missing ID", request(" "), 0, agents.ErrInvalidStep},
		{"missing name", agents.Step{Calls: []agents.Call{{ID: "a"}}}, 0, agents.ErrInvalidStep},
		{"mixed", agents.Step{Text: "answer", Calls: request("a").Calls}, 0, agents.ErrInvalidStep},
		{"no follow-up", request("a"), 1, agents.ErrStepLimit},
		{"negative limit", request("a"), -1, agents.ErrConfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := agents.Agent{
				MaxSteps: tc.limit,
				Model:    func(context.Context, agents.Turn) (agents.Step, error) { return tc.step, nil },
				Execute: func(context.Context, agents.Call) (string, error) {
					t.Fatal("unexpected dispatch")
					return "", nil
				},
			}
			got, err := a.Run(context.Background(), "book")
			if !errors.Is(err, tc.want) || got.Unconfirmed != nil || len(got.Receipts) != 0 {
				t.Fatalf("Run = %+v, %v", got, err)
			}
		})
	}
}

func TestNoExecutorDeniesToolsButAllowsText(t *testing.T) {
	a := agents.Agent{Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
		if turn.Prompt == "book" {
			return request("a"), nil
		}
		return agents.Step{Text: "hello"}, nil
	}}
	got, err := a.Run(context.Background(), "book")
	if !errors.Is(err, agents.ErrDenied) || got.Unconfirmed != nil {
		t.Fatalf("tool: %+v, %v", got, err)
	}
	if got, err = a.Run(context.Background(), "hello"); err != nil || got.Text != "hello" {
		t.Fatalf("text: %+v, %v", got, err)
	}
}

func TestRepeatedIDCannotDispatchTwice(t *testing.T) {
	count := 0
	a := agents.Agent{
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			s := request("same")
			if len(turn.Receipts) > 0 {
				s.Calls[0].Input = "chair"
			}
			return s, nil
		},
		Execute: func(context.Context, agents.Call) (string, error) { count++; return "done", nil },
	}
	got, err := a.Run(context.Background(), "book")
	if !errors.Is(err, agents.ErrDuplicateCall) || count != 1 || len(got.Receipts) != 1 {
		t.Fatalf("dispatches = %d, Run = %+v, %v", count, got, err)
	}
}

func TestFailedDispatchPreservesEarlierReceipt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		unknown bool
	}{
		{"denied", fmt.Errorf("policy: %w", agents.ErrDenied), false},
		{"reply lost", errors.New("connection closed"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := 0
			a := agents.Agent{
				Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
					return request(fmt.Sprint(len(turn.Receipts))), nil
				},
				Execute: func(_ context.Context, c agents.Call) (string, error) {
					count++
					if count == 1 {
						return "confirmed", nil
					}
					return "partial", tc.err
				},
			}
			got, err := a.Run(context.Background(), "book")
			if !errors.Is(err, tc.err) || count != 2 || len(got.Receipts) != 1 ||
				got.Receipts[0].Output != "confirmed" || got.Text != "" {
				t.Fatalf("dispatches = %d, Run = %+v, %v", count, got, err)
			}
			if (got.Unconfirmed != nil) != tc.unknown || tc.unknown && got.Unconfirmed.ID != "1" {
				t.Fatalf("unconfirmed = %+v", got.Unconfirmed)
			}
		})
	}
}

func TestCancellationBeforeAndDuringDispatch(t *testing.T) {
	for _, before := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				calls++
				if before {
					cancel()
				}
				return request("a"), nil
			},
			Execute: func(context.Context, agents.Call) (string, error) {
				if before {
					t.Fatal("dispatched after cancellation")
				}
				cancel()
				return "confirmed", nil
			},
		}
		got, err := a.Run(ctx, "book")
		cancel()
		wantReceipts := 1
		if before {
			wantReceipts = 0
		}
		if !errors.Is(err, context.Canceled) || calls != 1 ||
			got.Unconfirmed != nil || len(got.Receipts) != wantReceipts {
			t.Fatalf("before = %v, Run = %+v, %v", before, got, err)
		}
	}
}

func TestParallelRunsDoNotShareIDsOrHistory(t *testing.T) {
	a := agents.Agent{
		Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
			if len(t.Receipts) > 0 {
				return agents.Step{Text: t.Receipts[0].Output}, nil
			}
			step := request("shared")
			step.Calls[0].Input = t.Prompt
			return step, nil
		},
		Execute: func(_ context.Context, c agents.Call) (string, error) { return c.Input, nil },
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			prompt := fmt.Sprint(i)
			got, err := a.Run(context.Background(), prompt)
			if err != nil || got.Text != prompt || len(got.Receipts) != 1 {
				t.Errorf("prompt = %s, Run = %+v, %v", prompt, got, err)
			}
		}()
	}
	wg.Wait()
}

func TestModelFailureCannotAuthorizeCall(t *testing.T) {
	failure := errors.New("incomplete response")
	a := agents.Agent{
		Model: func(context.Context, agents.Turn) (agents.Step, error) { return request("a"), failure },
		Execute: func(context.Context, agents.Call) (string, error) {
			t.Fatal("dispatched incomplete request")
			return "", nil
		},
	}
	got, err := a.Run(context.Background(), "book")
	if !errors.Is(err, failure) || got.Unconfirmed != nil || got.Text != "" {
		t.Fatalf("Run = %+v, %v", got, err)
	}
}

func TestDefaultBudgetReservesTheLastStep(t *testing.T) {
	dispatched := 0
	a := agents.Agent{
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			return request(fmt.Sprint(len(turn.Receipts))), nil
		},
		Execute: func(context.Context, agents.Call) (string, error) {
			dispatched++
			return "done", nil
		},
	}
	got, err := a.Run(context.Background(), "book")
	if !errors.Is(err, agents.ErrStepLimit) || dispatched != 7 || len(got.Receipts) != dispatched {
		t.Fatalf("dispatches = %d, Run = %+v, %v", dispatched, got, err)
	}
}
