package sessionfile_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/sessionfile"
)

func TestTransferProcess(t *testing.T) {
	stage := os.Getenv("SDK_TRANSFER_STOP")
	if stage != "" {
		s, err := sessionfile.Open("state.db")
		if err != nil {
			t.Fatal(err)
		}
		h := transferHost(agents.Agent{})
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "move", Name: "transfer"}, {ID: "retired", Name: "other"}}}, nil
			},
			Execute: func(ctx context.Context, c agents.Call) (string, error) {
				if c.ID != "move" {
					t.Fatal("retired action")
				}
				if err := os.WriteFile("accepted", []byte(agents.OperationID(ctx)), 0600); err != nil {
					t.Fatal(err)
				}
				if stage == "unconfirmed" {
					os.Exit(81)
				}
				return "previous-only", nil
			}}
		_, err = s.RunWith(t.Context(), a, "private", agents.Controls{Host: h, OnEvent: func(e agents.Event) {
			if stage == "confirmed" && e.Kind == agents.ToolConfirmed {
				os.Exit(81)
			}
		}})
		t.Fatalf("no interruption: %v", err)
	}
	for _, stop := range []string{"unconfirmed", "confirmed"} {
		t.Run(stop, func(t *testing.T) {
			dir := t.TempDir()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, exe, "-test.run=^TestTransferProcess$")
			child.Dir = dir
			child.Env = append(os.Environ(), "SDK_TRANSFER_STOP="+stop)
			out, err := child.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 81 {
				t.Fatalf("unexpected exit %v %s", err, out)
			}
			s := open(t, dir)
			p := s.Pending()
			if p == nil {
				t.Fatal("lost pending turn")
			}
			receipt, err := os.ReadFile(filepath.Join(dir, "accepted"))
			if err != nil || string(receipt) != p.RunID+"/move" {
				t.Fatal("missing external receipt", err)
			}
			original := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
				t.Fatal("source invoked")
				return agents.Step{}, nil
			}, Execute: func(_ context.Context, c agents.Call) (string, error) { t.Fatalf("old call %v", c); return "", nil }}
			if stop == "unconfirmed" {
				if _, err = s.Resume(ctx, original, agents.Controls{Host: transferHost(agents.Agent{})}); !errors.Is(err, agents.ErrUnresolved) {
					t.Fatal(err)
				}
				if calls := p.Unresolved(); len(calls) != 1 || calls[0].ID != "move" {
					t.Fatal(calls)
				}
				if err = s.Resolve(p.RunID, agents.Receipt{Call: p.Unresolved()[0], Output: "verified"}); err != nil {
					t.Fatal(err)
				}
			}
			pause := true
			var operations []string
			target := agents.Agent{Model: func(_ context.Context, in agents.Turn) (agents.Step, error) {
				if in.Prompt != "approved" || len(in.Inputs) != 0 || in.History.Bytes() != 0 || in.Continuation != nil || !in.Recovered {
					t.Fatalf("unexpected context %+v", in)
				}
				if len(in.Receipts) == 0 {
					return agents.Step{Calls: []agents.Call{{ID: "new", Name: "read"}}}, nil
				}
				if len(in.Receipts) != 1 || in.Receipts[0].Output != "available" {
					t.Fatal(in)
				}
				return agents.Step{Text: "done"}, nil
			}, Execute: func(ctx context.Context, c agents.Call) (string, error) {
				operations = append(operations, agents.OperationID(ctx))
				return "available", nil
			}}
			h := transferHost(target)
			h.Before = func(_ context.Context, action agents.Action) (*agents.Correction, error) {
				if pause && action.Kind == agents.BeforeTools {
					return nil, agents.ErrPaused
				}
				return nil, nil
			}
			if _, err = s.Resume(ctx, original, agents.Controls{Host: h}); !errors.Is(err, agents.ErrPaused) {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s = open(t, dir)
			pause = false
			policy := h.Handoffs
			h.Handoffs = transferHost(agents.Agent{}).Handoffs
			if _, err = s.Resume(ctx, original, agents.Controls{Host: h}); !errors.Is(err, agents.ErrTargetUnavailable) || len(operations) != 0 {
				t.Fatal(operations, err)
			}
			h.Handoffs = policy
			r, err := s.Resume(ctx, original, agents.Controls{Host: h})
			if err != nil || r.Text != "done" || len(r.Transfers) != 1 || !slices.Equal(r.Transfers[0].Skipped, []string{"retired"}) || len(r.Receipts) != 2 || !slices.Equal(operations, []string{p.RunID + "/new"}) {
				t.Fatal(r, operations, err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s = open(t, dir)
			if c := s.Context(); len(c.Exchanges) != 1 || c.Exchanges[0].Question != "approved" || s.Entries()[0].Prompt != "private" {
				t.Fatal(c)
			}
			if _, err = s.Resume(ctx, original, agents.Controls{Host: h}); !errors.Is(err, agents.ErrNoPending) {
				t.Fatal(err)
			}
		})
	}
}

func transferHost(target agents.Agent) *agents.Host {
	return &agents.Host{Handoffs: &agents.HandoffPolicy{
		Tool: "transfer", Plan: func(context.Context, agents.Call) (agents.Handoff, error) {
			return agents.Handoff{Target: "review", Prompt: "approved"}, nil
		},
		Resolve: func(_ context.Context, id string) (agents.Agent, error) {
			if id != "review" {
				return agents.Agent{}, fmt.Errorf("unknown target")
			}
			return target, nil
		},
	}}
}
