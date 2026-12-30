package agents_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
)

// A host checks permission before writing. Losing the acknowledgement after
// a successful write must never cause an implicit second write.
func TestApprovedWrite(t *testing.T) {
	for _, decision := range []string{"approve", "deny", "cancel", "lost reply"} {
		t.Run(decision, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "receipt")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			model := func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Receipts) == 0 {
					return agents.Step{Calls: []agents.Call{{ID: "a", Name: "save", Input: "one"}}}, nil
				}
				return agents.Step{Text: turn.Receipts[0].Output}, nil
			}

			lost := errors.New("lost acknowledgement")
			attempts := 0
			save := func(ctx context.Context, call agents.Call) (string, error) {
				attempts++
				if call.Name != "save" || call.Input != "one" || decision == "deny" {
					return "", agents.ErrDenied
				}
				if decision == "cancel" {
					cancel()
				}
				if err := ctx.Err(); err != nil {
					return "", errors.Join(agents.ErrDenied, err)
				}
				if err := os.WriteFile(path, []byte(call.Input), 0600); err != nil {
					return "", err
				}
				if decision == "lost reply" {
					return "", lost
				}
				return "saved", nil
			}
			a := agents.Agent{Model: model, Execute: save}
			got, err := a.Run(ctx, "save one")
			data, readErr := os.ReadFile(path)
			if attempts != 1 {
				t.Fatalf("save called %d times", attempts)
			}
			switch decision {
			case "approve":
				if err != nil || readErr != nil || string(data) != "one" ||
					got.Text != "saved" || len(got.Receipts) != 1 || got.Unconfirmed != nil {
					t.Fatalf("write = %q, %v, Run = %+v, %v", data, readErr, got, err)
				}
			case "deny", "cancel":
				if !errors.Is(readErr, os.ErrNotExist) || !errors.Is(err, agents.ErrDenied) ||
					got.Unconfirmed != nil || got.Text != "" || len(got.Receipts) != 0 {
					t.Fatalf("read = %v, Run = %+v, %v", readErr, got, err)
				}
				if decision == "cancel" && !errors.Is(err, context.Canceled) {
					t.Fatalf("lost cancellation: %v", err)
				}
			case "lost reply":
				if readErr != nil || string(data) != "one" || !errors.Is(err, lost) ||
					got.Unconfirmed == nil || got.Unconfirmed.ID != "a" ||
					len(got.Receipts) != 0 || got.Text != "" {
					t.Fatalf("write = %q, %v, Run = %+v, %v", data, readErr, got, err)
				}
			}
		})
	}
}
