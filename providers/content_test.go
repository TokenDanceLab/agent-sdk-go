package providers_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func TestProjectedMessages(t *testing.T) {
	for _, tc := range []struct {
		protocol     providers.Protocol
		first, final string
		want         string
		tail         int
	}{
		{providers.ChatCompletions, request, answer, `[
			{"role":"system","content":"Read a count."},
			{"role":"user","content":[{"type":"text","text":"previous"},
				{"type":"image_url","image_url":{"url":"https://example.invalid/image?x=1&y=2"}},
				{"type":"file","file":{"file_id":"file-abc"}}]},
			{"role":"assistant","content":[{"type":"text","text":"checking"}],"tool_calls":[
				{"id":"a","type":"function","function":{"name":"prior","arguments":"{\"n\":1}"}},
				{"id":"b","type":"function","function":{"name":"prior","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"b","content":""},
			{"role":"tool","tool_call_id":"a","content":"stored"},
			{"role":"user","content":"Earlier conversation summary:\nnote"},
			{"role":"user","content":"question"},{"role":"assistant","content":"answer"},
			{"role":"user","content":"current"}
		]`, 2},
		{providers.Responses, responseCall, responseText, `[
			{"role":"user","content":[{"type":"input_text","text":"previous"},
				{"type":"input_image","detail":"auto","image_url":"https://example.invalid/image?x=1&y=2"},
				{"type":"input_file","file_id":"file-abc"},
				{"type":"input_file","file_url":"https://example.invalid/doc"},
				{"type":"input_image","detail":"auto","file_id":"file-img"}]},
			{"role":"assistant","content":"checking"},
			{"type":"function_call","call_id":"a","name":"prior","arguments":"{\"n\":1}"},
			{"type":"function_call","call_id":"b","name":"prior","arguments":"{}"},
			{"type":"function_call_output","call_id":"b","output":""},
			{"type":"function_call_output","call_id":"a","output":"stored"},
			{"role":"user","content":"Earlier conversation summary:\nnote"},
			{"role":"user","content":"question"},{"role":"assistant","content":"answer"},
			{"role":"user","content":"current"}
		]`, 3},
		{providers.Messages, messageCall, messageText, `[
			{"role":"user","content":[{"type":"text","text":"previous"},
				{"type":"image","source":{"type":"url","url":"https://example.invalid/image?x=1&y=2"}},
				{"type":"document","source":{"type":"file","file_id":"file-abc"}},
				{"type":"document","source":{"type":"url","url":"https://example.invalid/doc"}},
				{"type":"image","source":{"type":"file","file_id":"file-img"}}]},
			{"role":"assistant","content":[{"type":"text","text":"checking"},
				{"type":"tool_use","id":"a","name":"prior","input":{"n":1}},
				{"type":"tool_use","id":"b","name":"prior","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","is_error":false},
				{"type":"tool_result","tool_use_id":"a","is_error":false,"content":[{"type":"text","text":"stored"}]}]},
			{"role":"user","content":[{"type":"text","text":"Earlier conversation summary:\nnote"}]},
			{"role":"user","content":[{"type":"text","text":"question"}]},
			{"role":"assistant","content":[{"type":"text","text":"answer"}]},
			{"role":"user","content":[{"type":"text","text":"current"}]}
		]`, 2},
	} {
		t.Run(string(tc.protocol), func(t *testing.T) {
			var want []any
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			var n atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Messages, Input []any }
				body, err := io.ReadAll(r.Body)
				if err != nil || json.Unmarshal(body, &req) != nil || bytes.Contains(body, []byte("host-only")) {
					t.Error("invalid request or leaked host metadata")
					return
				}
				items := req.Messages
				if tc.protocol == providers.Responses {
					items = req.Input
				}
				size, reply := len(want), tc.first
				if n.Add(1) == 2 {
					size, reply = size+tc.tail, tc.final
				}
				if len(items) != size || !reflect.DeepEqual(items[:len(want)], want) {
					t.Errorf("unexpected projection or continuation: %s", body)
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, reply)
			}))
			defer s.Close()
			cfg := config(s.URL)
			cfg.Protocol = tc.protocol
			model, err := providers.New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			parts := []agents.Block{
				{Kind: agents.TextBlock, Text: "previous"},
				{Kind: agents.ImageBlock, URL: "https://example.invalid/image?x=1&y=2", MediaType: "image/png"},
				{Kind: agents.FileBlock, FileID: "file-abc", MediaType: "application/pdf", Name: "host-only-label"},
			}
			if tc.protocol != providers.ChatCompletions {
				parts = append(parts, agents.Block{Kind: agents.FileBlock, URL: "https://example.invalid/doc", MediaType: "application/pdf"},
					agents.Block{Kind: agents.ImageBlock, FileID: "file-img"})
			}
			a := agents.Call{ID: "a", Name: "prior", Input: `{"n":1}`}
			b := agents.Call{ID: "b", Name: "prior", Input: "{}"}
			turn := agents.Turn{
				Prompt:  "current",
				History: agents.Conversation{Summary: "note", Exchanges: []agents.Exchange{{Question: "question", Answer: "answer"}}},
				Messages: []agents.Message{
					{Role: "user", ID: "host-only-id", Source: "host-only-source", Content: parts},
					{Role: "assistant", Content: []agents.Block{
						{Kind: agents.TextBlock, Text: "checking"}, {Kind: agents.CallBlock, Call: &a}, {Kind: agents.CallBlock, Call: &b},
					}},
					{Role: "tool", Content: []agents.Block{{Kind: agents.ResultBlock, Receipt: &agents.Receipt{Call: b}}}},
					{Role: "tool", Content: []agents.Block{{Kind: agents.ResultBlock, Receipt: &agents.Receipt{Call: a, Output: "stored"}}}},
				},
			}
			step, err := model(t.Context(), turn)
			if err != nil || len(step.Calls) != 1 || step.Continuation == nil {
				t.Fatalf("first decision: %+v, %v", step, err)
			}
			turn.Continuation = step.Continuation
			turn.Receipts = []agents.Receipt{{Call: step.Calls[0], Output: "24"}}
			turn.Messages = []agents.Message{{Role: "user", Content: []agents.Block{{Kind: agents.TextBlock, Text: "host-only-unused"}}}}
			step, err = model(t.Context(), turn)
			if err != nil || step.Text != "24" || n.Load() != 2 {
				t.Fatalf("continued decision: %+v, %v", step, err)
			}
		})
	}
}

