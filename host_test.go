package agents_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func TestHostedPauseAndRevoke(t *testing.T) {
	var s agents.Session
	var captured []agents.Action
	var events []agents.StreamKind
	models, executions := 0, 0
	a := agents.Agent{Model: func(ctx context.Context, turn agents.Turn) (agents.Step, error) {
		models++
		if agents.AttemptID(ctx) != captured[len(captured)-1].AttemptID {
			t.Error("wrong model id")
		}
		if len(turn.Receipts) == 0 {
			return request("A"), nil
		}
		return agents.Step{Text: "reserved"}, nil
	},
		Execute: func(ctx context.Context, c agents.Call) (string, error) {
			executions++
			if agents.OperationID(ctx) != captured[0].RunID+"/A" {
				t.Error("wrong operation")
			}
			return "ok", nil
		}}
	block := agents.BeforeModel
	c := agents.Controls{Host: &agents.Host{Before: func(ctx context.Context, op agents.Action) (*agents.Correction, error) {
		captured = append(captured, op)
		if op.Kind == block {
			return nil, agents.ErrPaused
		}
		return nil, nil
	}, Stream: func(e agents.StreamEvent) error {
		events = append(events, e.Kind)
		if e.Kind == agents.Committed && (s.Head() == 0 || s.Pending() != nil || e.Text != "reserved") {
			t.Fatal("result not committed")
		}
		return nil
	}}}
	r, err := s.RunWith(t.Context(), a, "book", c)
	if !errors.Is(err, agents.ErrPaused) || r.Steps != 0 || s.Pending() == nil || models != 0 {
		t.Fatalf("paused model: %+v %v", r, err)
	}
	if _, err := s.Resume(t.Context(), a, agents.Controls{}); !errors.Is(err, agents.ErrHostRequired) {
		t.Fatal("lost guard", err)
	}
	block = agents.BeforeTools
	r, err = s.Resume(t.Context(), a, c)
	if !errors.Is(err, agents.ErrPaused) || r.Steps != 1 || models != 1 || executions != 0 || captured[0].AttemptID != captured[1].AttemptID {
		t.Fatal(r, err)
	}
	block = agents.BeforeCommit
	r, err = s.Resume(t.Context(), a, c)
	if !errors.Is(err, agents.ErrPaused) || r.Text != "" || models != 2 || executions != 1 || s.Head() != 0 {
		t.Fatal(r, err)
	}
	_, err = s.Resume(t.Context(), a, c)
	if !errors.Is(err, agents.ErrPaused) || models != 2 || executions != 1 {
		t.Error("replayed while paused")
	}
	block = ""
	r, err = s.Resume(t.Context(), a, c)
	if err != nil || r.Text != "reserved" || models != 2 || executions != 1 || !slices.Equal(events, []agents.StreamKind{agents.Accepted, agents.Accepted, agents.Committed}) {
		t.Fatal(r, err, events)
	}
}

func TestHostCorrection(t *testing.T) {
	for _, phase := range []agents.ActionKind{agents.BeforeModel, agents.BeforeTools, agents.BeforeCommit} {
		t.Run(string(phase), func(t *testing.T) {
			var s agents.Session
			c := agents.Controls{Host: &agents.Host{Before: func(ctx context.Context, p agents.Action) (*agents.Correction, error) {
				if p.Kind == phase || p.Step > 1 {
					return &agents.Correction{ID: "1", Text: "skip it"}, nil
				}
				return nil, nil
			}}}
			a := agents.Agent{Model: func(_ context.Context, x agents.Turn) (agents.Step, error) {
				if len(x.Inputs) > 0 {
					return agents.Step{Text: x.Inputs[0].Text}, nil
				}
				if phase == agents.BeforeTools {
					return request("no"), nil
				}
				return agents.Step{Text: "stale"}, nil
			}, Execute: func(context.Context, agents.Call) (string, error) { t.Fatal("stale effect"); return "", nil }}
			got, err := s.RunWith(t.Context(), a, "original", c)
			if err != nil || len(got.Inputs) != 1 || got.Inputs[0].ID != "1" || got.Text != "skip it" {
				t.Fatal(got, err)
			}
		})
	}
}

