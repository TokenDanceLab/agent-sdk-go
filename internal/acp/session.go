package acp

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"

	"github.com/TokenDanceLab/agent-sdk-go"
	bolt "go.etcd.io/bbolt"
)

type session struct {
	project    string
	root       *os.Root
	lastCreate *creation
	db         *bolt.DB
	history    agents.Conversation
	cancel     context.CancelFunc // owned by the input loop
	running    bool
}

func (s *server) open(r request) {
	create := r.Method == "session/new"
	if !create && s.cfg.SessionDir == "" {
		s.fail(r.ID, -32601, "Method not found")
		return
	}
	var p struct {
		ID         string           `json:"sessionId"`
		Cwd        string           `json:"cwd"`
		Servers    []jsontext.Value `json:"mcpServers"`
		Additional []jsontext.Value `json:"additionalDirectories"`
		System     jsontext.Value   `json:"systemPrompt"`
	}
	if json.Unmarshal(r.Params, &p) != nil || !filepath.IsAbs(p.Cwd) || len(p.Servers) != 0 || len(p.Additional) != 0 ||
		(p.System != nil && p.System.Kind() != jsontext.KindNull) || (!create && p.ID == "") {
		s.fail(r.ID, -32602, "Expected one absolute cwd and no MCP servers or custom system prompt")
		return
	}
	id := p.ID
	if create {
		id = rand.Text()
	}
	if s.sessions[id] != nil {
		s.fail(r.ID, -32600, "Session already open")
		return
	}
	root, err := os.OpenRoot(p.Cwd)
	if err != nil {
		s.fail(r.ID, -32602, "Cannot open cwd as a directory")
		return
	}
	sess := &session{root: root}
	var history []transcriptTurn
	if s.cfg.SessionDir != "" {
		history, err = s.cfg.attach(sess, id, create)
		if err != nil {
			sess.close()
			if create {
				s.fail(r.ID, -32603, "Cannot create a private session for this directory")
			} else {
				s.fail(r.ID, -32002, "Session unavailable for this directory or configuration")
			}
			return
		}
	}
	s.sessions[id] = sess
	switch {
	case create:
		s.send(object{"id": r.ID, "result": object{"sessionId": id}})
	case r.Method == "session/load" && len(history) > 0:
		// Drain notifications before acknowledging load. The input loop remains
		// free to observe EOF even if the client stops reading a large history.
		sess.running = true
		s.workers.Go(func() {
			for _, turn := range history {
				if err := turn.replay(func(event object) error { return s.update(s.ctx, id, event) }); err != nil {
					return
				}
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			sess.running = false
			s.send(object{"id": r.ID, "result": sess.restored()})
		})
	default:
		s.send(object{"id": r.ID, "result": sess.restored()})
	}
}

func (s *server) update(ctx context.Context, id string, event object) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.send(object{"method": "session/update", "params": object{"sessionId": id, "update": event}})
	return s.err
}

// Creation effects outlive a canceled prompt. Report their final state
// while the connection is open, even if cancellation won the next turn.
func (s *server) finishTool(ctx context.Context, sessionID string, tool toolNotice, status string) {
	if tool.Name == createTool {
		ctx = s.ctx
	}
	s.update(ctx, sessionID, tool.finish(status))
}

func chunk(kind, text string) object {
	return object{"sessionUpdate": kind, "content": object{"type": "text", "text": text}}
}

func (n toolNotice) start() object {
	if n.Name == createTool {
		return object{"sessionUpdate": "tool_call", "toolCallId": n.ID, "title": "Create Go file", "kind": "edit", "status": "pending"}
	}
	return object{"sessionUpdate": "tool_call", "toolCallId": n.ID, "title": n.Name, "kind": n.Name, "status": "in_progress"}
}

func (n toolNotice) finish(status string) object {
	return object{"sessionUpdate": "tool_call_update", "toolCallId": n.ID, "status": status}
}

func (t transcriptTurn) replay(send func(object) error) error {
	if err := send(chunk("user_message_chunk", t.Question)); err != nil {
		return err
	}
	for _, tool := range t.Tools {
		if tool.Preamble != "" {
			if err := send(chunk("agent_message_chunk", tool.Preamble)); err != nil {
				return err
			}
		}
		if err := send(tool.start()); err != nil {
			return err
		}
		if err := send(tool.finish("completed")); err != nil {
			return err
		}
	}
	return send(chunk("agent_message_chunk", t.Answer))
}
