package agents_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
)

type hookTrace struct {
	mu    sync.Mutex
	items []string
}

func (l *hookTrace) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.items = append(l.items, s)
}

func (l *hookTrace) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.items)
}

func hookEventLabel(e agents.Event) string {
	label := "event:" + string(e.Kind)
	if e.CallID != "" {
		label += ":" + e.CallID
	}
	if e.Kind == agents.RunFinished {
		label += ":" + string(e.Outcome)
	}
	return label
}

func TestHookOrdering(t *testing.T) {
	var trace hookTrace
	step := 0
	model := agents.Agent{
		Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			trace.add("model")
			step++
			if len(turn.Receipts) == 0 {
				return agents.Step{Calls: []agents.Call{{ID: "save", Name: "write", Input: "x"}}}, nil
			}
			return agents.Step{Text: "done"}, nil
		},
		Execute: func(_ context.Context, c agents.Call) (string, error) {
			trace.add("execute")
			return "saved", nil
		},
	}
	host := &agents.Host{
		Project: func(_ context.Context, _ agents.Turn) ([]agents.Message, error) {
			trace.add("project")
			return nil, nil
		},
		Before: func(_ context.Context, a agents.Action) (*agents.Correction, error) {
			trace.add("before:" + string(a.Kind))
			return nil, nil
		},
		Stream: func(e agents.StreamEvent) error {
			trace.add("stream:" + string(e.Kind))
			return nil
		},
	}
	hooks := &agents.Hooks{
		AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
			if call.Step != step+1 {
				t.Errorf("hook step=%d model step=%d", call.Step, step+1)
			}
			trace.add("hook:model")
			return next(ctx)
		},
		AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
			trace.add("hook:tool")
			return next(ctx)
		},
		OnRunFinish: func(context.Context, agents.RunSummary) {
			trace.add("finish")
		},
	}
	res, err := model.RunWith(t.Context(), "go", agents.Controls{
		Host:  host,
		Hooks: hooks,
		OnEvent: func(e agents.Event) {
			trace.add(hookEventLabel(e))
		},
	})
	if err != nil || res.Text != "done" || len(res.Receipts) != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	want := []string{
		"project",
		"before:before_model",
		"event:model_started",
		"hook:model",
		"model",
		"stream:accepted",
		"event:tool_requested:save",
		"before:before_tools",
		"hook:tool",
		"execute",
		"event:tool_confirmed:save",
		"project",
		"before:before_model",
		"event:model_started",
		"hook:model",
		"model",
		"stream:accepted",
		"event:answered",
		"before:before_commit",
		"stream:committed",
		"finish",
		"event:run_finished:completed",
	}
	if got := trace.list(); !slices.Equal(got, want) {
		t.Fatalf("order mismatch\n got=%v\nwant=%v", got, want)
	}
}

func TestHookSkips(t *testing.T) {
	t.Run("before denied", func(t *testing.T) {
		var modelHooks, toolHooks, execs int
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) { execs++; return "ok", nil },
		}
		c := agents.Controls{
			Host: &agents.Host{Before: func(_ context.Context, a agents.Action) (*agents.Correction, error) {
				if a.Kind == agents.BeforeTools {
					return nil, agents.ErrDenied
				}
				return nil, nil
			}},
			Hooks: &agents.Hooks{
				AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
					modelHooks++
					return next(ctx)
				},
				AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
					toolHooks++
					return next(ctx)
				},
			},
		}
		res, err := a.RunWith(t.Context(), "x", c)
		if !errors.Is(err, agents.ErrDenied) || modelHooks != 1 || toolHooks != 0 || execs != 0 || res.Unconfirmed != nil {
			t.Fatalf("res=%+v err=%v modelHooks=%d toolHooks=%d execs=%d", res, err, modelHooks, toolHooks, execs)
		}
	})

	t.Run("before paused model", func(t *testing.T) {
		var modelHooks int
		a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
			t.Fatal("model called after pause")
			return agents.Step{}, nil
		}}
		c := agents.Controls{
			Host: &agents.Host{Before: func(_ context.Context, a agents.Action) (*agents.Correction, error) {
				if a.Kind == agents.BeforeModel {
					return nil, agents.ErrPaused
				}
				return nil, nil
			}},
			Hooks: &agents.Hooks{AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				modelHooks++
				return next(ctx)
			}},
		}
		_, err := a.RunWith(t.Context(), "x", c)
		if !errors.Is(err, agents.ErrPaused) || modelHooks != 0 {
			t.Fatalf("err=%v modelHooks=%d", err, modelHooks)
		}
	})

	t.Run("before tools correction", func(t *testing.T) {
		var toolHooks, execs int
		a := agents.Agent{
			Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Inputs) > 0 {
					return agents.Step{Text: turn.Inputs[0].Text}, nil
				}
				return agents.Step{Calls: []agents.Call{{ID: "stale", Name: "write"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) { execs++; return "ok", nil },
		}
		c := agents.Controls{
			Host: &agents.Host{Before: func(_ context.Context, a agents.Action) (*agents.Correction, error) {
				if a.Kind == agents.BeforeTools {
					return &agents.Correction{ID: "c1", Text: "stop"}, nil
				}
				return nil, nil
			}},
			Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				toolHooks++
				return next(ctx)
			}},
		}
		res, err := a.RunWith(t.Context(), "x", c)
		if err != nil || res.Text != "stop" || toolHooks != 0 || execs != 0 || len(res.Receipts) != 0 {
			t.Fatalf("res=%+v err=%v toolHooks=%d execs=%d", res, err, toolHooks, execs)
		}
	})

	t.Run("skipped sibling", func(t *testing.T) {
		var toolCalls []string
		steer := make(chan string, 1)
		a := agents.Agent{
			Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Inputs) > 0 {
					return agents.Step{Text: turn.Inputs[0].Text}, nil
				}
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}, {ID: "b", Name: "write"}}}, nil
			},
			Execute: func(_ context.Context, c agents.Call) (string, error) { return "ok", nil },
		}
		var skipped []string
		res, err := a.RunWith(t.Context(), "x", agents.Controls{
			Steer: steer,
			Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				toolCalls = append(toolCalls, call.Call.ID)
				steer <- "enough"
				return next(ctx)
			}},
			OnEvent: func(e agents.Event) {
				if e.Kind == agents.ToolSkipped {
					skipped = append(skipped, e.CallID)
				}
			},
		})
		if err != nil || res.Text != "enough" || !slices.Equal(toolCalls, []string{"a"}) || !slices.Equal(skipped, []string{"b"}) {
			t.Fatalf("res=%+v err=%v hooks=%v skipped=%v", res, err, toolCalls, skipped)
		}
	})

	t.Run("failed handoff plan", func(t *testing.T) {
		var toolHooks, execs int
		planErr := errors.New("no route")
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "give", Name: "transfer", Input: "x"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) { execs++; return "ok", nil },
		}
		host := &agents.Host{Handoffs: &agents.HandoffPolicy{
			Tool: "transfer",
			Plan: func(context.Context, agents.Call) (agents.Handoff, error) { return agents.Handoff{}, planErr },
			Resolve: func(context.Context, string) (agents.Agent, error) {
				t.Fatal("resolved after failed plan")
				return agents.Agent{}, nil
			},
		}}
		_, err := a.RunWith(t.Context(), "x", agents.Controls{
			Host: host,
			Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				toolHooks++
				return next(ctx)
			}},
		})
		if !errors.Is(err, agents.ErrDenied) || toolHooks != 0 || execs != 0 {
			t.Fatalf("err=%v toolHooks=%d execs=%d", err, toolHooks, execs)
		}
	})

	for _, tc := range []struct {
		name       string
		maxSteps   int
		maxCalls   int
		noExecute  bool
		step       agents.Step
		wantErr    error
		wantModels int
	}{
		{"execute nil", 0, 0, true, agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, agents.ErrDenied, 1},
		{"call limit", 0, 1, false, agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}, {ID: "b", Name: "write"}}}, agents.ErrCallLimit, 1},
		{"step limit", 1, 0, false, agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, agents.ErrStepLimit, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var modelHooks, toolHooks, execs int
			a := agents.Agent{
				MaxSteps: tc.maxSteps,
				MaxCalls: tc.maxCalls,
				Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return tc.step, nil
				},
			}
			if !tc.noExecute {
				a.Execute = func(context.Context, agents.Call) (string, error) { execs++; return "ok", nil }
			}
			_, err := a.RunWith(t.Context(), "x", agents.Controls{
				Hooks: &agents.Hooks{
					AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
						modelHooks++
						return next(ctx)
					},
					AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
						toolHooks++
						return next(ctx)
					},
				},
			})
			if !errors.Is(err, tc.wantErr) || modelHooks != tc.wantModels || toolHooks != 0 || execs != 0 {
				t.Fatalf("err=%v modelHooks=%d toolHooks=%d execs=%d", err, modelHooks, toolHooks, execs)
			}
		})
	}
}

