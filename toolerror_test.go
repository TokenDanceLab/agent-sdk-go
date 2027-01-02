package agents_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/TokenDanceLab/agent-sdk-go"
)

func TestRecoverableToolErrorCorrectionAndLimits(t *testing.T) {
	secretCause := errors.New("internal-db-secret-dsn")
	var events []agents.EventKind
	var calls int
	a := agents.Agent{
		MaxSteps: 4,
		MaxCalls: 4,
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			switch len(turn.Receipts) {
			case 0:
				return agents.Step{Calls: []agents.Call{{ID: "c1", Name: "lookup", Input: "typo.go"}}}, nil
			case 1:
				r := turn.Receipts[0]
				if r.Status != agents.ReceiptError || r.Output != "choose an existing file" || r.ModelView() != "choose an existing file" {
					t.Fatalf("unexpected error receipt: %+v", r)
				}
				if strings.Contains(r.Output, "internal-db-secret-dsn") {
					t.Fatalf("cause leaked into receipt: %+v", r)
				}
				return agents.Step{Calls: []agents.Call{{ID: "c2", Name: "lookup", Input: "real.go"}}}, nil
			default:
				r := turn.Receipts[1]
				if r.Status != agents.ReceiptOK || r.Output != "found" {
					t.Fatalf("unexpected ok receipt: %+v", r)
				}
				return agents.Step{Text: "done:" + r.Output}, nil
			}
		},
		Execute: func(_ context.Context, c agents.Call) (string, error) {
			calls++
			if c.Input == "typo.go" {
				return "", agents.Recoverable("choose an existing file", secretCause)
			}
			return "found", nil
		},
	}
	res, err := a.RunWith(t.Context(), "find it", agents.Controls{OnEvent: func(e agents.Event) {
		events = append(events, e.Kind)
	}})
	if err != nil || res.Text != "done:found" || calls != 2 || res.Steps != 3 || len(res.Receipts) != 2 {
		t.Fatalf("res=%+v calls=%d err=%v", res, calls, err)
	}
	wantEvents := []agents.EventKind{
		agents.ModelStarted, agents.ToolRequested, agents.ToolErrored,
		agents.ModelStarted, agents.ToolRequested, agents.ToolConfirmed,
		agents.ModelStarted, agents.Answered, agents.RunFinished,
	}
	if !slices.Equal(events, wantEvents) {
		t.Fatalf("events=%v want=%v", events, wantEvents)
	}

	// Budget exhaustion: recoverable failures still charge steps and calls.
	budget := agents.Agent{
		MaxSteps: 4,
		MaxCalls: 1,
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			if len(turn.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{{ID: "b1", Name: "lookup"}}}, nil
			}
			return agents.Step{Calls: []agents.Call{{ID: "b2", Name: "lookup"}}}, nil
		},
		Execute: func(context.Context, agents.Call) (string, error) {
			return "", agents.Recoverable("try again", nil)
		},
	}
	if _, err := budget.Run(t.Context(), "retry forever"); !errors.Is(err, agents.ErrCallLimit) {
		t.Fatalf("expected ErrCallLimit, got %v", err)
	}

	// Blank or invalid UTF-8 ToolError messages fail closed as unconfirmed errors.
	for _, badMsg := range []string{"", "   ", string([]byte{0xff, 0xfe})} {
		bad := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "x1", Name: "lookup"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) {
				return "", agents.Recoverable(badMsg, nil)
			},
		}
		got, err := bad.Run(t.Context(), "check")
		if err == nil || got.Unconfirmed == nil || len(got.Receipts) != 0 {
			t.Fatalf("msg=%q expected unconfirmed stop, got %+v %v", badMsg, got, err)
		}
	}
}