func TestUnknownModelResolution(t *testing.T) {
	store := new(faultStore)
	s, err := agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	var streams []agents.StreamKind
	var late context.Context
	a := agents.Agent{Model: func(ctx context.Context, _ agents.Turn) (agents.Step, error) {
		calls++
		late = ctx
		if err := agents.EmitText(ctx, "private preview"); err != nil {
			t.Fatal(err)
		}
		if err := agents.ReportModel(ctx, agents.ModelReport{RequestID: "provider-4", Usage: &agents.Usage{InputTokens: 7, Partial: true}}); err != nil {
			t.Fatal(err)
		}
		return agents.Step{}, errors.New("private transport details")
	}}
	c := agents.Controls{Host: &agents.Host{Stream: func(e agents.StreamEvent) error { streams = append(streams, e.Kind); return nil }}}
	r, err := s.RunWith(t.Context(), a, "test", c)
	if !errors.Is(err, agents.ErrModelUnresolved) || len(r.Attempts) != 1 || r.Attempts[0].Stage != "stream" || r.Attempts[0].Report.Usage.InputTokens != 7 || r.Attempts[0].Status != agents.ModelUnknown {
		t.Fatal(r, err)
	}
	if strings.Contains(string(store.cursor), "private") {
		t.Fatal("leaked private text")
	}
	if !errors.Is(agents.EmitText(late, "late"), agents.ErrModelClosed) {
		t.Error("late stream allowed")
	}
	id := s.Pending().OpenAttempt
	r.Attempts[0].Report.Usage.InputTokens = 555
	s.Close()
	s, err = agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Discard(s.Pending().RunID); !errors.Is(err, agents.ErrModelUnresolved) {
		t.Error("unknown discarded")
	}
	if _, err = s.Resume(t.Context(), a, c); !errors.Is(err, agents.ErrModelUnresolved) || calls != 1 {
		t.Fatal("recharged")
	}
	if s.Pending().Result.Attempts[0].Report.Usage.InputTokens != 7 {
		t.Fatal("mutable snapshot")
	}
	outcome := agents.ModelResolution{Status: agents.ModelConfirmed, Step: agents.Step{Text: "answer", Continuation: "private state"}, Report: agents.ModelReport{Usage: &agents.Usage{InputTokens: 7, OutputTokens: 9}}}
	if err := s.ResolveModel("wrong", outcome); !errors.Is(err, agents.ErrModelUnresolved) {
		t.Fatal(err)
	}
	if err := s.ResolveModel(id, outcome); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(store.cursor), "private") {
		t.Fatal("continuation persisted")
	}
	if err := s.ResolveModel(id, outcome); !errors.Is(err, agents.ErrModelUnresolved) {
		t.Fatal("double confirmation")
	}
	r, err = s.Resume(t.Context(), a, c)
	if err != nil || r.Text != "answer" || r.Steps != 1 || len(r.Attempts) != 1 || calls != 1 || !slices.Equal(streams, []agents.StreamKind{agents.Delta, agents.Committed}) {
		t.Fatal(r, err, streams)
	}
	got := r.Attempts[0]
	if got.Report.RequestID != "provider-4" || got.Report.Usage.Partial || got.Report.Usage.OutputTokens != 9 || got.Status != agents.ModelConfirmed {
		t.Fatal(got)
	}
}

func TestKnownZeroAndMissingUsage(t *testing.T) {
	var s agents.Session
	sends := 0
	c := agents.Controls{Host: &agents.Host{}}
	a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) { return agents.Step{}, agents.ErrNotSent }}
	r, err := s.RunWith(t.Context(), a, "ask", c)
	if !errors.Is(err, agents.ErrNotSent) || s.Pending().OpenAttempt != "" || r.Attempts[0].Status != agents.ModelNotSent || r.Attempts[0].Report.Usage == nil || *r.Attempts[0].Report.Usage != (agents.Usage{}) {
		t.Fatal(r, err)
	}
	a.Model = func(context.Context, agents.Turn) (agents.Step, error) { sends++; return agents.Step{Text: "ok"}, nil }
	r, err = s.Resume(t.Context(), a, c)
	if err != nil || sends != 1 || len(r.Attempts) != 2 || r.Attempts[1].Report.Usage != nil || r.Attempts[0].ID == r.Attempts[1].ID {
		t.Fatal(r, err)
	}
}

func TestCancellationAndSettlement(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	failure := errors.New("settlement refused")
	a := agents.Agent{Model: func(ctx context.Context, _ agents.Turn) (agents.Step, error) {
		cancel()
		if err := agents.ReportModel(ctx, agents.ModelReport{Usage: &agents.Usage{InputTokens: 2, OutputTokens: 1, Partial: true}}); err != nil {
			t.Fatal(err)
		}
		return agents.Step{}, failure
	}}
	var s agents.Session
	r, err := s.RunWith(ctx, a, "test", agents.Controls{Host: &agents.Host{}})
	if !errors.Is(err, failure) || !errors.Is(err, context.Canceled) || !r.Attempts[0].Canceled || r.Attempts[0].Report.Usage.OutputTokens != 1 || s.Head() != 0 {
		t.Fatal(err, r)
	}
}

