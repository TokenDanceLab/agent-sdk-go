package agents_test

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func ExampleAgent_Run() {
	a := agents.Agent{
		Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
			if len(t.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{{ID: "1", Name: "stock", Input: t.Prompt}}}, nil
			}
			return agents.Step{Text: t.Receipts[0].Output + " units"}, nil
		},
		Execute: func(_ context.Context, call agents.Call) (string, error) {
			if call.Name != "stock" || call.Input != "paper" {
				return "", agents.ErrDenied
			}
			return "24", nil
		},
	}
	result, err := a.Run(context.Background(), "paper")
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Text)
	// Output: 24 units
}

func ExampleAgent_Run_unconfirmed() {
	a := agents.Agent{
		Model: func(context.Context, agents.Turn) (agents.Step, error) {
			return agents.Step{Calls: []agents.Call{{ID: "1", Name: "reserve", Input: "desk"}}}, nil
		},
		Execute: func(context.Context, agents.Call) (string, error) {
			// The destination may have accepted the reservation.
			return "", errors.New("lost reply")
		},
	}
	result, err := a.Run(context.Background(), "reserve a desk")
	if err != nil && result.Unconfirmed != nil {
		fmt.Println("Check the original reservation before retrying.")
	}
	// Output: Check the original reservation before retrying.
}

func ExampleAgent_RunWith() {
	follow := make(chan string, 1)
	follow <- "Give me the short version."
	a := agents.Agent{Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
		if len(t.Inputs) == 0 {
			return agents.Step{Text: "The report has been saved."}, nil
		}
		return agents.Step{Text: "Saved."}, nil
	}}
	result, err := a.RunWith(context.Background(), "Status?", agents.Controls{
		FollowUp: follow,
		OnEvent: func(e agents.Event) {
			if e.Kind == agents.RunFinished {
				fmt.Println(e.Outcome, e.Step)
			}
		},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Inputs[0].AfterAnswer)
	fmt.Println(result.Text)
	// Output:
	// completed 2
	// The report has been saved.
	// Saved.
}

// A handoff succeeds, then the reviewer is interrupted before its first read.
// The audit includes the transfer receipt even though the reviewer sees none.
func ExampleResult() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source := agents.Agent{
		Model: func(context.Context, agents.Turn) (agents.Step, error) {
			return agents.Step{Calls: []agents.Call{{ID: "1", Name: "transfer"}}}, nil
		},
		Execute: func(_ context.Context, c agents.Call) (string, error) {
			if c.Name != "transfer" {
				return "", agents.ErrDenied
			}
			return "accepted", nil // The local reviewer accepts this task.
		},
	}
	reviewer := agents.Agent{
		Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
			if len(t.Inputs) == 0 {
				return agents.Step{Text: "Ready for review."}, nil
			}
			fmt.Println("Receipts before follow-up in Turn:", t.Inputs[0].AfterReceipts)
			return agents.Step{Calls: []agents.Call{{ID: "2", Name: "read"}}}, nil
		},
		Execute: func(ctx context.Context, c agents.Call) (string, error) {
			cancel() // Canceled before any effect.
			return "", errors.Join(agents.ErrDenied, ctx.Err())
		},
	}
	policy := &agents.HandoffPolicy{
		Tool: "transfer",
		Plan: func(context.Context, agents.Call) (agents.Handoff, error) {
			return agents.Handoff{Target: "reviewer", Prompt: "Review the order."}, nil
		},
		Resolve: func(context.Context, string) (agents.Agent, error) { return reviewer, nil },
	}
	follow := make(chan string, 1)
	follow <- "Read the order."
	r, err := source.RunWith(ctx, "Assign a reviewer.", agents.Controls{
		FollowUp: follow, Host: &agents.Host{Handoffs: policy},
	})
	if !errors.Is(err, context.Canceled) || len(r.Transfers) == 0 {
		panic("expected cancellation after handoff")
	}
	view := r.CurrentView()
	fmt.Println("Receipts before follow-up in Result:", r.Inputs[0].AfterReceipts)
	fmt.Println("Receipts before follow-up in View:", view.Inputs[0].AfterReceipts)
	fmt.Println("Reviewer receipts since follow-up:", len(view.Receipts[view.Inputs[0].AfterReceipts:]))
	// Output:
	// Receipts before follow-up in Turn: 0
	// Receipts before follow-up in Result: 1
	// Receipts before follow-up in View: 0
	// Reviewer receipts since follow-up: 0
}

func ExampleHooks() {
	a := agents.Agent{
		Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
			if len(t.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{{ID: "1", Name: "profile"}}}, nil
			}
			return agents.Step{Text: t.Receipts[0].Output}, nil
		},
		Execute: func(context.Context, agents.Call) (string, error) {
			return "name: Ada\ntoken: secret-123", nil
		},
	}
	hooks := &agents.Hooks{
		AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
			fmt.Println("model attempt", call.Step)
			return next(ctx)
		},
		AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
			out, err := next(ctx)
			if err != nil {
				return "", err
			}
			// The receipt and the next model turn see the hook's output.
			return strings.ReplaceAll(out, "secret-123", "[redacted]"), nil
		},
		OnRunFinish: func(_ context.Context, summary agents.RunSummary) {
			fmt.Println("finished with", len(summary.Result.Receipts), "receipt")
		},
	}
	result, err := a.RunWith(context.Background(), "profile", agents.Controls{Hooks: hooks})
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Text)
	// Output:
	// model attempt 1
	// model attempt 2
	// finished with 1 receipt
	// name: Ada
	// token: [redacted]
}
