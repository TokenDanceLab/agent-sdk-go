package acp

import (
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// An inode can be reused immediately after deletion. Its birth time stays
// stable when ordinary files in a project change.
func fileIdentity(f *os.File) (string, error) {
	var st unix.Statx_t
	err := unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_INO|unix.STATX_BTIME, &st)
	runtime.KeepAlive(f)
	if err != nil || st.Mask&unix.STATX_BTIME == 0 || st.Mask&unix.STATX_INO == 0 {
		return "", errWorkspace
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d", st.Dev_major, st.Dev_minor, st.Ino, st.Btime.Sec, st.Btime.Nsec), nil
}
