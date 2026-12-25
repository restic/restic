//go:build !windows

package restorer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/restic/restic/internal/repository"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/text/unicode/norm"
)

func TestDetectFilenameRules(t *testing.T) {
	dir := rtest.TempDir(t)
	rtest.OK(t, os.WriteFile(filepath.Join(dir, "Report.txt"), []byte("hello"), 0o644))

	entries, err := os.ReadDir(dir)
	rtest.OK(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	caseInsensitive, _ := detectFilenameRules(dir, names)
	_, err = os.Lstat(filepath.Join(dir, "report.txt"))
	wantCaseInsensitive := err == nil
	rtest.Equals(t, wantCaseInsensitive, caseInsensitive)
}

func TestRestoreDeleteEquivalentNames(t *testing.T) {
	repo := repository.TestRepository(t)
	ctx := t.Context()

	probe := rtest.TempDir(t)
	rtest.OK(t, os.WriteFile(filepath.Join(probe, "Report.txt"), []byte("hello"), 0o644))
	_, caseErr := os.Lstat(filepath.Join(probe, "report.txt"))
	caseInsensitive := caseErr == nil

	nfc := "café"
	nfd := norm.NFD.String(nfc)
	rtest.Assert(t, nfc != nfd, "test requires distinct NFC and NFD spellings")
	rtest.OK(t, os.WriteFile(filepath.Join(probe, nfc), []byte("hello"), 0o644))
	_, normErr := os.Lstat(filepath.Join(probe, nfd))
	normInsensitive := normErr == nil

	sn, _ := saveSnapshot(t, repo, Snapshot{
		Nodes: map[string]Node{
			"Report.txt": File{Data: "hello"},
			nfc:          File{Data: "hello"},
			"keep":       File{Data: "hello"},
		},
	}, noopGetGenericAttributes)

	dirSn, _ := saveSnapshot(t, repo, Snapshot{
		Nodes: map[string]Node{
			"Reports": Dir{
				Mode: normalizeFileMode(0o755 | os.ModeDir),
				Nodes: map[string]Node{
					"inside": File{Data: "hello"},
				},
			},
		},
	}, noopGetGenericAttributes)

	if caseInsensitive {
		t.Run("case", func(t *testing.T) {
			target := rtest.TempDir(t)
			rtest.OK(t, os.WriteFile(filepath.Join(target, "report.txt"), []byte("hello"), 0o644))
			rtest.OK(t, os.WriteFile(filepath.Join(target, "extra"), []byte("gone"), 0o644))

			res := NewRestorer(repo, sn, Options{Delete: true})
			_, err := res.RestoreTo(ctx, target)
			rtest.OK(t, err)

			_, err = os.Lstat(filepath.Join(target, "report.txt"))
			rtest.OK(t, err)
			_, err = os.Lstat(filepath.Join(target, "extra"))
			rtest.Assert(t, os.IsNotExist(err), "unexpected file extra was kept: %v", err)
		})
		t.Run("case-directory", func(t *testing.T) {
			target := rtest.TempDir(t)
			rtest.OK(t, os.Mkdir(filepath.Join(target, "reports"), 0o755))
			rtest.OK(t, os.WriteFile(filepath.Join(target, "reports", "inside"), []byte("hello"), 0o644))

			res := NewRestorer(repo, dirSn, Options{Delete: true})
			_, err := res.RestoreTo(ctx, target)
			rtest.OK(t, err)

			_, err = os.Lstat(filepath.Join(target, "reports", "inside"))
			rtest.OK(t, err)
		})
	} else {
		t.Run("case-sensitive", func(t *testing.T) {
			target := rtest.TempDir(t)
			rtest.OK(t, os.WriteFile(filepath.Join(target, "report.txt"), []byte("hello"), 0o644))

			res := NewRestorer(repo, sn, Options{Delete: true})
			_, err := res.RestoreTo(ctx, target)
			rtest.OK(t, err)

			_, err = os.Lstat(filepath.Join(target, "Report.txt"))
			rtest.OK(t, err)
			_, err = os.Lstat(filepath.Join(target, "report.txt"))
			rtest.Assert(t, os.IsNotExist(err), "case-sensitive restore kept report.txt: %v", err)
		})
	}

	if normInsensitive {
		t.Run("normalization", func(t *testing.T) {
			target := rtest.TempDir(t)
			rtest.OK(t, os.WriteFile(filepath.Join(target, nfd), []byte("hello"), 0o644))

			res := NewRestorer(repo, sn, Options{Delete: true})
			_, err := res.RestoreTo(ctx, target)
			rtest.OK(t, err)

			_, err = os.Lstat(filepath.Join(target, nfd))
			rtest.OK(t, err)
			_, err = os.Lstat(filepath.Join(target, nfc))
			rtest.OK(t, err)
		})
	}
}
