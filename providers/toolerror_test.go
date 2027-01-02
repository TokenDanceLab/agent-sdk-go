package providers_test

import (
	"context"
	"encoding/json"
	"errors"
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

func callFrame(p providers.Protocol, stream bool, callID, name, args string) string {
	switch p {
	case providers.ChatCompletions:
		if !stream {
			return fmt.Sprintf(`{"id":"c1","object":"chat.completion","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]}}]}`, callID, name, args)
		}
		return fmt.Sprintf("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":%q,\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%q}}]}}]}\n\n", callID, name, args) +
			"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\ndata: [DONE]\n\n"
	case providers.Responses:
		if !stream {
			return fmt.Sprintf(`{"id":"r1","status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":%q,"name":%q,"arguments":%q}]}`, callID, name, args)
		}
		return fmt.Sprintf("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[{\"type\":\"function_call\",\"id\":\"fc_1\",\"call_id\":%q,\"name\":%q,\"arguments\":%q}]}}\n\n", callID, name, args)
	default:
		if !stream {
			return fmt.Sprintf(`{"id":"m1","type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":%q,"name":%q,"input":%s}]}`, callID, name, args)
		}
		return fmt.Sprintf("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n"+
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":%q,\"name\":%q,\"input\":{}}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":%q}}\n\n"+
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"}}\n\n"+
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", callID, name, args)
	}
}