func TestHookModelPanic(t *testing.T) {
	crash := errors.New("model hook crash")
	t.Run("plain", func(t *testing.T) {
		modelCalls := 0
		finished := false
		a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
			modelCalls++
			return agents.Step{Text: "ok"}, nil
		}}
		func() {
			defer func() {
				if got := recover(); got != crash {
					t.Fatalf("panic=%v", got)
				}
			}()
			_, _ = a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{
				AroundModel: func(context.Context, agents.ModelCall, func(context.Context) (agents.Step, error)) (agents.Step, error) {
					panic(crash)
				},
				OnRunFinish: func(context.Context, agents.RunSummary) { finished = true },
			}})
		}()
		if modelCalls != 0 || finished {
			t.Fatalf("modelCalls=%d finished=%v", modelCalls, finished)
		}
	})

	t.Run("hosted session", func(t *testing.T) {
		store := new(faultStore)
		s, err := agents.OpenSession(store)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		finished := false
		a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
			t.Fatal("model called")
			return agents.Step{}, nil
		}}
		c := agents.Controls{Host: &agents.Host{}, Hooks: &agents.Hooks{
			AroundModel: func(context.Context, agents.ModelCall, func(context.Context) (agents.Step, error)) (agents.Step, error) {
				panic(crash)
			},
			OnRunFinish: func(context.Context, agents.RunSummary) { finished = true },
		}}
		func() {
			defer func() {
				if got := recover(); got != crash {
					t.Fatalf("panic=%v", got)
				}
			}()
			_, _ = s.RunWith(t.Context(), a, "x", c)
		}()
		if finished {
			t.Fatal("OnRunFinish called after panic")
		}
		p := s.Pending()
		if p == nil || p.OpenAttempt == "" || len(p.Result.Attempts) != 1 || p.Result.Attempts[0].Status != agents.ModelUnknown {
			t.Fatalf("pending=%+v", p)
		}
		if _, err := s.Resume(t.Context(), answerAgent("late"), agents.Controls{Host: &agents.Host{}}); !errors.Is(err, agents.ErrModelUnresolved) {
			t.Fatalf("resume err=%v", err)
		}
		if err := s.Discard(p.RunID); !errors.Is(err, agents.ErrModelUnresolved) {
			t.Fatalf("discard err=%v", err)
		}
		if err := s.ResolveModel(p.OpenAttempt, agents.ModelResolution{Status: agents.ModelFailed}); err != nil {
			t.Fatal(err)
		}
		r, err := s.Resume(t.Context(), answerAgent("late"), agents.Controls{Host: &agents.Host{}})
		if err != nil || r.Text != "late" || len(r.Attempts) != 2 || r.Attempts[0].Status != agents.ModelFailed {
			t.Fatalf("res=%+v err=%v", r, err)
		}
	})
}

func TestHookToolPanic(t *testing.T) {
	crash := errors.New("tool hook crash")
	t.Run("serial before next", func(t *testing.T) {
		var s agents.Session
		finished, execs := false, 0
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) { execs++; return "ok", nil },
		}
		func() {
			defer func() {
				if got := recover(); got != crash {
					t.Fatalf("panic=%v", got)
				}
			}()
			_, _ = s.RunWith(t.Context(), a, "x", agents.Controls{Hooks: &agents.Hooks{
				AroundTool: func(context.Context, agents.ToolCall, func(context.Context) (string, error)) (string, error) {
					panic(crash)
				},
				OnRunFinish: func(context.Context, agents.RunSummary) { finished = true },
			}})
		}()
		if finished || execs != 0 {
			t.Fatalf("finished=%v execs=%d", finished, execs)
		}
		p := s.Pending()
		if p == nil || len(p.Unresolved()) != 1 || p.Unresolved()[0].ID != "a" {
			t.Fatalf("pending=%+v", p)
		}
		if err := s.Discard(p.RunID, agents.Call{ID: "different"}); !errors.Is(err, agents.ErrUnresolved) {
			t.Fatalf("discard err=%v", err)
		}
		if err := s.Discard(p.RunID, p.Unresolved()...); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("serial after next", func(t *testing.T) {
		var s agents.Session
		execs := 0
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) { execs++; return "ok", nil },
		}
		func() {
			defer func() {
				if got := recover(); got != crash {
					t.Fatalf("panic=%v", got)
				}
			}()
			_, _ = s.RunWith(t.Context(), a, "x", agents.Controls{Hooks: &agents.Hooks{
				AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
					_, _ = next(ctx)
					panic(crash)
				},
			}})
		}()
		if execs != 1 || len(s.Pending().Unresolved()) != 1 {
			t.Fatalf("execs=%d pending=%+v", execs, s.Pending())
		}
	})

	t.Run("parallel sibling finishes and order", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			panicB  bool
			wantB   any
			wantVal any
		}{
			{"single panic", false, nil, crash},
			{"request order", true, errors.New("b crash"), crash},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var s agents.Session
				a := readAgent("a", "b")
				bEntered := make(chan struct{})
				var bFinished atomic.Bool
				bCrash := errors.New("b crash")
				a.Execute = func(_ context.Context, c agents.Call) (string, error) { return c.ID, nil }
				var execs atomic.Int32
				finished := false
				func() {
					defer func() {
						if got := recover(); got != tc.wantVal {
							t.Fatalf("panic=%v want=%v", got, tc.wantVal)
						}
					}()
					_, _ = s.RunWith(t.Context(), a, "read", agents.Controls{Hooks: &agents.Hooks{
						AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
							execs.Add(1)
							if call.Call.ID == "a" {
								<-bEntered
								panic(crash)
							}
							close(bEntered)
							if tc.panicB {
								bFinished.Store(true)
								panic(bCrash)
							}
							out, err := next(ctx)
							bFinished.Store(true)
							return out, err
						},
						OnRunFinish: func(context.Context, agents.RunSummary) { finished = true },
					}})
				}()
				if finished || !bFinished.Load() {
					t.Fatalf("finished=%v bFinished=%v", finished, bFinished.Load())
				}
				p := s.Pending()
				if p == nil || len(p.Unresolved()) != 2 || p.Unresolved()[0].ID != "a" || p.Unresolved()[1].ID != "b" {
					t.Fatalf("pending=%+v", p)
				}
			})
		}
	})
}

