//go:build windows

package fs

// xattrSupported reports whether the volume containing path supports extended
// attributes. It only queries the volume capability, so a regression in the
// extended attribute restore or fill code cannot be mistaken for a missing
// filesystem feature.
func xattrSupported(path string) bool {
	supported, err := checkAndStoreEASupport(path)
	return err == nil && supported
}
