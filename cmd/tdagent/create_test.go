package main

import (
	"encoding/json"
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

const proposal = "package sample\n\nconst Count = 3\n"

type permissionRequest struct {
	ID, Method string
	Params     struct {
		SessionID string
		ToolCall  struct {
			ToolCallID, Status, Kind string
			Content                  []struct {
				Type, Path, NewText string
				OldText             *string
			}
		}
		Options []struct{ Kind, OptionID string }
	}
}

func (p *peer) requestPermission(session, dir string) permissionRequest {
	p.t.Helper()
	m := p.next(0).Params
	if m.SessionID != session || m.Update.SessionUpdate != "tool_call" || m.Update.Kind != "edit" || m.Update.Status != "pending" {
		p.t.Fatal(m)
	}
	var perm permissionRequest
	if !p.out.Scan() || json.Unmarshal(p.out.Bytes(), &perm) != nil || perm.ID == "" || perm.Method != "session/request_permission" || perm.Params.SessionID != session {
		p.t.Fatal(p.out.Text())
	}
	call := perm.Params.ToolCall
	if call.ToolCallID != m.Update.ToolCallID || call.Kind != "edit" || call.Status != "pending" || len(call.Content) != 1 {
		p.t.Fatal(perm)
	}
	diff := call.Content[0]
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		p.t.Fatal(err)
	}
	if diff.Type != "diff" || diff.Path != filepath.Join(dir, "count.go") || diff.OldText != nil || diff.NewText != proposal {
		p.t.Fatal(diff)
	}
	if opts := perm.Params.Options; len(opts) != 2 || opts[0].Kind != "allow_once" || opts[1].Kind != "reject_once" || opts[0].OptionID == "" || opts[0].OptionID == opts[1].OptionID {
		p.t.Fatal(opts)
	}
	if _, err := os.Lstat(diff.Path); !os.IsNotExist(err) {
		p.t.Fatal("write before permission", err)
	}
	return perm
}

func (p *peer) reply(id, option string) {
	p.t.Helper()
	outcome := obj{"outcome": "cancelled"}
	if option != "" {
		outcome = obj{"outcome": "selected", "optionId": option}
	}
	if err := json.NewEncoder(p.in).Encode(obj{"jsonrpc": "2.0", "id": id, "result": obj{"outcome": outcome}}); err != nil {
		p.t.Fatal(err)
	}
}

func creationFixture(t *testing.T, enabled bool) (string, *atomic.Int32) {
	t.Helper()
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "create_go_file") != enabled {
			t.Error("unexpected tool selection")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		n := count.Add(1)
		if n == 1 || !strings.Contains(string(b), "function_call_output") {
			input, _ := json.Marshal(obj{"path": "count.go", "content": proposal})
			fmt.Fprintf(w, "event: response.completed\n"+`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"provider_1","name":"create_go_file","arguments":%q}]}}`+"\n\n", string(input))
			return
		}
		if n != 2 || !strings.Contains(string(b), "function_call_output") {
			t.Error("unexpected follow-up")
		}
		fmt.Fprint(w, "event: response.completed\n"+`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"created"}]}]}}`+"\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &count
}

func TestCreatePermission(t *testing.T) {
	for _, mode := range []string{"approve", "deny", "stale", "cancel", "late reply", "wrong option", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			state, dir := privateDir(t), t.TempDir()
			endpoint, count := creationFixture(t, true)
			if mode == "disconnect" {
				t.Cleanup(func() {
					if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
						t.Error("wrote on disconnect", entries, err)
					}
				})
			}
			p := persistent(t, endpoint, state, "--allow-create")
			id := p.session(dir)
			p.prompt(3, id, "Create a file")
			req := p.requestPermission(id, dir)
			path := filepath.Join(dir, "count.go")
			choice := req.Params.Options[0].OptionID
			reason := "refusal"
			expected := ""
			switch mode {
			case "deny":
				choice = req.Params.Options[1].OptionID
			case "cancel":
				choice = ""
				reason = "cancelled"
			case "late reply":
				p.send(0, "session/cancel", obj{"sessionId": id})
				reason = "cancelled"
			case "wrong option":
				choice = "allow_once"
			case "stale":
				expected = "package existing"
				if err := os.WriteFile(path, []byte(expected), 0600); err != nil {
					t.Fatal(err)
				}
			case "approve":
				expected = proposal
				reason = "end_turn"
			case "disconnect":
				return
			}
			p.reply("unrelated", req.Params.Options[0].OptionID)
			p.reply(req.ID, choice)
			if mode == "approve" {
				if p.next(0).Params.Update.Status != "in_progress" || p.next(0).Params.Update.Status != "completed" || p.chunk(id) != "created" {
					t.Fatal(p.out.Text())
				}
			} else if p.next(0).Params.Update.Status != "failed" {
				t.Fatal(p.out.Text())
			}
			p.stop(3, reason)
			if mode == "approve" && count.Load() != 2 || mode != "approve" && count.Load() != 1 {
				t.Fatal(count.Load())
			}
			data, err := os.ReadFile(path)
			if expected == "" && !os.IsNotExist(err) || expected != "" && (err != nil || string(data) != expected) {
				t.Fatal(string(data), err)
			}
			files, _ := os.ReadDir(dir)
			if len(files) > 0 && expected == "" || len(files) > 1 {
				t.Fatal(files)
			}
		})
	}
}

func TestReadOnlyByDefault(t *testing.T) {
	endpoint, count := creationFixture(t, false)
	dir := t.TempDir()
	p := launch(t, endpoint)
	p.init()
	id := p.session(dir)
	p.prompt(3, id, "create")
	if p.next(3).Error == nil {
		t.Fatal(p.out.Text())
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 || count.Load() != 1 {
		t.Fatal(files, err, count.Load())
	}
}

func TestCreateGrantsAreNotInterchangeable(t *testing.T) {
	endpoint, count := creationFixture(t, true)
	p := persistent(t, endpoint, privateDir(t), "--allow-create")
	a, b := t.TempDir(), t.TempDir()
	first, second := p.session(a), p.session(b)
	p.prompt(3, first, "create")
	one := p.requestPermission(first, a)
	p.prompt(4, second, "create")
	two := p.requestPermission(second, b)
	p.reply(one.ID, two.Params.Options[0].OptionID)
	if p.next(0).Params.Update.Status != "failed" {
		t.Fatal(p.out.Text())
	}
	p.stop(3, "refusal")
	p.reply(one.ID, one.Params.Options[0].OptionID)
	p.reply(two.ID, one.Params.Options[0].OptionID)
	if p.next(0).Params.Update.Status != "failed" {
		t.Fatal(p.out.Text())
	}
	p.stop(4, "refusal")
	for _, dir := range []string{a, b} {
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 0 || count.Load() != 2 {
			t.Fatal(files, err, count.Load())
		}
	}
}
