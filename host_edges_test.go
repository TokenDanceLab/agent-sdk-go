package agents_test

import (
	"context"
	"errors"
	"github.com/TokenDanceLab/agent-sdk-go"
	"testing"
)

func TestHostLateSteering(t *testing.T) {
	for _, phase := range []agents.ActionKind{agents.BeforeTools, agents.BeforeCommit} {
		t.Run(string(phase), func(t *testing.T) {
			ch := make(chan string, 1)
			var s agents.Session
			a := agents.Agent{Model: func(_ context.Context, x agents.Turn) (agents.Step, error) {
				if len(x.Inputs) != 0 {
					return agents.Step{Text: x.Inputs[0].Text}, nil
				}
				if phase == agents.BeforeTools {
					return request("old"), nil
				}
				return agents.Step{Text: "unwanted"}, nil
			}, Execute: func(context.Context, agents.Call) (string, error) {
				t.Error("late correction missed")
				return "written", nil
			}}
			r, err := s.RunWith(t.Context(), a, "original", agents.Controls{Steer: ch, Host: &agents.Host{
				Before: func(_ context.Context, action agents.Action) (*agents.Correction, error) {
					if action.Kind == phase && action.Step == 1 {
						ch <- "updated"
					}
					return nil, nil
				}}})
			if err != nil || r.Text != "updated" {
				t.Fatal(r, err)
			}
		})
	}
}

func TestHostStreamFailureKeepsFinalUsage(t *testing.T) {
	var s agents.Session
	a := agents.Agent{Model: func(ctx context.Context, t agents.Turn) (agents.Step, error) {
		defer agents.ReportModel(ctx, agents.ModelReport{Usage: &agents.Usage{InputTokens: 30, OutputTokens: 1, Partial: true}})
		return agents.Step{}, agents.EmitText(ctx, "paid text")
	}}
	r, err := s.RunWith(t.Context(), a, "ask", agents.Controls{Host: &agents.Host{Stream: func(e agents.StreamEvent) error { return agents.ErrNotSent }}})
	u := r.Attempts[0].Report.Usage
	if !errors.Is(err, agents.ErrModelUnresolved) || u == nil || u.InputTokens != 30 || s.Pending().OpenAttempt == "" {
		t.Fatalf("usage=%+v result=%+v %v", u, r, err)
	}
}

func TestAgentRunHasNoDurableOperation(t *testing.T) {
	a := readAgent("one")
	a.Execute = func(ctx context.Context, c agents.Call) (string, error) {
		if agents.OperationID(ctx) != "" {
			t.Error("operation id outside session")
		}
		return "ok", nil
	}
	if _, err := a.Run(t.Context(), "run"); err != nil {
		t.Fatal(err)
	}
}

