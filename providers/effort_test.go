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
	"sync/atomic"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

var effortProtocols = []providers.Protocol{providers.Responses, providers.ChatCompletions, providers.Messages}

var effortLevels = []providers.Effort{
	providers.EffortNone,
	providers.EffortLow,
	providers.EffortMedium,
	providers.EffortHigh,
	providers.EffortXHigh,
	providers.EffortMax,
}

func effortReply(protocol providers.Protocol, stream bool) (contentType, body string) {
	switch protocol {
	case providers.ChatCompletions:
		if stream {
			return "text/event-stream", streamAnswer
		}
		return "application/json", answer
	case providers.Responses:
		if stream {
			return "text/event-stream", responseStream(false)
		}
		return "application/json", responseText
	case providers.Messages:
		if stream {
			return "text/event-stream", messageStream(false)
		}
		return "application/json", messageText
	}
	panic("unknown protocol")
}

func sendEffortRequest(t *testing.T, cfg providers.Config) string {
	t.Helper()
	var body string
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body = string(b)
		contentType, reply := effortReply(cfg.Protocol, cfg.OnText != nil)
		w.Header().Set("Content-Type", contentType)
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	cfg.BaseURL = srv.URL + "/v1/"
	cfg.Model = "demo"
	m, err := providers.New(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m(context.Background(), agents.Turn{Prompt: "paper"}); err != nil {
		t.Fatalf("model: %v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
	return body
}

func checkJSONEqual(t *testing.T, key string, got json.RawMessage, want string) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("%s %s: %v", key, got, err)
	}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("invalid expected %s: %v", want, err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Errorf("%s = %s, want %s", key, got, want)
	}
}

func TestEffortMapping(t *testing.T) {
	for _, protocol := range effortProtocols {
		for _, stream := range []bool{false, true} {
			for _, effort := range effortLevels {
				t.Run(fmt.Sprintf("%s/stream=%t/%s", protocol, stream, effort), func(t *testing.T) {
					cfg := providers.Config{Protocol: protocol, Effort: effort}
					if stream {
						cfg.OnText = func(string) error { return nil }
					}
					body := sendEffortRequest(t, cfg)
					var fields map[string]json.RawMessage
					if err := json.Unmarshal([]byte(body), &fields); err != nil {
						t.Fatalf("body %s: %v", body, err)
					}
					level := string(effort)
					var wantKey, wantValue string
					var forbidden []string
					switch protocol {
					case providers.Responses:
						wantKey, wantValue = "reasoning", `{"effort":"`+level+`"}`
						forbidden = []string{"reasoning_effort", "output_config", "thinking"}
					case providers.ChatCompletions:
						wantKey, wantValue = "reasoning_effort", `"`+level+`"`
						forbidden = []string{"reasoning", "output_config", "thinking"}
					case providers.Messages:
						forbidden = []string{"reasoning", "reasoning_effort"}
						if effort == providers.EffortNone {
							wantKey, wantValue = "thinking", `{"type":"disabled"}`
							forbidden = append(forbidden, "output_config")
						} else {
							wantKey, wantValue = "output_config", `{"effort":"`+level+`"}`
							forbidden = append(forbidden, "thinking")
						}
					}
					got, ok := fields[wantKey]
					if !ok {
						t.Fatalf("body %s is missing %s", body, wantKey)
					}
					checkJSONEqual(t, wantKey, got, wantValue)
					for _, key := range forbidden {
						if _, ok := fields[key]; ok {
							t.Errorf("body %s must not carry %s", body, key)
						}
					}
				})
			}
		}
	}
}

func TestEffortUnsetLeavesBodyUnchanged(t *testing.T) {
	baselines := map[string]string{
		"chat/false":      `{"messages":[{"content":"paper","role":"user"}],"model":"demo"}`,
		"chat/true":       `{"messages":[{"content":"paper","role":"user"}],"model":"demo","stream_options":{"include_usage":true},"stream":true}`,
		"responses/false": `{"store":false,"include":["reasoning.encrypted_content"],"input":[{"content":"paper","role":"user"}],"model":"demo"}`,
		"responses/true":  `{"store":false,"include":["reasoning.encrypted_content"],"input":[{"content":"paper","role":"user"}],"model":"demo","stream":true}`,
		"messages/false":  `{"max_tokens":1024,"messages":[{"content":[{"text":"paper","type":"text"}],"role":"user"}],"model":"demo"}`,
		"messages/true":   `{"max_tokens":1024,"messages":[{"content":[{"text":"paper","type":"text"}],"role":"user"}],"model":"demo","stream":true}`,
	}
	for _, protocol := range effortProtocols {
		for _, stream := range []bool{false, true} {
			name := fmt.Sprintf("%s/%t", protocol, stream)
			t.Run(name, func(t *testing.T) {
				cfg := providers.Config{Protocol: protocol}
				if stream {
					cfg.OnText = func(string) error { return nil }
				}
				body := sendEffortRequest(t, cfg)
				if body != baselines[name] {
					t.Errorf("unset body = %s, want %s", body, baselines[name])
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(body), &fields); err != nil {
					t.Fatalf("body %s: %v", body, err)
				}
				for _, key := range []string{"reasoning", "reasoning_effort", "output_config", "thinking"} {
					if _, ok := fields[key]; ok {
						t.Errorf("unset Effort sent %q: %s", key, body)
					}
				}
			})
		}
	}
}

func TestEffortRejectsUnknown(t *testing.T) {
	for _, effort := range []providers.Effort{"minimal", "HIGH", " high", "xhigh "} {
		for _, protocol := range effortProtocols {
			t.Run(fmt.Sprintf("%s/%q", protocol, effort), func(t *testing.T) {
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					http.Error(w, "unexpected request", http.StatusInternalServerError)
				}))
				defer srv.Close()
				cfg := providers.Config{Protocol: protocol, BaseURL: srv.URL + "/v1/", Model: "demo", Effort: effort}
				if _, err := providers.New(cfg, ""); !errors.Is(err, providers.ErrConfig) {
					t.Errorf("New error = %v, want ErrConfig", err)
				}
				if _, err := providers.NewAgent(cfg, ""); !errors.Is(err, providers.ErrConfig) {
					t.Errorf("NewAgent error = %v, want ErrConfig", err)
				}
				if n := requests.Load(); n != 0 {
					t.Errorf("requests = %d, want 0", n)
				}
			})
		}
	}
}
