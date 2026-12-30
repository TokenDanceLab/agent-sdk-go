package providers_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

// All protocol fixtures describe the same two independent requests. The
// second is deliberately distinct so that swapped outputs can be detected.
func multiFrames(p providers.Protocol, stream bool) (string, string) {
	second := strings.NewReplacer("call-1", "call-2", "paper", "ink", "fc_123", "fc_456")
	switch p {
	case providers.ChatCompletions:
		if stream {
			next := second.Replace(strings.ReplaceAll(streamCall, `"index":0`, `"index":1`))
			parts := strings.Split(streamCall, `data: {"choices":[{"delta":{},`)
			return parts[0] + next, streamAnswer
		}
		return strings.Replace(request, call, call+","+second.Replace(call), 1), answer
	case providers.Responses:
		both := strings.Replace(responseCall, responseTool, responseTool+","+second.Replace(responseTool), 1)
		if stream {
			return events(`{"type":"response.completed","response":` + both + `}`), responseStream(false)
		}
		return both, responseText
	case providers.Messages:
		if stream {
			first := messageStream(true)
			start := strings.Index(first, `event: content_block_start
data: {"type":"content_block_start","index":1`)
			end := strings.Index(first, "event: message_delta")
			another := second.Replace(strings.ReplaceAll(first[start:end], `"index":1`, `"index":2`))
			return first[:end] + another + first[end:], messageStream(false)
		}
		return strings.Replace(messageCall, block, block+","+second.Replace(block), 1), messageText
	}
	panic("unrecognized test protocol")
}

func TestBatchAndQueuedInput(t *testing.T) {
	for _, protocol := range protocols {
		for _, stream := range []bool{false, true} {
			for _, mode := range []string{"serial", "steer", "parallel"} {
				correct := mode == "steer"
				name := fmt.Sprintf("%s/stream=%t/%s", protocol, stream, mode)
				t.Run(name, func(t *testing.T) {
					batch, final := multiFrames(protocol, stream)
					var count atomic.Int32
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						b, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error(err)
							return
						}
						payload := string(b)
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
						} else {
							w.Header().Set("Content-Type", "application/json")
						}
						n := count.Add(1)
						if n == 1 {
							if strings.Contains(payload, "summarize") {
								t.Error("follow-up ran before answer")
							}
							io.WriteString(w, batch)
							return
						}
						second := "ink-count"
						if correct {
							second = "user_correction"
						}
						left, right := strings.Index(payload, "paper-count"), strings.Index(payload, second)
						if left < 0 || right <= left || strings.Count(payload, "paper-count") != 1 || strings.Count(payload, second) != 1 ||
							strings.Count(payload, "call-1") != 2 || strings.Count(payload, "call-2") != 2 {
							t.Errorf("wrong receipt order or IDs: %s", payload)
						}
						if correct && (strings.Count(payload, "use paper only") != 1 || strings.Index(payload, "use paper only") <= right || strings.Contains(payload, "ink-count")) {
							t.Error("bad correction")
						}
						switch n {
						case 2:
							if strings.Contains(payload, "summarize") {
								t.Error("follow-up arrived mid-batch")
							}
						case 3:
							if strings.Count(payload, "summarize") != 1 || strings.Index(payload, "summarize") <= strings.Index(payload, "24") || !strings.Contains(payload, "24") {
								t.Errorf("missing first answer or follow-up: %s", payload)
							}
						default:
							t.Error("unexpected model request")
						}
						io.WriteString(w, final)
					}))
					defer srv.Close()
					cfg := config(srv.URL)
					cfg.Protocol = protocol
					cfg.AllowMultipleCalls = true
					if stream {
						cfg.OnText = func(string) error { return nil }
					}
					model, err := providers.New(cfg, "")
					if err != nil {
						t.Fatal(err)
					}
					steer, follow := make(chan string, 1), make(chan string, 1)
					follow <- "summarize"
					secondReady := make(chan struct{})
					a := agents.Agent{Model: model, Execute: func(ctx context.Context, c agents.Call) (string, error) {
						switch c.ID {
						case "call-1":
							if mode == "parallel" {
								select {
								case <-secondReady:
								case <-ctx.Done():
									return "", ctx.Err()
								}
							}
							if correct {
								steer <- "use paper only"
							}
							return "paper-count", nil
						case "call-2":
							close(secondReady)
							if correct {
								t.Error("corrected tool ran")
							}
							return "ink-count", nil
						default:
							t.Error("unknown tool")
							return "", nil
						}
					}}
					if mode == "parallel" {
						a.MaxParallelReads = 2
						a.IsIndependentRead = func(c agents.Call) bool { return c.Name == "stock" }
					}
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					got, err := a.RunWith(ctx, "Check stock", agents.Controls{Steer: steer, FollowUp: follow})
					receipts := 2
					if correct {
						receipts = 1
					}
					if err != nil || got.Text != "24" || len(got.Receipts) != receipts || count.Load() != 3 || len(got.Inputs) != 3-receipts || got.Inputs[len(got.Inputs)-1].AfterAnswer != "24" {
						t.Fatalf("result=%+v err=%v requests=%d", got, err, count.Load())
					}
				})
			}
		}
	}
}

func TestInvalidSecondCallNeverExecutesFirst(t *testing.T) {
	for _, protocol := range protocols {
		t.Run(string(protocol), func(t *testing.T) {
			b, _ := multiFrames(protocol, false)
			b = strings.ReplaceAll(b, "stock", "unknown")
			b = strings.Replace(b, "unknown", "stock", 1)
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, b)
			}))
			defer s.Close()
			cfg := config(s.URL)
			cfg.Protocol = protocol
			cfg.AllowMultipleCalls = true
			m, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			a := agents.Agent{Model: m, Execute: func(context.Context, agents.Call) (string, error) { t.Fatal("partial batch"); return "", nil }}
			if _, err := a.Run(t.Context(), "check"); !errors.Is(err, providers.ErrResponse) {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}
