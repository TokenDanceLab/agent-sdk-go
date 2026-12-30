package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func privateDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	return d
}

func persistent(t *testing.T, endpoint, dir string, args ...string) *peer {
	t.Helper()
	p := launch(t, endpoint, append([]string{"--session-dir", dir}, args...)...)
	p.send(1, "initialize", obj{"protocolVersion": 1, "clientCapabilities": obj{}})
	caps := p.next(1).Result.AgentCapabilities
	if caps.LoadSession == nil || !*caps.LoadSession || caps.SessionCapabilities.Resume == nil {
		t.Fatal(p.out.Text())
	}
	return p
}

func (p *peer) restore(method, id, dir string) {
	p.t.Helper()
	p.send(2, "session/"+method, obj{"cwd": dir, "sessionId": id, "mcpServers": []any{}})
}

func (p *peer) restored() {
	p.t.Helper()
	if e := p.next(2).Error; e != nil {
		p.t.Fatal(e)
	}
}

func (p *peer) rejected() {
	p.t.Helper()
	if e := p.next(2).Error; e == nil {
		p.t.Fatalf("unexpected success %s", p.out.Text())
	}
}

func TestPersistentACP(t *testing.T) {
	state, project := privateDir(t), t.TempDir()
	var id string
	t.Run("create", func(t *testing.T) {
		p := persistent(t, "", state, "--offline")
		id = p.session(project)
		p.prompt(3, id, "first")
		if p.chunk(id) != "Offline: " || p.chunk(id) != "first" {
			t.Fatal(p.out.Text())
		}
		p.stop(3, "end_turn")
		p.prompt(4, id, "skip me")
		p.chunk(id)
		p.send(0, "session/cancel", obj{"sessionId": id})
		p.stop(4, "cancelled")
		t.Run("exclusive", func(t *testing.T) {
			other := persistent(t, "", state, "--offline")
			other.restore("resume", id, project)
			other.rejected()
		})
	})
	if err := os.WriteFile(filepath.Join(project, "new.go"), []byte("package demo"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("load", func(t *testing.T) {
		p := persistent(t, "", state, "--offline")
		p.restore("load", id, project)
		m := p.next(0).Params
		if m.SessionID != id || m.Update.SessionUpdate != "user_message_chunk" || m.Update.Content.Text != "first" || p.chunk(id) != "Offline: first" {
			t.Fatal(p.out.Text())
		}
		p.restored()
		p.prompt(3, id, "next")
		if p.chunk(id) != "Offline: " || p.chunk(id) != "next" {
			t.Fatal(p.out.Text())
		}
		p.stop(3, "end_turn")
	})
	t.Run("resume", func(t *testing.T) {
		p := persistent(t, "", state, "--offline")
		p.restore("resume", id, project)
		p.restored()
		p.restore("load", id, project)
		p.rejected()
		p.prompt(3, id, "third")
		if p.chunk(id) != "Offline: " || p.chunk(id) != "third" {
			t.Fatal(p.out.Text())
		}
		p.stop(3, "end_turn")
	})
	t.Run("scope", func(t *testing.T) {
		p := persistent(t, "", state, "--offline")
		for _, bad := range []string{"", "../other", strings.Repeat("A", len(id))} {
			p.restore("load", bad, project)
			p.rejected()
		}
		p.restore("load", id, t.TempDir())
		p.rejected()
		for _, param := range []string{"systemPrompt", "additionalDirectories", "mcpServers"} {
			p.send(2, "session/load", obj{"sessionId": id, "cwd": project, param: []string{project}})
			p.rejected()
		}
		p.send(2, "session/new", obj{"cwd": state})
		p.rejected()
		q := persistent(t, "", state)
		q.restore("load", id, project)
		q.rejected()
		if entries, err := os.ReadDir(state); err != nil || len(entries) != 1 {
			t.Fatal(entries, err)
		}
	})
	t.Run("different storage profile", func(t *testing.T) {
		dst := privateDir(t)
		files, err := os.ReadDir(state)
		if err != nil || len(files) != 1 {
			t.Fatal(files, err)
		}
		name := files[0].Name()
		raw, err := os.ReadFile(filepath.Join(state, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
		p := persistent(t, "", dst, "--offline")
		p.restore("load", id, project)
		p.rejected()
	})
	t.Run("moved and replaced", func(t *testing.T) {
		moved := project + "-renamed"
		if err := os.Rename(project, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(project, 0700); err != nil {
			t.Fatal(err)
		}
		p := persistent(t, "", state, "--offline")
		for _, path := range []string{moved, project} {
			p.restore("resume", id, path)
			p.rejected()
		}
	})
}

func TestRecoverEmptySession(t *testing.T) {
	state, project := privateDir(t), t.TempDir()
	var id string
	t.Run("disconnect", func(t *testing.T) {
		p := persistent(t, "", state, "--offline")
		id = p.session(project)
		p.prompt(3, id, "discard on exit")
		p.chunk(id)
	})
	p := persistent(t, "", state, "--offline")
	p.restore("load", id, project)
	p.restored()
}

func TestRestoreToolHistory(t *testing.T) {
	state, project := privateDir(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "sample.go"), []byte("package filemarker"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		data := string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		n := calls.Add(1)
		switch n {
		case 1:
			fmt.Fprint(w, "event: response.completed\n"+`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"read1","name":"read","arguments":"{\"path\":\"sample.go\"}"}]}}`+"\n\n")
			return
		case 2:
			if !strings.Contains(data, "filemarker") {
				t.Error("missing tool output")
			}
		case 3:
			if strings.Count(data, "inspect-once") != 1 || strings.Count(data, "saved-answer") != 1 || strings.Contains(data, "filemarker") || !strings.Contains(data, "follow-up") {
				t.Error("incorrect restored context")
			}
		default:
			t.Error("unexpected provider request")
		}
		reply := "saved-answer"
		if n == 3 {
			reply = "continued"
		}
		fmt.Fprintf(w, "event: response.completed\n"+`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}}`+"\n\n", reply)
	}))
	t.Cleanup(srv.Close)
	var id, tool string
	t.Run("save", func(t *testing.T) {
		p := persistent(t, srv.URL, state)
		id = p.session(project)
		p.prompt(3, id, "inspect-once")
		tool = p.next(0).Params.Update.ToolCallID
		if tool == "" || p.next(0).Params.Update.Status != "completed" || p.chunk(id) != "saved-answer" {
			t.Fatal(p.out.Text())
		}
		p.stop(3, "end_turn")
	})
	t.Run("target changed", func(t *testing.T) {
		p := persistent(t, srv.URL+"/other", state)
		p.restore("resume", id, project)
		p.rejected()
	})
	t.Run("load", func(t *testing.T) {
		p := persistent(t, srv.URL, state)
		p.restore("load", id, project)
		for _, kind := range []string{"user_message_chunk", "tool_call", "tool_call_update", "agent_message_chunk"} {
			e := p.next(0).Params
			if e.SessionID != id || e.Update.SessionUpdate != kind || (strings.HasPrefix(kind, "tool") && e.Update.ToolCallID != tool) {
				t.Fatal(p.out.Text())
			}
		}
		p.restored()
		if calls.Load() != 2 {
			t.Fatal("load invoked the provider")
		}
	})
	t.Run("resume", func(t *testing.T) {
		p := persistent(t, srv.URL, state)
		p.restore("resume", id, project)
		p.restored()
		p.prompt(3, id, "follow-up")
		if p.chunk(id) != "continued" {
			t.Fatal(p.out.Text())
		}
		p.stop(3, "end_turn")
	})
	if calls.Load() != 3 {
		t.Fatal(calls.Load())
	}
	files, err := os.ReadDir(state)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	raw, err := os.ReadFile(filepath.Join(state, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"filemarker", "fixture-key", srv.URL, "read1"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("unneeded data persisted: %q", forbidden)
		}
	}
}
