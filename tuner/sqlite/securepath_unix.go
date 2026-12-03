//go:build unix

package sqlite

import (
	"os"
	"syscall"
)

func openFileNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	fd, e := syscall.Open(path, flag|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, uint32(perm.Perm()))
	if e != nil {
		return nil, e
	}
	return os.NewFile(uintptr(fd), path), nil
}
