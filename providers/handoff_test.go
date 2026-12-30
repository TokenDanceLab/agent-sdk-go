package providers_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
	"github.com/TokenDanceLab/agent-sdk-go/sessionfile"
)

func TestHandoffWireView(t *testing.T) {
	for _, protocol := range protocols {
		t.Run(string(protocol), func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil || strings.Contains(string(b), "sender-") || strings.Count(string(b), "visible-task") != 1 || strings.Contains(string(b), "interrupted turn") {
					t.Error("unexpected recipient context", string(b), err)
				}
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch protocol {
				case providers.Responses:
					io.WriteString(w, responseText)
				case providers.Messages:
					io.WriteString(w, messageText)
				default:
					io.WriteString(w, answer)
				}
			}))
			defer srv.Close()
			cfg := config(srv.URL)
			cfg.Protocol = protocol
			m, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, restart := range []bool{false, true} {
				path := filepath.Join(t.TempDir(), "session.db")
				s, err := sessionfile.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				prior := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{Text: "sender-history"}, nil
				}}
				if _, err = s.Run(t.Context(), prior, "sender-initial"); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				source := agents.Agent{Model: func(context.Context, agents.Turn) (agents.Step, error) {
					return agents.Step{Continuation: "sender-native", Calls: []agents.Call{{ID: "sender-id", Name: "handoff", Input: "sender-args"}}}, nil
				}, Execute: func(context.Context, agents.Call) (string, error) {
					if restart {
						cancel()
					}
					return "sender-receipt", nil
				}}
				steer := make(chan string, 1)
				steer <- "sender-correction"
				h := &agents.Host{
					Project: func(context.Context, agents.Turn) ([]agents.Message, error) {
						return []agents.Message{{Role: "user", Content: []agents.Block{{Kind: agents.TextBlock, Text: "sender-projection"}}}}, nil
					},
					Handoffs: &agents.HandoffPolicy{Tool: "handoff",
						Plan: func(context.Context, agents.Call) (agents.Handoff, error) {
							return agents.Handoff{Target: "stock", Prompt: "visible-task"}, nil
						},
						Resolve: func(context.Context, string) (agents.Agent, error) { return agents.Agent{Model: m}, nil },
					}}
				c := agents.Controls{Host: h, Steer: steer}
				result, err := s.RunWith(ctx, source, "sender-question", c)
				cancel()
				if restart {
					if !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
					if err = s.Close(); err != nil {
						t.Fatal(err)
					}
					s, err = sessionfile.Open(path)
					if err != nil {
						t.Fatal(err)
					}
					result, err = s.Resume(t.Context(), source, c)
				}
				if err != nil || result.Text != "24" || len(result.Receipts) != 1 || len(result.Inputs) != 1 {
					t.Fatal(result, err)
				}
				if err = s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if requests.Load() != 2 {
				t.Fatal(requests.Load())
			}
		})
	}
}
