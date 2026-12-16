package fs

import (
	"testing"
)

func TestFixpathUNC(t *testing.T) {
	var tests = []struct {
		path string
		want string
	}{
		{path: `\\host\share`, want: `\\?\UNC\host\share\`},
		{path: `\\host\share\`, want: `\\?\UNC\host\share\`},
		{path: `\\host\share\dir`, want: `\\?\UNC\host\share\dir`},
		{path: `\\?\UNC\host\share`, want: `\\?\UNC\host\share\`},
		{path: `\\?\UNC\host\share\dir`, want: `\\?\UNC\host\share\dir`},
		{path: `C:\dir`, want: `\\?\C:\dir`},
	}

	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			got := fixpath(test.path)
			if got != test.want {
				t.Errorf("fixpath(%q) = %q, want %q", test.path, got, test.want)
			}
		})
	}
}
