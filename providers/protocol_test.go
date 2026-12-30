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

const (
	responseTool = `{"type":"function_call","id":"fc_123","call_id":"call-1","name":"stock","arguments":"{\"item\":\"paper\"}","status":"completed"}`
	responseCall = `{"id":"resp_1","status":"completed","output":[{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"opaque-value"},` + responseTool + `]}`
	responseText = `{"id":"resp_2","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"24"}]}]}`
	block        = `{"type":"tool_use","id":"call-1","name":"stock","input":{"item":"paper"}}`
	messageCall  = `{"id":"msg_1","role":"assistant","type":"message","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"opaque-value","signature":"signature"},` + block + `]}`
	messageText  = `{"id":"msg_2","role":"assistant","type":"message","stop_reason":"end_turn","content":[{"type":"text","text":"24"}]}`
)

func events(frames ...string) string {
	var b strings.Builder
	for _, frame := range frames {
		var kind struct{ Type string }
		if err := json.Unmarshal([]byte(frame), &kind); err != nil {
			panic(err)
		}
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", kind.Type, frame)
	}
	return b.String()
}

func responseStream(first bool) string {
	if first {
		return events(`{"type":"response.function_call_arguments.delta","item_id":"fc_123","delta":"{"}`,
			`{"type":"response.completed","response":`+responseCall+`}`)
	}
	return events(`{"type":"response.output_text.delta","delta":"2"}`,
		`{"type":"response.output_text.delta","delta":"4"}`,
		`{"type":"response.completed","response":`+responseText+`}`)
}

func messageStream(first bool) string {
	start := events(`{"type":"message_start","message":{"type":"message","id":"msg_1","role":"assistant","content":[]}}`)
	end := events(`{"type":"message_stop"}`)
	if first {
		return start + events(
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"opaque-value"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"signature"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call-1","name":"stock","input":{}}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"item\":"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"paper\"}"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`) + end
	}
	return start + events(
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"2"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"4"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`) + end
}

func TestNativeToolRoundTrip(t *testing.T) {
	for _, protocol := range []providers.Protocol{providers.Responses, providers.Messages} {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/stream=%t", protocol, stream), func(t *testing.T) {
				var n atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var data struct {
						Model        string
						Stream       bool
						Store        *bool
						Instructions string
						MaxTokens    int `json:"max_tokens"`
						System       []struct{ Text string }
						Tools        []struct {
							Name        string
							InputSchema json.RawMessage `json:"input_schema"`
							Parameters  json.RawMessage
						}
						Messages []struct {
							Role    string
							Content json.RawMessage
						}
					}
					body, err := io.ReadAll(r.Body)
					if err != nil || json.Unmarshal(body, &data) != nil || data.Stream != stream || data.Model != "demo" ||
						len(data.Tools) != 1 || data.Tools[0].Name != "stock" {
						t.Error("invalid model request")
						return
					}
					first := n.Add(1) == 1
					w.Header().Set("Content-Type", "application/json")
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
					}
					if protocol == providers.Responses {
						if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer test-only" || r.Header.Get("X-Api-Key") != "" ||
							data.Store == nil || *data.Store || data.Instructions != "Read a count." || data.Tools[0].Parameters == nil {
							t.Error("invalid Responses request")
						}
						var inputs struct {
							Input []struct {
								Type, Name, Output string
								CallID             string `json:"call_id"`
								Encrypted          string `json:"encrypted_content"`
							}
						}
						if err := json.Unmarshal(body, &inputs); err != nil {
							t.Error(err)
							return
						}
						items := inputs.Input
						if first && len(items) != 1 || !first && (len(items) != 4 || items[1].Encrypted != "opaque-value" ||
							items[2].Type != "function_call" || items[2].CallID != "call-1" || items[3].Type != "function_call_output" ||
							items[3].CallID != "call-1" || items[3].Output != "24") {
							t.Errorf("invalid response input: %+v", items)
						}
						if stream {
							io.WriteString(w, responseStream(first))
						} else if first {
							io.WriteString(w, responseCall)
						} else {
							io.WriteString(w, responseText)
						}
					} else {
						if r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != "test-only" || r.Header.Get("Authorization") != "" ||
							r.Header.Get("Anthropic-Version") == "" || data.MaxTokens != 1024 || len(data.System) != 1 || data.System[0].Text != "Read a count." || data.Tools[0].InputSchema == nil {
							t.Error("invalid Messages request")
						}
						m := data.Messages
						if first && len(m) != 1 || !first && (len(m) != 3 || m[1].Role != "assistant" || m[2].Role != "user") {
							t.Error("invalid message order")
							return
						}
						if !first {
							var blocks []struct {
								Type, Signature, ID, Thinking string
								Input                         map[string]string
							}
							var result []struct {
								Type    string
								Target  string `json:"tool_use_id"`
								Content []struct{ Text string }
							}
							if json.Unmarshal(m[1].Content, &blocks) != nil || len(blocks) != 2 || blocks[0].Signature != "signature" || blocks[0].Thinking != "opaque-value" ||
								blocks[1].ID != "call-1" || blocks[1].Input["item"] != "paper" || json.Unmarshal(m[2].Content, &result) != nil || len(result) != 1 ||
								result[0].Target != "call-1" || result[0].Type != "tool_result" || len(result[0].Content) != 1 || result[0].Content[0].Text != "24" {
								t.Errorf("unexpected blocks: %s %s", m[1].Content, m[2].Content)
							}
						}
						if stream {
							io.WriteString(w, messageStream(first))
						} else if first {
							io.WriteString(w, messageCall)
						} else {
							io.WriteString(w, messageText)
						}
					}
				}))
				defer srv.Close()
				cfg := config(srv.URL)
				cfg.Protocol = protocol
				var fragments []string
				if stream {
					cfg.OnText = func(s string) error { fragments = append(fragments, s); return nil }
				}
				model, err := providers.New(cfg, "test-only")
				if err != nil {
					t.Fatal(err)
				}
				a := agents.Agent{Model: model, Execute: func(_ context.Context, c agents.Call) (string, error) {
					if c.ID != "call-1" || c.Name != "stock" || c.Input != `{"item":"paper"}` {
						t.Fatalf("bad call: %+v", c)
					}
					return "24", nil
				}}
				result, err := a.Run(context.Background(), "paper")
				if err != nil || result.Text != "24" || len(result.Receipts) != 1 || n.Load() != 2 || stream && strings.Join(fragments, "/") != "2/4" {
					t.Fatalf("%+v err=%v requests=%d fragments=%v", result, err, n.Load(), fragments)
				}
			})
		}
	}
}