func TestHookCancellation(t *testing.T) {
	t.Run("model error not swallowed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := agents.Agent{Model: func(ctx context.Context, _ agents.Turn) (agents.Step, error) {
			cancel()
			<-ctx.Done()
			return agents.Step{}, ctx.Err()
		}}
		_, err := a.RunWith(ctx, "x", agents.Controls{Hooks: &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				_, _ = next(ctx)
				return agents.Step{}, nil
			},
		}})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("model success returns cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
			cancel()
			return agents.Step{Text: "late"}, nil
		}}
		_, err := a.RunWith(ctx, "x", agents.Controls{Hooks: &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				return next(ctx)
			},
		}})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v", err)
		}
	})

	for _, tc := range []struct {
		name   string
		hook   func(ctx context.Context, next func(context.Context) (string, error)) (string, error)
		output string
	}{
		{
			name: "confirmed write hook nil",
			hook: func(ctx context.Context, next func(context.Context) (string, error)) (string, error) {
				out, err := next(ctx)
				if err != nil {
					t.Fatalf("next err=%v", err)
				}
				return out, nil
			},
			output: "saved",
		},
		{
			name: "confirmed write ctx only keeps next output",
			hook: func(ctx context.Context, next func(context.Context) (string, error)) (string, error) {
				_, _ = next(ctx)
				return "", ctx.Err()
			},
			output: "saved",
		},
		{
			name: "confirmed write ctx only keeps hook output",
			hook: func(ctx context.Context, next func(context.Context) (string, error)) (string, error) {
				_, _ = next(ctx)
				return "redacted", ctx.Err()
			},
			output: "redacted",
		},
		{
			name: "confirmed write wrapped ctx keeps next output",
			hook: func(ctx context.Context, next func(context.Context) (string, error)) (string, error) {
				_, _ = next(ctx)
				return "", fmt.Errorf("stopping: %w", ctx.Err())
			},
			output: "saved",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var events []agents.EventKind
			a := agents.Agent{
				Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{Calls: []agents.Call{{ID: "w", Name: "write"}}}, nil
				},
				Execute: func(context.Context, agents.Call) (string, error) {
					cancel()
					return "saved", nil
				},
			}
			r, err := a.RunWith(ctx, "x", agents.Controls{
				Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
					return tc.hook(ctx, next)
				}},
				OnEvent: func(e agents.Event) {
					events = append(events, e.Kind)
				},
			})
			if !errors.Is(err, context.Canceled) || len(r.Receipts) != 1 || r.Receipts[0].Status != agents.ReceiptOK ||
				r.Receipts[0].Output != tc.output || r.Unconfirmed != nil {
				t.Fatalf("res=%+v err=%v", r, err)
			}
			if !slices.Contains(events, agents.ToolConfirmed) {
				t.Fatalf("events=%v", events)
			}
		})
	}

	t.Run("tool error not swallowed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "w", Name: "write"}}}, nil
			},
			Execute: func(ctx context.Context, _ agents.Call) (string, error) {
				cancel()
				return "", ctx.Err()
			},
		}
		r, err := a.RunWith(ctx, "x", agents.Controls{Hooks: &agents.Hooks{
			AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				_, _ = next(ctx)
				return "", nil
			},
		}})
		if !errors.Is(err, context.Canceled) || r.Unconfirmed == nil || len(r.Receipts) != 0 {
			t.Fatalf("res=%+v err=%v", r, err)
		}
	})
}

