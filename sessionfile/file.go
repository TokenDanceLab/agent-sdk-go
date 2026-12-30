// Package sessionfile stores one agent session per local bbolt file.
package sessionfile

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"runtime"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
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
	info, err := os.Lstat(path)
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return nil, err
	}
	if !fresh && (!info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0)) {
		return nil, bad
	}
	opts := &bolt.Options{Timeout: 250 * time.Millisecond, NoFreelistSync: true}
	opts.OpenFile = func(name string, flags int, mode os.FileMode) (*os.File, error) {
		if fresh {
			return os.OpenFile(name, flags|os.O_EXCL, mode)
		}
		f, err := os.OpenFile(name, flags&^os.O_CREATE, mode)
		if err != nil {
			return nil, err
		}
		if st, err := f.Stat(); err != nil || st.Size() == 0 || !os.SameFile(info, st) {
			return nil, errors.Join(bad, f.Close())
		}
		return f, nil
	}
	db, err := bolt.Open(path, 0600, opts)
	if err != nil {
		return nil, err
	}
	db.NoFreelistSync = false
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
