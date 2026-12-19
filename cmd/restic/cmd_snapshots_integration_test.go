package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/global"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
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

// TestSnapshotsExplicitIDWithHostFilter covers the regression from #22284:
// with RESTIC_HOST set, listing an explicit snapshot ID must warn that the
// filter is ignored and show the snapshot instead of failing.
func TestSnapshotsExplicitIDWithHostFilter(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	secondSnapshotID := snapshotsGroupTestData(t, env, true)

	t.Setenv("RESTIC_HOST", "test-host")
	opts := SnapshotOptions{}
	finalizeSnapshotFilter(&opts.SnapshotFilter)

	buf, errBuf, err := withCaptureStdoutStderr(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		gopts.JSON = true
		return runSnapshots(ctx, opts, gopts, []string{secondSnapshotID}, gopts.Term)
	})
	rtest.OK(t, err)
	rtest.Assert(t, strings.Contains(errBuf.String(), `Ignoring "filters": explicit snapshot ids are given`),
		"expected unused filter warning on stderr, got %q", errBuf.String())

	snapshots := []Snapshot{}
	rtest.OK(t, json.Unmarshal(buf.Bytes(), &snapshots))
	rtest.Assert(t, len(snapshots) == 1, "expected only one snapshot, got %d", len(snapshots))
	rtest.Equals(t, snapshots[0].ID.String(), secondSnapshotID, "unexpected snapshot ID")
}
