package acp

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
)

// Windows permissions come from the user's ACL, not Unix mode bits.
// Require a nonsymlink directory. The caller selects a private profile path.
func privateDirectory(info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func directoryID(f *os.File) (string, error) {
	var info syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info)
	runtime.KeepAlive(f)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d:%d:%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow, info.CreationTime.Nanoseconds()), nil
}
