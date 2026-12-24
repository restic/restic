package backend

import (
	"strings"
	"unicode"

	"github.com/restic/restic/internal/errors"
)

// SplitShellStrings returns the list of shell strings from a shell command
// string. It supports single- and double-quoted strings. Inside single quotes
// all characters are taken literally. Outside single quotes, backslashes are
// preserved literally unless they immediately precede a quote character that
// would otherwise start or end a quoted section (either quote when unquoted,
// or '"' inside double quotes): 2n backslashes produce n backslashes and keep
// the quote special, while 2n+1 backslashes produce n backslashes and a
// literal quote.
func SplitShellStrings(data string) ([]string, error) {
	var (
		strs        []string
		cur         strings.Builder
		hasToken    bool
		quote       rune
		backslashes int
	)

	flushBackslashes := func(n int) {
		for range n {
			cur.WriteByte('\\')
		}
		if n > 0 {
			hasToken = true
		}
	}

	for _, r := range data {
		// Inside single quotes, every character except the closing quote is literal.
		if quote == '\'' {
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}

		if r == '\\' {
			backslashes++
			continue
		}

		// Determine whether r is a quote character that is special in the
		// current quoting state: '"' or '\'' when unquoted, only '"' inside
		// double quotes.
		isSpecialQuote := (quote == 0 && (r == '"' || r == '\'')) || (quote == '"' && r == '"')
		if isSpecialQuote {
			// Apply backslash run escaping only immediately before a special quote:
			// 2n backslashes -> n literal backslashes + quote delimiter
			// 2n+1 backslashes -> n literal backslashes + literal quote
			flushBackslashes(backslashes / 2)
			escaped := backslashes%2 == 1
			backslashes = 0

			if escaped {
				cur.WriteRune(r)
				hasToken = true
				continue
			}

			if quote == 0 {
				quote = r
				hasToken = true
			} else {
				quote = 0
			}
			continue
		}

		// Any pending backslashes were not followed by a special quote, so keep
		// all of them literally (preserving Windows paths and UNC prefixes).
		if backslashes > 0 {
			flushBackslashes(backslashes)
			backslashes = 0
		}

		if quote == 0 && unicode.IsSpace(r) {
			if hasToken {
				strs = append(strs, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}

		cur.WriteRune(r)
		hasToken = true
	}

	if backslashes > 0 {
		flushBackslashes(backslashes)
	}

	switch quote {
	case '\'':
		return nil, errors.New("single-quoted string not terminated")
	case '"':
		return nil, errors.New("double-quoted string not terminated")
	}

	if hasToken {
		strs = append(strs, cur.String())
	}

	if len(strs) == 0 {
		return nil, errors.New("command string is empty")
	}

	return strs, nil
}
