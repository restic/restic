//go:build darwin || freebsd || netbsd || linux || solaris

package fs

import (
	"bytes"

	"github.com/pkg/xattr"
)

// xattrSupported reports whether the filesystem containing path stores user.*
// extended attributes. It talks to the xattr package directly so that a
// regression in restic's own extended attribute code cannot be mistaken for a
// missing filesystem feature.
func xattrSupported(path string) bool {
	const (
		name  = "user.foo"
		value = "bar"
	)

	if err := xattr.LSet(path, name, []byte(value)); err != nil {
		return false
	}
	got, err := xattr.LGet(path, name)
	return err == nil && bytes.Equal(got, []byte(value))
}
