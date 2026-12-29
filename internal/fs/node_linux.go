package fs

import (
	"strconv"

	"github.com/restic/restic/internal/data"
	"golang.org/x/sys/unix"
)

// utimesNano is like syscall.UtimesNano, except that it does not follow symlinks.
func utimesNano(path string, atime, mtime int64, _ data.NodeType) error {
	times := []unix.Timespec{
		unix.NsecToTimespec(atime),
		unix.NsecToTimespec(mtime),
	}
	return unix.UtimesNanoAt(unix.AT_FDCWD, path, times, unix.AT_SYMLINK_NOFOLLOW)
}

// lchmod is like syscall.Chmod, except that it does not follow symlinks. As
// Linux cannot change the mode of a symlink, ELOOP is returned for a symlink.
func lchmod(path string, mode uint32) error {
	// fchmodat only supports AT_SYMLINK_NOFOLLOW since Linux 6.6 (fchmodat2)
	err := unix.Fchmodat(unix.AT_FDCWD, path, mode, unix.AT_SYMLINK_NOFOLLOW)
	if err != unix.EOPNOTSUPP && err != unix.EPERM {
		return err
	}
	// EOPNOTSUPP is returned for a symlink, by a kernel without fchmodat2 and
	// by a filesystem that does not support the mode. Seccomp filters that
	// do not know fchmodat2 can return EPERM.
	return lchmodFd(path, mode)
}

// lchmodFd opens path without following symlinks and changes the mode via
// the file descriptor in /proc/self/fd. O_PATH does not require access
// permissions for the file and has no side effects for fifos and devices.
func lchmodFd(path string, mode uint32) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()

	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return unix.ELOOP
	}

	err = unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), mode)
	if err == unix.ENOENT {
		// /proc is not mounted. The check above only rules out a symlink
		// that already existed, the path is resolved again here.
		err = unix.Chmod(path, mode)
	}
	return err
}