func TestRecoverableHardStopPrecedence(t *testing.T) {
	cases := []struct {
		name      string
		cause     error
		cancelCtx bool
		wantErr   error
		unconf    bool
	}{
		{"wrapped ErrDenied", agents.ErrDenied, false, agents.ErrDenied, false},
		{"wrapped ErrPaused", agents.ErrPaused, false, agents.ErrPaused, true},
		{"wrapped context.Canceled", context.Canceled, false, context.Canceled, true},
		{"wrapped context.DeadlineExceeded", context.DeadlineExceeded, false, context.DeadlineExceeded, true},
		{"canceled ctx with nil cause", nil, true, context.Canceled, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			modelSteps := 0
			a := agents.Agent{
				MaxSteps: 4,
				Model: func(context.Context, agents.Turn) (agents.Step, error) {
					modelSteps++
					return agents.Step{Calls: []agents.Call{{ID: "c1", Name: "write"}}}, nil
				},
				Execute: func(context.Context, agents.Call) (string, error) {
					if tc.cancelCtx {
						cancel()
					}
					return "", agents.Recoverable("please retry", tc.cause)
				},
			}
			got, err := a.Run(ctx, "do write")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v want %v", err, tc.wantErr)
			}
			if modelSteps != 1 || len(got.Receipts) != 0 || (got.Unconfirmed != nil) != tc.unconf {
				t.Fatalf("steps=%d res=%+v err=%v", modelSteps, got, err)
			}
		})
	}
}

func TestRecoverableParallelReads(t *testing.T) {
	var events []agents.Event
	a := agents.Agent{
		MaxSteps:          3,
		MaxCalls:          4,
		MaxParallelReads:  3,
		IsIndependentRead: func(c agents.Call) bool { return c.Name == "read" },
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			if len(turn.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{
					{ID: "r1", Name: "read", Input: "a.go"},
					{ID: "r2", Name: "read", Input: "missing.go"},
					{ID: "r3", Name: "read", Input: "c.go"},
				}}, nil
			}
			if len(turn.Receipts) != 3 ||
				turn.Receipts[0].Status != agents.ReceiptOK || turn.Receipts[0].Output != "A" ||
				turn.Receipts[1].Status != agents.ReceiptError || turn.Receipts[1].Output != "missing.go not found" ||
				turn.Receipts[2].Status != agents.ReceiptOK || turn.Receipts[2].Output != "C" {
				t.Fatalf("unexpected parallel receipts: %+v", turn.Receipts)
			}
			return agents.Step{Text: "recovered"}, nil
		},
		Execute: func(_ context.Context, c agents.Call) (string, error) {
			switch c.Input {
			case "a.go":
				return "A", nil
			case "missing.go":
				return "", agents.Recoverable("missing.go not found", nil)
			default:
				return "C", nil
			}
		},
	}
	res, err := a.RunWith(t.Context(), "read three", agents.Controls{OnEvent: func(e agents.Event) {
		if e.Kind == agents.ToolConfirmed || e.Kind == agents.ToolErrored {
			events = append(events, e)
		}
	}})
	if err != nil || res.Text != "recovered" || len(events) != 3 {
		t.Fatalf("res=%+v events=%+v err=%v", res, events, err)
	}
	if events[0].CallID != "r1" || events[0].Kind != agents.ToolConfirmed ||
		events[1].CallID != "r2" || events[1].Kind != agents.ToolErrored ||
		events[2].CallID != "r3" || events[2].Kind != agents.ToolConfirmed {
		t.Fatalf("unexpected event order: %+v", events)
	}

	// If a sibling returns ErrDenied alongside a recoverable error, the run stops.
	a.Execute = func(_ context.Context, c agents.Call) (string, error) {
		switch c.Input {
		case "a.go":
			return "A", nil
		case "missing.go":
			return "", agents.Recoverable("missing.go not found", nil)
		default:
			return "", agents.ErrDenied
		}
	}
	got, err := a.Run(t.Context(), "read mixed")
	if !errors.Is(err, agents.ErrDenied) || len(got.Receipts) != 2 || got.Receipts[1].Status != agents.ReceiptError || got.Unconfirmed != nil {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestRecoverableHandoffErrorStaysOnSender(t *testing.T) {
	store := new(faultStore)
	s, err := agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var skipped []string
	var errored []string
	targetRan := false
	sourceSteps := 0
	source := agents.Agent{
		MaxSteps: 4,
		MaxCalls: 4,
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			sourceSteps++
			if sourceSteps == 1 {
				return transferBatch(), nil
			}
			if len(turn.Receipts) != 1 || turn.Receipts[0].Call.ID != "give" ||
				turn.Receipts[0].Status != agents.ReceiptError || turn.Receipts[0].Output != "reviewer busy, retry later" {
				t.Fatalf("unexpected sender turn after failed handoff: %+v", turn)
			}
			return agents.Step{Text: "handled locally"}, nil
		},
		Execute: func(_ context.Context, c agents.Call) (string, error) {
			if c.Name != "transfer" {
				t.Fatalf("unexpected call %+v", c)
			}
			return "", agents.Recoverable("reviewer busy, retry later", nil)
		},
	}
	target := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
		targetRan = true
		return agents.Step{Text: "wrong"}, nil
	}}
	res, err := s.RunWith(t.Context(), source, "route task", agents.Controls{
		Host: routing(target),
		OnEvent: func(e agents.Event) {
			switch e.Kind {
			case agents.ToolSkipped:
				skipped = append(skipped, e.CallID)
			case agents.ToolErrored:
				errored = append(errored, e.CallID)
			}
		},
	})
	if err != nil || res.Text != "handled locally" || targetRan || len(res.Transfers) != 0 ||
		!slices.Equal(errored, []string{"give"}) || !slices.Equal(skipped, []string{"stale"}) {
		t.Fatalf("res=%+v targetRan=%t errored=%v skipped=%v err=%v", res, targetRan, errored, skipped, err)
	}

	// Reopening the session must accept the persisted ReceiptError for the handoff tool.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	entries := reopened.Entries()
	if len(entries) != 1 || len(entries[0].Result.Transfers) != 0 || entries[0].Result.Receipts[0].Status != agents.ReceiptError {
		t.Fatalf("entries=%+v", entries)
	}
}

