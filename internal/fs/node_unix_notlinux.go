//go:build !linux && unix

package fs

import (
	"syscall"

	"github.com/restic/restic/internal/data"
	"golang.org/x/sys/unix"
)

// utimesNano is like syscall.UtimesNano, except that it skips symlinks.
func utimesNano(path string, atime, mtime int64, typ data.NodeType) error {
	if typ == data.NodeTypeSymlink {
		return nil
	}

	return syscall.UtimesNano(path, []syscall.Timespec{
		syscall.NsecToTimespec(atime),
		syscall.NsecToTimespec(mtime),
	})
}

// lchmod is like syscall.Chmod, except that it does not follow symlinks.
func lchmod(path string, mode uint32) error {
	return unix.Fchmodat(unix.AT_FDCWD, path, mode, unix.AT_SYMLINK_NOFOLLOW)
}
