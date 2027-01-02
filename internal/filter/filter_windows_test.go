package filter

import "testing"

func TestDrivePatternNormalization(t *testing.T) {
	for _, test := range []struct {
		input, snapshot string
	}{
		{`D:\docs\*.pdf`, "/D/docs/*.pdf"},
		{"!d:/../docs/keep.pdf", "!/d/docs/keep.pdf"},
		{"/d/documents/*.pdf", "/d/documents/*.pdf"},
		{`D:docs\*.pdf`, `D:docs\*.pdf`},
		{`\\server\share\*.pdf`, `\\server\share\*.pdf`},
		{"?:/docs/*.pdf", "?:/docs/*.pdf"},
	} {
		patterns := []string{test.input}
		if got := SnapshotPath.patterns(patterns)[0]; got != test.snapshot {
			t.Errorf("snapshot pattern %q = %q, want %q", test.input, got, test.snapshot)
		}
		// Reusing the same options for backup must preserve the original pattern.
		if got := LocalPath.patterns(patterns)[0]; got != test.input {
			t.Errorf("local pattern %q changed to %q", test.input, got)
		}
	}
}

func TestSnapshotDriveInclude(t *testing.T) {
	opts := IncludePatternOptions{InsensitiveIncludes: []string{`D:\Documents\*.pdf`}}
	include, err := opts.CollectPatterns(SnapshotPath, t.Errorf)
	if err != nil {
		t.Fatal(err)
	}
	if matched, _ := include[0]("/d/documents/big.pdf"); !matched {
		t.Error("expected matching document")
	}
	if _, child := include[0]("/d"); !child {
		t.Error("expected traversal of matching drive")
	}
	if _, child := include[0]("/e"); child {
		t.Error("unexpected traversal of unrelated drive")
	}
}