func TestOutputBoundingAndReconciliation(t *testing.T) {
	// Negative MaxToolOutputBytes is rejected.
	bad := agents.Agent{Model: answerAgent("ok").Model, MaxToolOutputBytes: -1}
	if _, err := bad.Run(t.Context(), "hi"); !errors.Is(err, agents.ErrConfig) {
		t.Fatalf("expected ErrConfig, got %v", err)
	}

	// Multibyte UTF-8 outputs and tiny limits smaller than the truncation marker.
	multibyte := "😀你好世界🚀" + strings.Repeat("世", 20)
	for _, limit := range []int{1, 2, 3, 5, 14, 15, 16, 20, 32} {
		var seenModelView string
		a := agents.Agent{
			MaxToolOutputBytes: limit,
			Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Receipts) == 0 {
					return agents.Step{Calls: []agents.Call{{ID: "c1", Name: "write"}}}, nil
				}
				seenModelView = turn.Receipts[0].ModelView()
				return agents.Step{Text: "ok"}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) {
				return multibyte, nil
			},
		}
		res, err := a.Run(t.Context(), "write")
		if err != nil {
			t.Fatalf("limit=%d err=%v", limit, err)
		}
		r := res.Receipts[0]
		if r.Output != multibyte {
			t.Fatalf("limit=%d full Output mutated", limit)
		}
		if r.ModelOutput == "" || r.ModelOutput != seenModelView {
			t.Fatalf("limit=%d missing ModelOutput: %q", limit, r.ModelOutput)
		}
		if len(r.ModelOutput) > limit || !utf8.ValidString(r.ModelOutput) {
			t.Fatalf("limit=%d invalid bounded output len=%d valid=%t %q", limit, len(r.ModelOutput), utf8.ValidString(r.ModelOutput), r.ModelOutput)
		}
	}

	// Oversized recoverable error message is also bounded while preserving safe Output and omitting Cause.
	longErr := strings.Repeat("说明", 30)
	secret := errors.New("secret-cause-never-stored")
	a := agents.Agent{
		MaxToolOutputBytes: 24,
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			if len(turn.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{{ID: "e1", Name: "read"}}}, nil
			}
			return agents.Step{Text: turn.Receipts[0].ModelView()}, nil
		},
		Execute: func(context.Context, agents.Call) (string, error) {
			return "", agents.Recoverable(longErr, secret)
		},
	}
	res, err := a.Run(t.Context(), "read")
	if err != nil {
		t.Fatal(err)
	}
	r := res.Receipts[0]
	if r.Status != agents.ReceiptError || r.Output != longErr || r.ModelOutput == "" || len(r.ModelOutput) > 24 || !utf8.ValidString(r.ModelOutput) {
		t.Fatalf("unexpected bounded error receipt: %+v", r)
	}
	if strings.Contains(r.Output, "secret-cause") || strings.Contains(r.ModelOutput, "secret-cause") {
		t.Fatalf("cause leaked: %+v", r)
	}
}

