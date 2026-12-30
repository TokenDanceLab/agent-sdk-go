package sessionfile_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/sessionfile"
)

func request() agents.Step {
	return agents.Step{Calls: []agents.Call{{ID: "order", Name: "write", Input: "A"}}}
}

// This subprocess exits without closing its database at each transition.
func interruptedWorker(t *testing.T) {
	mode := os.Getenv("SDK_TEST_EXIT_STAGE")
	if mode == "" {
		return
	}
	s, err := sessionfile.Open("state.db")
	if mode == "locked" {
		if err == nil {
			s.Close()
			t.Fatal("second writer admitted")
		}
		os.Exit(73)
	}
	if err != nil {
		t.Fatal(err)
	}
	a := agents.Agent{
		Model: func(_ context.Context, x agents.Turn) (agents.Step, error) {
			if len(x.Receipts) == 0 {
				return request(), nil
			}
			return agents.Step{Text: "saved"}, nil
		},
		Execute: func(ctx context.Context, c agents.Call) (string, error) {
			f, err := os.OpenFile("writes", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = fmt.Fprintln(f, agents.OperationID(ctx)); err != nil {
				t.Fatal(err)
			}
			if err = f.Sync(); err != nil {
				t.Fatal(err)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
			if mode == "effect" {
				os.Exit(73)
			}
			return "saved", nil
		},
	}
	_, err = s.RunWith(t.Context(), a, "save", agents.Controls{OnEvent: func(e agents.Event) {
		if string(e.Kind) == mode {
			os.Exit(73)
		}
	}})
	t.Fatalf("missed interruption %s %v", mode, err)
}

func runChild(t *testing.T, dir, stage string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestProcessRecovery$")
	cmd.Env = append(os.Environ(), "SDK_TEST_EXIT_STAGE="+stage)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 73 {
		t.Fatalf("%s: %v %s", stage, err, output)
	}
}

func open(t *testing.T, dir string) *agents.Session {
	t.Helper()
	s, err := sessionfile.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestProcessRecovery(t *testing.T) {
	if os.Getenv("SDK_TEST_EXIT_STAGE") != "" {
		interruptedWorker(t)
		return
	}
	for _, stage := range []string{"tool_requested", "effect", "tool_confirmed", "answered"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			runChild(t, dir, stage)
			s := open(t, dir)
			p := s.Pending()
			if p == nil {
				t.Fatal("missing turn")
			}
			modelCalls, writes := 0, 0
			a := agents.Agent{Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				modelCalls++
				if !turn.Recovered || turn.Prompt != "save" || len(turn.Receipts) != 1 || turn.Receipts[0].Output != "saved" {
					t.Fatalf("lost context %+v", turn)
				}
				return agents.Step{Text: "saved"}, nil
			}, Execute: func(context.Context, agents.Call) (string, error) { writes++; return "", agents.ErrDenied }}
			if stage == "tool_requested" {
				_, err := s.Resume(t.Context(), a, agents.Controls{})
				if !errors.Is(err, agents.ErrDenied) || writes != 1 || modelCalls != 0 {
					t.Fatal("stale approval reused", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "writes")); !os.IsNotExist(err) {
					t.Fatal("unexpected write")
				}
				return
			}
			if stage == "effect" {
				for range 2 {
					got, err := s.Resume(t.Context(), a, agents.Controls{})
					if !errors.Is(err, agents.ErrUnresolved) || got.Unconfirmed == nil || *got.Unconfirmed != request().Calls[0] || modelCalls != 0 || writes != 0 {
						t.Fatal("uncertain call replayed", got, err)
					}
					if err = s.Close(); err != nil {
						t.Fatal(err)
					}
					s = open(t, dir)
				}
				if err := s.Resolve(p.RunID, agents.Receipt{Call: request().Calls[0], Output: "saved"}); err != nil {
					t.Fatal(err)
				}
			}
			result, err := s.Resume(t.Context(), a, agents.Controls{})
			if err != nil || result.Text != "saved" || writes != 0 || len(result.Receipts) != 1 || s.Pending() != nil {
				t.Fatal(result, err, writes)
			}
			if stage == "answered" && modelCalls != 0 {
				t.Fatal("repeated already answered generation")
			}
			b, err := os.ReadFile(filepath.Join(dir, "writes"))
			if err != nil || strings.TrimSuffix(string(b), "\n") != p.RunID+"/order" {
				t.Fatal("operation ledger", string(b), err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s = open(t, dir)
			if len(s.Entries()) != 1 || s.Pending() != nil {
				t.Fatal("completed turn missing")
			}
			if _, err = s.Resume(t.Context(), a, agents.Controls{}); !errors.Is(err, agents.ErrNoPending) {
				t.Fatal("replayed turn", err)
			}
		})
	}
}

func TestPersistentBranchAndExclusiveWriter(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	a := agents.Agent{Model: func(_ context.Context, x agents.Turn) (agents.Step, error) {
		return agents.Step{Text: "answer " + x.Prompt}, nil
	}}
	for _, question := range []string{"root", "branch A"} {
		if _, err := s.Run(t.Context(), a, question); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Compact(t.Context(), 1, func(context.Context, agents.Conversation) (string, error) { return "root summary", nil }); err != nil {
		t.Fatal(err)
	}
	left := s.Head()
	if err := s.Checkout(1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(t.Context(), a, "B"); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkout(left); err != nil {
		t.Fatal(err)
	}
	runChild(t, dir, "locked")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir)
	c := s.Context()
	if s.Head() != left || len(s.Entries()) != 4 || c.Summary != "root summary" || len(c.Exchanges) != 1 || c.Exchanges[0].Question != "branch A" {
		t.Fatalf("%d %+v", s.Head(), c)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(filepath.Join(dir, "state.db"))
		if err != nil || st.Mode().Perm() != 0600 {
			t.Fatal(st, err)
		}
	}
}

func TestRejectForeignFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes")
	const text = "other application"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := sessionfile.Open(path); err == nil {
		s.Close()
		t.Fatal("opened foreign file")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != text {
		t.Fatal("changed foreign file")
	}
}
