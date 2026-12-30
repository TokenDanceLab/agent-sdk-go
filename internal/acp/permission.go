package acp

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
)

var (
	errRefused  = errors.New("creation was not authorized")
	errCanceled = errors.New("creation canceled")
)

type permission struct {
	Outcome struct {
		Kind   string `json:"outcome"`
		Option string `json:"optionId"`
	} `json:"outcome"`
}

// Replies are consumed once. Unknown IDs include late replies after a cancel.
func (s *server) answerPermission(r request) {
	var id string
	if json.Unmarshal(r.ID, &id) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := s.approvals[id]
	if ch == nil {
		return
	}
	delete(s.approvals, id)
	var answer permission
	if r.Error != nil || json.Unmarshal(r.Result, &answer) != nil {
		answer = permission{}
	}
	ch <- answer
}

func (s *server) authorize(ctx context.Context, sessionID string, tool toolNotice, dir string, file newFile) error {
	requestID, allow := rand.Text(), rand.Text()
	reply := make(chan permission, 1)
	path := filepath.Join(dir, file.Path)
	s.mu.Lock()
	if s.approvals == nil {
		s.approvals = make(map[string]chan permission)
	}
	s.approvals[requestID] = reply
	if ctx.Err() == nil {
		s.send(object{"method": "session/request_permission", "id": requestID, "params": object{
			"sessionId": sessionID,
			"toolCall": object{
				"toolCallId": tool.ID, "kind": "edit", "title": "Create " + file.Path, "status": "pending",
				"locations": []object{{"path": path}},
				"content":   []object{{"type": "diff", "path": path, "oldText": nil, "newText": file.Content}},
			},
			"options": []object{
				{"kind": "allow_once", "name": "Create file", "optionId": allow},
				{"kind": "reject_once", "name": "Reject", "optionId": rand.Text()},
			},
		}})
	}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.approvals, requestID); s.mu.Unlock() }()
	select {
	case <-ctx.Done():
		return errCanceled
	case answer := <-reply:
		if answer.Outcome.Kind == "cancelled" {
			return errCanceled
		}
		if answer.Outcome.Kind != "selected" || answer.Outcome.Option != allow {
			return errRefused
		}
		return nil
	}
}

func (s *server) create(ctx context.Context, sess *session, id string, tool toolNotice, file newFile) (string, error) {
	if !s.cfg.AllowCreate || sess.db == nil || !sess.canCreate(file) {
		return "", errors.Join(agents.ErrDenied, errRefused)
	}
	ctx, stop := context.WithTimeout(ctx, 2*time.Minute)
	defer stop()
	if err := s.authorize(ctx, id, tool, sess.root.Name(), file); err != nil {
		return "", errors.Join(agents.ErrDenied, err)
	}
	if ctx.Err() != nil {
		return "", errors.Join(agents.ErrDenied, errCanceled)
	}
	if !sess.canCreate(file) {
		return "", errors.Join(agents.ErrDenied, errRefused)
	}
	if err := s.update(ctx, id, tool.finish("in_progress")); err != nil {
		return "", errors.Join(agents.ErrDenied, errCanceled)
	}
	if err := sess.create(ctx, tool.ID, file); err != nil {
		return "", err
	}
	return "Created " + file.Path, nil
}
