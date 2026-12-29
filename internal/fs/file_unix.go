//go:build !windows

package fs

import (
	"os"
	"syscall"
)

// fixpath returns an absolute path on windows, so restic can open long file
// names.
func fixpath(name string) string {
	return name
}

// isNotSupported returns true if the error is caused by an unsupported file system feature.
func isNotSupported(err error) bool {
	if perr, ok := err.(*os.PathError); ok && perr.Err == syscall.ENOTSUP {
		return true
	}
	return false
}

// chmod changes the mode of the named file to mode. It does not follow a
// symlink in the last path element.
func chmod(name string, mode os.FileMode) error {
	var err error
	for {
		err = lchmod(fixpath(name), syscallMode(mode))
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		err = &os.PathError{Op: "chmod", Path: name, Err: err}
	}

	// ignore the error if the FS does not support setting this mode (e.g. CIFS with gvfs on Linux)
	if err != nil && isNotSupported(err) {
		return nil
	}

	return err
}

// syscallMode returns the syscall-specific mode bits from Go's portable mode bits.
func syscallMode(mode os.FileMode) uint32 {
	m := uint32(mode.Perm())
	if mode&os.ModeSetuid != 0 {
		m |= syscall.S_ISUID
	}
	if mode&os.ModeSetgid != 0 {
		m |= syscall.S_ISGID
	}
	if mode&os.ModeSticky != 0 {
		m |= syscall.S_ISVTX
	}
	return m
}
