package backend

import (
	"strings"
	"unicode"

	"github.com/restic/restic/internal/errors"
)

// SplitShellStrings splits a command string into separate arguments. It
// supports single and double quoted strings as well as backslash escapes.
//
// A backslash escapes the following character so that it loses any special
// meaning. In particular an escaped quote is treated as a literal character
// and neither starts nor ends a quoted section, and the backslash itself is
// removed from the output. Whitespace inside single or double quotes is
// preserved. A quoted section that directly abuts other characters (without
// intervening whitespace) belongs to the same argument, mirroring the
// behavior of a POSIX shell.
func SplitShellStrings(data string) (strs []string, err error) {
	var (
		current strings.Builder
		quote   rune // the open quote character, or 0 when outside a quoted section
		started bool // whether current holds the start of an argument
		escaped bool // whether the previous character was an escaping backslash
	)

	flush := func() {
		if started {
			strs = append(strs, current.String())
			current.Reset()
			started = false
		}
	}

	for _, r := range data {
		switch {
		case escaped:
			// the preceding backslash escapes this character, store it verbatim
			current.WriteRune(r)
			started = true
			escaped = false
		case r == '\\':
			// start an escape sequence; the backslash itself is dropped
			escaped = true
		case quote != 0:
			// inside a quoted section
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
				started = true
			}
		case r == '"' || r == '\'':
			// start a quoted section
			quote = r
		case unicode.IsSpace(r):
			flush()
		default:
			current.WriteRune(r)
			started = true
		}
	}

	switch quote {
	case '\'':
		return nil, errors.New("single-quoted string not terminated")
	case '"':
		return nil, errors.New("double-quoted string not terminated")
	}

	flush()

	if len(strs) == 0 {
		return nil, errors.New("command string is empty")
	}

	return strs, nil
}