func TestJournalCursorV4AndResume(t *testing.T) {
	store := new(faultStore)
	s, err := agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	fullReceipt := "reservation=res_99999 " + strings.Repeat("payload-", 20)
	writeCount := 0
	interrupt := errors.New("network dropped before next decision")
	a := agents.Agent{
		MaxSteps:           4,
		MaxToolOutputBytes: 30,
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			switch len(turn.Receipts) {
			case 0:
				return agents.Step{Calls: []agents.Call{{ID: "w1", Name: "reserve"}}}, nil
			default:
				return agents.Step{}, interrupt
			}
		},
		Execute: func(context.Context, agents.Call) (string, error) {
			writeCount++
			return fullReceipt, nil
		},
	}
	if _, err := s.Run(t.Context(), a, "book"); !errors.Is(err, interrupt) {
		t.Fatalf("err=%v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Cursor must have upgraded to version 4.
	var rawCursor map[string]any
	if err := json.Unmarshal(store.cursor, &rawCursor); err != nil {
		t.Fatal(err)
	}
	if got := int(rawCursor["Version"].(float64)); got != 4 {
		t.Fatalf("cursor version=%d want 4", got)
	}

	// A downgraded cursor version (< 4) carrying v4 receipt fields must be rejected.
	rawCursor["Version"] = 3
	badStore := &faultStore{cursor: mustJSON(t, rawCursor), entries: slices.Clone(store.entries)}
	if _, err := agents.OpenSession(badStore); !errors.Is(err, agents.ErrSessionData) {
		t.Fatalf("expected ErrSessionData for v3 cursor with v4 receipt, got %v", err)
	}

	// Reopening with a different MaxToolOutputBytes keeps the stored ModelView unchanged and does not repeat the write.
	reopened, err := agents.OpenSession(store)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	storedView := reopened.Pending().Result.Receipts[0].ModelView()
	if storedView == "" || len(storedView) > 30 || reopened.Pending().Result.Receipts[0].Output != fullReceipt {
		t.Fatalf("unexpected pending receipt: %+v", reopened.Pending().Result.Receipts[0])
	}
	var resumedView string
	resumedAgent := agents.Agent{
		MaxSteps:           4,
		MaxToolOutputBytes: 100, // Changed limit applies only to future tool calls.
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			resumedView = turn.Receipts[0].ModelView()
			return agents.Step{Text: "confirmed"}, nil
		},
		Execute: func(context.Context, agents.Call) (string, error) {
			writeCount++
			return "duplicate", nil
		},
	}
	res, err := reopened.Resume(t.Context(), resumedAgent, agents.Controls{})
	if err != nil || res.Text != "confirmed" || writeCount != 1 || resumedView != storedView || res.Receipts[0].Output != fullReceipt {
		t.Fatalf("res=%+v writes=%d resumedView=%q err=%v", res, writeCount, resumedView, err)
	}

	// ValidateMessages rejects an unknown ReceiptStatus.
	invalidMsg := []agents.Message{
		{Role: "assistant", Content: []agents.Block{{Kind: agents.CallBlock, Call: &agents.Call{ID: "1", Name: "f", Input: "{}"}}}},
		{Role: "tool", Content: []agents.Block{{Kind: agents.ResultBlock, Receipt: &agents.Receipt{Call: agents.Call{ID: "1", Name: "f", Input: "{}"}, Status: agents.ReceiptStatus("bogus")}}}},
	}
	if err := agents.ValidateMessages(invalidMsg); err == nil {
		t.Fatal("ValidateMessages accepted invalid ReceiptStatus")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
