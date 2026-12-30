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
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func config(url string) providers.Config {
	return providers.Config{
		Protocol: providers.ChatCompletions,
		BaseURL:  url + "/v1/", Model: "demo", Instructions: "Read a count.",
		Tools: []providers.Tool{{Name: "stock", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}
}

const (
	call       = `{"id":"call-1","type":"function","function":{"name":"stock","arguments":"{\"item\":\"paper\"}"}}`
	request    = `{"choices":[{"message":{"role":"assistant","tool_calls":[` + call + `]},"finish_reason":"tool_calls"}]}`
	answer     = `{"choices":[{"message":{"role":"assistant","content":"24"},"finish_reason":"stop"}]}`
	streamCall = `: keepalive

data: {"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"stock","arguments":"{\"item\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"paper\"}"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	streamAnswer = `data: {"choices":[{"delta":{"content":"2"}}]}

data: {"choices":[{"delta":{"content":"4"},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"total_tokens":60}}

data: [DONE]

`
)

func TestStockLookup(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			var n atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-only" {
					t.Error("unexpected request target or authorization")
				}
				var data struct {
					Model    string
					Messages []struct {
						Role, Content string
						ID            string `json:"tool_call_id"`
						Calls         []struct {
							ID, Type string
							Function struct{ Name, Arguments string }
						} `json:"tool_calls"`
					}
					Tools    []struct{ Function providers.Tool }
					Parallel *bool `json:"parallel_tool_calls"`
					Stream   bool
				}
				if json.NewDecoder(r.Body).Decode(&data) != nil || data.Model != "demo" || data.Stream != stream ||
					data.Parallel == nil || *data.Parallel || len(data.Tools) != 1 || data.Tools[0].Function.Name != "stock" ||
					string(data.Tools[0].Function.Parameters) != `{"type":"object"}` {
					t.Error("invalid request")
					return
				}
				h := data.Messages
				if len(h) < 2 || h[0].Role != "system" || h[1].Role != "user" || h[1].Content != "paper" {
					t.Error("missing prompt")
					return
				}
				first := n.Add(1) == 1
				if first && len(h) != 2 || !first && (len(h) != 4 || h[2].Role != "assistant" || len(h[2].Calls) != 1 ||
					h[2].Calls[0].ID != "call-1" || h[2].Calls[0].Type != "function" || h[2].Calls[0].Function.Name != "stock" || h[2].Calls[0].Function.Arguments != `{"item":"paper"}` || h[3].Role != "tool" || h[3].ID != "call-1" || h[3].Content != "24") {
					t.Error("tool receipt does not match the request")
					return
				}
				if stream {
					w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
					if first {
						io.WriteString(w, streamCall)
					} else {
						io.WriteString(w, strings.ReplaceAll(streamAnswer, "\n", "\r\n"))
					}
				} else {
					w.Header().Set("Content-Type", "application/json")
					if first {
						io.WriteString(w, request)
					} else {
						io.WriteString(w, answer)
					}
				}
			}))
			defer s.Close()
			cfg := config(s.URL)
			var fragments []string
			if stream {
				cfg.OnText = func(s string) error { fragments = append(fragments, s); return nil }
			}
			model, err := providers.New(cfg, "test-only")
			if err != nil {
				t.Fatal(err)
			}
			cfg.Tools[0].Parameters[0] = '!'
			a := agents.Agent{Model: model, Execute: func(_ context.Context, c agents.Call) (string, error) {
				if c.ID != "call-1" || c.Name != "stock" || c.Input != `{"item":"paper"}` {
					t.Fatalf("unexpected call %+v", c)
				}
				return "24", nil
			}}
			got, err := a.Run(context.Background(), "paper")
			if err != nil || got.Text != "24" || n.Load() != 2 || len(got.Receipts) != 1 ||
				stream && strings.Join(fragments, "/") != "2/4" {
				t.Fatalf("Run = %+v, %v", got, err)
			}
		})
	}
}

func TestNoDispatchOnInvalidResponse(t *testing.T) {
	for name, body := range map[string]string{
		"empty":                       "{}",
		"incomplete":                  request[:len(request)-4],
		"invalid input":               strings.Replace(request, `{\"item\":\"paper\"}`, "[1]", 1),
		"unsupported":                 strings.Replace(request, "stock", "write", 1),
		"two calls":                   strings.Replace(request, call, call+","+call, 1),
		"unattributed preamble":       strings.Replace(request, `"role":"assistant"`, `"content":"hello"`, 1),
		"wrong finish":                strings.Replace(request, `:"tool_calls"`, `:"length"`, 1),
		"stop with a call":            strings.Replace(request, `:"tool_calls"`, `:"stop"`, 1),
		"truncated preamble and call": strings.Replace(strings.Replace(request, `"role":"assistant"`, `"role":"assistant","content":"Checking stock"`, 1), `:"tool_calls"`, `:"length"`, 1),
		"over size":                   request + strings.Repeat(" ", 4<<20),
		"missing done":                strings.Split(streamCall, "data: [DONE]")[0],
		"missing finish":              strings.Replace(streamCall, `"finish_reason":"tool_calls"`, `"finish_reason":null`, 1),
		"two indices":                 strings.Replace(streamCall, `"index":0`, `"index":1`, 1),
		"stream error":                strings.Replace(streamCall, "data: [DONE]", `data: {"error":{"message":"test-only"}}`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			stream := strings.HasPrefix(body, ":")
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("unexpected authorization")
				}
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				io.WriteString(w, body)
			}))
			defer s.Close()
			cfg := config(s.URL)
			if stream {
				cfg.OnText = func(string) error { return nil }
			}
			m, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			a := agents.Agent{Model: m, Execute: func(context.Context, agents.Call) (string, error) {
				t.Fatal("invalid response triggered an action")
				return "", nil
			}}
			got, err := a.Run(context.Background(), "paper")
			if !errors.Is(err, providers.ErrResponse) || got.Text != "" || got.Unconfirmed != nil {
				t.Fatalf("Run = %+v, %v", got, err)
			}
		})
	}
}

