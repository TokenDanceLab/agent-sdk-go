package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Re-exec the command in a child with real pipes, including under go test -race.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "acp" {
		main()
		return
	}
	os.Exit(m.Run())
}

type obj map[string]any
type frame struct {
	JSONRPC, Method string
	ID              *int
	Error           *struct {
		Code    int
		Message string
	}
	Result struct {
		ProtocolVersion   int
		AgentInfo         struct{ Name, Version string }
		AgentCapabilities struct {
			LoadSession         *bool
			SessionCapabilities struct{ Resume *struct{} }
		}
		SessionID, StopReason string
	}
	Params struct {
		SessionID string
		Update    struct {
			SessionUpdate, ToolCallID, Kind, Status string
			Content                                 struct{ Type, Text string }
		}
	}
}

type peer struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Scanner
	dir string
}

func launch(t *testing.T, endpoint string, args ...string) *peer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"acp"}, args...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "AGENT_BASE_URL=", "AGENT_MODEL=", "AGENT_API_KEY=", "GORACE=atexit_sleep_ms=0")
	if endpoint != "" {
		cmd.Env = append(cmd.Env, "AGENT_BASE_URL="+endpoint+"/v1", "AGENT_MODEL=mock", "AGENT_API_KEY=fixture-key")
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &peer{t, in, bufio.NewScanner(out), cmd.Dir}
	t.Cleanup(func() {
		in.Close()
		for p.out.Scan() {
			t.Errorf("unexpected late stdout: %s", p.out.Text())
		}
		if err := cmd.Wait(); err != nil || stderr.Len() != 0 || p.out.Err() != nil {
			t.Errorf("child exit %v, stdout %v, stderr %q", err, p.out.Err(), stderr.String())
		}
	})
	return p
}

func (p *peer) send(id int, method string, params any) {
	p.t.Helper()
	req := obj{"jsonrpc": "2.0", "method": method, "params": params}
	if id != 0 {
		req["id"] = id
	}
	if err := json.NewEncoder(p.in).Encode(req); err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) next(id int) frame {
	p.t.Helper()
	var m frame
	if !p.out.Scan() {
		p.t.Fatal("missing protocol message", p.out.Err())
	}
	if err := json.Unmarshal(p.out.Bytes(), &m); err != nil || m.JSONRPC != "2.0" {
		p.t.Fatalf("invalid stdout %q: %v", p.out.Text(), err)
	}
	if id == 0 {
		if m.ID != nil || m.Method != "session/update" {
			p.t.Fatal(p.out.Text())
		}
	} else if m.ID == nil || *m.ID != id || m.Method != "" {
		p.t.Fatalf("wanted response %d, got %s", id, p.out.Text())
	}
	return m
}

func (p *peer) init() {
	p.t.Helper()
	p.send(1, "initialize", obj{"protocolVersion": 1, "clientCapabilities": obj{}})
	r := p.next(1).Result
	if r.ProtocolVersion != 1 || r.AgentInfo.Name != "tdagent" || r.AgentInfo.Version == "" ||
		r.AgentCapabilities.LoadSession == nil || *r.AgentCapabilities.LoadSession || r.AgentCapabilities.SessionCapabilities.Resume != nil {
		p.t.Fatal(p.out.Text())
	}
}

func (p *peer) session(cwd string) string {
	p.t.Helper()
	p.send(2, "session/new", obj{"cwd": cwd, "mcpServers": []any{}})
	id := p.next(2).Result.SessionID
	if id == "" {
		p.t.Fatal(p.out.Text())
	}
	return id
}

func (p *peer) prompt(id int, session, text string) {
	p.send(id, "session/prompt", obj{"sessionId": session, "prompt": []obj{{"type": "text", "text": text}}})
}

func (p *peer) chunk(session string) string {
	p.t.Helper()
	m := p.next(0).Params
	if m.SessionID != session || m.Update.SessionUpdate != "agent_message_chunk" || m.Update.Content.Type != "text" {
		p.t.Fatal(p.out.Text())
	}
	return m.Update.Content.Text
}

func (p *peer) stop(id int, reason string) {
	p.t.Helper()
	if p.next(id).Result.StopReason != reason {
		p.t.Fatal(p.out.Text())
	}
}

func TestOffline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("offline prompt contacted the provider")
	}))
	t.Cleanup(srv.Close)
	p := launch(t, srv.URL, "--offline")
	p.init()
	id := p.session(p.dir)
	const text = "echo 🐾\n> never.go"
	p.prompt(3, id, text)
	if p.chunk(id) != "Offline: " || p.chunk(id) != text {
		t.Fatal(p.out.Text())
	}
	p.stop(3, "end_turn")
	p.prompt(4, id, "cancel this")
	p.chunk(id)
	p.send(0, "session/cancel", obj{"sessionId": id})
	p.stop(4, "cancelled")
	p.send(5, "session/prompt", obj{"sessionId": id, "prompt": []obj{
		{"type": "text", "text": "check"},
		{"type": "resource_link", "name": "file", "uri": srv.URL},
	}})
	if p.chunk(id) != "Offline: " || p.chunk(id) != "check\nfile ("+srv.URL+")" {
		t.Fatal(p.out.Text())
	}
	p.stop(5, "end_turn")
	p.prompt(6, id, "disconnect")
	p.chunk(id)
	if files, err := os.ReadDir(p.dir); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	// Cleanup closes stdin mid-turn and checks for late output.
}

