// Command steer demonstrates editing a request while a run is in progress.
// A scripted planner asks for two file operations in a temporary directory.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func main() {
	if err := demo(); err != nil {
		fmt.Fprintln(os.Stderr, "demo failed:", err)
		os.Exit(1)
	}
}

func demo() error {
	dir, err := os.MkdirTemp("", "draft-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	draft := filepath.Join(dir, "draft.txt")
	published := filepath.Join(dir, "published.txt")

	agent := agents.Agent{
		Model: plan,
		Execute: func(ctx context.Context, c agents.Call) (string, error) {
			if ctx.Err() != nil {
				return "", errors.Join(agents.ErrDenied, ctx.Err())
			}
			switch c.Name {
			case "save":
				return "Draft saved", os.WriteFile(draft, []byte(c.Input), 0600)
			case "publish":
				return "published", os.Rename(draft, published)
			default:
				return "", agents.ErrDenied
			}
		},
	}
	steer := make(chan string, 1)
	follow := make(chan string, 1)
	follow <- "Summarize the changes."
	controls := agents.Controls{
		Steer: steer, FollowUp: follow,
		OnEvent: func(e agents.Event) {
			fmt.Printf("%d %s", e.Step, e.Kind)
			if e.Tool != "" {
				fmt.Print(" ", e.Tool)
			}
			if e.Outcome != "" {
				fmt.Print(" ", e.Outcome)
			}
			fmt.Println()
			if e.Kind == agents.ToolConfirmed && e.Tool == "save" {
				steer <- "Keep the draft private."
			}
		},
	}
	result, err := agent.RunWith(context.Background(), "Save and publish the draft.", controls)
	if err != nil {
		return err
	}
	body, err := os.ReadFile(draft)
	if err != nil {
		return err
	}
	if _, err := os.Stat(published); !errors.Is(err, os.ErrNotExist) || string(body) != "Release notes" || len(result.Receipts) != 1 {
		return errors.New("expected exactly one private draft")
	}
	fmt.Println(result.Text)
	return nil
}

func plan(_ context.Context, t agents.Turn) (agents.Step, error) {
	if len(t.Receipts) == 0 {
		return agents.Step{Calls: []agents.Call{
			{ID: "1", Name: "save", Input: "Release notes"},
			{ID: "2", Name: "publish"},
		}}, nil
	}
	if len(t.Inputs) == 0 {
		return agents.Step{Text: "Published."}, nil
	}
	last := t.Inputs[len(t.Inputs)-1]
	switch last.Text {
	case "Keep the draft private.":
		return agents.Step{Text: "The draft is private."}, nil
	case "Summarize the changes.":
		return agents.Step{Text: t.Receipts[0].Output + ". " + last.AfterAnswer}, nil
	default:
		return agents.Step{}, errors.New("unexpected input")
	}
}
