package sessionfile_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/sessionfile"
)

// Simulate the distinct remote service and SDK commits. The process exits
// without running any defers, once on each side of the SDK acknowledgement.
func TestHostedRestart(t *testing.T) {
	if stage := os.Getenv("SDK_MODEL_STAGE"); stage != "" {
		s, err := sessionfile.Open("host.db")
		if err != nil {
			t.Fatal(err)
		}
		a := agents.Agent{Model: func(ctx context.Context, turn agents.Turn) (agents.Step, error) {
			f, err := os.OpenFile("charges", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprintln(f, agents.AttemptID(ctx)); err != nil {
				t.Fatal(err)
			}
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if stage == "preview" {
				return agents.Step{}, agents.EmitText(ctx, "draft-never-replay")
			}
			if err := agents.ReportModel(ctx, agents.ModelReport{RequestID: "provider-record", Usage: &agents.Usage{InputTokens: 17, OutputTokens: 5}}); err != nil {
				t.Fatal(err)
			}
			if err := agents.EmitText(ctx, "draft-never-replay"); err != nil {
				t.Fatal(err)
			}
			if stage == "unknown" {
				os.Exit(83)
			}
			return agents.Step{Text: "finished", Continuation: "restricted-secret"}, nil
		}}
		_, err = s.RunWith(t.Context(), a, "ask", agents.Controls{Host: &agents.Host{Stream: func(e agents.StreamEvent) error {
			if e.Kind == agents.Accepted || (stage == "preview" && e.Kind == agents.Delta) {
				os.Exit(83)
			}
			return nil
		}}})
		t.Fatal("missed exit", err)
	}
	for _, stage := range []string{"preview", "unknown", "confirmed"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestHostedRestart$")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "SDK_MODEL_STAGE="+stage)
			b, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 83 {
				t.Fatalf("child failed: %v %s", err, b)
			}
			path := filepath.Join(dir, "host.db")
			raw, err := os.ReadFile(path)
			if err != nil || strings.Contains(string(raw), "draft-never-replay") || strings.Contains(string(raw), "restricted-secret") {
				t.Fatal("preview or continuation persisted", err)
			}
			s, err := sessionfile.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			events := []agents.StreamKind{}
			a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
				t.Fatal("double charge")
				return agents.Step{}, nil
			}}
			c := agents.Controls{Host: &agents.Host{Stream: func(e agents.StreamEvent) error { events = append(events, e.Kind); return nil }}}
			p := s.Pending()
			if p == nil || len(p.Result.Attempts) != 1 {
				t.Fatal("lost intent")
			}
			original := p.Result.Attempts[0]
			if stage == "preview" {
				err := s.ResolveModel(original.ID, agents.ModelResolution{Status: agents.ModelNotSent})
				if !errors.Is(err, agents.ErrModelUnresolved) || s.Pending().OpenAttempt != original.ID {
					t.Fatal("accepted non-delivery after displaying a preview", err)
				}
				return
			}
			if stage == "unknown" {
				if _, err := s.Resume(ctx, a, c); !errors.Is(err, agents.ErrModelUnresolved) {
					t.Fatalf("automatic retry %v", err)
				}
				if p.OpenAttempt != original.ID || original.Report.RequestID != "provider-record" {
					t.Fatal("missing reconciliation ID")
				}
				if err := s.ResolveModel(original.ID, agents.ModelResolution{Status: agents.ModelConfirmed, Step: agents.Step{Text: "finished"}}); err != nil {
					t.Fatal(err)
				}
			}
			c.Host.Before = func(context.Context, agents.Action) (*agents.Correction, error) { return nil, agents.ErrPaused }
			if _, err := s.Resume(ctx, a, c); !errors.Is(err, agents.ErrPaused) || len(events) != 0 || s.Head() != 0 {
				t.Fatal("published after revocation")
			}
			c.Host.Before = func(context.Context, agents.Action) (*agents.Correction, error) { return nil, nil }
			result, err := s.Resume(ctx, a, c)
			if err != nil || result.Text != "finished" || !slices.Equal(events, []agents.StreamKind{agents.Committed}) || len(result.Attempts) != 1 || result.Attempts[0].Report.Usage.InputTokens != 17 {
				t.Fatal(result, events, err)
			}
			charges, err := os.ReadFile(filepath.Join(dir, "charges"))
			if err != nil || string(charges) != original.ID+"\n" {
				t.Fatal("unexpected charge", err)
			}
		})
	}
}
