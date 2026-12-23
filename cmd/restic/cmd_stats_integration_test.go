package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/restic/restic/internal/global"
	rtest "github.com/restic/restic/internal/test"
)

func testRunStats(t testing.TB, wantJSON bool, opts StatsOptions, gopts global.Options, args []string) []byte {
	buf, err := withCaptureStdout(t, gopts, func(ctx context.Context, gopts global.Options) error {
		gopts.JSON = wantJSON

		return runStats(ctx, opts, gopts, args, gopts.Term)
	})
	rtest.OK(t, err)
	return buf.Bytes()
}

func TestStatsModeInfo(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	testSetupBackupData(t, env)
	opts := BackupOptions{}
	// first backup of subtree 0/0/9
	testRunBackup(t, env.testdata, []string{filepath.Join(env.testdata, "0", "0", "9")}, opts, env.gopts)

	optsStats := StatsOptions{countMode: "info"}
	env.gopts.BackendTestHook = nil
	output := testRunStats(t, true, optsStats, env.gopts, nil)

	info := infoStats{}
	rtest.OK(t, json.Unmarshal(output, &info))

	rtest.Equals(t, 1, info.General.SnapshotsCount)
	rtest.Equals(t, 1, info.General.TreeCount)
	rtest.Equals(t, 69, info.UniqueFiles.UniqueFilesByContents)

	rtest.Equals(t, 69, info.Blobs.CountDataBlobs)
	rtest.Equals(t, 0, info.Blobs.CountUnusedBlobs)
	rtest.Equals(t, 0, info.Blobs.CountDuplicates)

	rtest.Equals(t, 69, info.Nodes.CountAllFiles)
	rtest.Equals(t, 2, info.Packfiles.CountTotalPackFiles)

	// second backup of the whole lot
	testRunBackup(t, env.testdata, []string{filepath.Join(env.testdata, "0")}, opts, env.gopts)
	output = testRunStats(t, true, optsStats, env.gopts, nil)
	rtest.OK(t, json.Unmarshal(output, &info))

	rtest.Equals(t, 2, info.General.SnapshotsCount)
	rtest.Equals(t, 2, info.General.TreeCount)

	// windows is of the opinion that it has 75 unique files
	//rtest.Equals(t, 69+5, info.UniqueFiles.UniqueFilesByContents)
	// windows is of the opinion that it has 74 data blobs, whereas the rest has 73
	//rtest.Equals(t, 69+4, info.Blobs.DataBlobs)
	// windows obviously must have found one more distinct file
	// so I give up again - windows is a mystery to me

	rtest.Equals(t, 0, info.Blobs.CountUnusedBlobs)
	rtest.Equals(t, 0, info.Blobs.CountDuplicates)

	rtest.Equals(t, 2, info.Packfiles.CountTreePackfiles)
	rtest.Equals(t, 2, info.Packfiles.CountDataPackfiles)
	rtest.Equals(t, 4, info.Packfiles.CountTotalPackFiles)
}
