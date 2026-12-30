package acp

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/TokenDanceLab/agent-sdk-go"
	bolt "go.etcd.io/bbolt"
)

const (
	createTool = "create_go_file"
	maxCreate  = 32 << 10
)

type newFile struct {
	Path    string `json:"path" jsonschema:"New file name in the project root such as sample.go"`
	Content string `json:"content" jsonschema:"Complete UTF-8 source for the new file"`
}

var (
	fileName         = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*\.go$`)
	creationKey      = []byte("latest-creation")
	errUnknownCreate = errors.New("file creation could not be confirmed")
)

// One outstanding operation per session. The private record contains no
// source text. Keep it separate from the transcript, which can be canceled
// or lost after a successful write.
type creation struct {
	ID, Path, Identity string
	Digest             [32]byte
	Confirmed          bool
}

func (s *session) canCreate(file newFile) bool {
	if !fileName.MatchString(file.Path) || !filepath.IsLocal(file.Path) || len(file.Path) > 128 ||
		len(file.Content) == 0 || len(file.Content) > maxCreate || strings.ContainsRune(file.Content, 0) ||
		!s.present() || s.lastCreate != nil && !s.lastCreate.Confirmed {
		return false
	}
	_, err := s.root.Lstat(file.Path)
	return errors.Is(err, os.ErrNotExist)
}

func (s *session) saveCreate(op *creation) error {
	data, err := json.Marshal(op)
	if err != nil {
		return err
	}
	err = s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(turns)
		if op == nil {
			return b.Delete(creationKey)
		}
		return b.Put(creationKey, data)
	})
	if err == nil {
		s.lastCreate = op
	}
	return err
}

// A content match alone cannot prove which writer created a file.
func (s *session) matches(op creation, path string) bool {
	info, err := s.root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxCreate {
		return false
	}
	f, err := s.root.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(opened, info) {
		return false
	}
	id, err := fileIdentity(f)
	if err != nil || id != op.Identity {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCreate+1))
	return err == nil && sha256.Sum256(data) == op.Digest
}

// A crash on either side of Link never authorizes a second create.
func (s *session) reconcileCreate() error {
	if s.lastCreate == nil || s.lastCreate.Confirmed {
		return nil
	}
	op := *s.lastCreate
	if s.matches(op, op.Path) {
		op.Confirmed = true
		if err := s.saveCreate(&op); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) create(ctx context.Context, id string, file newFile) error {
	if err := s.publish(ctx, id, file); err != nil {
		return err
	}
	if s.reconcileCreate() != nil || !s.lastCreate.Confirmed {
		return errUnknownCreate
	}
	return nil
}

// publish makes the exact approved file visible without replacing any path.
// If the process exits after this returns, the stored intent is still pending.
func (s *session) publish(ctx context.Context, id string, file newFile) error {
	denied := errors.Join(agents.ErrDenied, errRefused)
	if ctx.Err() != nil {
		return errors.Join(agents.ErrDenied, errCanceled)
	}
	if !s.canCreate(file) {
		return denied
	}
	stage := ".tdagent-" + id
	f, err := s.root.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return denied
	}
	original, statErr := f.Stat()
	defer func() {
		if info, err := s.root.Lstat(stage); err == nil && statErr == nil && os.SameFile(original, info) {
			s.root.Remove(stage)
		}
	}()
	identity, err := fileIdentity(f)
	if err == nil && statErr == nil {
		_, err = f.WriteString(file.Content)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close(), statErr)
	if err != nil {
		return denied
	}
	op := &creation{ID: id, Path: file.Path, Identity: identity, Digest: sha256.Sum256([]byte(file.Content))}
	if err = s.saveCreate(op); err != nil {
		return denied
	}
	// Recheck the grant and the exact bytes at the publication boundary.
	// Link is atomic and fails if anything already occupies the requested name.
	if !s.present() || !s.matches(*op, stage) || ctx.Err() != nil {
		if err := s.saveCreate(nil); err != nil {
			return errUnknownCreate
		}
		if ctx.Err() != nil {
			return errors.Join(agents.ErrDenied, errCanceled)
		}
		return denied
	}
	if err := s.root.Link(stage, file.Path); err != nil {
		if errors.Is(err, os.ErrExist) {
			if err := s.saveCreate(nil); err == nil {
				return denied
			}
		}
		return errUnknownCreate
	}
	return nil
}

func (s *session) restored() object {
	result := object{}
	if op := s.lastCreate; op != nil {
		status := "unknown"
		if op.Confirmed {
			status = "completed"
		}
		result["_meta"] = object{"tokendancelab.com/lastCreate": object{"toolCallId": op.ID, "path": op.Path, "status": status}}
	}
	return result
}