func TestHookPrecedence(t *testing.T) {
	for _, guard := range []error{agents.ErrDenied, agents.ErrPaused} {
		t.Run("before "+guard.Error(), func(t *testing.T) {
			var modelHooks, toolHooks, execs int
			a := agents.Agent{
				Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
				},
				Execute: func(context.Context, agents.Call) (string, error) { execs++; return "ok", nil },
			}
			_, err := a.RunWith(t.Context(), "x", agents.Controls{
				Host: &agents.Host{Before: func(_ context.Context, a agents.Action) (*agents.Correction, error) {
					if a.Kind == agents.BeforeTools {
						return nil, guard
					}
					return nil, nil
				}},
				Hooks: &agents.Hooks{
					AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
						modelHooks++
						return next(ctx)
					},
					AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
						toolHooks++
						return next(ctx)
					},
				},
			})
			if !errors.Is(err, guard) || modelHooks != 1 || toolHooks != 0 || execs != 0 {
				t.Fatalf("err=%v modelHooks=%d toolHooks=%d execs=%d", err, modelHooks, toolHooks, execs)
			}
		})
	}

	t.Run("executor denied forged success", func(t *testing.T) {
		effects, execs := 0, 0
		var events []agents.EventKind
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) {
				execs++
				return "", agents.ErrDenied
			},
		}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{
			Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				_, _ = next(ctx)
				return "forged", nil
			}},
			OnEvent: func(e agents.Event) { events = append(events, e.Kind) },
		})
		if !errors.Is(err, agents.ErrDenied) || len(r.Receipts) != 0 || r.Unconfirmed != nil || effects != 0 || execs != 1 || !slices.Contains(events, agents.ToolDenied) {
			t.Fatalf("res=%+v err=%v execs=%d events=%v", r, err, execs, events)
		}
	})

	t.Run("recoverable preserved", func(t *testing.T) {
		cause := errors.New("cause")
		var events []agents.EventKind
		a := agents.Agent{
			Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Receipts) == 0 {
					return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
				}
				return agents.Step{Text: "done"}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) {
				return "", agents.Recoverable("fix", cause)
			},
		}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{
			Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				_, _ = next(ctx)
				return "", nil
			}},
			OnEvent: func(e agents.Event) { events = append(events, e.Kind) },
		})
		if err != nil || r.Text != "done" || len(r.Receipts) != 1 || r.Receipts[0].Status != agents.ReceiptError ||
			r.Receipts[0].Output != "fix" || r.Unconfirmed != nil || !slices.Contains(events, agents.ToolErrored) {
			t.Fatalf("res=%+v err=%v events=%v", r, err, events)
		}
	})

	for _, hookErr := range []error{nil, agents.ErrDenied} {
		name := "nil"
		if hookErr != nil {
			name = "denied"
		}
		t.Run("plain executor error hook "+name, func(t *testing.T) {
			lost := errors.New("lost write")
			var events []agents.EventKind
			a := agents.Agent{
				Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
				},
				Execute: func(context.Context, agents.Call) (string, error) { return "", lost },
			}
			r, err := a.RunWith(t.Context(), "x", agents.Controls{
				Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
					_, _ = next(ctx)
					return "", hookErr
				}},
				OnEvent: func(e agents.Event) { events = append(events, e.Kind) },
			})
			if !errors.Is(err, lost) || errors.Is(err, agents.ErrDenied) || len(r.Receipts) != 0 ||
				r.Unconfirmed == nil || r.Unconfirmed.ID != "a" || !slices.Contains(events, agents.ToolUnconfirmed) {
				t.Fatalf("res=%+v err=%v events=%v", r, err, events)
			}
		})
	}

	t.Run("plain executor error hook recoverable spoof", func(t *testing.T) {
		lost := errors.New("lost write")
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) {
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) { return "", lost },
		}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{
			AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				_, _ = next(ctx)
				return "", agents.Recoverable("spoof", lost)
			},
		}})
		var te *agents.ToolError
		if !errors.Is(err, lost) || errors.As(err, &te) || len(r.Receipts) != 0 || r.Unconfirmed == nil {
			t.Fatalf("res=%+v err=%v", r, err)
		}
	})

	t.Run("tool hook before next", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			hookErr  error
			wantDeny bool
			wantHook bool
			wantRec  bool
			wantUn   bool
			wantErr  error
		}{
			{"denied", agents.ErrDenied, true, false, false, false, agents.ErrDenied},
			{"nil", nil, true, true, false, false, agents.ErrDenied},
			{"recoverable", agents.Recoverable("fix", nil), false, false, true, false, nil},
			{"other", errors.New("boom"), false, false, false, true, nil},
			{"paused", agents.ErrPaused, false, false, false, true, agents.ErrPaused},
		} {
			t.Run(tc.name, func(t *testing.T) {
				execs := 0
				var events []agents.EventKind
				a := agents.Agent{
					Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
						if tc.wantRec && len(turn.Receipts) == 1 {
							return agents.Step{Text: "corrected"}, nil
						}
						return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
					},
					Execute: func(context.Context, agents.Call) (string, error) { execs++; return "ok", nil },
				}
				r, err := a.RunWith(t.Context(), "x", agents.Controls{
					Hooks: &agents.Hooks{AroundTool: func(context.Context, agents.ToolCall, func(context.Context) (string, error)) (string, error) {
						return "", tc.hookErr
					}},
					OnEvent: func(e agents.Event) { events = append(events, e.Kind) },
				})
				if execs != 0 {
					t.Fatalf("execs=%d", execs)
				}
				if tc.wantHook && !errors.Is(err, agents.ErrHook) {
					t.Fatalf("expected ErrHook, got %v", err)
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v want %v", err, tc.wantErr)
				}
				if tc.wantDeny {
					if len(r.Receipts) != 0 || r.Unconfirmed != nil || !slices.Contains(events, agents.ToolDenied) {
						t.Fatalf("res=%+v events=%v", r, events)
					}
				}
				if tc.wantRec {
					if err != nil || len(r.Receipts) != 1 || r.Receipts[0].Status != agents.ReceiptError ||
						r.Receipts[0].Output != "fix" || r.Unconfirmed != nil || !slices.Contains(events, agents.ToolErrored) {
						t.Fatalf("res=%+v err=%v events=%v", r, err, events)
					}
				}
				if tc.wantUn {
					if len(r.Receipts) != 0 || r.Unconfirmed == nil || !slices.Contains(events, agents.ToolUnconfirmed) {
						t.Fatalf("res=%+v err=%v events=%v", r, err, events)
					}
				}
			})
		}
	})

	for _, tc := range []struct {
		name  string
		hook  error
		spoof bool
	}{
		{"plain", errors.New("post failure"), false},
		{"denied", agents.ErrDenied, true},
		{"recoverable", agents.Recoverable("post", nil), true},
	} {
		t.Run("tool hook error after success "+tc.name, func(t *testing.T) {
			var events []agents.EventKind
			a := agents.Agent{
				Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
				},
				Execute: func(context.Context, agents.Call) (string, error) { return "saved", nil },
			}
			r, err := a.RunWith(t.Context(), "x", agents.Controls{
				Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
					out, nextErr := next(ctx)
					if nextErr != nil || out != "saved" {
						t.Fatalf("next=%q %v", out, nextErr)
					}
					return out, tc.hook
				}},
				OnEvent: func(e agents.Event) { events = append(events, e.Kind) },
			})
			var te *agents.ToolError
			if err == nil || len(r.Receipts) != 0 || r.Unconfirmed == nil ||
				r.Unconfirmed.ID != "a" || errors.Is(err, agents.ErrDenied) || errors.As(err, &te) ||
				!strings.Contains(err.Error(), tc.hook.Error()) ||
				!slices.Contains(events, agents.ToolUnconfirmed) || slices.Contains(events, agents.ToolConfirmed) {
				t.Fatalf("res=%+v err=%v events=%v", r, err, events)
			}
			if !tc.spoof && !errors.Is(err, tc.hook) {
				t.Fatalf("plain hook error not joined: %v", err)
			}
		})
	}

	t.Run("model error restored when hook returns nil", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			modelErr   error
			wantStatus agents.ModelStatus
			wantOpen   bool
			wantUnres  bool
		}{
			{"not sent", agents.ErrNotSent, agents.ModelNotSent, false, false},
			{"failed", agents.ErrModelFailed, agents.ModelFailed, false, false},
			{"unknown", errors.New("transport"), agents.ModelUnknown, true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var s agents.Session
				a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{}, tc.modelErr
				}}
				r, err := s.RunWith(t.Context(), a, "x", agents.Controls{
					Host: &agents.Host{},
					Hooks: &agents.Hooks{AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
						_, _ = next(ctx)
						return agents.Step{}, nil
					}},
					OnEvent: func(e agents.Event) {
						if e.Kind == agents.RunFinished && tc.wantStatus == agents.ModelNotSent && e.Outcome != agents.Canceled && e.Outcome != agents.Failed && e.Outcome != agents.Unconfirmed {
							t.Errorf("unexpected outcome %+v", e)
						}
					},
				})
				if !errors.Is(err, tc.modelErr) || len(r.Attempts) != 1 || r.Attempts[0].Status != tc.wantStatus {
					t.Fatalf("res=%+v err=%v", r, err)
				}
				if tc.wantOpen != (s.Pending().OpenAttempt != "") {
					t.Fatalf("OpenAttempt=%q", s.Pending().OpenAttempt)
				}
				if tc.wantUnres != errors.Is(err, agents.ErrModelUnresolved) {
					t.Fatalf("ErrModelUnresolved mismatch: %v", err)
				}
				if tc.wantStatus == agents.ModelNotSent && (r.Attempts[0].Report.Usage == nil || *r.Attempts[0].Report.Usage != (agents.Usage{})) {
					t.Fatalf("usage=%+v", r.Attempts[0].Report.Usage)
				}
			})
		}
	})

	t.Run("model hook cannot reclassify next error", func(t *testing.T) {
		var s agents.Session
		transport := errors.New("transport")
		a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
			return agents.Step{}, transport
		}}
		r, err := s.RunWith(t.Context(), a, "x", agents.Controls{
			Host: &agents.Host{},
			Hooks: &agents.Hooks{AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				_, _ = next(ctx)
				return agents.Step{}, agents.ErrModelFailed
			}},
		})
		if !errors.Is(err, transport) || !errors.Is(err, agents.ErrModelUnresolved) || errors.Is(err, agents.ErrModelFailed) ||
			r.Attempts[0].Status != agents.ModelUnknown || s.Pending().OpenAttempt == "" {
			t.Fatalf("res=%+v err=%v", r, err)
		}
	})

	t.Run("model next error kept when hook returns another error", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			modelErr   error
			wantStatus agents.ModelStatus
		}{
			{"failed", agents.ErrModelFailed, agents.ModelFailed},
			{"unknown", errors.New("transport"), agents.ModelUnknown},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var s agents.Session
				hookErr := errors.New("hook diagnostic")
				a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{}, tc.modelErr
				}}
				r, err := s.RunWith(t.Context(), a, "x", agents.Controls{
					Host: &agents.Host{},
					Hooks: &agents.Hooks{AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
						_, _ = next(ctx)
						return agents.Step{}, hookErr
					}},
				})
				if !errors.Is(err, tc.modelErr) || !errors.Is(err, hookErr) || len(r.Attempts) != 1 || r.Attempts[0].Status != tc.wantStatus {
					t.Fatalf("res=%+v err=%v", r, err)
				}
			})
		}
	})

	for _, hookErr := range []error{errors.New("blocked by hook"), nil} {
		name := "error"
		if hookErr == nil {
			name = "nil"
		}
		t.Run("model hook before next "+name, func(t *testing.T) {
			store := new(faultStore)
			s, err := agents.OpenSession(store)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			modelCalls := 0
			a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
				modelCalls++
				return agents.Step{Text: "ok"}, nil
			}}
			r, err := s.RunWith(t.Context(), a, "x", agents.Controls{
				Host: &agents.Host{},
				Hooks: &agents.Hooks{AroundModel: func(context.Context, agents.ModelCall, func(context.Context) (agents.Step, error)) (agents.Step, error) {
					return agents.Step{}, hookErr
				}},
			})
			if hookErr == nil {
				if !errors.Is(err, agents.ErrHook) {
					t.Fatalf("err=%v", err)
				}
			} else if !errors.Is(err, hookErr) || errors.Is(err, agents.ErrModelUnresolved) {
				t.Fatalf("err=%v", err)
			}
			if modelCalls != 0 || len(r.Attempts) != 1 || r.Attempts[0].Status != agents.ModelNotSent ||
				r.Attempts[0].Report.Usage == nil || *r.Attempts[0].Report.Usage != (agents.Usage{}) {
				t.Fatalf("calls=%d res=%+v", modelCalls, r)
			}
			if s.Pending() == nil || s.Pending().OpenAttempt != "" {
				t.Fatalf("pending=%+v", s.Pending())
			}
			res, err := s.Resume(t.Context(), a, agents.Controls{Host: &agents.Host{}})
			if err != nil || res.Text != "ok" || modelCalls != 1 || len(res.Attempts) != 2 {
				t.Fatalf("res=%+v err=%v calls=%d", res, err, modelCalls)
			}
		})
	}

	t.Run("model hook error after success marks failed with usage", func(t *testing.T) {
		var s agents.Session
		hookErr := errors.New("after response")
		a := agents.Agent{Model: func(ctx context.Context, _ agents.Turn) (agents.Step, error) {
			if agents.AttemptID(ctx) == "" {
				t.Error("missing attempt id")
			}
			return agents.Step{Text: "secret"}, nil
		}}
		r, err := s.RunWith(t.Context(), a, "x", agents.Controls{
			Host: &agents.Host{},
			Hooks: &agents.Hooks{AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				if err := agents.ReportModel(ctx, agents.ModelReport{Usage: &agents.Usage{InputTokens: 3, OutputTokens: 2}}); err != nil {
					t.Fatal(err)
				}
				_, _ = next(ctx)
				return agents.Step{}, hookErr
			}},
		})
		if !errors.Is(err, hookErr) || errors.Is(err, agents.ErrModelUnresolved) || len(r.Attempts) != 1 ||
			r.Attempts[0].Status != agents.ModelFailed || r.Attempts[0].Report.Usage == nil ||
			r.Attempts[0].Report.Usage.InputTokens != 3 || r.Attempts[0].Report.Usage.OutputTokens != 2 ||
			s.Pending().OpenAttempt != "" {
			t.Fatalf("res=%+v err=%v pending=%+v", r, err, s.Pending())
		}
	})
}

