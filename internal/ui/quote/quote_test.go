package quote

import (
	"strconv"
	"testing"

	rtest "github.com/restic/restic/internal/test"
)

func TestString(t *testing.T) {
	for _, c := range []struct {
		in        string
		needQuote bool
	}{
		{"foo.bar/baz", false},
		{"föó_bàŕ-bãẑ", false},
		{" foo ", false},
		{"foo bar", false},
		{"foo\nbar", true},
		{"foo\rbar", true},
		{"foo\abar", true},
		{"\xff", true},
		{`c:\foo\bar`, false},
		// Issue #2260: terminal control characters.
		{"\x1bm_red_is_beautiful", true},
	} {
		if c.needQuote {
			rtest.Equals(t, strconv.Quote(c.in), String(c.in))
		} else {
			rtest.Equals(t, c.in, String(c.in))
		}
	}
}

func TestSlice(t *testing.T) {
	in := []string{"ok", "a\nb", "plain"}
	rtest.Equals(t, []string{"ok", strconv.Quote("a\nb"), "plain"}, Slice(in))
	rtest.Equals(t, "a\nb", in[1])
	rtest.Equals(t, []string{}, Slice(nil))
}