func TestResolutionDoesNotReplayWrite(t *testing.T) {
	var s agents.Session
	writes := 0
	a := agents.Agent{Model: func(_ context.Context, x agents.Turn) (agents.Step, error) {
		if len(x.Receipts) == 0 {
			return request("old"), nil
		}
		return agents.Step{}, errors.New("lost")
	}, Execute: func(context.Context, agents.Call) (string, error) { writes++; return "ok", nil }}
	c := agents.Controls{Host: &agents.Host{}}
	_, err := s.RunWith(t.Context(), a, "test", c)
	if !errors.Is(err, agents.ErrModelUnresolved) {
		t.Fatal(err)
	}
	if err := s.ResolveModel(s.Pending().OpenAttempt, agents.ModelResolution{Status: agents.ModelConfirmed, Step: request("new")}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Resume(t.Context(), a, c); !errors.Is(err, agents.ErrDuplicateCall) || writes != 1 {
		t.Fatalf("executed %d times, err=%v", writes, err)
	}
}

func TestSmallerBudgetDoesNotCorruptAnswer(t *testing.T) {
	store := new(faultStore)
	s, err := agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	a := readAgent("one")
	a.Execute = func(context.Context, agents.Call) (string, error) { return "ok", nil }
	pause := true
	c := agents.Controls{Host: &agents.Host{Before: func(_ context.Context, p agents.Action) (*agents.Correction, error) {
		if p.Kind == agents.BeforeCommit && pause {
			return nil, agents.ErrPaused
		}
		return nil, nil
	}}}
	if _, err = s.RunWith(t.Context(), a, "test", c); !errors.Is(err, agents.ErrPaused) {
		t.Fatal(err)
	}
	a.MaxSteps = 1
	if _, err = s.Resume(t.Context(), a, c); !errors.Is(err, agents.ErrPaused) && !errors.Is(err, agents.ErrStepLimit) {
		t.Fatal(err)
	}
	s.Close()
	s, err = agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	pause = false
	a.MaxSteps = 8
	r, err := s.Resume(t.Context(), a, c)
	if err != nil || r.Text != "done" || r.Steps != 2 {
		t.Fatal(r, err)
	}
}

func TestHostFinalCancellation(t *testing.T) {
	var s agents.Session
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := agents.Controls{Host: &agents.Host{Before: func(_ context.Context, p agents.Action) (*agents.Correction, error) {
		if p.Kind == agents.BeforeCommit {
			cancel()
		}
		return nil, nil
	}, Stream: func(e agents.StreamEvent) error {
		if e.Kind == agents.Committed {
			t.Fatal("published after cancellation")
		}
		return nil
	}}}
	a := answerAgent("final")
	r, err := s.RunWith(ctx, a, "question", c)
	if !errors.Is(err, context.Canceled) || r.Text != "" || s.Pending() == nil || s.Head() != 0 {
		t.Fatal(r, err)
	}
}

func TestHostApprovalSeesOnlyProjectedContext(t *testing.T) {
	var s agents.Session
	var checks int
	c := agents.Controls{Host: &agents.Host{
		Project: func(ctx context.Context, t1 agents.Turn) ([]agents.Message, error) {
			return []agents.Message{{Role: "user", Source: "selected", Content: []agents.Block{{Kind: agents.TextBlock, Text: "context"}}}}, nil
		},
		Before: func(_ context.Context, action agents.Action) (*agents.Correction, error) {
			if action.Kind == agents.BeforeModel {
				checks++
				if action.Turn == nil || len(action.Turn.Messages) != 1 || action.Turn.Continuation != nil {
					t.Fatal("wrong view")
				}
				action.Turn.Messages[0].Content[0].Text = "mutated"
			}
			return nil, nil
		},
	}}
	a := agents.Agent{Model: func(ctx context.Context, x agents.Turn) (agents.Step, error) {
		if x.Messages[0].Content[0].Text != "context" {
			t.Fatal("modified snapshot")
		}
		if len(x.Receipts) == 0 {
			r := request("one")
			r.Continuation = "secret"
			return r, nil
		}
		return agents.Step{Text: "ok"}, nil
	}, Execute: func(context.Context, agents.Call) (string, error) { return "done", nil }}
	if _, err := s.RunWith(t.Context(), a, "ask", c); err != nil || checks != 2 {
		t.Error(err, checks)
	}
}

func TestHostCorrectionBudget(t *testing.T) {
	var s agents.Session
	n := 0
	c := agents.Controls{Host: &agents.Host{Before: func(_ context.Context, a agents.Action) (*agents.Correction, error) {
		n++
		if n > 2 {
			t.Fatal("unbounded input")
		}
		return &agents.Correction{ID: string(rune('a' + n)), Text: "new"}, nil
	}}}
	r, err := s.RunWith(t.Context(), answerAgent("not reached"), "start", c)
	if !errors.Is(err, agents.ErrPaused) || n != 2 || r.Steps != 0 || len(s.Pending().Result.Inputs) != 2 {
		t.Fatal(err, n, r)
	}
}

func TestUpgradeUnknownAttempt(t *testing.T) {
	store := new(faultStore)
	s, err := agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) { n++; return agents.Step{}, errors.New("lost") }}
	if _, err = s.Run(t.Context(), a, "ask"); err == nil {
		t.Fatal("missing error")
	}
	c := agents.Controls{Host: &agents.Host{}}
	if _, err = s.Resume(t.Context(), a, c); !errors.Is(err, agents.ErrModelUnresolved) || n != 1 {
		t.Fatal(n, err)
	}
	s.Close()
	s, err = agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ResolveModel(s.Pending().OpenAttempt, agents.ModelResolution{Status: agents.ModelNotSent}); err != nil {
		t.Fatal(err)
	}
	r, err := s.Resume(t.Context(), answerAgent("yes"), c)
	if err != nil || r.Text != "yes" || len(r.Attempts) != 2 || r.Attempts[0].Report.Usage == nil {
		t.Fatal(r, err)
	}
}