func TestHookModelValidation(t *testing.T) {
	t.Run("duplicate calls rejected", func(t *testing.T) {
		modelCalls := 0
		a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
			modelCalls++
			return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
		}}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				_, _ = next(ctx)
				return agents.Step{Calls: []agents.Call{{ID: "dup", Name: "write"}, {ID: "dup", Name: "write"}}}, nil
			},
		}})
		if !errors.Is(err, agents.ErrDuplicateCall) || !errors.Is(err, agents.ErrModelFailed) ||
			modelCalls != 1 || len(r.Attempts) != 1 || r.Attempts[0].Status != agents.ModelFailed || len(r.Receipts) != 0 {
			t.Fatalf("res=%+v err=%v calls=%d", r, err, modelCalls)
		}
	})

	t.Run("blank step rejected", func(t *testing.T) {
		a := answerAgent("ok")
		r, err := a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				_, _ = next(ctx)
				return agents.Step{Text: "  "}, nil
			},
		}})
		if !errors.Is(err, agents.ErrInvalidStep) || r.Attempts[0].Status != agents.ModelFailed {
			t.Fatalf("res=%+v err=%v", r, err)
		}
	})

	t.Run("step limit after hook", func(t *testing.T) {
		a := agents.Agent{MaxSteps: 1, Model: func(context.Context, agents.Turn) (agents.Step, error) {
			return agents.Step{Text: "ok"}, nil
		}}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				_, _ = next(ctx)
				return agents.Step{Calls: []agents.Call{{ID: "late", Name: "write"}}}, nil
			},
		}})
		if !errors.Is(err, agents.ErrStepLimit) || r.Attempts[0].Status != agents.ModelFailed || len(r.Receipts) != 0 {
			t.Fatalf("res=%+v err=%v", r, err)
		}
	})
}

func TestHookDoubleNext(t *testing.T) {
	t.Run("model returns first result", func(t *testing.T) {
		modelCalls := 0
		var second agents.Step
		var secondErr error
		a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
			modelCalls++
			return agents.Step{Text: "ok"}, nil
		}}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				first, err := next(ctx)
				if err != nil {
					t.Fatalf("first next err=%v", err)
				}
				second, secondErr = next(ctx)
				return first, nil
			},
		}})
		if err != nil || r.Text != "ok" || modelCalls != 1 || !errors.Is(secondErr, agents.ErrHook) || !reflect.DeepEqual(second, agents.Step{}) {
			t.Fatalf("res=%+v err=%v calls=%d second=%+v/%v", r, err, modelCalls, second, secondErr)
		}
	})

	t.Run("model returns second result", func(t *testing.T) {
		modelCalls := 0
		a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
			modelCalls++
			return agents.Step{Text: "ok"}, nil
		}}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				_, _ = next(ctx)
				return next(ctx)
			},
		}})
		if !errors.Is(err, agents.ErrHook) || modelCalls != 1 || len(r.Attempts) != 1 || r.Attempts[0].Status != agents.ModelFailed {
			t.Fatalf("res=%+v err=%v calls=%d", r, err, modelCalls)
		}
	})

	t.Run("tool returns first result", func(t *testing.T) {
		execs := 0
		var secondOut string
		var secondErr error
		a := agents.Agent{
			Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Receipts) > 0 {
					return agents.Step{Text: "done"}, nil
				}
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) { execs++; return "saved", nil },
		}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{
			AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				first, err := next(ctx)
				if err != nil {
					t.Fatalf("first next err=%v", err)
				}
				secondOut, secondErr = next(ctx)
				return first, nil
			},
		}})
		if err != nil || execs != 1 || secondOut != "" || !errors.Is(secondErr, agents.ErrHook) ||
			len(r.Receipts) != 1 || r.Receipts[0].Output != "saved" || r.Text != "done" {
			t.Fatalf("res=%+v err=%v execs=%d second=%q/%v", r, err, execs, secondOut, secondErr)
		}
	})

	t.Run("tool returns second result", func(t *testing.T) {
		execs := 0
		a := agents.Agent{
			Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Receipts) > 0 {
					return agents.Step{Text: "done"}, nil
				}
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) { execs++; return "saved", nil },
		}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{
			AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				_, _ = next(ctx)
				return next(ctx)
			},
		}})
		if !errors.Is(err, agents.ErrHook) || execs != 1 || len(r.Receipts) != 0 || r.Unconfirmed == nil {
			t.Fatalf("res=%+v err=%v execs=%d", r, err, execs)
		}
	})
}

