package providers_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func TestChatPostFinishUsageSummary(t *testing.T) {
	body := chatFrames(
		`{`+identity+`,"choices":[{"delta":{"content":"2"}}]}`,
		`{`+identity+`,"choices":[{"delta":{"content":"4"},"finish_reason":"stop"}]}`,
		`{"id":"req_1","object":"chat.completion","model":"served","choices":[{"finish_reason":"stop","index":0,"message":{"content":"SMOKE_OK","role":"assistant"}}],"usage":`+chatTokens+`}`,
		`[DONE]`,
	)
	var fragments []string
	result, err := runReported(t, t.Context(), providers.ChatCompletions, body, func(s string) error {
		fragments = append(fragments, s)
		return nil
	}, nil)
	if err != nil || result.Text != "24" || strings.Join(fragments, "/") != "2/4" {
		t.Fatalf("text=%q, fragments=%q, error=%v", result.Text, fragments, err)
	}
	checkReport(t, result, "stop", &agents.Usage{InputTokens: 11, OutputTokens: 8, CacheReadTokens: 4, CacheWriteTokens: 2, ReasoningTokens: 3})
	if u := result.Attempts[0].Report.Usage; u == nil || u.Partial {
		t.Fatalf("summary usage = %+v", u)
	}
}

func TestChatPostFinishUsageSummaryVariants(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
	}{
		{"empty finish reason", `{"id":"req_1","model":"served","choices":[{"finish_reason":"","index":0,"delta":{}}],"usage":` + chatTokens + `}`},
		{"null finish reason", `{"id":"req_1","model":"served","choices":[{"finish_reason":null,"index":0,"delta":{}}],"usage":` + chatTokens + `}`},
		{"role-only delta", `{"id":"req_1","model":"served","choices":[{"finish_reason":"stop","index":0,"delta":{"role":"assistant"}}],"usage":` + chatTokens + `}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := chatFrames(
				`{`+identity+`,"choices":[{"delta":{"content":"2"}}]}`,
				`{`+identity+`,"choices":[{"delta":{"content":"4"},"finish_reason":"stop"}]}`,
				tc.frame,
				`[DONE]`,
			)
			var fragments []string
			result, err := runReported(t, t.Context(), providers.ChatCompletions, body, func(s string) error {
				fragments = append(fragments, s)
				return nil
			}, nil)
			if err != nil || result.Text != "24" || strings.Join(fragments, "/") != "2/4" {
				t.Fatalf("text=%q, fragments=%q, error=%v", result.Text, fragments, err)
			}
			checkReport(t, result, "stop", &agents.Usage{InputTokens: 11, OutputTokens: 8, CacheReadTokens: 4, CacheWriteTokens: 2, ReasoningTokens: 3})
		})
	}
}

func TestChatToolCallPostFinishUsageSummary(t *testing.T) {
	body := chatFrames(
		`{`+identity+`,"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"stock","arguments":"{\"item\":"}}]}}]}`,
		`{`+identity+`,"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"paper\"}"}}]}}]}`,
		`{`+identity+`,"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"id":"req_1","object":"chat.completion","model":"served","choices":[{"finish_reason":"tool_calls","index":0,"delta":{}}],"usage":`+chatTokens+`}`,
		`[DONE]`,
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, body)
	}))
	defer srv.Close()
	cfg := config(srv.URL)
	var fragments []string
	cfg.OnText = func(s string) error { fragments = append(fragments, s); return nil }
	model, err := providers.New(cfg, "test-only")
	if err != nil {
		t.Fatal(err)
	}
	step, err := model(context.Background(), agents.Turn{Prompt: "paper"})
	if err != nil || step.Text != "" || len(fragments) != 0 || len(step.Calls) != 1 ||
		step.Calls[0].ID != "call-1" || step.Calls[0].Name != "stock" || step.Calls[0].Input != `{"item":"paper"}` {
		t.Fatalf("step=%+v, fragments=%q, error=%v", step, fragments, err)
	}
}

func TestChatPostFinishSummaryRejectsContent(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
	}{
		{"delta content", `{"id":"req_1","model":"served","choices":[{"finish_reason":"stop","index":0,"delta":{"content":"x"}}],"usage":` + chatTokens + `}`},
		{"delta tool call", `{"id":"req_1","model":"served","choices":[{"finish_reason":"stop","index":0,"delta":{"tool_calls":[{"index":0,"id":"call-2","type":"function","function":{"name":"stock","arguments":"{}"}}]}}],"usage":` + chatTokens + `}`},
		{"delta refusal", `{"id":"req_1","model":"served","choices":[{"finish_reason":"stop","index":0,"delta":{"refusal":"no"}}],"usage":` + chatTokens + `}`},
		{"delta function call", `{"id":"req_1","model":"served","choices":[{"finish_reason":"stop","index":0,"delta":{"function_call":{"name":"stock","arguments":"{}"}}}],"usage":` + chatTokens + `}`},
		{"choice index 1", `{"id":"req_1","model":"served","choices":[{"finish_reason":"stop","index":1,"delta":{}}],"usage":` + chatTokens + `}`},
		{"two choices", `{"id":"req_1","model":"served","choices":[{"finish_reason":"stop","index":0,"delta":{}},{"finish_reason":"stop","index":0,"delta":{}}],"usage":` + chatTokens + `}`},
		{"different finish reason", `{"id":"req_1","model":"served","choices":[{"finish_reason":"length","index":0,"delta":{}}],"usage":` + chatTokens + `}`},
		{"no usage", `{"id":"req_1","model":"served","choices":[{"finish_reason":"stop","index":0,"delta":{}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := chatFrames(
				`{`+identity+`,"choices":[{"delta":{"content":"2"}}]}`,
				`{`+identity+`,"choices":[{"delta":{"content":"4"},"finish_reason":"stop"}]}`,
				tc.frame,
				`[DONE]`,
			)
			result, err := runReported(t, t.Context(), providers.ChatCompletions, body, func(string) error { return nil }, nil)
			if !errors.Is(err, providers.ErrResponse) || result.Text != "" {
				t.Fatalf("text=%q, error=%v", result.Text, err)
			}
		})
	}
}
