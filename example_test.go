package agents_test

import (
	"context"
	"errors"
	"fmt"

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
