// Package sessiondb opens private, exclusively locked local session files.
package sessiondb

import (
	"errors"
	"os"
	"runtime"
	"time"

	bolt "go.etcd.io/bbolt"
)

var bad = errors.New("sessiondb: invalid or shared file")

// Open reports whether it created the file. Use zero for an existing
// session, os.O_CREATE to allow creation, and add os.O_EXCL for a new ID.
func Open(path string, mode int) (*bolt.DB, bool, error) {
	info, err := os.Lstat(path)
	fresh := errors.Is(err, os.ErrNotExist)
	if fresh && mode&os.O_CREATE == 0 {
		return nil, false, err
	}
	if !fresh && mode&os.O_EXCL != 0 {
		return nil, false, os.ErrExist
	}
	if err != nil && !fresh {
		return nil, false, err
	}
	if !fresh && (!info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0)) {
		return nil, false, bad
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
		return nil, false, err
	}
	db.NoFreelistSync = false
	return db, fresh, nil
}
