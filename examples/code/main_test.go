package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/internal/gotools"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func TestOfflineProject(t *testing.T) {
	var buf bytes.Buffer
	if err := demo(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	output := buf.String()
	if !strings.Contains(output, "orders.go:5:") || !strings.Contains(output, "return packs <= available") || !strings.Contains(output, "Already formatted.") {
		t.Fatal(output)
	}
}

func TestGoTools(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	p := gotools.Project{Root: root}
	src := "package demo\nfunc findMe(){}\n"
	for _, path := range []string{"sample.go", ".hidden.go", "key.txt"} {
		if err := root.WriteFile(path, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.WriteFile("large.go", make([]byte, 32769), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../sample.go", "/sample.go", ".hidden.go", "key.txt", "x\\sample.go"} {
		if _, err := p.Read(t.Context(), gotools.FileArg{Path: path}); !errors.Is(err, agents.ErrDenied) {
			t.Errorf("read %s: %v", path, err)
		}
	}
	for _, path := range []string{"missing.go", "large.go"} {
		var te *agents.ToolError
		if _, err := p.Read(t.Context(), gotools.FileArg{Path: path}); !errors.As(err, &te) || errors.Is(err, agents.ErrDenied) {
			t.Errorf("expected recoverable error for %s, got %v", path, err)
		}
	}
	var te *agents.ToolError
	if _, err := p.Search(t.Context(), gotools.SearchArg{Text: "   "}); !errors.As(err, &te) || errors.Is(err, agents.ErrDenied) {
		t.Errorf("expected recoverable error for blank search, got %v", err)
	}
	if got, err := p.Search(t.Context(), gotools.SearchArg{Text: "findMe"}); err != nil || got != "sample.go:2: func findMe(){}" {
		t.Fatal(got, err)
	}
	got, err := project{root}.format(t.Context(), gotools.FileArg{Path: "sample.go"})
	if err != nil || got != "Formatting changes needed." {
		t.Fatal(got, err)
	}
	if output, err := root.ReadFile("sample.go"); err != nil || string(output) != src {
		t.Fatal("gofmt modified source")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Search(ctx, gotools.SearchArg{Text: "sample"}); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	outside := filepath.Join(t.TempDir(), "other.go")
	if err := os.WriteFile(outside, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.go")); err == nil {
		if _, err := p.Read(t.Context(), gotools.FileArg{Path: "link.go"}); !errors.Is(err, agents.ErrDenied) {
			t.Fatal("read symlink")
		}
	} else {
		t.Logf("host could not create a symlink: %v", err)
	}
}

func streamReply(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", text)
	fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n", text)
}

func TestSession(t *testing.T) {
	for _, mode := range []string{"steer", "cancel", "model"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			first := make(chan struct{})
			release := make(chan struct{})
			var calls atomic.Int32
			var requestMu sync.Mutex
			var requests []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				requestMu.Lock()
				requests = append(requests, string(b))
				requestMu.Unlock()
				if calls.Add(1) == 1 {
					close(first)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					case <-ctx.Done():
						return
					}
					if mode == "steer" {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprint(w, `event: response.completed
data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"s1","name":"read","arguments":"{}"}]}}`+"\n\n")
						return
					}
					if mode == "cancel" {
						return
					}
					streamReply(w, "first answer")
					return
				}
				streamReply(w, "second answer")
			}))
			defer srv.Close()
			var buf bytes.Buffer
			s := session{cfg: providers.Config{BaseURL: srv.URL + "/v1", Model: "first-model", Protocol: providers.Responses}, out: &buf,
				tools: []providers.Function{providers.Func("read", "", func(context.Context, struct{}) (string, error) {
					t.Error("superseded tool ran")
					return "oops", nil
				})}}
			lines := make(chan string)
			signals := make(chan os.Signal)
			done := make(chan error, 1)
			go func() { done <- s.chat(lines, signals) }()
			send := func(line string) {
				select {
				case lines <- line:
				case <-ctx.Done():
					t.Fatal("blocked sending", line)
				}
			}
			send("check source")
			select {
			case <-first:
			case <-ctx.Done():
				t.Fatal("missing first request")
			}
			switch mode {
			case "steer":
				send("stop reading")
				// The second line is a barrier. The first correction has entered the queue.
				send("")
			case "cancel":
				signals <- os.Interrupt
				send("/resume")
			case "model":
				send("/model second-model")
				send("what else")
			}
			if mode != "cancel" {
				close(release)
			}
			close(lines)
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("blocked completing")
			}
			requestMu.Lock()
			defer requestMu.Unlock()
			if len(requests) != 2 || len(s.thread.Context().Exchanges) == 0 || strings.Count(buf.String(), "second answer") != 1 {
				t.Fatalf("requests=%d history=%v out=%s", len(requests), s.thread.Context().Exchanges, buf.String())
			}
			var r struct {
				Model string
				Input json.RawMessage
			}
			if err := json.Unmarshal([]byte(requests[1]), &r); err != nil {
				t.Fatal(err)
			}
			input := string(r.Input)
			switch mode {
			case "steer":
				if !strings.Contains(input, "stop reading") || !strings.Contains(input, "user_correction") {
					t.Error(input)
				}
			case "cancel":
				if !strings.Contains(input, "check source") || s.thread.Pending() != nil || len(s.thread.Context().Exchanges) != 1 {
					t.Error(input)
				}
			case "model":
				if r.Model != "second-model" || !strings.Contains(input, "first answer") || !strings.Contains(input, "what else") || len(s.thread.Context().Exchanges) != 2 {
					t.Error(input)
				}
			}
		})
	}
}

func TestBranchCommands(t *testing.T) {
	var summaries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "private-answer") || !strings.Contains(string(b), "public-answer") {
			t.Error("wrong summary context")
		}
		summaries.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"short"}]}]}`)
	}))
	defer srv.Close()
	var out bytes.Buffer
	s := session{thread: new(agents.Session), out: &out, cfg: providers.Config{Protocol: providers.Responses, Model: "fixture", BaseURL: srv.URL + "/v1"}}
	a := agents.Agent{Model: func(_ context.Context, t agents.Turn) (agents.Step, error) {
		return agents.Step{Text: t.Prompt + "-answer" + strings.Repeat("x", 33000)}, nil
	}}
	for _, q := range []string{"public", "private"} {
		if _, err := s.thread.Run(t.Context(), a, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{"/switch 1", "/compact", "/tree"} {
		if err := s.command(c); err != nil {
			t.Fatal(err)
		}
	}
	if s.thread.Context().Summary != "short" || summaries.Load() != 1 || !strings.Contains(out.String(), "* 3 <- 1") {
		t.Fatalf("wrong head: %s", out.String())
	}
	if err := s.command("/clear"); err != nil || s.thread.Head() != 0 || len(s.thread.Entries()) != 3 {
		t.Fatal("clear lost history", err)
	}
	if err := s.command("/switch 2"); err != nil || len(s.thread.Context().Exchanges) != 2 {
		t.Fatal(err)
	}
}