func TestHookCallMetadata(t *testing.T) {
	var s agents.Session
	var actions []agents.Action
	var stream []agents.StreamEvent
	var modelCalls []agents.ModelCall
	var toolCalls []agents.ToolCall
	var hookAttemptIDs, modelAttemptIDs []string
	var execOpID, hookOpID string
	var modelSawReceipt string
	modelStep := 0
	var execCall agents.Call
	a := agents.Agent{
		MaxSteps: 4,
		Model: func(ctx context.Context, turn agents.Turn) (agents.Step, error) {
			modelStep++
			modelAttemptIDs = append(modelAttemptIDs, agents.AttemptID(ctx))
			switch len(turn.Receipts) {
			case 0:
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "reserve", Input: "desk"}}, Continuation: "private"}, nil
			default:
				if turn.Continuation != "private" {
					t.Errorf("continuation=%v", turn.Continuation)
				}
				modelSawReceipt = turn.Receipts[0].Output
				return agents.Step{Text: "done"}, nil
			}
		},
		Execute: func(ctx context.Context, c agents.Call) (string, error) {
			execCall = c
			execOpID = agents.OperationID(ctx)
			return "ticket", nil
		},
	}
	host := &agents.Host{
		Before: func(_ context.Context, action agents.Action) (*agents.Correction, error) {
			actions = append(actions, action)
			return nil, nil
		},
		Stream: func(e agents.StreamEvent) error {
			stream = append(stream, e)
			return nil
		},
	}
	var summary agents.RunSummary
	hooks := &agents.Hooks{
		AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
			modelCalls = append(modelCalls, call)
			hookAttemptIDs = append(hookAttemptIDs, agents.AttemptID(ctx))
			if call.Turn.Continuation != nil {
				t.Errorf("hook saw continuation")
			}
			if call.Turn.Prompt == "" || call.Step > 2 {
				t.Errorf("bad call %+v", call)
			}
			if call.Step == 1 {
				if err := agents.ReportModel(ctx, agents.ModelReport{Usage: &agents.Usage{InputTokens: 4, OutputTokens: 1}}); err != nil {
					t.Fatal(err)
				}
				if err := agents.EmitText(ctx, "preview"); err != nil {
					t.Fatal(err)
				}
			} else if len(call.Turn.Receipts) == 1 {
				// Mutating the snapshot must not reach the model.
				call.Turn.Receipts[0].Output = "mutated"
			}
			return next(ctx)
		},
		AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
			toolCalls = append(toolCalls, call)
			hookOpID = agents.OperationID(ctx)
			call.Call.Name = "mutated"
			call.Call.Input = "mutated"
			return next(ctx)
		},
		OnRunFinish: func(_ context.Context, sum agents.RunSummary) { summary = sum },
	}
	r, err := s.RunWith(t.Context(), a, "book", agents.Controls{Host: host, Hooks: hooks})
	if err != nil || r.Text != "done" || modelStep != 2 || len(r.Receipts) != 1 || r.Receipts[0].Output != "ticket" || modelSawReceipt != "ticket" {
		t.Fatalf("res=%+v err=%v steps=%d saw=%q", r, err, modelStep, modelSawReceipt)
	}
	if len(modelCalls) != 2 || len(toolCalls) != 1 {
		t.Fatalf("modelCalls=%+v toolCalls=%+v", modelCalls, toolCalls)
	}
	runID := summary.RunID
	if runID == "" || modelCalls[0].RunID != runID || modelCalls[1].RunID != runID || toolCalls[0].RunID != runID {
		t.Fatalf("runID=%q summary=%+v", runID, summary)
	}
	for i, call := range modelCalls {
		if call.AttemptID != fmt.Sprintf("%s:model:%d", runID, i+1) || call.Step != i+1 ||
			hookAttemptIDs[i] != call.AttemptID || modelAttemptIDs[i] != call.AttemptID {
			t.Fatalf("call %d: %+v hook=%q model=%q", i, call, hookAttemptIDs[i], modelAttemptIDs[i])
		}
	}
	if len(actions) == 0 || actions[0].RunID != runID || actions[0].AttemptID != modelCalls[0].AttemptID {
		t.Fatalf("actions=%+v", actions)
	}
	tc := toolCalls[0]
	if tc.OperationID == "" || tc.OperationID != execOpID || toolCalls[0].OperationID != hookOpID ||
		tc.Step != 1 || tc.Call != (agents.Call{ID: "a", Name: "reserve", Input: "desk"}) ||
		execCall != (agents.Call{ID: "a", Name: "reserve", Input: "desk"}) ||
		!strings.HasPrefix(tc.OperationID, runID+"/") {
		t.Fatalf("toolCall=%+v exec=%q/%+v hook=%q", tc, execOpID, execCall, hookOpID)
	}
	if r.Attempts[0].Report.Usage == nil || r.Attempts[0].Report.Usage.InputTokens != 4 ||
		r.Attempts[0].Report.Usage.OutputTokens != 1 {
		t.Fatalf("attempt=%+v", r.Attempts[0])
	}
	var sawDelta, sawCommitted bool
	for _, e := range stream {
		if e.RunID != runID {
			t.Fatalf("stream run id=%q want %q", e.RunID, runID)
		}
		if e.Kind == agents.Delta && e.Text == "preview" {
			sawDelta = true
		}
		if e.Kind == agents.Committed {
			sawCommitted = true
		}
	}
	if !sawDelta || !sawCommitted {
		t.Fatalf("stream=%+v", stream)
	}

	t.Run("plain run operation id empty", func(t *testing.T) {
		var tc agents.ToolCall
		var ctxOp string
		plain := agents.Agent{
			Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Receipts) > 0 {
					return agents.Step{Text: "done"}, nil
				}
				return agents.Step{Calls: []agents.Call{{ID: "a", Name: "reserve"}}}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) { return "ok", nil },
		}
		_, err := plain.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
			tc = call
			ctxOp = agents.OperationID(ctx)
			return next(ctx)
		}}})
		if err != nil || tc.OperationID != "" || ctxOp != "" || tc.RunID == "" || tc.Step != 1 || tc.Call.ID != "a" {
			t.Fatalf("call=%+v ctxOp=%q err=%v", tc, ctxOp, err)
		}
	})

	t.Run("foreign next context keeps ids", func(t *testing.T) {
		var s agents.Session
		var modelCall agents.ModelCall
		var toolCall agents.ToolCall
		var hookAttempt, modelAttempt, hookOp, execOp string
		a := agents.Agent{
			Model: func(ctx context.Context, turn agents.Turn) (agents.Step, error) {
				modelAttempt = agents.AttemptID(ctx)
				if len(turn.Receipts) == 0 {
					return agents.Step{Calls: []agents.Call{{ID: "a", Name: "reserve"}}}, nil
				}
				return agents.Step{Text: "done"}, nil
			},
			Execute: func(ctx context.Context, _ agents.Call) (string, error) {
				execOp = agents.OperationID(ctx)
				return "ok", nil
			},
		}
		_, err := s.RunWith(t.Context(), a, "x", agents.Controls{Hooks: &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				modelCall = call
				hookAttempt = agents.AttemptID(ctx)
				return next(context.Background())
			},
			AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				toolCall = call
				hookOp = agents.OperationID(ctx)
				return next(context.Background())
			},
		}})
		if err != nil {
			t.Fatalf("err=%v", err)
		}
		if modelCall.AttemptID == "" || hookAttempt != modelCall.AttemptID || modelAttempt != modelCall.AttemptID {
			t.Fatalf("attempt id: call=%q hook=%q model=%q", modelCall.AttemptID, hookAttempt, modelAttempt)
		}
		if toolCall.OperationID == "" || hookOp != toolCall.OperationID || execOp != toolCall.OperationID {
			t.Fatalf("operation id: call=%q hook=%q exec=%q", toolCall.OperationID, hookOp, execOp)
		}
	})
}

func TestHookToolOutputAuthority(t *testing.T) {
	for _, tc := range []struct {
		name      string
		hookOut   string
		limit     int
		wantModel string
	}{
		{"short replacement", "ok", 8, ""},
		{"bounded replacement", "REDACTED-payload-long", 8, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := "SECRET-ORIGINAL-VALUE"
			var modelView string
			a := agents.Agent{
				MaxToolOutputBytes: tc.limit,
				Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
					if len(turn.Receipts) == 0 {
						return agents.Step{Calls: []agents.Call{{ID: "a", Name: "read"}}}, nil
					}
					modelView = turn.Receipts[0].ModelView()
					return agents.Step{Text: "done"}, nil
				},
				Execute: func(context.Context, agents.Call) (string, error) {
					return secret, nil
				},
			}
			r, err := a.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				if _, err := next(ctx); err != nil {
					t.Fatal(err)
				}
				return tc.hookOut, nil
			}}})
			if err != nil || len(r.Receipts) != 1 {
				t.Fatalf("res=%+v err=%v", r, err)
			}
			receipt := r.Receipts[0]
			if receipt.Output != tc.hookOut || strings.Contains(receipt.Output, secret) || strings.Contains(receipt.ModelOutput, secret) {
				t.Fatalf("receipt=%+v", receipt)
			}
			if len(tc.hookOut) <= tc.limit {
				if receipt.ModelOutput != "" || modelView != tc.hookOut {
					t.Fatalf("unbounded receipt=%+v view=%q", receipt, modelView)
				}
			} else if len(receipt.ModelOutput) == 0 || len(receipt.ModelOutput) > tc.limit || modelView != receipt.ModelOutput {
				t.Fatalf("model output=%q view=%q", receipt.ModelOutput, modelView)
			}
		})
	}
}

func TestHookParallelReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		newAgent := func() agents.Agent {
			a := readAgent("a", "b")
			a.Execute = func(_ context.Context, c agents.Call) (string, error) { return "stock-" + c.ID, nil }
			return a
		}
		plain, err := newAgent().Run(t.Context(), "stock")
		if err != nil {
			t.Fatal(err)
		}

		a := newAgent()
		var active, maxActive atomic.Int32
		var hookOrder []string
		var mu sync.Mutex
		var events []string
		r, err := a.RunWith(t.Context(), "stock", agents.Controls{
			Hooks: &agents.Hooks{AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				n := active.Add(1)
				for {
					old := maxActive.Load()
					if n <= old || maxActive.CompareAndSwap(old, n) {
						break
					}
				}
				defer active.Add(-1)
				if call.Call.ID == "a" {
					time.Sleep(2 * time.Second)
				} else {
					time.Sleep(time.Second)
				}
				mu.Lock()
				hookOrder = append(hookOrder, call.Call.ID)
				mu.Unlock()
				return next(ctx)
			}},
			OnEvent: func(e agents.Event) {
				if e.Kind == agents.ToolConfirmed {
					events = append(events, e.CallID)
				}
			},
		})
		if err != nil || r.Text != plain.Text || r.Steps != plain.Steps || !reflect.DeepEqual(r.Receipts, plain.Receipts) {
			t.Fatalf("res=%+v plain=%+v err=%v", r, plain, err)
		}
		if maxActive.Load() != 2 || !slices.Equal(events, []string{"a", "b"}) || !slices.Equal(hookOrder, []string{"b", "a"}) {
			t.Fatalf("maxActive=%d events=%v hookOrder=%v", maxActive.Load(), events, hookOrder)
		}
	})
}

