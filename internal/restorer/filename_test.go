package restorer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/restic/restic/internal/repository"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/text/unicode/norm"
)

func TestEntriesToKeep(t *testing.T) {
	dir := rtest.TempDir(t)
	rtest.OK(t, os.WriteFile(filepath.Join(dir, "İstanbul.txt"), []byte("dotted"), 0o644))
	rtest.OK(t, os.WriteFile(filepath.Join(dir, "kayıt.txt"), []byte("dotless"), 0o644))
	rtest.OK(t, os.WriteFile(filepath.Join(dir, "report.txt"), []byte("hello"), 0o644))
	rtest.OK(t, os.WriteFile(filepath.Join(dir, "extra"), []byte("gone"), 0o644))

	// İstanbul.txt is listed before report.txt so the decision cannot depend on
	// a later case probe. Go's simple case mapping does not fold dotted İ to i,
	// and APFS does not fold ı to I.
	entries := []string{"İstanbul.txt", "kayıt.txt", "report.txt", "extra"}
	expected := []string{"İstanbul.txt", "kayıt.txt", "Report.txt"}
	keep, err := entriesToKeep(dir, entries, expected)
	rtest.OK(t, err)

	_, keptIstanbul := keep["İstanbul.txt"]
	rtest.Assert(t, keptIstanbul, "exact name İstanbul.txt was not kept")
	_, keptKayit := keep["kayıt.txt"]
	rtest.Assert(t, keptKayit, "exact name kayıt.txt was not kept")
	_, keptExtra := keep["extra"]
	rtest.Assert(t, !keptExtra, "unexpected name extra was kept")

	sameReport := namesAreSameFile(t, filepath.Join(dir, "report.txt"), filepath.Join(dir, "Report.txt"))
	_, keptReport := keep["report.txt"]
	if sameReport {
		rtest.Assert(t, keptReport, "report.txt is the same file as Report.txt and was not kept")
	} else {
		rtest.Assert(t, !keptReport, "report.txt is a different file from Report.txt and was kept")
	}
}

func TestEntriesToKeepHardLink(t *testing.T) {
	dir := rtest.TempDir(t)
	rtest.OK(t, os.WriteFile(filepath.Join(dir, "a"), []byte("hello"), 0o644))
	rtest.OK(t, os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "b")))

	keep, err := entriesToKeep(dir, []string{"a", "b"}, []string{"a"})
	rtest.OK(t, err)
	_, keptA := keep["a"]
	rtest.Assert(t, keptA, "snapshot name a was not kept")
	_, keptB := keep["b"]
	rtest.Assert(t, !keptB, "hard link b was kept because it is the same file as a")
}

func TestEntriesToKeepNormalization(t *testing.T) {
	nfc := norm.NFC.String("café")
	nfd := norm.NFD.String(nfc)
	rtest.Assert(t, nfc != nfd, "test requires distinct NFC and NFD spellings")

	dir := rtest.TempDir(t)
	rtest.OK(t, os.WriteFile(filepath.Join(dir, nfd), []byte("hello"), 0o644))

	keep, err := entriesToKeep(dir, []string{nfd}, []string{nfc})
	rtest.OK(t, err)
	_, kept := keep[nfd]
	if namesAreSameFile(t, filepath.Join(dir, nfc), filepath.Join(dir, nfd)) {
		rtest.Assert(t, kept, "NFD name is the same file as the NFC snapshot name and was not kept")
	} else {
		rtest.Assert(t, !kept, "NFD name is a different file from the NFC snapshot name and was kept")
	}
}

