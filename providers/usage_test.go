package providers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func runReported(t *testing.T, ctx context.Context, p providers.Protocol, body string, onText func(string) error, host func(agents.StreamEvent) error) (agents.Result, error) {
	t.Helper()
	stream := onText != nil
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var data struct {
			Stream  bool
			Options *struct {
				IncludeUsage bool `json:"include_usage"`
			} `json:"stream_options"`
		}
		if err := json.NewDecoder(req.Body).Decode(&data); err != nil || data.Stream != stream {
			t.Errorf("request stream=%t, error=%v", data.Stream, err)
		}
		if stream && p == providers.ChatCompletions {
			if data.Options == nil || !data.Options.IncludeUsage {
				t.Error("missing include_usage")
			}
		} else if data.Options != nil {
			t.Error("unexpected stream_options")
		}
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		io.WriteString(w, body)
	}))
	defer srv.Close()
	cfg := config(srv.URL)
	cfg.Protocol, cfg.OnText = p, onText
	model, err := providers.New(cfg, "test-only")
	if err != nil {
		t.Fatal(err)
	}
	a := agents.Agent{Model: model}
	return a.RunWith(ctx, "count", agents.Controls{Host: &agents.Host{Stream: host}})
}

func checkReport(t *testing.T, got agents.Result, finish string, usage *agents.Usage) {
	t.Helper()
	if len(got.Attempts) != 1 {
		t.Fatalf("got %d attempts, want one", len(got.Attempts))
	}
	r := got.Attempts[0].Report
	if r.RequestID != "req_1" || r.Model != "served" || r.FinishReason != finish || !reflect.DeepEqual(r.Usage, usage) {
		t.Errorf("report=%+v usage=%+v, want req_1 served %q %+v", r, r.Usage, finish, usage)
	}
}

const (
	identity       = `"id":"req_1","model":"served"`
	chatTokens     = `{"prompt_tokens":11,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":4,"cache_write_tokens":2},"completion_tokens_details":{"reasoning_tokens":3}}`
	responseTokens = `{"input_tokens":11,"output_tokens":8,"input_tokens_details":{"cached_tokens":4,"cache_write_tokens":2},"output_tokens_details":{"reasoning_tokens":3}}`
	messageTokens  = `{"input_tokens":11,"output_tokens":8,"cache_read_input_tokens":4,"cache_creation_input_tokens":2,"output_tokens_details":{"thinking_tokens":3}}`
	chatResult     = `{` + identity + `,"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"24"}}],"usage":` + chatTokens + `}`
	responseResult = `{` + identity + `,"status":"completed","output":[{"type":"reasoning","encrypted_content":"private"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"24"}]}],"usage":` + responseTokens + `}`
	messageResult  = `{` + identity + `,"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"24"}],"usage":` + messageTokens + `}`
)

func chatFrames(frames ...string) string {
	return "data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"
}

// Each prefix includes the first text fragment and a provisional usage snapshot.
var reportedStreams = []struct {
	protocol                             providers.Protocol
	finish, body, tokens, prefix, suffix string
}{
	{providers.ChatCompletions, "stop", chatResult, chatTokens,
		chatFrames(`{` + identity + `,"choices":[{"delta":{"content":"2"}}],"usage":{"prompt_tokens":11,"completion_tokens":1}}`),
		chatFrames(`{`+identity+`,"choices":[{"delta":{"content":"4"},"finish_reason":"stop"}],"usage":null}`,
			`{"choices":[],"usage":`+chatTokens+`}`, "[DONE]")},
	{providers.Responses, "completed", responseResult, responseTokens,
		events(`{"type":"response.created","response":{`+identity+`,"status":"in_progress","usage":{"input_tokens":11,"output_tokens":1}}}`,
			`{"type":"response.reasoning_text.delta","delta":"private"}`,
			`{"type":"response.output_text.delta","delta":"2"}`),
		events(`{"type":"response.output_text.delta","delta":"4"}`,
			`{"type":"response.completed","response":`+responseResult+`}`)},
	{providers.Messages, "end_turn", messageResult, messageTokens,
		events(`{"type":"message_start","message":{`+identity+`,"role":"assistant","content":[],"usage":{"input_tokens":11,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"private"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"2"}}`),
		events(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"4"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{},"usage":{"output_tokens":5,"cache_read_input_tokens":4,"cache_creation_input_tokens":2}}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":8,"output_tokens_details":{"thinking_tokens":3}}}`,
			`{"type":"message_stop"}`)},
}

