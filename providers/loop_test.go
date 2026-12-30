package providers_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

// A short preamble can accompany a tool call. Neither it nor a completed
// tool result is the final answer. Each decision must see prior pairs in order.
func TestTwoToolDecisions(t *testing.T) {
	for _, protocol := range protocols {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", protocol, stream), func(t *testing.T) {
				preamble := "Checking stock"
				callFrame, final := strings.Replace(request, `"role":"assistant"`, `"role":"assistant","content":"Checking stock"`, 1), answer
				switch protocol {
				case providers.Responses:
					callFrame = strings.Replace(responseCall, responseTool, `{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Checking stock"}]},`+responseTool, 1)
					final = responseText
				case providers.Messages:
					callFrame = strings.Replace(messageCall, block, `{"type":"text","text":"Checking stock"},`+block, 1)
					final = messageText
				}

				if stream {
					switch protocol {
					case providers.ChatCompletions:
						callFrame = strings.Replace(streamCall, `"role":"assistant"`, `"role":"assistant","content":"Checking stock"`, 1)
						final = streamAnswer
					case providers.Responses:
						callFrame = events(`{"type":"response.output_text.delta","delta":"Checking stock"}`, `{"type":"response.completed","response":`+callFrame+`}`)
						final = responseStream(false)
					case providers.Messages:
						callFrame = messageStream(true)
						preamble = "opaque-value"
						final = messageStream(false)
					}
				}
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						return
					}
					n := requests.Add(1)
					prior := int(n) - 1
					history := string(body)
					if strings.Count(history, preamble) != prior {
						t.Error("assistant history missing or duplicated")
					}
					last := -1
					for i := 1; i <= prior; i++ {
						id := fmt.Sprintf("call-%d", i)
						value := fmt.Sprintf("receipt-%d", i)
						pos := strings.Index(history, value)
						if pos <= last || strings.Count(history, id) != 2 || strings.Count(history, value) != 1 {
							t.Errorf("request %d: missing, duplicated or out-of-order pair for %s", n, id)
							return
						}
						last = pos
					}
					w.Header().Set("Content-Type", "application/json")
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
					}
					switch n {
					case 1:
						io.WriteString(w, callFrame)
					case 2:
						io.WriteString(w, strings.NewReplacer("call-1", "call-2", "paper", "ink", "rs_1", "rs_2", "fc_123", "fc_456", "msg_1", "msg_2").Replace(callFrame))
					case 3:
						io.WriteString(w, final)
					default:
						t.Error("unnecessary model request")
					}
				}))
				defer server.Close()
				cfg := config(server.URL)
				cfg.Protocol = protocol
				if stream {
					cfg.OnText = func(string) error { return nil }
				}
				m, err := providers.New(cfg, "")
				if err != nil {
					t.Fatal(err)
				}
				calls := 0
				a := agents.Agent{Model: m, MaxSteps: 3, Execute: func(_ context.Context, c agents.Call) (string, error) {
					calls++
					if calls > 2 || c.ID != fmt.Sprintf("call-%d", calls) || !strings.Contains(c.Input, []string{"paper", "ink"}[calls-1]) {
						t.Fatalf("unexpected call %+v", c)
					}
					return fmt.Sprintf("receipt-%d", calls), nil
				}}
				got, err := a.Run(t.Context(), "Check both items.")
				if err != nil || got.Text != "24" || len(got.Receipts) != 2 || calls != 2 || requests.Load() != 3 {
					t.Fatalf("Run = %+v, error %v; %d calls, %d requests", got, err, calls, requests.Load())
				}
			})
		}
	}
}