func TestAbortStream(t *testing.T) {
	for _, reason := range []string{"consumer", "context"} {
		t.Run(reason, func(t *testing.T) {
			closed := make(chan struct{})
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(closed)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, strings.Split(streamAnswer, "data: [DONE]")[0])
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer s.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			cfg := config(s.URL)
			stop := errors.New("reader stopped")
			want := stop
			if reason == "context" {
				want = context.Canceled
			}
			count := 0
			cfg.OnText = func(string) error {
				count++
				if reason == "context" {
					cancel()
					return nil
				}
				return stop
			}
			m, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			got, err := m(ctx, agents.Turn{Prompt: "paper"})
			if !errors.Is(err, want) || count != 1 || got.Text != "" || len(got.Calls) != 0 {
				t.Errorf("fragments=%d, step=%+v, error=%v", count, got, err)
			}
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Fatal("upstream request still live")
			}
		})
	}
}

func TestNoRedirectOrResponseLeak(t *testing.T) {
	for _, code := range []int{307, 401, 429, 500} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var n atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n.Add(1)
				w.Header().Set("Location", "/elsewhere?private")
				http.Error(w, "private: "+r.Header.Get("Authorization"), code)
			}))
			defer s.Close()
			m, err := providers.New(config(s.URL), "test-only")
			if err != nil {
				t.Fatal(err)
			}
			_, err = m(context.Background(), agents.Turn{Prompt: "query"})
			if !errors.Is(err, providers.StatusError(code)) || n.Load() != 1 ||
				strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "test-only") {
				t.Fatalf("requests=%d, error=%v", n.Load(), err)
			}
		})
	}
}

func TestConfiguration(t *testing.T) {
	for _, endpoint := range []string{"", "file:///example", "http://example.org", "https://user@example.org", "https://example.org/?private", "https://example.org/#private"} {
		if _, err := providers.New(config(endpoint), ""); !errors.Is(err, providers.ErrConfig) {
			t.Fatal("invalid endpoint accepted")
		}
	}
	cfg := config("https://example.org")
	cfg.Tools = append(cfg.Tools, cfg.Tools[0])
	if _, err := providers.New(cfg, ""); !errors.Is(err, providers.ErrConfig) {
		t.Fatal("duplicate tool accepted")
	}
}

func TestTextOnly(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var fields map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
			t.Error(err)
			return
		}
		if fields["tools"] != nil || fields["parallel_tool_calls"] != nil || r.Header.Get("Authorization") != "" {
			t.Error("unexpected tool or credential on a text-only request")
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		io.WriteString(w, answer)
	}))
	defer s.Close()
	model, err := providers.New(providers.Config{
		Protocol: providers.ChatCompletions, BaseURL: s.URL, Model: "demo"}, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := (agents.Agent{Model: model}).Run(context.Background(), "count")
	if err != nil || got.Text != "24" || len(got.Receipts) != 0 {
		t.Fatalf("result %+v, error %v", got, err)
	}
}

func TestTransportFailure(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer s.Close()
	model, err := providers.New(config(s.URL+"/private-path"), "test-only")
	if err != nil {
		t.Fatal(err)
	}
	_, err = model(context.Background(), agents.Turn{})
	if !errors.Is(err, providers.ErrTransport) || strings.Contains(err.Error(), "private-path") {
		t.Fatalf("unexpected error %v", err)
	}
}
