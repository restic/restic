//go:build aix || dragonfly || openbsd

package fs

// xattrSupported always reports false, as extended attributes are not
// supported on these platforms (see node_noxattr.go).
func xattrSupported(_ string) bool {
	return false
}