func TestHostStreamCanStop(t *testing.T) {
	for _, stop := range []agents.StreamKind{agents.Delta, agents.Accepted, agents.Committed} {
		t.Run(string(stop), func(t *testing.T) {
			var s agents.Session
			reject := errors.New("observer refused")
			var events []agents.StreamKind
			modelCalls := 0
			a := agents.Agent{Model: func(ctx context.Context, _ agents.Turn) (agents.Step, error) {
				modelCalls++
				_ = agents.EmitText(ctx, "fragment")
				return agents.Step{Text: "done"}, nil
			}}
			c := agents.Controls{Host: &agents.Host{Stream: func(e agents.StreamEvent) error {
				events = append(events, e.Kind)
				if e.Kind == stop {
					return reject
				}
				return nil
			}}}
			got, err := s.RunWith(t.Context(), a, "test", c)
			if !errors.Is(err, reject) {
				t.Fatal(err)
			}
			if stop == agents.Committed {
				if !errors.Is(err, agents.ErrAfterCommit) || s.Head() == 0 || s.Pending() != nil {
					t.Fatal("not committed")
				}
			} else if s.Head() != 0 || got.Text != "" {
				t.Fatal("false commit")
			}
			if stop == agents.Accepted {
				if _, err = s.Resume(t.Context(), a, c); err != nil || modelCalls != 1 || !slices.Equal(events, []agents.StreamKind{agents.Delta, agents.Accepted, agents.Committed}) {
					t.Fatal(err, events)
				}
			}
		})
	}
}
func TestHostProjectionChanges(t *testing.T) {
	var s agents.Session
	allowed := true
	project := []agents.Message{{ID: "ref", Source: "document", Role: "user", Content: []agents.Block{{Kind: agents.ImageBlock, URL: "https://example.org/a.png"}}}}
	c := agents.Controls{Host: &agents.Host{Project: func(ctx context.Context, t1 agents.Turn) ([]agents.Message, error) {
		if t1.Continuation != nil {
			t.Error("exposed private state")
		}
		if !allowed {
			return nil, nil
		}
		return project, nil
	}}}
	a := agents.Agent{Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
		if len(turn.Receipts) == 0 {
			if len(turn.Messages) != 1 || turn.Messages[0].Source != "document" {
				t.Fatal("missing projection")
			}
			turn.Messages[0].Content[0].URL = "mutated"
			first := request("first")
			first.Continuation = "private"
			return first, nil
		}
		if len(turn.Messages) != 0 || turn.Continuation != nil || !turn.Recovered {
			t.Fatal("revoked content retained", turn)
		}
		return agents.Step{Text: "ok"}, nil
	}, Execute: func(context.Context, agents.Call) (string, error) { allowed = false; return "receipt", nil }}
	r, err := s.RunWith(t.Context(), a, "test", c)
	if err != nil || r.Text != "ok" || project[0].Content[0].URL == "mutated" {
		t.Fatal(r, err)
	}
}

func TestModelReceiptWriteFailure(t *testing.T) {
	for _, applied := range []bool{false, true} {
		journal := &faultStore{applied: applied}
		s, err := agents.OpenSession(journal)
		if err != nil {
			t.Fatal(err)
		}
		charges := 0
		published := 0
		a := agents.Agent{Model: func(ctx context.Context, t agents.Turn) (agents.Step, error) {
			charges++
			journal.fail = true
			return agents.Step{Text: "settled"}, nil
		}}
		c := agents.Controls{Host: &agents.Host{Stream: func(e agents.StreamEvent) error { published++; return nil }}}
		r, err := s.RunWith(t.Context(), a, "test", c)
		if !errors.Is(err, errStorage) || r.Text != "" || published != 0 {
			t.Fatal(r, err)
		}
		s.Close()
		journal.fail = false
		s, err = agents.OpenSession(journal)
		if err != nil {
			t.Fatal(err)
		}
		r, err = s.Resume(t.Context(), a, c)
		if applied {
			if err != nil || r.Text != "settled" || published != 1 {
				t.Fatal(r, err)
			}
		} else if !errors.Is(err, agents.ErrModelUnresolved) || published != 0 {
			t.Fatal(r, err)
		}
		if charges != 1 {
			t.Fatal("charged twice")
		}
	}
}
