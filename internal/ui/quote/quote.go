package quote

import (
	"strconv"
	"unicode"
)

// String quotes lines with funny characters in them, meaning control chars, newlines,
// tabs, anything else non-printable and invalid UTF-8.
//
// This is intended to produce a string that does not mess up the terminal
// rather than produce an unambiguous quoted string.
func String(line string) string {
	for _, r := range line {
		// The replacement character usually means the input is not UTF-8.
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return strconv.Quote(line)
		}
	}
	return line
}

// Slice quotes elements that contain terminal control characters.
// Elements that are already safe to print are left unchanged.
func Slice(vals []string) []string {
	out := make([]string, len(vals))
	for i, v := range vals {
		out[i] = String(v)
	}
	return out
}
