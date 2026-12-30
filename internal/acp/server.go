// Package acp connects a newline-delimited ACP v1 stream to the SDK.
package acp

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

type Config struct {
	SessionDir  string
	AllowCreate bool
	Offline     bool
	Protocol    providers.Protocol
}

type object map[string]any

type request struct {
	Version string         `json:"jsonrpc"`
	ID      jsontext.Value `json:"id"`
	Method  string         `json:"method"`
	Params  jsontext.Value `json:"params"`
	Result  jsontext.Value `json:"result"`
	Error   jsontext.Value `json:"error"`
}

type server struct {
	cfg       Config
	ctx       context.Context
	stop      context.CancelFunc
	sessions  map[string]*session
	approvals map[string]chan permission
	workers   sync.WaitGroup

	// Serialize requests and output. Cancellation must not wait for stdout.
	mu      sync.Mutex
	out     chan object
	written chan error
	err     error
}

func (c Config) Serve(in io.Reader, out io.Writer) error {
	if c.AllowCreate && (c.Offline || c.SessionDir == "") {
		return errors.New("--allow-create requires --session-dir and a configured provider")
	}
	if c.SessionDir != "" {
		dir, err := storagePath(c.SessionDir)
		if err != nil {
			return errSessionDir
		}
		c.SessionDir = dir
	}
	ctx, stop := context.WithCancel(context.Background())
	s := server{cfg: c, ctx: ctx, stop: stop, out: make(chan object), written: make(chan error, 1)}
	// A client can stop draining stdout before closing stdin. Keep the OS
	// write off the prompt goroutine so EOF can still stop the run.
	go func() {
		enc := jsontext.NewEncoder(out)
		for msg := range s.out {
			s.written <- json.MarshalEncode(enc, msg)
		}
	}()
	defer close(s.out)
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 4<<20)
	for lines.Scan() {
		s.handle(lines.Bytes())
		if ctx.Err() != nil {
			break
		}
	}
	stop()
	s.workers.Wait()
	for _, sess := range s.sessions {
		sess.close()
	}
	return errors.Join(lines.Err(), s.err)
}

func (s *server) send(msg object) {
	if s.ctx.Err() != nil {
		return
	}
	msg["jsonrpc"] = "2.0"
	s.out <- msg
	select {
	case s.err = <-s.written:
		if s.err != nil {
			s.stop()
		}
	case <-s.ctx.Done():
	}
}

func (s *server) fail(id any, code int, message string) {
	s.send(object{"id": id, "error": object{"code": code, "message": message}})
}

func (s *server) handle(line []byte) {
	var r request
	err := json.Unmarshal(line, &r)
	if err == nil && r.Version == "2.0" && r.Method == "" && r.ID != nil && (r.Result != nil || r.Error != nil) {
		s.answerPermission(r)
		return
	}
	if err == nil && r.ID == nil && r.Version == "2.0" && r.Method != "" {
		// Notifications never receive a response, including unknown ones.
		var p struct {
			ID string `json:"sessionId"`
		}
		if r.Method == "session/cancel" && json.Unmarshal(r.Params, &p) == nil {
			if sess := s.sessions[p.ID]; sess != nil && sess.cancel != nil {
				sess.cancel()
			}
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if !jsontext.Value(line).IsValid() {
			s.fail(nil, -32700, "Parse error")
		} else {
			s.fail(nil, -32600, "Invalid request")
		}
		return
	}
	switch r.ID.Kind() {
	case jsontext.KindNull, jsontext.KindString, jsontext.KindNumber:
	default:
		s.fail(nil, -32600, "Invalid request ID")
		return
	}
	if r.Version != "2.0" || r.Method == "" {
		s.fail(nil, -32600, "Invalid request")
		return
	}
	if r.Method != "initialize" && s.sessions == nil {
		s.fail(r.ID, -32600, "Initialize first")
		return
	}
	switch r.Method {
	case "initialize":
		var p struct {
			Version uint16 `json:"protocolVersion"`
		}
		if s.sessions != nil {
			s.fail(r.ID, -32600, "Already initialized")
			return
		}
		if json.Unmarshal(r.Params, &p) != nil || p.Version == 0 {
			s.fail(r.ID, -32602, "Expected protocolVersion")
			return
		}
		s.sessions = make(map[string]*session)
		caps := object{"loadSession": false}
		if s.cfg.SessionDir != "" {
			caps["loadSession"] = true
			caps["sessionCapabilities"] = object{"resume": object{}}
		}
		version := "(devel)"
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
			version = info.Main.Version
		}
		s.send(object{"id": r.ID, "result": object{
			"protocolVersion": 1, "agentCapabilities": caps,
			"agentInfo":   object{"name": "tdagent", "version": version},
			"authMethods": []string{},
		}})
	case "session/new", "session/load", "session/resume":
		s.open(r)
	case "session/prompt":
		var p struct {
			ID     string  `json:"sessionId"`
			Prompt []block `json:"prompt"`
		}
		if json.Unmarshal(r.Params, &p) != nil {
			s.fail(r.ID, -32602, "Invalid prompt parameters")
			return
		}
		sess := s.sessions[p.ID]
		if sess == nil {
			s.fail(r.ID, -32002, "Session not found")
			return
		}
		if sess.db != nil && !sess.present() {
			s.fail(r.ID, -32002, "Session directory changed")
			return
		}
		if sess.running {
			s.fail(r.ID, -32600, "A prompt is already running in this session")
			return
		}
		prompt := promptText(p.Prompt)
		if strings.TrimSpace(prompt) == "" {
			s.fail(r.ID, -32602, "Expected text or resource links")
			return
		}
		ctx, cancel := context.WithCancel(s.ctx)
		sess.cancel = cancel
		sess.running = true
		s.workers.Go(func() {
			defer cancel()
			s.prompt(ctx, sess, r.ID, p.ID, prompt)
		})
	default:
		s.fail(r.ID, -32601, "Method not found")
	}
}

type block struct {
	Type string  `json:"type"`
	Text *string `json:"text"`
	Name string  `json:"name"`
	URI  string  `json:"uri"`
}

func promptText(blocks []block) string {
	var parts []string
	for _, b := range blocks {
		switch {
		case b.Type == "text" && b.Text != nil:
			parts = append(parts, *b.Text)
		case b.Type == "resource_link" && b.Name != "" && b.URI != "":
			// A reference is context, never authority to fetch a URI.
			parts = append(parts, b.Name+" ("+b.URI+")")
		default:
			return ""
		}
	}
	return strings.Join(parts, "\n")
}
