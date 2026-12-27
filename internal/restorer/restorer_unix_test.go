//go:build !windows

package restorer

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/restic/restic/internal/repository"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

func TestRestorerRestoreEmptyHardlinkedFields(t *testing.T) {
	repo := repository.TestRepository(t)

	sn, _ := saveSnapshot(t, repo, Snapshot{
		Nodes: map[string]Node{
			"dirtest": Dir{
				Nodes: map[string]Node{
					"file1": File{Links: 2, Inode: 1},
					"file2": File{Links: 2, Inode: 1},
				},
			},
		},
	}, noopGetGenericAttributes)

	res := NewRestorer(repo, sn, Options{})

	tempdir := rtest.TempDir(t)
	ctx := t.Context()

	_, err := res.RestoreTo(ctx, tempdir)
	rtest.OK(t, err)

	f1, err := os.Stat(filepath.Join(tempdir, "dirtest/file1"))
	rtest.OK(t, err)
	rtest.Equals(t, int64(0), f1.Size())
	s1, ok1 := f1.Sys().(*syscall.Stat_t)

	f2, err := os.Stat(filepath.Join(tempdir, "dirtest/file2"))
	rtest.OK(t, err)
	rtest.Equals(t, int64(0), f2.Size())
	s2, ok2 := f2.Sys().(*syscall.Stat_t)

	if ok1 && ok2 {
		rtest.Equals(t, s1.Ino, s2.Ino)
	}
}

func getBlockCount(t *testing.T, filename string) int64 {
	fi, err := os.Stat(filename)
	rtest.OK(t, err)
	st := fi.Sys().(*syscall.Stat_t)
	if st == nil {
		return -1
	}
	return st.Blocks
}

func TestRestorerProgressBar(t *testing.T) {
	testRestorerProgressBar(t, false)
}

func TestRestorerProgressBarDryRun(t *testing.T) {
	testRestorerProgressBar(t, true)
}

func testRestorerProgressBar(t *testing.T, dryRun bool) {
	repo := repository.TestRepository(t)

	sn, _ := saveSnapshot(t, repo, Snapshot{
		Nodes: map[string]Node{
			"dirtest": Dir{
				Nodes: map[string]Node{
					"file1": File{Links: 2, Inode: 1, Data: "foo"},
					"file2": File{Links: 2, Inode: 1, Data: "foo"},
				},
			},
			"file2": File{Links: 1, Inode: 2, Data: "example"},
		},
	}, noopGetGenericAttributes)

	progress := newTestProgress()
	res := NewRestorer(repo, sn, Options{Progress: progress, DryRun: dryRun})

	tempdir := rtest.TempDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	_, err := res.RestoreTo(ctx, tempdir)
	rtest.OK(t, err)

	rtest.Equals(t, progressState{
		FilesFinished:   4,
		FilesTotal:      4,
		FilesSkipped:    0,
		AllBytesWritten: 10,
		AllBytesTotal:   10,
		AllBytesSkipped: 0,
	}, progress.state())
}

func TestRestorePermissions(t *testing.T) {
	snapshot := Snapshot{
		Nodes: map[string]Node{
			"foo": File{Data: "content: foo\n", Mode: 0o600, ModTime: time.Now()},
		},
	}

	repo := repository.TestRepository(t)
	tempdir := filepath.Join(rtest.TempDir(t), "target")
	ctx := t.Context()

	sn, id := saveSnapshot(t, repo, snapshot, noopGetGenericAttributes)
	t.Logf("snapshot saved as %v", id.Str())

	res := NewRestorer(repo, sn, Options{})
	_, err := res.RestoreTo(ctx, tempdir)
	rtest.OK(t, err)

	for _, overwrite := range []OverwriteBehavior{OverwriteIfChanged, OverwriteAlways} {
		// tamper with permissions
		path := filepath.Join(tempdir, "foo")
		rtest.OK(t, os.Chmod(path, 0o700))

		res = NewRestorer(repo, sn, Options{Overwrite: overwrite})
		_, err := res.RestoreTo(ctx, tempdir)
		rtest.OK(t, err)
		fi, err := os.Stat(path)
		rtest.OK(t, err)
		rtest.Equals(t, fs.FileMode(0o600), fi.Mode().Perm(), "unexpected permissions")
	}
}

