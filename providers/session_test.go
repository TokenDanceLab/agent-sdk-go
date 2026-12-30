package providers_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func TestCatalog(t *testing.T) {
	tool := func(name string) providers.Function {
		return providers.Func(name, "", func(context.Context, struct{}) (string, error) { return name, nil })
	}
	var c providers.Catalog
	base, err := c.With([]providers.Function{tool("read")}, []providers.Function{tool("write")})
	if err != nil {
		t.Fatal(err)
	}
	if bad, err := base.With([]providers.Function{tool("search"), tool("read")}); !errors.Is(err, providers.ErrConfig) || !slices.Equal(bad.Names(), []string{"read", "write"}) {
		t.Fatal(bad.Names(), err)
	}
	next, err := base.With([]providers.Function{tool("search")})
	if err != nil || len(base.Names()) != 2 || len(next.Names()) != 3 {
		t.Fatal(err)
	}
	for _, names := range [][]string{{"read", "read"}, {"write", "unknown"}} {
		if selected, err := next.Select(names...); selected != nil || !errors.Is(err, providers.ErrConfig) {
			t.Fatal("partial selection")
		}
	}
	if none, err := next.Select(); err != nil || len(none) > 0 {
		t.Fatal("unexpected default")
	}
	selected, err := next.Select("search", "read")
	if err != nil {
		t.Fatal(err)
	}
	defs, execute, err := providers.Bind(selected...)
	if err != nil || len(defs) != 2 || defs[0].Name != "search" || defs[1].Name != "read" {
		t.Fatal(defs, err)
	}
	selected[0] = tool("write")
	if got, err := execute(t.Context(), agents.Call{Name: "search", Input: "{}"}); err != nil || got != "search" {
		t.Fatal(got, err)
	}
	if _, err := execute(t.Context(), agents.Call{Name: "write", Input: "{}"}); !errors.Is(err, agents.ErrDenied) {
		t.Fatal(err)
	}
}

func TestSessionProtocolRecovery(t *testing.T) {
	for _, protocol := range protocols {
		t.Run(string(protocol), func(t *testing.T) {
			var s agents.Session
			for _, text := range []string{"old", "keep", "sibling"} {
				a := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{Text: text + "-answer"}, nil
				}}
				if _, err := s.Run(t.Context(), a, text+"-question"); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Checkout(2); err != nil {
				t.Fatal(err)
			}
			if err := s.Compact(t.Context(), 1, func(context.Context, agents.Conversation) (string, error) { return "memory-summary", nil }); err != nil {
				t.Fatal(err)
			}
			stop := errors.New("interrupt after receipts")
			first := agents.Agent{Model: func(_ context.Context, input agents.Turn) (agents.Step, error) {
				if len(input.Receipts) != 0 {
					return agents.Step{}, stop
				}
				return agents.Step{Calls: []agents.Call{
					{ID: "lost1", Name: "stock", Input: "blue-paper"},
					{ID: "lost2", Name: "stock", Input: "black-ink"},
				}}, nil
			}, Execute: func(_ context.Context, c agents.Call) (string, error) {
				if c.ID == "lost1" {
					return "qty-24", nil
				}
				return "qty-6", nil
			}}
			if _, err := s.Run(t.Context(), first, "check inventory"); !errors.Is(err, stop) {
				t.Fatal(err)
			}
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				body := string(b)
				for _, x := range []string{"memory-summary", "keep-question", "keep-answer", "check inventory", "blue-paper", "qty-24", "black-ink", "qty-6"} {
					if strings.Count(body, x) != 1 {
						t.Errorf("expected exactly one %s in %s", x, body)
					}
				}
				if strings.Contains(body, "sibling") || strings.Contains(body, "old-question") {
					t.Error("wrong branch or cutoff")
				}
				var obj map[string]any
				if err := json.Unmarshal(b, &obj); err != nil {
					t.Error(err)
				}
				key := "messages"
				if protocol == providers.Responses {
					key = "input"
				}
				messages := obj[key].([]any)
				if messages[2].(map[string]any)["role"] != "assistant" {
					t.Error("prior answer lost its role")
				}
				var start, end string
				switch protocol {
				case providers.Responses:
					start, end = responseCall, responseText
				case providers.ChatCompletions:
					start, end = request, answer
				case providers.Messages:
					start, end = messageCall, messageText
				}
				w.Header().Set("Content-Type", "application/json")
				if n.Add(1) == 1 {
					io.WriteString(w, start)
				} else {
					io.WriteString(w, end)
				}
			}))
			defer srv.Close()
			cfg := config(srv.URL)
			cfg.Protocol = protocol
			cfg.Instructions = ""
			model, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			first.Model = model
			first.Execute = func(context.Context, agents.Call) (string, error) { return "fresh-count", nil }
			r, err := s.Resume(t.Context(), first, agents.Controls{})
			if err != nil || r.Text != "24" || len(r.Receipts) != 3 || n.Load() != 2 {
				t.Fatal(r, err)
			}
		})
	}
}