func TestModelReport(t *testing.T) {
	for _, tc := range reportedStreams {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.protocol, stream), func(t *testing.T) {
				body := tc.body
				var onText func(string) error
				var legacy, deltas []string
				want := ""
				if stream {
					body, want = tc.prefix+tc.suffix, "2/4"
					onText = func(s string) error { legacy = append(legacy, s); return nil }
				}
				result, err := runReported(t, t.Context(), tc.protocol, body, onText, func(e agents.StreamEvent) error {
					if e.Kind == agents.Delta {
						deltas = append(deltas, e.Text)
					}
					return nil
				})
				if err != nil || result.Text != "24" || strings.Join(legacy, "/") != want || strings.Join(deltas, "/") != want {
					t.Fatalf("text=%q, OnText=%q, deltas=%q, error=%v", result.Text, legacy, deltas, err)
				}
				input := int64(11)
				if tc.protocol == providers.Messages {
					input = 17
				}
				checkReport(t, result, tc.finish, &agents.Usage{InputTokens: input, OutputTokens: 8, CacheReadTokens: 4, CacheWriteTokens: 2, ReasoningTokens: 3})
			})
		}
	}
}

func TestAbsentAndZeroUsage(t *testing.T) {
	for _, tc := range reportedStreams {
		zero := `{"input_tokens":0,"output_tokens":0}`
		if tc.protocol == providers.ChatCompletions {
			zero = `{"prompt_tokens":0,"completion_tokens":0}`
		}
		for _, test := range []struct {
			name, wire string
			want       *agents.Usage
		}{
			{"absent", "", nil},
			{"null", `,"usage":null`, nil},
			{"zero", `,"usage":` + zero, &agents.Usage{}},
		} {
			t.Run(string(tc.protocol)+"/"+test.name, func(t *testing.T) {
				body := strings.Replace(tc.body, `,"usage":`+tc.tokens, test.wire, 1)
				result, err := runReported(t, t.Context(), tc.protocol, body, nil, nil)
				if err != nil || result.Text != "24" {
					t.Fatalf("text=%q, error=%v", result.Text, err)
				}
				checkReport(t, result, tc.finish, test.want)
			})
		}
	}
}

func TestInterruptedReport(t *testing.T) {
	stop := errors.New("stop reading")
	for _, tc := range reportedStreams {
		for _, mode := range []string{"truncated", "OnText", "host", "cancel", "cancel and reject"} {
			t.Run(string(tc.protocol)+"/"+mode, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				body, want, wantDeltas := tc.prefix+tc.suffix, stop, 1
				switch mode {
				case "truncated":
					body, want = tc.prefix, providers.ErrResponse
				case "OnText":
					wantDeltas = 0
				case "cancel":
					want = context.Canceled
				}
				legacy, deltas := 0, 0
				result, err := runReported(t, ctx, tc.protocol, body, func(string) error {
					legacy++
					if mode == "OnText" {
						return stop
					}
					return nil
				}, func(e agents.StreamEvent) error {
					if e.Kind == agents.Delta {
						deltas++
						switch mode {
						case "host":
							return stop
						case "cancel":
							cancel()
						case "cancel and reject":
							cancel()
							return stop
						}
					}
					return nil
				})
				if !errors.Is(err, want) || result.Text != "" || legacy != 1 || deltas != wantDeltas {
					t.Fatalf("text=%q, OnText=%d, deltas=%d, error=%v", result.Text, legacy, deltas, err)
				}
				if mode == "cancel and reject" && !errors.Is(err, context.Canceled) {
					t.Fatalf("lost cancellation: %v", err)
				}
				checkReport(t, result, "", &agents.Usage{InputTokens: 11, OutputTokens: 1, Partial: true})
			})
		}
	}
}

