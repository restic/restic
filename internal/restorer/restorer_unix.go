//go:build !windows

package restorer

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/restic/restic/internal/errors"

	"golang.org/x/text/unicode/norm"
)

// comparableFilenames returns a comparison function for names in dir.
// Case-sensitive filesystems keep exact-byte comparison. A case-insensitive or
// normalization-insensitive target, including default APFS, folds names that
// the filesystem treats as the same file.
func comparableFilenames(dir string, entries []string) func(string) string {
	caseInsensitive, normInsensitive := detectFilenameRules(dir, entries)
	return func(name string) string {
		return comparableFilename(name, caseInsensitive, normInsensitive)
	}
}

// detectFilenameRules reports whether dir treats names that differ only by case
// or by Unicode normalization as the same file. Detection uses the directory
// listing and does not create files. When the listing cannot answer, names stay
// case-sensitive and normalization-sensitive.
func detectFilenameRules(dir string, entries []string) (caseInsensitive, normInsensitive bool) {
	listed := make(map[string]struct{}, len(entries))
	for _, name := range entries {
		listed[name] = struct{}{}
	}

	caseKnown := false
	normKnown := false
	for _, name := range entries {
		if !caseKnown {
			if variant, ok := caseVariant(name); ok {
				if insensitive, known := spellingResolves(dir, variant, listed); known {
					caseInsensitive = insensitive
					caseKnown = true
				}
			}
		}
		if !normKnown {
			if variant, ok := normVariant(name); ok {
				if insensitive, known := spellingResolves(dir, variant, listed); known {
					normInsensitive = insensitive
					normKnown = true
				}
			}
		}
		if caseKnown && normKnown {
			break
		}
	}
	return caseInsensitive, normInsensitive
}

// spellingResolves reports whether an alternate spelling of an existing entry
// names that same directory entry. A listed alternate spelling means the
// filesystem kept both names, so comparison stays exact.
func spellingResolves(dir, variant string, listed map[string]struct{}) (insensitive bool, known bool) {
	if _, ok := listed[variant]; ok {
		return false, true
	}
	_, err := os.Lstat(filepath.Join(dir, variant))
	if err == nil {
		return true, true
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, true
	}
	return false, false
}

func caseVariant(name string) (string, bool) {
	lower := strings.ToLower(name)
	if lower != name {
		return lower, true
	}
	upper := strings.ToUpper(name)
	if upper != name {
		return upper, true
	}
	return "", false
}

func normVariant(name string) (string, bool) {
	nfc := norm.NFC.String(name)
	if nfc != name {
		return nfc, true
	}
	nfd := norm.NFD.String(name)
	if nfd != name {
		return nfd, true
	}
	return "", false
}
