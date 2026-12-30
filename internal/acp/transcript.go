package acp

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/internal/sessiondb"
	bolt "go.etcd.io/bbolt"
)

// The conversation is a transcript of successful turns. Tool arguments,
// file contents, private continuations and incomplete responses stay in memory.
type transcriptTurn struct {
	agents.Exchange
	Tools []toolNotice
}

type toolNotice struct{ ID, Name, Preamble string }

var (
	errSessionDir = errors.New("--session-dir must name an existing private absolute directory")
	errWorkspace  = errors.New("cannot verify editor session")
	turns         = []byte("acp/transcript/v1")
	binding       = []byte("scope")
)

func storagePath(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", errWorkspace
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !privateDirectory(info) {
		return "", errWorkspace
	}
	return filepath.EvalSymlinks(dir)
}

func (s *session) close() {
	if s.db != nil {
		s.db.Close()
	}
	s.root.Close()
}

// The open directory and the path supplied when attaching must still agree.
func (s *session) present() bool {
	info, err := s.root.Stat(".")
	if err != nil {
		return false
	}
	named, err := os.Stat(s.root.Name())
	if err != nil || !os.SameFile(info, named) {
		return false
	}
	if s.project != "" && s.project != s.root.Name() {
		resolved, err := os.Stat(s.project)
		return err == nil && os.SameFile(info, resolved)
	}
	return true
}

// A client can supply a session ID and cwd, but cannot choose a different
// account, project, storage location or model service for a saved conversation.
func (c Config) scope(s *session, id string) ([32]byte, error) {
	var zero [32]byte
	owner, err := user.Current()
	if err != nil || owner.Uid == "" {
		return zero, errWorkspace
	}
	project, err := filepath.EvalSymlinks(s.root.Name())
	s.project = project
	if err != nil || !s.present() {
		return zero, errWorkspace
	}
	rel, err := filepath.Rel(project, c.SessionDir)
	if err == nil && filepath.IsLocal(rel) {
		return zero, errWorkspace
	}
	f, err := s.root.Open(".")
	if err != nil {
		return zero, err
	}
	defer f.Close()
	identity, err := fileIdentity(f)
	if err != nil {
		return zero, err
	}
	fields := []string{id, owner.Uid, c.SessionDir, project, identity}
	if c.Offline {
		fields = append(fields, "offline")
	} else {
		fields = append(fields, string(c.Protocol), os.Getenv("AGENT_BASE_URL"), os.Getenv("AGENT_MODEL"))
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return zero, err
	}
	return sha256.Sum256(raw), nil
}

func (c Config) attach(s *session, id string, create bool) ([]transcriptTurn, error) {
	// Recheck the directory at the point of opening a file. Permissions or
	// the target of a parent link may have changed since initialization.
	dir, err := storagePath(c.SessionDir)
	if err != nil || dir != c.SessionDir {
		return nil, errWorkspace
	}
	digest, err := c.scope(s, id)
	if err != nil {
		return nil, err
	}
	// External IDs never become path components.
	name := fmt.Sprintf("%x.db", sha256.Sum256([]byte(id)))
	flags := 0
	if create {
		flags = os.O_CREATE | os.O_EXCL
	}
	db, _, err := sessiondb.Open(filepath.Join(c.SessionDir, name), flags)
	if err != nil {
		return nil, err
	}
	s.db = db
	if create {
		return nil, db.Update(func(tx *bolt.Tx) error {
			bucket, err := tx.CreateBucket(turns)
			if err != nil {
				return err
			}
			return bucket.Put(binding, digest[:])
		})
	}
	var history []transcriptTurn
	err = db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(turns)
		if b == nil || !bytes.Equal(b.Get(binding), digest[:]) {
			return errWorkspace
		}
		if data := b.Get(creationKey); data != nil {
			var op creation
			if json.Unmarshal(data, &op) != nil || !fileName.MatchString(op.Path) || op.ID == "" || op.Identity == "" {
				return errWorkspace
			}
			s.lastCreate = &op
		}
		for i := range b.Sequence() {
			var t transcriptTurn
			data := b.Get(binary.BigEndian.AppendUint64(nil, i+1))
			if json.Unmarshal(data, &t) != nil || t.Question == "" || t.Answer == "" {
				return errWorkspace
			}
			history = append(history, t)
			s.history.Exchanges = append(s.history.Exchanges, t.Exchange)
		}
		return nil
	})
	if err == nil {
		err = s.reconcileCreate()
	}
	return history, err
}

func (s *session) commit(t transcriptTurn) error {
	if s.db != nil {
		data, err := json.Marshal(t)
		if err != nil {
			return err
		}
		err = s.db.Update(func(tx *bolt.Tx) error {
			b := tx.Bucket(turns)
			n, err := b.NextSequence()
			if err != nil {
				return err
			}
			return b.Put(binary.BigEndian.AppendUint64(nil, n), data)
		})
		if err != nil {
			return err
		}
	}
	s.history.Exchanges = append(s.history.Exchanges, t.Exchange)
	return nil
}