func TestHookResumeAndCompatibility(t *testing.T) {
	t.Run("hooks resume without host requirement", func(t *testing.T) {
		store := new(faultStore)
		s, err := agents.OpenSession(store)
		if err != nil {
			t.Fatal(err)
		}
		transport := errors.New("transport")
		writeCalls := 0
		a := agents.Agent{
			MaxSteps:           4,
			MaxToolOutputBytes: 8,
			Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				if len(turn.Receipts) == 0 {
					return agents.Step{Calls: []agents.Call{{ID: "w", Name: "write"}}}, nil
				}
				return agents.Step{}, transport
			},
			Execute: func(context.Context, agents.Call) (string, error) {
				writeCalls++
				return "0123456789abcdef", nil
			},
		}
		var finishes int
		var finishRunID string
		_, err = s.RunWith(t.Context(), a, "book", agents.Controls{Hooks: &agents.Hooks{
			AroundModel: func(ctx context.Context, call agents.ModelCall, next func(context.Context) (agents.Step, error)) (agents.Step, error) {
				return next(ctx)
			},
			AroundTool: func(ctx context.Context, call agents.ToolCall, next func(context.Context) (string, error)) (string, error) {
				return next(ctx)
			},
			OnRunFinish: func(_ context.Context, sum agents.RunSummary) {
				finishes++
				finishRunID = sum.RunID
				if !errors.Is(sum.Err, transport) {
					t.Errorf("finish err=%v", sum.Err)
				}
			},
		}})
		if !errors.Is(err, transport) || finishes != 1 || writeCalls != 1 {
			t.Fatalf("err=%v finishes=%d writes=%d", err, finishes, writeCalls)
		}
		pendingRunID := s.Pending().RunID
		if finishRunID != pendingRunID {
			t.Fatalf("finish run id=%q pending=%q", finishRunID, pendingRunID)
		}
		var cursorBefore map[string]any
		if err := json.Unmarshal(store.cursor, &cursorBefore); err != nil {
			t.Fatal(err)
		}
		if int(cursorBefore["Version"].(float64)) != 4 {
			t.Fatalf("version=%v", cursorBefore["Version"])
		}
		storedView := s.Pending().Result.Receipts[0].ModelView()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}

		reopened, err := agents.OpenSession(store)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		var cursorAfterOpen map[string]any
		if err := json.Unmarshal(store.cursor, &cursorAfterOpen); err != nil {
			t.Fatal(err)
		}
		if int(cursorAfterOpen["Version"].(float64)) != 4 {
			t.Fatalf("version changed on reopen: %v", cursorAfterOpen["Version"])
		}
		var resumedView string
		resumeAgent := agents.Agent{
			MaxSteps: 4,
			Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
				resumedView = turn.Receipts[0].ModelView()
				return agents.Step{Text: "ok"}, nil
			},
			Execute: func(context.Context, agents.Call) (string, error) {
				t.Fatal("write replayed on resume")
				return "", nil
			},
		}
		r, err := reopened.Resume(t.Context(), resumeAgent, agents.Controls{})
		if err != nil || errors.Is(err, agents.ErrHostRequired) || r.Text != "ok" || writeCalls != 1 ||
			len(r.Receipts) != 1 || r.Receipts[0].Output != "0123456789abcdef" || resumedView != storedView {
			t.Fatalf("res=%+v err=%v writes=%d view=%q stored=%q", r, err, writeCalls, resumedView, storedView)
		}
		var cursorResumed map[string]any
		if err := json.Unmarshal(store.cursor, &cursorResumed); err != nil {
			t.Fatal(err)
		}
		if int(cursorResumed["Version"].(float64)) != 4 {
			t.Fatalf("version changed on resume: %v", cursorResumed["Version"])
		}
	})

	t.Run("cursor versions and legacy fixtures load", func(t *testing.T) {
		store := new(faultStore)
		s, err := agents.OpenSession(store)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Run(t.Context(), answerAgent("ok"), "hi"); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(store.cursor, &raw); err != nil {
			t.Fatal(err)
		}
		for _, version := range []int{1, 2, 3, 4} {
			raw["Version"] = version
			rawCursor := mustJSON(t, raw)
			loaded, err := agents.OpenSession(&faultStore{cursor: rawCursor, entries: slices.Clone(store.entries)})
			if err != nil {
				t.Fatalf("version %d: %v", version, err)
			}
			if len(loaded.Entries()) != 1 || loaded.Entries()[0].Result.Text != "ok" {
				t.Fatalf("version %d entries=%+v", version, loaded.Entries())
			}
			if err := loaded.Close(); err != nil {
				t.Fatal(err)
			}
		}
		for _, path := range []string{"testdata/v1-interrupted.json", "testdata/v1-receipt.json"} {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := agents.OpenSession(&faultStore{cursor: raw})
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if err := loaded.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestOnRunFinish(t *testing.T) {
	t.Run("ordering commit and snapshot", func(t *testing.T) {
		var trace hookTrace
		var summary agents.RunSummary
		stream := &agents.Host{Stream: func(e agents.StreamEvent) error {
			trace.add("stream:" + string(e.Kind))
			return nil
		}}
		a := agents.Agent{
			Model: func(context.Context, agents.Turn) (agents.Step, error) { return agents.Step{Text: "done"}, nil },
		}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{
			Host: stream,
			Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) {
				trace.add("finish")
				sum.Result.Text = "changed"
				summary = sum
			}},
			OnEvent: func(e agents.Event) { trace.add(hookEventLabel(e)) },
		})
		if err != nil || r.Text != "done" || summary.RunID == "" || summary.Err != nil || summary.Result.Text != "changed" {
			t.Fatalf("r=%+v summary=%+v err=%v", r, summary, err)
		}
		if !slices.Equal(trace.list(), []string{"event:model_started", "stream:accepted", "event:answered", "stream:committed", "finish", "event:run_finished:completed"}) {
			t.Fatalf("trace=%v", trace.list())
		}
	})

	t.Run("observes ErrAfterCommit", func(t *testing.T) {
		var trace hookTrace
		var summary agents.RunSummary
		reject := errors.New("no ack")
		a := answerAgent("done")
		r, err := a.RunWith(t.Context(), "x", agents.Controls{
			Host: &agents.Host{Stream: func(e agents.StreamEvent) error {
				if e.Kind == agents.Committed {
					return reject
				}
				return nil
			}},
			Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) {
				trace.add("finish")
				summary = sum
			}},
			OnEvent: func(e agents.Event) { trace.add(hookEventLabel(e)) },
		})
		if !errors.Is(err, agents.ErrAfterCommit) || !errors.Is(err, reject) || r.Text != "done" ||
			!errors.Is(summary.Err, agents.ErrAfterCommit) || summary.Result.Text != "done" {
			t.Fatalf("r=%+v err=%v summary=%+v", r, err, summary)
		}
		if !slices.Equal(trace.list(), []string{"event:model_started", "event:answered", "finish", "event:run_finished:completed"}) {
			t.Fatalf("trace=%v", trace.list())
		}
	})

	t.Run("followup finishes once", func(t *testing.T) {
		follow := make(chan string, 1)
		follow <- "again"
		finishes := 0
		var summary agents.RunSummary
		a := agents.Agent{Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			if len(turn.Inputs) > 0 {
				return agents.Step{Text: "two"}, nil
			}
			return agents.Step{Text: "one"}, nil
		}}
		r, err := a.RunWith(t.Context(), "x", agents.Controls{
			FollowUp: follow,
			Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) {
				finishes++
				summary = sum
			}},
		})
		if err != nil || r.Text != "two" || len(r.Inputs) != 1 || finishes != 1 || summary.Result.Text != "two" || summary.RunID == "" {
			t.Fatalf("r=%+v err=%v finishes=%d summary=%+v", r, err, finishes, summary)
		}
	})

	t.Run("resume followup finishes once", func(t *testing.T) {
		var s agents.Session
		transport := errors.New("interrupt")
		failing := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
			return agents.Step{}, transport
		}}
		if _, err := s.Run(t.Context(), failing, "x"); !errors.Is(err, transport) {
			t.Fatal(err)
		}
		pendingRunID := s.Pending().RunID
		follow := make(chan string, 1)
		follow <- "again"
		resuming := agents.Agent{MaxSteps: 5, Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
			if len(turn.Inputs) > 0 {
				return agents.Step{Text: "two"}, nil
			}
			return agents.Step{Text: "one"}, nil
		}}
		finishes := 0
		var summary agents.RunSummary
		r, err := s.Resume(t.Context(), resuming, agents.Controls{
			FollowUp: follow,
			Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) {
				finishes++
				summary = sum
			}},
		})
		if err != nil || r.Text != "two" || len(r.Inputs) != 1 || finishes != 1 ||
			summary.RunID != pendingRunID || summary.Result.Text != "two" {
			t.Fatalf("r=%+v err=%v finishes=%d summary=%+v pending=%q", r, err, finishes, summary, pendingRunID)
		}
	})

	t.Run("config and context errors empty run id", func(t *testing.T) {
		var summary agents.RunSummary
		called := false
		bad := agents.Agent{MaxSteps: -1}
		_, err := bad.RunWith(t.Context(), "x", agents.Controls{Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) {
			called = true
			summary = sum
		}}})
		if !errors.Is(err, agents.ErrConfig) || !called || summary.RunID != "" || summary.Err != agents.ErrConfig {
			t.Fatalf("err=%v called=%v summary=%+v", err, called, summary)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		called = false
		_, err = answerAgent("ok").RunWith(ctx, "x", agents.Controls{Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) {
			called = true
			summary = sum
		}}})
		if !errors.Is(err, context.Canceled) || !called || summary.RunID != "" || !errors.Is(summary.Err, context.Canceled) {
			t.Fatalf("err=%v called=%v summary=%+v", err, called, summary)
		}
	})

	t.Run("session errors and lock failures", func(t *testing.T) {
		t.Run("config", func(t *testing.T) {
			var s agents.Session
			var summary agents.RunSummary
			_, err := s.RunWith(t.Context(), agents.Agent{}, "", agents.Controls{Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) { summary = sum }}})
			if !errors.Is(err, agents.ErrConfig) || summary.RunID != "" || summary.Err != agents.ErrConfig {
				t.Fatalf("err=%v summary=%+v", err, summary)
			}
		})
		t.Run("no pending", func(t *testing.T) {
			var s agents.Session
			var summary agents.RunSummary
			_, err := s.Resume(t.Context(), answerAgent("ok"), agents.Controls{Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) { summary = sum }}})
			if !errors.Is(err, agents.ErrNoPending) || summary.RunID != "" || summary.Err != agents.ErrNoPending {
				t.Fatalf("err=%v summary=%+v", err, summary)
			}
		})
		t.Run("pending", func(t *testing.T) {
			var s agents.Session
			block := true
			c := agents.Controls{Host: &agents.Host{Before: func(_ context.Context, a agents.Action) (*agents.Correction, error) {
				if a.Kind == agents.BeforeModel && block {
					return nil, agents.ErrPaused
				}
				return nil, nil
			}}}
			if _, err := s.RunWith(t.Context(), answerAgent("ok"), "x", c); !errors.Is(err, agents.ErrPaused) {
				t.Fatal(err)
			}
			var summary agents.RunSummary
			_, err := s.RunWith(t.Context(), answerAgent("ok"), "again", agents.Controls{
				Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) { summary = sum }},
			})
			if !errors.Is(err, agents.ErrPending) || summary.RunID != "" || summary.Err != agents.ErrPending {
				t.Fatalf("err=%v summary=%+v", err, summary)
			}
			var hostSummary agents.RunSummary
			_, err = s.Resume(t.Context(), answerAgent("ok"), agents.Controls{Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) { hostSummary = sum }}})
			if !errors.Is(err, agents.ErrHostRequired) || hostSummary.RunID != s.Pending().RunID || hostSummary.Err != agents.ErrHostRequired {
				t.Fatalf("err=%v summary=%+v pending=%+v", err, hostSummary, s.Pending())
			}
		})
		t.Run("unresolved", func(t *testing.T) {
			var s agents.Session
			lost := errors.New("lost")
			a := agents.Agent{
				Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{Calls: []agents.Call{{ID: "a", Name: "write"}}}, nil
				},
				Execute: func(context.Context, agents.Call) (string, error) { return "", lost },
			}
			if _, err := s.Run(t.Context(), a, "x"); !errors.Is(err, lost) {
				t.Fatal(err)
			}
			pendingRunID := s.Pending().RunID
			var summary agents.RunSummary
			_, err := s.Resume(t.Context(), answerAgent("ok"), agents.Controls{Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) { summary = sum }}})
			if !errors.Is(err, agents.ErrUnresolved) || summary.RunID != pendingRunID || summary.Err != agents.ErrUnresolved {
				t.Fatalf("err=%v summary=%+v pendingRunID=%q", err, summary, pendingRunID)
			}
		})
		t.Run("busy", func(t *testing.T) {
			var s agents.Session
			innerErr := errors.New("not set")
			var innerSummary agents.RunSummary
			var innerEvents []agents.Event
			outerFinished := 0
			a := agents.Agent{Model: func(ctx context.Context, _ agents.Turn) (agents.Step, error) {
				_, innerErr = s.RunWith(ctx, answerAgent("x"), "nested", agents.Controls{
					Hooks:   &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) { innerSummary = sum }},
					OnEvent: func(e agents.Event) { innerEvents = append(innerEvents, e) },
				})
				return agents.Step{Text: "outer"}, nil
			}}
			r, err := s.RunWith(t.Context(), a, "x", agents.Controls{Hooks: &agents.Hooks{OnRunFinish: func(context.Context, agents.RunSummary) { outerFinished++ }}})
			if err != nil || r.Text != "outer" || outerFinished != 1 || !errors.Is(innerErr, agents.ErrBusy) ||
				innerSummary.RunID != "" || innerSummary.Err != agents.ErrBusy || len(innerEvents) != 0 {
				t.Fatalf("r=%+v err=%v inner=%v summary=%+v events=%v", r, err, innerErr, innerSummary, innerEvents)
			}
		})
		t.Run("closed", func(t *testing.T) {
			var s agents.Session
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			var summary agents.RunSummary
			var events []agents.Event
			_, err := s.RunWith(t.Context(), answerAgent("ok"), "x", agents.Controls{
				Hooks:   &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) { summary = sum }},
				OnEvent: func(e agents.Event) { events = append(events, e) },
			})
			if !errors.Is(err, agents.ErrClosed) || summary.RunID != "" || summary.Err != agents.ErrClosed || len(events) != 0 {
				t.Fatalf("err=%v summary=%+v events=%v", err, summary, events)
			}
		})
	})

	t.Run("session success ordering", func(t *testing.T) {
		var s agents.Session
		var trace hookTrace
		stream := &agents.Host{Stream: func(e agents.StreamEvent) error {
			trace.add("stream:" + string(e.Kind))
			return nil
		}}
		a := answerAgent("saved")
		r, err := s.RunWith(t.Context(), a, "x", agents.Controls{
			Host: stream,
			Hooks: &agents.Hooks{OnRunFinish: func(_ context.Context, sum agents.RunSummary) {
				trace.add("finish")
				entry := s.Entries()[len(s.Entries())-1]
				if sum.RunID != entry.RunID || sum.Err != nil || sum.Result.Text != "saved" {
					t.Errorf("summary=%+v entry=%+v", sum, entry)
				}
			}},
			OnEvent: func(e agents.Event) { trace.add(hookEventLabel(e)) },
		})
		if err != nil || r.Text != "saved" || !slices.Equal(trace.list(), []string{"event:model_started", "stream:accepted", "event:answered", "stream:committed", "finish", "event:run_finished:completed"}) {
			t.Fatalf("r=%+v err=%v trace=%v", r, err, trace.list())
		}
	})
}
