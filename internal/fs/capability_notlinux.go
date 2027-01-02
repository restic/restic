//go:build !linux && !windows

package fs

// hasCapability reports whether the calling process has the given capability.
// Capabilities are a Linux concept, the other unix systems do not have them.
func hasCapability(_ uint) bool {
	return false
}