func TestReportsBeforeRejection(t *testing.T) {
	for _, tc := range []struct {
		protocol     providers.Protocol
		finish, body string
		stream       bool
	}{
		{providers.ChatCompletions, "length", strings.Replace(chatResult, `"stop"`, `"length"`, 1), false},
		{providers.Messages, "max_tokens", strings.Replace(messageResult, `"end_turn"`, `"max_tokens"`, 1), false},
		{providers.Responses, "incomplete", strings.Replace(responseResult, `"completed"`, `"incomplete"`, 1), false},
		{providers.Responses, "failed", events(`{"type":"response.failed","response":{` + identity + `,"status":"failed","error":{"message":"private"},"usage":` + responseTokens + `}}`), true},
	} {
		t.Run(tc.finish, func(t *testing.T) {
			var onText func(string) error
			if tc.stream {
				onText = func(string) error { return nil }
			}
			result, err := runReported(t, t.Context(), tc.protocol, tc.body, onText, nil)
			if !errors.Is(err, providers.ErrResponse) || strings.Contains(err.Error(), "private") || result.Text != "" {
				t.Fatalf("text=%q, error=%v", result.Text, err)
			}
			input := int64(11)
			if tc.protocol == providers.Messages {
				input = 17
			}
			checkReport(t, result, tc.finish, &agents.Usage{InputTokens: input, OutputTokens: 8, CacheReadTokens: 4, CacheWriteTokens: 2, ReasoningTokens: 3})
		})
	}
}

func TestCancelledResponseKeepsProvisionalUsage(t *testing.T) {
	body := events(`{"type":"response.created","response":{`+identity+`,"status":"in_progress","usage":{"input_tokens":11}}}`,
		`{"type":"response.cancelled"}`)
	result, err := runReported(t, t.Context(), providers.Responses, body, func(string) error { return nil }, nil)
	if !errors.Is(err, providers.ErrResponse) || result.Text != "" {
		t.Fatalf("text=%q, error=%v", result.Text, err)
	}
	checkReport(t, result, "cancelled", &agents.Usage{InputTokens: 11, Partial: true})
}

func TestSparseStreamUsage(t *testing.T) {
	for _, tc := range []struct {
		name         string
		protocol     providers.Protocol
		body, finish string
		usage        *agents.Usage
	}{
		{"no trailer", providers.ChatCompletions,
			chatFrames(`{`+identity+`,"choices":[{"delta":{"content":"24"},"finish_reason":"stop"}],"usage":null}`, "[DONE]"),
			"stop", nil},
		{"unsplit total", providers.ChatCompletions,
			chatFrames(`{`+identity+`,"choices":[{"delta":{"content":"24"},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":{"total_tokens":19}}`, "[DONE]"),
			"stop", nil},
		{"only input", providers.Responses, events(`{"type":"response.completed","response":` + strings.Replace(responseResult, responseTokens, `{"input_tokens":11}`, 1) + `}`),
			"completed", &agents.Usage{InputTokens: 11, Partial: true}},
		{"zero replaces earlier count", providers.Messages,
			events(`{"type":"message_start","message":{`+identity+`,"role":"assistant","content":[{"type":"text","text":"24"}],"usage":{"input_tokens":11,"output_tokens":1,"cache_read_input_tokens":4}}}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":null,"output_tokens":0,"cache_read_input_tokens":0}}`,
				`{"type":"message_stop"}`),
			"end_turn", &agents.Usage{InputTokens: 11}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := runReported(t, t.Context(), tc.protocol, tc.body, func(string) error { return nil }, nil)
			if err != nil || result.Text != "24" {
				t.Fatalf("text=%q, error=%v", result.Text, err)
			}
			checkReport(t, result, tc.finish, tc.usage)
		})
	}
}
