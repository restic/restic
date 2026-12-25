//go:build windows

package restorer

import "strings"

// toComparableFilename returns a filename suitable for equality checks. On Windows, it returns the
// uppercase version of the string. On all other systems, it returns the unmodified filename.
func toComparableFilename(path string) string {
	// apparently NTFS internally uppercases filenames for comparison
	return strings.ToUpper(path)
}

// comparableFilenames returns a comparison function for names in dir.
// Windows keeps the existing case-insensitive comparison.
func comparableFilenames(_ string, _ []string) func(string) string {
	return toComparableFilename
}