func TestInitializationAndErrors(t *testing.T) {
	p := launch(t, "")
	p.init()
	if files, err := os.ReadDir(p.dir); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	file := filepath.Join(p.dir, "regular.go")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", ".", file, filepath.Join(p.dir, "absent")} {
		p.send(2, "session/new", obj{"cwd": path})
		if e := p.next(2).Error; e == nil || e.Code != -32602 {
			t.Fatal(path, p.out.Text())
		}
	}
	p.send(2, "session/new", obj{"cwd": p.dir, "mcpServers": []obj{{"name": "example", "command": "unavailable"}}})
	if e := p.next(2).Error; e == nil || e.Code != -32602 {
		t.Fatal(p.out.Text())
	}
	id := p.session(p.dir)
	p.send(0, "unknown/notification", obj{})
	p.send(3, "session/load", obj{"sessionId": id})
	if e := p.next(3).Error; e == nil || e.Code != -32601 {
		t.Fatal(p.out.Text())
	}
	p.prompt(4, "unknown", "hello")
	if e := p.next(4).Error; e == nil || e.Code != -32002 {
		t.Fatal(p.out.Text())
	}
	p.send(5, "session/prompt", obj{"sessionId": id, "prompt": []obj{{"type": "image"}}})
	if e := p.next(5).Error; e == nil || e.Code != -32602 {
		t.Fatal(p.out.Text())
	}
	p.prompt(6, id, "hello")
	if e := p.next(6).Error; e == nil || e.Code != -32603 || !strings.Contains(e.Message, "AGENT_BASE_URL") {
		t.Fatal(p.out.Text())
	}
}

func TestProtocolFlag(t *testing.T) {
	for _, tc := range []struct{ protocol, path, stream string }{
		{"chat", "/v1/chat/completions", `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}

data: [DONE]

`},
		{"messages", "/v1/messages", `event: message_start
data: {"type":"message_start","message":{"type":"message","id":"m1","role":"assistant","content":[]}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}

event: message_stop
data: {"type":"message_stop"}

`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					t.Error(r.URL.Path)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, tc.stream)
			}))
			t.Cleanup(srv.Close)
			p := launch(t, srv.URL, "--protocol", tc.protocol)
			p.init()
			id := p.session(p.dir)
			p.prompt(3, id, "hello")
			if p.chunk(id) != "ok" {
				t.Fatal(p.out.Text())
			}
			p.stop(3, "end_turn")
		})
	}
}

func TestStopStreamingProvider(t *testing.T) {
	for _, mode := range []string{"cancel", "EOF"} {
		t.Run(mode, func(t *testing.T) {
			disconnected := make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"first\"}\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					disconnected <- struct{}{}
				case <-time.After(5 * time.Second):
					t.Error("provider did not disconnect")
				}
			}))
			t.Cleanup(srv.Close)
			p := launch(t, srv.URL)
			p.init()
			id := p.session(p.dir)
			p.prompt(3, id, "start")
			if p.chunk(id) != "first" {
				t.Fatal(p.out.Text())
			}
			p.prompt(4, id, "overlap")
			if e := p.next(4).Error; e == nil || e.Code != -32600 {
				t.Fatal(p.out.Text())
			}
			if mode == "cancel" {
				p.send(0, "session/cancel", obj{"sessionId": id})
			} else {
				p.in.Close()
			}
			select {
			case <-disconnected:
			case <-time.After(2 * time.Second):
				t.Fatal("upstream connection still active")
			}
			if mode == "cancel" {
				p.stop(3, "cancelled")
			}
		})
	}
}

func TestReadProject(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for path, src := range map[string]string{"project/main.go": "package localdemo", "outside.go": "package private"} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{"main.go", "../outside.go"}
	if err := os.Symlink(filepath.Join(dir, "outside.go"), filepath.Join(root, "link.go")); err == nil {
		paths = append(paths, "link.go")
	} else {
		t.Logf("host cannot create symlink: %v", err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer fixture-key" ||
			strings.Contains(body, "package private") || strings.Contains(body, "gofmt") {
			t.Errorf("unexpected provider request: %s %s", r.URL.Path, b)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		n := int(calls.Add(1))
		if n == 2 {
			if !strings.Contains(body, "package localdemo") {
				t.Error("missing tool receipt", body)
			}
			fmt.Fprint(w, `event: response.completed
data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"here"}]}]}}

`)
			return
		}
		if n > 2 {
			if !strings.Contains(body, "here") {
				t.Error("lost previous answer")
			}
			n--
		}
		if n > len(paths) {
			t.Error("extra provider call")
			return
		}
		fmt.Fprintf(w, `event: response.completed
data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"read1","name":"read","arguments":%q}]}}

`, fmt.Sprintf(`{"path":%q}`, paths[n-1]))
	}))
	t.Cleanup(srv.Close)
	p := launch(t, srv.URL)
	p.init()
	id := p.session(root)
	if calls.Load() != 0 {
		t.Fatal("provider called before a prompt")
	}
	for i, path := range paths {
		p.prompt(3+i, id, "inspect "+path)
		start := p.next(0).Params.Update
		end := p.next(0).Params.Update
		if start.SessionUpdate != "tool_call" || start.Kind != "read" || start.ToolCallID == "" ||
			end.SessionUpdate != "tool_call_update" || end.ToolCallID != start.ToolCallID {
			t.Fatal(start, end)
		}
		if i == 0 {
			if end.Status != "completed" || p.chunk(id) != "here" {
				t.Fatal(p.out.Text())
			}
			p.stop(3, "end_turn")
		} else if e := p.next(3 + i).Error; end.Status != "failed" || e == nil || e.Code != -32603 {
			t.Fatal(path, end, e)
		}
	}
}