func TestRestorerOverwriteHardlinkedPartial(t *testing.T) {
	baseTime := time.Now().Add(-time.Hour)
	newTime := time.Now()

	parts := []string{"aaaa", "bbbb", "cccc", "dddd"}
	changed := []string{"aaaa", "bbbb", "XXXX", "dddd"}

	baseSnapshot := Snapshot{
		Nodes: map[string]Node{
			"foo": File{DataParts: parts, ModTime: baseTime},
		},
	}
	overwriteSnapshot := Snapshot{
		Nodes: map[string]Node{
			"foo": File{DataParts: changed, ModTime: newTime},
		},
	}

	repo := repository.TestRepository(t)
	tempdir := filepath.Join(rtest.TempDir(t), "target")
	ctx := t.Context()

	sn, _ := saveSnapshot(t, repo, baseSnapshot, noopGetGenericAttributes)
	_, err := NewRestorer(repo, sn, Options{}).RestoreTo(ctx, tempdir)
	rtest.OK(t, err)

	// add a second hard link to the restored file, like `cp -al` does
	target := filepath.Join(tempdir, "foo")
	linked := filepath.Join(rtest.TempDir(t), "linked")
	rtest.OK(t, os.Link(target, linked))

	sn, _ = saveSnapshot(t, repo, overwriteSnapshot, noopGetGenericAttributes)
	for _, overwrite := range []OverwriteBehavior{OverwriteIfChanged, OverwriteAlways} {
		_, err = NewRestorer(repo, sn, Options{Overwrite: overwrite}).RestoreTo(ctx, tempdir)
		rtest.OK(t, err)

		buf, err := os.ReadFile(target)
		rtest.OK(t, err)
		rtest.Equals(t, strings.Join(changed, ""), string(buf))

		// the other hard link must be left untouched
		buf, err = os.ReadFile(linked)
		rtest.OK(t, err)
		rtest.Equals(t, strings.Join(parts, ""), string(buf))

		// restore the old file content and link again for the next round
		rtest.OK(t, os.Remove(target))
		rtest.OK(t, os.Link(linked, target))
	}
}

func TestRestorerOverwriteSkippedHardlink(t *testing.T) {
	snapshotTime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	localTime := time.Date(2025, 6, 7, 8, 9, 10, 0, time.UTC)
	file := File{Data: "content: snapshot\n", Inode: 42, Links: 3, ModTime: snapshotTime}
	names := []string{"a", "b", "c"}

	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{
		Nodes: map[string]Node{"a": file, "b": file, "c": file},
	}, noopGetGenericAttributes)

	for _, existing := range [][]string{{"a"}, {"b"}, {"a", "b"}} {
		for _, overwrite := range []OverwriteBehavior{OverwriteAlways, OverwriteIfChanged, OverwriteIfNewer, OverwriteNever} {
			t.Run(fmt.Sprintf("%v/%v", strings.Join(existing, ","), overwrite.String()), func(t *testing.T) {
				tempdir := rtest.TempDir(t)
				for _, name := range existing {
					path := filepath.Join(tempdir, name)
					rtest.OK(t, os.WriteFile(path, []byte("content: local\n"), 0o644))
					rtest.OK(t, os.Chtimes(path, localTime, localTime))
				}

				progress := newTestProgress()
				res := NewRestorer(repo, sn, Options{Overwrite: overwrite, Progress: progress})
				count, err := res.RestoreTo(t.Context(), tempdir)
				rtest.OK(t, err)

				keepExisting := overwrite == OverwriteIfNewer || overwrite == OverwriteNever
				skipped := 0
				restored := 0
				inodes := make(map[uint64]uint64)
				for _, name := range names {
					path := filepath.Join(tempdir, name)
					buf, err := os.ReadFile(path)
					rtest.OK(t, err)
					fi, err := os.Stat(path)
					rtest.OK(t, err)
					st := fi.Sys().(*syscall.Stat_t)

					if keepExisting && slices.Contains(existing, name) {
						// skipped files must be left untouched
						skipped++
						rtest.Equals(t, "content: local\n", string(buf), name)
						rtest.Assert(t, fi.ModTime().Equal(localTime), "%v: unexpected modification time %v", name, fi.ModTime())
						rtest.Equals(t, uint64(1), uint64(st.Nlink), name)
					} else {
						restored++
						rtest.Equals(t, "content: snapshot\n", string(buf), name)
						inodes[uint64(st.Ino)] = uint64(st.Nlink)
					}
				}

				// all restored names must be hard links of a single file
				rtest.Equals(t, 1, len(inodes), "restored names are not hard linked")
				for _, nlink := range inodes {
					rtest.Equals(t, uint64(restored), nlink, "unexpected link count")
				}
				rtest.Equals(t, uint64(skipped), progress.state().FilesSkipped, "unexpected number of skipped files")

				verified, err := res.VerifyFiles(t.Context(), tempdir, count, restic.NoopCounter)
				rtest.OK(t, err)
				rtest.Equals(t, 1, verified, "unexpected number of verified files")
			})
		}
	}
}
