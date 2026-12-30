// Package sessionfile stores one agent session per local bbolt file.
package sessionfile

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/internal/sessiondb"
	bolt "go.etcd.io/bbolt"
)

var (
	root = []byte("TokenDance/agent-session/v1")
	head = []byte("cursor")
	bad  = errors.New("sessionfile: invalid, shared or foreign session file")
)

type store struct{ *bolt.DB }

// Open creates a private file or reopens an existing session. It holds an
// exclusive lock until Close. Use a trusted directory on a local filesystem.
func Open(path string) (*agents.Session, error) {
	db, fresh, err := sessiondb.Open(path, os.O_CREATE)
	if err != nil {
		return nil, err
	}
	if fresh {
		err = db.Update(func(tx *bolt.Tx) error { _, err := tx.CreateBucket(root); return err })
		if err != nil {
			return nil, errors.Join(err, db.Close())
		}
	}
	return agents.OpenSession(store{db})
}

func (s store) Load() (cursor []byte, entries [][]byte, err error) {
	err = s.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(root)
		if b == nil {
			return bad
		}
		cursor = bytes.Clone(b.Get(head))
		for i := range b.Sequence() {
			v := b.Get(binary.BigEndian.AppendUint64(nil, i+1))
			if v == nil {
				return bad
			}
			entries = append(entries, bytes.Clone(v))
		}
		return nil
	})
	return
}

func (s store) Commit(cursor, entry []byte) error {
	return s.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(root)
		if err := b.Put(head, cursor); err != nil || entry == nil {
			return err
		}
		n, err := b.NextSequence()
		if err != nil {
			return err
		}
		key := binary.BigEndian.AppendUint64(nil, n)
		if n == 0 || b.Get(key) != nil {
			return bad
		}
		return b.Put(key, entry)
	})
}
