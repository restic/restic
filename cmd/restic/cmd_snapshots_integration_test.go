package main

import (
	"bufio"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/global"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
	"github.com/restic/restic/internal/ui/progress"
)

func testRunSnapshots(t testing.TB, gopts global.Options) (newest *Snapshot, snapmap map[restic.ID]Snapshot) {
	buf, err := withCaptureStdout(t, gopts, func(ctx context.Context, gopts global.Options) error {
		gopts.JSON = true

		opts := SnapshotOptions{}
		return runSnapshots(ctx, opts, gopts, []string{}, gopts.Term)
	})
	rtest.OK(t, err)

	snapshots := []Snapshot{}
	rtest.OK(t, json.Unmarshal(buf.Bytes(), &snapshots))

	snapmap = make(map[restic.ID]Snapshot, len(snapshots))
	for _, sn := range snapshots {
		snapmap[*sn.ID] = sn
		if newest == nil || sn.Time.After(newest.Time) {
			newest = &sn
		}
	}
	return
}

func testRunListSnapshotsSort(t testing.TB, gopts global.Options) restic.IDs {
	t.Helper()
	buf, err := withCaptureStdout(t, gopts, func(ctx context.Context, gopts global.Options) error {
		return runList(ctx, gopts, []string{"snapshots"}, gopts.Term, "")
	})
	rtest.OK(t, err)

	snapshotIDs := make([]string, 0, 16)
	sc := bufio.NewScanner(buf)
	for sc.Scan() {
		snapshotIDs = append(snapshotIDs, sc.Text())
	}
	rtest.OK(t, sc.Err())

	snapshots := make([]*data.Snapshot, 0, len(snapshotIDs))
	// feed snapshotIDs through data.FindAll to get the data.Snapshots, so they can be sorted
	// in time ascending order
	rtest.OK(t, withTermStatus(t, gopts, func(ctx context.Context, gopts global.Options) error {
		printer := progress.NewTerminalPrinter(gopts.JSON, gopts.Verbosity, gopts.Term)

		_, repo, unlock, err := openWithReadLock(ctx, gopts, gopts.NoLock, printer)
		defer unlock()
		rtest.OK(t, err)

		snapshotLister, err := restic.MemorizeList(ctx, repo, restic.SnapshotFile)
		rtest.OK(t, err)

		rtest.OK(t, repo.LoadIndex(ctx, printer))

		emptyFilter := &data.SnapshotFilter{}
		err = emptyFilter.FindAll(ctx, snapshotLister, repo, snapshotIDs, func(_ string, sn *data.Snapshot, err error) error {
			rtest.OK(t, err)
			snapshots = append(snapshots, sn)
			return nil
		})
		rtest.OK(t, err)
		return nil
	}))

	// sort the lot in time ascending order
	slices.SortStableFunc(snapshots, func(a, b *data.Snapshot) int {
		return a.Time.Compare(b.Time)
	})

	result := make([]restic.ID, len(snapshots))
	for i, sn := range snapshots {
		result[i] = *sn.ID()
	}
	return result
}

func testListSnapshotsSort(t testing.TB, gopts global.Options, expected int) restic.IDs {
	t.Helper()
	snapshotIDs := testRunListSnapshotsSort(t, gopts)
	rtest.Assert(t, len(snapshotIDs) == expected, "expected %v snapshot, got %v", expected, snapshotIDs)
	return snapshotIDs
}

func snapshotsGroupTestData(t *testing.T, env *testEnvironment, keepPath bool) string {
	testSetupBackupData(t, env)
	// two backups on the same host but with different paths
	opts := BackupOptions{Host: "testhost", TimeStamp: time.Now().Format(time.DateTime)}
	testRunBackup(t, filepath.Dir(env.testdata), []string{"testdata"}, opts, env.gopts)
	// Use later timestamp for second backup
	opts.TimeStamp = time.Now().Add(time.Second).Format(time.DateTime)
	snapshotsIDs := loadSnapshotMap(t, env.gopts)

	targets := []string{"testdata/0"}
	if keepPath {
		targets = []string{"testdata"}
	}
	testRunBackup(t, filepath.Dir(env.testdata), targets, opts, env.gopts)
	_, secondSnapshotID := lastSnapshot(snapshotsIDs, loadSnapshotMap(t, env.gopts))

	return secondSnapshotID
}

func TestSnapshotsGroupByAndLatest(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	secondSnapshotID := snapshotsGroupTestData(t, env, false)
	buf, err := withCaptureStdout(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		gopts.JSON = true
		// only group by host but not path
		opts := SnapshotOptions{GroupBy: data.SnapshotGroupByOptions{Host: true}, Latest: 1}
		return runSnapshots(ctx, opts, gopts, []string{}, gopts.Term)
	})
	rtest.OK(t, err)
	snapshots := []SnapshotGroup{}
	rtest.OK(t, json.Unmarshal(buf.Bytes(), &snapshots))
	rtest.Assert(t, len(snapshots) == 1, "expected only one snapshot group, got %d", len(snapshots))
	rtest.Assert(t, snapshots[0].GroupKey.Hostname == "testhost", "expected group_key.hostname to be set to testhost, got %s", snapshots[0].GroupKey.Hostname)
	rtest.Assert(t, snapshots[0].GroupKey.Paths == nil, "expected group_key.paths to be set to nil, got %s", snapshots[0].GroupKey.Paths)
	rtest.Assert(t, snapshots[0].GroupKey.Tags == nil, "expected group_key.tags to be set to nil, got %s", snapshots[0].GroupKey.Tags)
	rtest.Assert(t, len(snapshots[0].Snapshots) == 1, "expected only one latest snapshot, got %d", len(snapshots[0].Snapshots))
	rtest.Equals(t, snapshots[0].Snapshots[0].ID.String(), secondSnapshotID, "unexpected snapshot ID")
}

func TestSnapshotsLatest(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	secondSnapshotID := snapshotsGroupTestData(t, env, true)

	buf, err := withCaptureStdout(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		gopts.JSON = true
		opts := SnapshotOptions{Latest: 1}
		return runSnapshots(ctx, opts, gopts, []string{}, gopts.Term)
	})
	rtest.OK(t, err)
	snapshots := []Snapshot{}
	rtest.OK(t, json.Unmarshal(buf.Bytes(), &snapshots))
	rtest.Assert(t, len(snapshots) == 1, "expected only one snapshot, got %d", len(snapshots))
	rtest.Equals(t, snapshots[0].ID.String(), secondSnapshotID, "unexpected snapshot ID")
}

func TestSnapshotsReverse(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	secondSnapshotID := snapshotsGroupTestData(t, env, true)

	for _, reverse := range []bool{false, true} {
		buf, err := withCaptureStdout(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
			gopts.JSON = true
			opts := SnapshotOptions{Reverse: reverse}
			return runSnapshots(ctx, opts, gopts, []string{}, gopts.Term)
		})
		rtest.OK(t, err)
		snapshots := []Snapshot{}
		rtest.OK(t, json.Unmarshal(buf.Bytes(), &snapshots))
		rtest.Assert(t, len(snapshots) == 2, "expected two snapshots, got %d", len(snapshots))

		if reverse {
			rtest.Equals(t, secondSnapshotID, snapshots[0].ID.String(), "expected newest snapshot first with --reverse")
		} else {
			rtest.Equals(t, secondSnapshotID, snapshots[1].ID.String(), "expected newest snapshot last by default")
		}
	}
}