func textFrame(p providers.Protocol, stream bool, text string) string {
	switch p {
	case providers.ChatCompletions:
		if !stream {
			return fmt.Sprintf(`{"id":"c2","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, text)
		}
		return fmt.Sprintf("data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", text) +
			"data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"finish_reason\":\"stop\",\"delta\":{}}]}\n\ndata: [DONE]\n\n"
	case providers.Responses:
		if !stream {
			return fmt.Sprintf(`{"id":"r2","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, text)
		}
		return fmt.Sprintf("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n"+
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r2\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n", text, text)
	default:
		if !stream {
			return fmt.Sprintf(`{"id":"m2","type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, text)
		}
		return fmt.Sprintf("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m2\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n"+
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n"+
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"+
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", text)
	}
}

func TestRecoverableAndBoundedWireFormats(t *testing.T) {
	fullPayload := "head-visible " + strings.Repeat("Z", 80) + " tail-hidden"
	for _, p := range protocols {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", p, stream), func(t *testing.T) {
				var step atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
					} else {
						w.Header().Set("Content-Type", "application/json")
					}
					switch step.Add(1) {
					case 1:
						// Step 1: send invalid schema arguments (missing required "item") to trigger default recoverable validation.
						io.WriteString(w, callFrame(p, stream, "bad1", "stock", `{}`))
					case 2:
						// Verify error wire encoding from Step 1.
						text := string(body)
						if strings.Contains(text, "secret-cause") {
							t.Errorf("cause leaked on wire: %s", text)
						}
						switch p {
						case providers.Messages:
							if !strings.Contains(text, `"is_error":true`) || !strings.Contains(text, "arguments for stock") || !strings.Contains(text, "[truncated]") {
								t.Errorf("messages missing is_error tool_result: %s", text)
							}
						default:
							if !strings.Contains(text, "Error: arguments for stock") || !strings.Contains(text, "[truncated]") {
								t.Errorf("%s missing Error prefix: %s", p, text)
							}
						}
						// Step 2: fix arguments and receive an oversized output.
						io.WriteString(w, callFrame(p, stream, "ok1", "stock", `{"item":"paper"}`))
					default:
						// Verify bounded ModelView was sent on wire, not fullPayload.
						text := string(body)
						if !strings.Contains(text, "head-visible") || !strings.Contains(text, "[truncated]") || strings.Contains(text, "tail-hidden") {
							t.Errorf("%s did not send bounded output: %s", p, text)
						}
						io.WriteString(w, textFrame(p, stream, "final"))
					}
				}))
				defer srv.Close()

				cfg := config(srv.URL)
				cfg.Tools = nil
				cfg.Protocol = p
				if stream {
					cfg.OnText = func(string) error { return nil }
				}
				f := providers.Func("stock", "Find stock", func(_ context.Context, args product) (string, error) {
					return fullPayload, nil
				})
				a, err := providers.NewAgent(cfg, "", f)
				if err != nil {
					t.Fatal(err)
				}
				a.MaxToolOutputBytes = 40
				res, err := a.Run(t.Context(), "check stock")
				if err != nil || res.Text != "final" || len(res.Receipts) != 2 {
					t.Fatalf("res=%+v err=%v", res, err)
				}
				if res.Receipts[0].Status != agents.ReceiptError || res.Receipts[1].Status != agents.ReceiptOK || res.Receipts[1].Output != fullPayload || res.Receipts[1].ModelOutput == "" {
					t.Fatalf("receipts=%+v", res.Receipts)
				}
			})
		}
	}
}

func TestRecoveredAndProjectedErrorReceipts(t *testing.T) {
	for _, p := range protocols {
		t.Run(string(p), func(t *testing.T) {
			var s agents.Session
			stop := errors.New("interrupted")
			first := agents.Agent{
				MaxToolOutputBytes: 28,
				Model: func(_ context.Context, turn agents.Turn) (agents.Step, error) {
					if len(turn.Receipts) == 0 {
						return agents.Step{Calls: []agents.Call{{ID: "e1", Name: "stock", Input: "{}"}}}, nil
					}
					return agents.Step{}, stop
				},
				Execute: func(context.Context, agents.Call) (string, error) {
					return "", agents.Recoverable("bad input detail "+strings.Repeat("x", 40), errors.New("private-err"))
				},
			}
			if _, err := s.Run(t.Context(), first, "check"); !errors.Is(err, stop) {
				t.Fatal(err)
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				text := string(body)
				if !strings.Contains(text, "Recoverable tool error") || strings.Contains(text, "Confirmed tool result") ||
					!strings.Contains(text, "[truncated]") || strings.Contains(text, "private-err") {
					t.Errorf("%s recovery wire body unexpected: %s", p, text)
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, textFrame(p, false, "recovered-ok"))
			}))
			defer srv.Close()

			cfg := config(srv.URL)
			cfg.Protocol = p
			model, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.Resume(t.Context(), agents.Agent{Model: model}, agents.Controls{})
			if err != nil || res.Text != "recovered-ok" {
				t.Fatalf("res=%+v err=%v", res, err)
			}

			// Verify Host.Project ResultBlock with ReceiptError and ModelOutput encodes cleanly.
			var projectedBody string
			srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				projectedBody = string(b)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, textFrame(p, false, "projected-ok"))
			}))
			defer srv2.Close()
			cfg.BaseURL = srv2.URL + "/v1"
			model2, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			c := agents.Call{ID: "p1", Name: "stock", Input: `{"item":"paper"}`}
			proj := &agents.Host{Project: func(context.Context, agents.Turn) ([]agents.Message, error) {
				return []agents.Message{
					{Role: "user", Content: []agents.Block{{Kind: agents.TextBlock, Text: "prior"}}},
					{Role: "assistant", Content: []agents.Block{{Kind: agents.CallBlock, Call: &c}}},
					{Role: "tool", Content: []agents.Block{{Kind: agents.ResultBlock, Receipt: &agents.Receipt{
						Call:        c,
						Output:      "full-unbounded-error-text",
						Status:      agents.ReceiptError,
						ModelOutput: "short-err",
					}}}},
				}, nil
			}}
			res2, err := (agents.Agent{Model: model2}).RunWith(t.Context(), "next", agents.Controls{Host: proj})
			if err != nil || res2.Text != "projected-ok" {
				t.Fatalf("res2=%+v err=%v", res2, err)
			}
			if strings.Contains(projectedBody, "full-unbounded-error-text") || !strings.Contains(projectedBody, "short-err") {
				t.Fatalf("%s projected wrong output: %s", p, projectedBody)
			}
			var parsed map[string]any
			if err := json.Unmarshal([]byte(projectedBody), &parsed); err != nil {
				t.Fatal(err)
			}
			if p == providers.Messages && !strings.Contains(projectedBody, `"is_error":true`) {
				t.Fatalf("messages projection missing is_error: %s", projectedBody)
			}
			if p != providers.Messages && !strings.Contains(projectedBody, "Error: short-err") {
				t.Fatalf("%s projection missing Error prefix: %s", p, projectedBody)
			}
		})
	}
}
