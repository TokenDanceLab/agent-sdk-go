package agents_test

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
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

func TestSteerDuringModelApproval(t *testing.T) {
	ch := make(chan string, 1)
	var approved []string
	h := &agents.Host{
		Project: func(_ context.Context, turn agents.Turn) ([]agents.Message, error) {
			text := turn.Prompt
			if len(turn.Inputs) > 0 {
				text = turn.Inputs[0].Text
			}
			return []agents.Message{{Role: "user", Content: []agents.Block{{Kind: agents.TextBlock, Text: text}}}}, nil
		},
		Before: func(_ context.Context, action agents.Action) (*agents.Correction, error) {
			if action.Kind == agents.BeforeModel {
				approved = append(approved, action.Turn.Messages[0].Content[0].Text)
				if len(approved) == 1 {
					ch <- "updated"
				}
			}
			return nil, nil
		},
	}
	var sent []string
	a := agents.Agent{Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
		text := turn.Messages[0].Content[0].Text
		sent = append(sent, text)
		return agents.Step{Text: text}, nil
	}}
	var s agents.Session
	r, err := s.RunWith(t.Context(), a, "original", agents.Controls{Steer: ch, Host: h})
	if err != nil || len(approved) != 2 || approved[0] != "original" || approved[1] != "updated" ||
		len(sent) != 1 || sent[0] != "updated" || r.Steps != 1 || r.Text != "updated" {
		t.Fatalf("approved %v, sent %v, result %+v, err %v", approved, sent, r, err)
	}
}

func TestNotSentCannotEraseDeliveryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name            string
		saved, proposed agents.ModelReport
	}{
		{name: "request", saved: agents.ModelReport{RequestID: "r"}},
		{name: "usage", saved: agents.ModelReport{Usage: &agents.Usage{InputTokens: 17}}, proposed: agents.ModelReport{Usage: &agents.Usage{}}},
		{name: "new evidence", proposed: agents.ModelReport{Usage: &agents.Usage{InputTokens: 1}}},
		{name: "finish", saved: agents.ModelReport{FinishReason: "stop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := new(faultStore)
			s, err := agents.OpenSession(store)
			if err != nil {
				t.Fatal(err)
			}
			var calls int
			a := agents.Agent{Model: func(ctx context.Context, _ agents.Turn) (agents.Step, error) {
				calls++
				if err := agents.ReportModel(ctx, tc.saved); err != nil {
					t.Fatal(err)
				}
				return agents.Step{}, io.ErrUnexpectedEOF
			}}
			c := agents.Controls{Host: &agents.Host{}}
			if _, err = s.RunWith(t.Context(), a, "ask", c); !errors.Is(err, agents.ErrModelUnresolved) {
				t.Fatal(err)
			}
			id := s.Pending().OpenAttempt
			s.Close()
			s, err = agents.OpenSession(store)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			original := string(store.cursor)
			err = s.ResolveModel(id, agents.ModelResolution{Status: agents.ModelNotSent, Report: tc.proposed})
			if !errors.Is(err, agents.ErrModelUnresolved) || s.Pending().OpenAttempt != id || string(store.cursor) != original {
				t.Fatalf("conflicting resolution changed the checkpoint: %+v, %v", s.Pending(), err)
			}
			if _, err = s.Resume(t.Context(), a, c); !errors.Is(err, agents.ErrModelUnresolved) || calls != 1 {
				t.Fatal(calls, err)
			}
			if err := s.ResolveModel(id, agents.ModelResolution{Status: agents.ModelFailed}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func openV1Session(t *testing.T, path string) *agents.Session {
	t.Helper()
	cursor, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := agents.OpenSession(&faultStore{cursor: cursor})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestInterruptedV1HasNoAttemptToReconcile(t *testing.T) {
	// Recorded by v0.3.0 on a lost response, with the random RunID replaced.
	s := openV1Session(t, "testdata/v1-interrupted.json")
	a := answerAgent("ok")
	if _, err := s.Resume(t.Context(), a, agents.Controls{Host: &agents.Host{}}); !errors.Is(err, agents.ErrModelUnresolved) {
		t.Fatalf("upgraded a request with no delivery record: %v", err)
	}
	if p := s.Pending(); p == nil || p.OpenAttempt != "" || len(p.Result.Attempts) != 0 {
		t.Fatalf("invented attempt: %+v", p)
	}
	r, err := s.Resume(t.Context(), a, agents.Controls{})
	if err != nil || r.Text != "ok" || r.Steps != 2 || len(r.Attempts) != 1 {
		t.Fatal(r, err)
	}
}

func TestV1ConfirmedToolDoesNotRunAgain(t *testing.T) {
	// v0.3.0 stopped immediately after confirming the first tool.
	s := openV1Session(t, "testdata/v1-receipt.json")
	r, err := s.Resume(t.Context(), answerAgent("done"), agents.Controls{Host: &agents.Host{}})
	if err != nil || len(r.Receipts) != 1 || r.Receipts[0].Output != "24" || len(r.Attempts) != 1 || r.Attempts[0].Step != 2 {
		t.Fatal(r, err)
	}
}
