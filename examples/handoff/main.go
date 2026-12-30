// Command handoff moves a task to a reviewer after a normal consultation.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func main() {
	source := agents.Agent{
		Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
			if len(t.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{{ID: "1", Name: "consult"}}}, nil
			}
			return agents.Step{Calls: []agents.Call{
				{ID: "2", Name: "transfer", Input: "review"},
				{ID: "3", Name: "publish"},
			}}, nil
		},
		Execute: func(_ context.Context, c agents.Call) (string, error) {
			switch c.Name {
			case "consult":
				return "Private inventory notes", nil
			case "transfer":
				return "Accepted", nil
			default:
				return "", agents.ErrDenied
			}
		},
	}
	reviewer := agents.Agent{Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
		if t.Prompt != "Review the order for 30 packs." || len(t.Receipts) != 0 || t.History.Bytes() != 0 {
			return agents.Step{}, fmt.Errorf("unexpected review input")
		}
		return agents.Step{Text: "Review complete."}, nil
	}}
	policy := &agents.HandoffPolicy{
		Tool: "transfer",
		Plan: func(_ context.Context, c agents.Call) (agents.Handoff, error) {
			if c.Input != "review" {
				return agents.Handoff{}, agents.ErrDenied
			}
			return agents.Handoff{Target: "reviewer", Prompt: "Review the order for 30 packs."}, nil
		},
		Resolve: func(_ context.Context, target string) (agents.Agent, error) {
			if target != "reviewer" {
				return agents.Agent{}, agents.ErrTargetUnavailable
			}
			return reviewer, nil
		},
	}
	var session agents.Session
	r, err := session.RunWith(context.Background(), source, "Check my private order.", agents.Controls{Host: &agents.Host{Handoffs: policy}})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(r.Text)
	fmt.Printf("%d decisions, %d receipts, %d skipped call.\n", r.Steps, len(r.Receipts), len(r.Transfers[0].Skipped))
}
