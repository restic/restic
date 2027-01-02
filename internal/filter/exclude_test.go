package filter

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRejectByPattern(t *testing.T) {
	var tests = []struct {
		filename string
		reject   bool
	}{
		{filename: "/home/user/foo.go", reject: true},
		{filename: "/home/user/foo.c", reject: false},
		{filename: "/home/user/foobar", reject: false},
		{filename: "/home/user/foobar/x", reject: true},
		{filename: "/home/user/README", reject: false},
		{filename: "/home/user/README.md", reject: true},
	}

	patterns := []string{"*.go", "README.md", "/home/user/foobar/*"}

	for _, tc := range tests {
		t.Run("", func(t *testing.T) {
			reject := RejectByPattern(patterns, nil)
			res := reject(tc.filename)
			if res != tc.reject {
				t.Fatalf("wrong result for filename %v: want %v, got %v",
					tc.filename, tc.reject, res)
			}
		})
	}
}

func TestRejectByInsensitivePattern(t *testing.T) {
	var tests = []struct {
		filename string
		reject   bool
	}{
		{filename: "/home/user/foo.GO", reject: true},
		{filename: "/home/user/foo.c", reject: false},
		{filename: "/home/user/foobar", reject: false},
		{filename: "/home/user/FOObar/x", reject: true},
		{filename: "/home/user/README", reject: false},
		{filename: "/home/user/readme.md", reject: true},
	}

	patterns := []string{"*.go", "README.md", "/home/user/foobar/*"}

	for _, tc := range tests {
		t.Run("", func(t *testing.T) {
			reject := RejectByInsensitivePattern(patterns, nil)
			res := reject(tc.filename)
			if res != tc.reject {
				t.Fatalf("wrong result for filename %v: want %v, got %v",
					tc.filename, tc.reject, res)
			}
		})
	}
}

func TestSnapshotPathExclude(t *testing.T) {
	opts := ExcludePatternOptions{Excludes: []string{"/d/documents/*.pdf"}}
	reject, err := opts.CollectPatterns(SnapshotPath, t.Errorf)
	if err != nil {
		t.Fatal(err)
	}
	if !reject[0]("/d/documents/big.pdf") {
		t.Error("expected snapshot pattern to exclude matching PDF")
	}
	if reject[0]("/nested/d/documents/big.pdf") {
		t.Error("snapshot pattern must remain anchored at the root")
	}
}

func TestDrivePatternsFromFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "excludes.txt")
	if err := os.WriteFile(file, []byte("d:/documents/*.pdf\n!d:/documents/keep.pdf\n"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := ExcludePatternOptions{ExcludeFiles: []string{file}}
	local, err := opts.CollectPatterns(LocalPath, t.Errorf)
	if err != nil {
		t.Fatal(err)
	}
	if !local[0]("d:/documents/big.pdf") || local[0]("d:/documents/keep.pdf") {
		t.Fatal("unexpected local exclusions")
	}

	snapshot, err := opts.CollectPatterns(SnapshotPath, t.Errorf)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"/d/documents/big.pdf":         runtime.GOOS == "windows",
		"/d/documents/keep.pdf":        false,
		"/e/documents/big.pdf":         false,
		"/nested/d/documents/big.pdf":  false,
		"/nested/d:/documents/big.pdf": runtime.GOOS != "windows",
	} {
		if got := snapshot[0](path); got != want {
			t.Errorf("exclude %q = %v, want %v", path, got, want)
		}
	}
}
