package restorer

import (
	"strings"

	"golang.org/x/text/unicode/norm"
)

// comparableFilename returns a filename suitable for equality checks under the
// given filesystem rules. Case-insensitive comparison uses Unicode upper case,
// matching the Windows restorer. Normalization-insensitive comparison uses NFC.
func comparableFilename(name string, caseInsensitive, normInsensitive bool) string {
	if normInsensitive {
		name = norm.NFC.String(name)
	}
	if caseInsensitive {
		name = strings.ToUpper(name)
		if normInsensitive {
			name = norm.NFC.String(name)
		}
	}
	return name
}