func TestRejectProjectionBeforeRequest(t *testing.T) {
	var n atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer s.Close()
	text := agents.Block{Kind: agents.TextBlock, Text: "visible"}
	for _, protocol := range protocols {
		cfg := config(s.URL)
		cfg.Protocol = protocol
		model, err := providers.New(cfg, "")
		if err != nil {
			t.Fatal(err)
		}
		reject := func(messages ...agents.Message) {
			t.Helper()
			_, err := model(t.Context(), agents.Turn{Messages: messages, Prompt: "current"})
			if !errors.Is(err, providers.ErrConfig) || n.Load() != 0 {
				t.Fatalf("%s: %v, requests=%d", protocol, err, n.Load())
			}
		}
		reject(agents.Message{Role: "system", Content: []agents.Block{text}})
		reject(agents.Message{Role: "user", Content: []agents.Block{text, {Kind: agents.ImageBlock, URL: "file:///local"}}})
		reject(agents.Message{Role: "user", Content: []agents.Block{text, {Kind: agents.ImageBlock, URL: "https://example.invalid/image", MediaType: "image/svg+xml"}}})
		reject(agents.Message{Role: "user", Content: []agents.Block{text, {Kind: agents.FileBlock, FileID: "file-audio", MediaType: "audio/mpeg"}}})
		if protocol == providers.Messages {
			reject(agents.Message{Role: "user", Content: []agents.Block{text, {Kind: agents.FileBlock, URL: "https://example.invalid/doc", MediaType: "text/plain"}}})
		}
		c := agents.Call{ID: "prior", Name: "read", Input: "{}"}
		calls := agents.Message{Role: "assistant", Content: []agents.Block{{Kind: agents.CallBlock, Call: &c}}}
		result := func() agents.Message {
			return agents.Message{Role: "tool", Content: []agents.Block{{Kind: agents.ResultBlock, Receipt: &agents.Receipt{Call: c}}}}
		}
		reject(calls)
		if protocol == providers.ChatCompletions {
			reject(agents.Message{Role: "user", Content: []agents.Block{{Kind: agents.ImageBlock, FileID: "file-img"}}})
			reject(agents.Message{Role: "user", Content: []agents.Block{text, {Kind: agents.FileBlock, URL: "https://example.invalid/doc", MediaType: "application/pdf"}}})
			reject(agents.Message{Role: "user", Content: []agents.Block{{Kind: agents.FileBlock, FileID: "file-text", MediaType: "text/plain"}}})
			reject(agents.Message{Role: "assistant", Content: []agents.Block{calls.Content[0], text}}, result())
		}
		for _, input := range []string{"", "[1]", `{"bad":}`, `{"x":1,"x":2}`} {
			c.Input = input
			reject(calls, result())
		}
	}
}