func TestNoPartialDispatch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol providers.Protocol
		stream   bool
		body     string
	}{
		{"incomplete", providers.Responses, false, strings.Replace(responseCall, "completed", "incomplete", 1)},
		{"wrong ID", providers.Responses, false, strings.Replace(responseCall, `"call_id":"call-1"`, `"call_id":""`, 1)},
		{"parallel responses", providers.Responses, false, strings.Replace(responseCall, responseTool, responseTool+","+responseTool, 1)},
		{"incomplete stream", providers.Responses, true, events(`{"type":"response.output_item.done","item":` + responseTool + `}`)},
		{"failed response", providers.Responses, true, events(`{"type":"response.failed","response":` + responseCall + `}`)},
		{"length", providers.Messages, false, strings.Replace(messageCall, "tool_use", "max_tokens", 1)},
		{"parallel messages", providers.Messages, false, strings.Replace(messageCall, block, block+","+block, 1)},
		{"truncated input", providers.Messages, true, strings.Split(messageStream(true), "event: message_stop")[0]},
		{"unfinished block", providers.Messages, true, strings.Split(messageStream(true), "event: content_block_stop")[0] + events(`{"type":"message_stop"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				io.WriteString(w, tc.body)
			}))
			defer s.Close()
			cfg := config(s.URL)
			cfg.Protocol = tc.protocol
			if tc.stream {
				cfg.OnText = func(string) error { return nil }
			}
			m, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			a := agents.Agent{Model: m, Execute: func(context.Context, agents.Call) (string, error) { t.Fatal("unexpected dispatch"); return "", nil }}
			got, err := a.Run(context.Background(), "paper")
			if !errors.Is(err, providers.ErrResponse) || got.Unconfirmed != nil || got.Text != "" {
				t.Fatalf("%+v, %v", got, err)
			}
		})
	}
}