func TestRestoreDeleteEquivalentNames(t *testing.T) {
	repo := repository.TestRepository(t)
	ctx := t.Context()

	nfc := norm.NFC.String("café")
	nfd := norm.NFD.String(nfc)
	rtest.Assert(t, nfc != nfd, "test requires distinct NFC and NFD spellings")

	sn, _ := saveSnapshot(t, repo, Snapshot{
		Nodes: map[string]Node{
			"Report.txt":   File{Data: "hello"},
			"İstanbul.txt": File{Data: "dotted"},
			"kayıt.txt":    File{Data: "dotless"},
			nfc:            File{Data: "hello"},
			"keep":         File{Data: "hello"},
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

	probe := rtest.TempDir(t)
	rtest.OK(t, os.WriteFile(filepath.Join(probe, "report.txt"), []byte("hello"), 0o644))
	caseInsensitive := namesAreSameFile(t, filepath.Join(probe, "report.txt"), filepath.Join(probe, "Report.txt"))

	rtest.OK(t, os.WriteFile(filepath.Join(probe, nfd), []byte("hello"), 0o644))
	normInsensitive := namesAreSameFile(t, filepath.Join(probe, nfc), filepath.Join(probe, nfd))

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
		t.Run("dry-run", func(t *testing.T) {
			target := rtest.TempDir(t)
			rtest.OK(t, os.WriteFile(filepath.Join(target, "report.txt"), []byte("hello"), 0o644))

			res := NewRestorer(repo, sn, Options{DryRun: true, Delete: true})
			_, err := res.RestoreTo(ctx, target)
			rtest.OK(t, err)

			_, err = os.Lstat(filepath.Join(target, "report.txt"))
			rtest.OK(t, err)
		})
	} else {
		t.Run("case-sensitive", func(t *testing.T) {
			target := rtest.TempDir(t)
			rtest.OK(t, os.WriteFile(filepath.Join(target, "report.txt"), []byte("hello"), 0o644))
			rtest.OK(t, os.WriteFile(filepath.Join(target, "İstanbul.txt"), []byte("dotted"), 0o644))
			rtest.OK(t, os.WriteFile(filepath.Join(target, "kayıt.txt"), []byte("dotless"), 0o644))

			res := NewRestorer(repo, sn, Options{Delete: true})
			_, err := res.RestoreTo(ctx, target)
			rtest.OK(t, err)

			_, err = os.Lstat(filepath.Join(target, "Report.txt"))
			rtest.OK(t, err)
			_, err = os.Lstat(filepath.Join(target, "report.txt"))
			rtest.Assert(t, os.IsNotExist(err), "case-sensitive restore kept report.txt: %v", err)
			_, err = os.Lstat(filepath.Join(target, "İstanbul.txt"))
			rtest.OK(t, err)
			_, err = os.Lstat(filepath.Join(target, "kayıt.txt"))
			rtest.OK(t, err)
		})
	}

	t.Run("turkish-i", func(t *testing.T) {
		target := rtest.TempDir(t)
		rtest.OK(t, os.WriteFile(filepath.Join(target, "İstanbul.txt"), []byte("dotted"), 0o644))
		rtest.OK(t, os.WriteFile(filepath.Join(target, "kayıt.txt"), []byte("dotless"), 0o644))
		rtest.OK(t, os.WriteFile(filepath.Join(target, "report.txt"), []byte("hello"), 0o644))
		rtest.OK(t, os.WriteFile(filepath.Join(target, "extra"), []byte("gone"), 0o644))

		res := NewRestorer(repo, sn, Options{Delete: true})
		_, err := res.RestoreTo(ctx, target)
		rtest.OK(t, err)

		_, err = os.Lstat(filepath.Join(target, "İstanbul.txt"))
		rtest.OK(t, err)
		_, err = os.Lstat(filepath.Join(target, "kayıt.txt"))
		rtest.OK(t, err)
		_, err = os.Lstat(filepath.Join(target, "extra"))
		rtest.Assert(t, os.IsNotExist(err), "unexpected file extra was kept: %v", err)

		if caseInsensitive {
			_, err = os.Lstat(filepath.Join(target, "report.txt"))
			rtest.OK(t, err)
		} else {
			_, err = os.Lstat(filepath.Join(target, "Report.txt"))
			rtest.OK(t, err)
			_, err = os.Lstat(filepath.Join(target, "report.txt"))
			rtest.Assert(t, os.IsNotExist(err), "case-sensitive restore kept report.txt: %v", err)
		}
	})

	if normInsensitive {
		t.Run("normalization", func(t *testing.T) {
			target := rtest.TempDir(t)
			rtest.OK(t, os.WriteFile(filepath.Join(target, nfd), []byte("hello"), 0o644))

			res := NewRestorer(repo, sn, Options{Delete: true})
			_, err := res.RestoreTo(ctx, target)
			rtest.OK(t, err)

			rtest.Assert(t, namesAreSameFile(t, filepath.Join(target, nfc), filepath.Join(target, nfd)),
				"NFC and NFD names are no longer the same file")
			_, err = os.Lstat(filepath.Join(target, nfd))
			rtest.OK(t, err)
		})
	} else {
		t.Run("normalization-sensitive", func(t *testing.T) {
			target := rtest.TempDir(t)
			rtest.OK(t, os.WriteFile(filepath.Join(target, nfc), []byte("hello"), 0o644))
			rtest.OK(t, os.WriteFile(filepath.Join(target, nfd), []byte("other"), 0o644))
			if namesAreSameFile(t, filepath.Join(target, nfc), filepath.Join(target, nfd)) {
				t.Skip("filesystem treats NFC and NFD names as the same file")
			}

			res := NewRestorer(repo, sn, Options{Delete: true})
			_, err := res.RestoreTo(ctx, target)
			rtest.OK(t, err)

			_, err = os.Lstat(filepath.Join(target, nfc))
			rtest.OK(t, err)
			_, err = os.Lstat(filepath.Join(target, nfd))
			rtest.Assert(t, os.IsNotExist(err), "normalization-sensitive restore kept the NFD name: %v", err)
		})
	}

	t.Run("hard-link", func(t *testing.T) {
		linkSn, _ := saveSnapshot(t, repo, Snapshot{
			Nodes: map[string]Node{
				"a": File{Data: "hello"},
			},
		}, noopGetGenericAttributes)

		target := rtest.TempDir(t)
		rtest.OK(t, os.WriteFile(filepath.Join(target, "a"), []byte("hello"), 0o644))
		rtest.OK(t, os.Link(filepath.Join(target, "a"), filepath.Join(target, "b")))

		res := NewRestorer(repo, linkSn, Options{Delete: true})
		_, err := res.RestoreTo(ctx, target)
		rtest.OK(t, err)

		_, err = os.Lstat(filepath.Join(target, "a"))
		rtest.OK(t, err)
		_, err = os.Lstat(filepath.Join(target, "b"))
		rtest.Assert(t, os.IsNotExist(err), "hard link b was kept: %v", err)
	})
}

func namesAreSameFile(t *testing.T, a, b string) bool {
	t.Helper()
	ainfo, aerr := os.Lstat(a)
	binfo, berr := os.Lstat(b)
	if os.IsNotExist(aerr) || os.IsNotExist(berr) {
		return false
	}
	rtest.OK(t, aerr)
	rtest.OK(t, berr)
	return os.SameFile(ainfo, binfo)
}
