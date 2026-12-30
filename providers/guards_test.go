package providers_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

var protocols = []providers.Protocol{providers.ChatCompletions, providers.Responses, providers.Messages}

func TestNoImplicitCredentialsOrRetries(t *testing.T) {
	for _, k := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_ORG_ID", "OPENAI_PROJECT_ID"} {
		t.Setenv(k, "ambient")
	}
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Test: ambient")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Test: ambient")
	for _, p := range protocols {
		t.Run(string(p), func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n.Add(1)
				for _, key := range []string{"Authorization", "X-Api-Key", "OpenAI-Organization", "OpenAI-Project", "X-Test"} {
					if r.Header.Get(key) != "" {
						t.Errorf("unexpected %s", key)
					}
				}
				http.Error(w, "private upstream details", 429)
			}))
			defer srv.Close()
			cfg := config(srv.URL)
			cfg.Protocol = p
			m, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = m(t.Context(), agents.Turn{Prompt: "paper"})
			if !errors.Is(err, providers.StatusError(429)) || strings.Contains(err.Error(), "private") || n.Load() != 1 {
				t.Fatalf("requests=%d, error=%v", n.Load(), err)
			}
		})
	}
}

func TestCancelBufferedText(t *testing.T) {
	for _, p := range protocols {
		t.Run(string(p), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				switch p {
				case providers.ChatCompletions:
					io.WriteString(w, streamAnswer)
				case providers.Responses:
					io.WriteString(w, responseStream(false))
				case providers.Messages:
					io.WriteString(w, messageStream(false))
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := config(srv.URL)
			cfg.Protocol = p
			count := 0
			cfg.OnText = func(text string) error { count++; cancel(); return nil }
			m, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			result, err := (agents.Agent{Model: m}).Run(ctx, "count")
			if !errors.Is(err, context.Canceled) || count != 1 || result.Text != "" {
				t.Fatalf("chunks=%d err=%v", count, err)
			}
		})
	}
}

func TestConcurrentRunsKeepSeparateContinuations(t *testing.T) {
	for _, p := range protocols {
		t.Run(string(p), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				body := string(b)
				id := "alpha"
				if strings.Contains(body, "bravo") {
					id = "bravo"
				}
				first, next := request, answer
				switch p {
				case providers.Responses:
					first, next = responseCall, responseText
				case providers.Messages:
					first, next = messageCall, messageText
				}
				if !strings.Contains(body, "confirmed-") {
					io.WriteString(w, strings.NewReplacer("call-1", id, "opaque-value", "state-"+id).Replace(first))
					return
				}
				if !strings.Contains(body, "confirmed-"+id) || (p != providers.ChatCompletions && !strings.Contains(body, "state-"+id)) ||
					(strings.Contains(body, "alpha") && strings.Contains(body, "bravo")) {
					t.Error("cross-run continuation")
				}
				io.WriteString(w, next)
			}))
			defer srv.Close()
			cfg := config(srv.URL)
			cfg.Protocol = p
			m, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			for _, id := range []string{"alpha", "bravo"} {
				wg.Go(func() {
					a := agents.Agent{Model: m, Execute: func(ctx context.Context, c agents.Call) (string, error) {
						if c.ID != id {
							return "", fmt.Errorf("unexpected ID %q", c.ID)
						}
						return "confirmed-" + id, nil
					}}
					result, err := a.Run(t.Context(), id)
					if err != nil || result.Text != "24" || len(result.Receipts) != 1 {
						t.Errorf("id=%s result=%+v error=%v", id, result, err)
					}
				})
			}
			wg.Wait()
		})
	}
}
