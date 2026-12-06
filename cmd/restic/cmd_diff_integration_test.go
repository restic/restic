package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/restic/restic/internal/global"
	rtest "github.com/restic/restic/internal/test"
)

// testRunDiffOutput deals with running diff - version 1 - compare two single snapshots
func testRunDiffOutput(t testing.TB, gopts global.Options, firstSnapshotID string, secondSnapshotID string) (string, error) {
	t.Helper()
	buf, err := withCaptureStdout(t, gopts, func(ctx context.Context, gopts global.Options) error {
		opts := DiffOptions{
			ShowMetadata: false,
		}
		return runDiff(ctx, opts, gopts, []string{firstSnapshotID, secondSnapshotID}, gopts.Term)
	})
	return buf.String(), err
}

// testRunDiffOutputWithOpts deals with running diff - version 2 - compare hosts
func testRunDiffOutputWithOpts(t testing.TB, opts DiffOptions, gopts global.Options, hostA string, hostB string,
) (*bytes.Buffer, error) {
	t.Helper()
	buf, err := withCaptureStdout(t, gopts, func(ctx context.Context, gopts global.Options) error {
		return runDiff(ctx, opts, gopts, []string{hostA, hostB}, gopts.Term)
	})
	return buf, err
}

// testRunDiffSetsMayFail deals with running diff - version 3 - snapshot sets
func testRunDiffSetsMayFail(t testing.TB, gopts global.Options, setA []string, setB []string) ([]byte, error) {
	t.Helper()
	gopts.JSON = true
	buf, err := withCaptureStdout(t, gopts, func(ctx context.Context, gopts global.Options) error {
		opts := DiffOptions{
			setASlice: setA,
			setBSlice: setB,
		}
		return runDiff(ctx, opts, gopts, nil, gopts.Term)
	})
	return buf.Bytes(), err
}

// testRunDiffMayFail deals with error exit tests
func testRunDiffMayFail(t testing.TB, gopts global.Options, opts DiffOptions, args []string) ([]byte, error) {
	t.Helper()
	buf, err := withCaptureStdout(t, gopts, func(ctx context.Context, gopts global.Options) error {
		return runDiff(ctx, opts, gopts, args, gopts.Term)
	})
	return buf.Bytes(), err
}

func copyFile(dst string, src string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}

	dstFile, err := os.Create(dst)
	if err != nil {
		// ignore subsequent errors
		_ = srcFile.Close()
		return err
	}

	_, err = io.Copy(dstFile, srcFile)
	if err != nil {
		// ignore subsequent errors
		_ = srcFile.Close()
		_ = dstFile.Close()
		return err
	}

	err = srcFile.Close()
	if err != nil {
		// ignore subsequent errors
		_ = dstFile.Close()
		return err
	}

	err = dstFile.Close()
	if err != nil {
		return err
	}

	return nil
}

var diffOutputRegexPatterns = []string{
	"-.+modfile",
	"M.+modfile1",
	"\\+.+modfile2",
	"\\+.+modfile3",
	"\\+.+modfile4",
	"-.+submoddir",
	"-.+submoddir.subsubmoddir",
	"\\+.+submoddir2",
	"\\+.+submoddir2.subsubmoddir",
	"Files: +2 new, +1 removed, +1 changed",
	"Dirs: +3 new, +2 removed",
	"Data Blobs: +2 new, +1 removed",
	"Added: +7[0-9]{2}\\.[0-9]{3} KiB",
	"Removed: +2[0-9]{2}\\.[0-9]{3} KiB",
}

func setupDiffRepo(t *testing.T) (*testEnvironment, func(), string, string) {
	env, cleanup := withTestEnvironment(t)
	testRunInit(t, env.gopts)

	datadir := filepath.Join(env.base, "testdata")
	testdir := filepath.Join(datadir, "testdir")
	subtestdir := filepath.Join(testdir, "subtestdir")
	testfile := filepath.Join(testdir, "testfile")

	rtest.OK(t, os.Mkdir(testdir, 0755))
	rtest.OK(t, os.Mkdir(subtestdir, 0755))
	rtest.OK(t, appendRandomData(testfile, 250*1024))

	moddir := filepath.Join(datadir, "moddir")
	submoddir := filepath.Join(moddir, "submoddir")
	subsubmoddir := filepath.Join(submoddir, "subsubmoddir")
	modfile := filepath.Join(moddir, "modfile")
	rtest.OK(t, os.Mkdir(moddir, 0755))
	rtest.OK(t, os.Mkdir(submoddir, 0755))
	rtest.OK(t, os.Mkdir(subsubmoddir, 0755))
	rtest.OK(t, copyFile(modfile, testfile))
	rtest.OK(t, appendRandomData(modfile+"1", 256*1024))

	snapshots := make(map[string]struct{})
	opts := BackupOptions{}
	// first backup
	testRunBackup(t, "", []string{datadir}, opts, env.gopts)
	snapshots, firstSnapshotID := lastSnapshot(snapshots, loadSnapshotMap(t, env.gopts))

	rtest.OK(t, os.Rename(modfile, modfile+"3"))
	rtest.OK(t, os.Rename(submoddir, submoddir+"2"))
	rtest.OK(t, appendRandomData(modfile+"1", 256*1024))
	rtest.OK(t, appendRandomData(modfile+"2", 256*1024))
	rtest.OK(t, os.Mkdir(modfile+"4", 0755))

	// second backup
	testRunBackup(t, "", []string{datadir}, opts, env.gopts)
	_, secondSnapshotID := lastSnapshot(snapshots, loadSnapshotMap(t, env.gopts))

	return env, cleanup, firstSnapshotID, secondSnapshotID
}

func TestDiff(t *testing.T) {
	env, cleanup, firstSnapshotID, secondSnapshotID := setupDiffRepo(t)
	defer cleanup()

	// quiet suppresses the diff output except for the summary
	env.gopts.Quiet = false
	_, err := testRunDiffOutput(t, env.gopts, "", secondSnapshotID)
	rtest.Assert(t, err != nil, "expected error on invalid snapshot id")

	out, err := testRunDiffOutput(t, env.gopts, firstSnapshotID, secondSnapshotID)
	rtest.OK(t, err)

	for _, pattern := range diffOutputRegexPatterns {
		r, err := regexp.Compile(pattern)
		rtest.Assert(t, err == nil, "failed to compile regexp %v", pattern)
		rtest.Assert(t, r.MatchString(out), "expected pattern %v in output, got\n%v", pattern, out)
	}

	// check quiet output
	env.gopts.Quiet = true
	outQuiet, err := testRunDiffOutput(t, env.gopts, firstSnapshotID, secondSnapshotID)
	rtest.OK(t, err)

	rtest.Assert(t, len(outQuiet) < len(out), "expected shorter output on quiet mode %v vs. %v", len(outQuiet), len(out))
}

type typeSniffer struct {
	MessageType string `json:"message_type"`
}

func TestDiffJSON(t *testing.T) {
	env, cleanup, firstSnapshotID, secondSnapshotID := setupDiffRepo(t)
	defer cleanup()

	// quiet suppresses the diff output except for the summary
	env.gopts.Quiet = false
	env.gopts.JSON = true
	out, err := testRunDiffOutput(t, env.gopts, firstSnapshotID, secondSnapshotID)
	rtest.OK(t, err)

	var stat DiffStatsContainer
	var changes int

	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := scanner.Text()
		var sniffer typeSniffer
		rtest.OK(t, json.Unmarshal([]byte(line), &sniffer))
		switch sniffer.MessageType {
		case "change":
			changes++
		case "statistics":
			rtest.OK(t, json.Unmarshal([]byte(line), &stat))
		default:
			t.Fatalf("unexpected message type %v", sniffer.MessageType)
		}
	}
	rtest.Equals(t, 9, changes)
	rtest.Assert(t, stat.Added.Files == 2 && stat.Added.Dirs == 3 && stat.Added.DataBlobs == 2 &&
		stat.Removed.Files == 1 && stat.Removed.Dirs == 2 && stat.Removed.DataBlobs == 1 &&
		stat.ChangedFiles == 1, "unexpected statistics")

	// check quiet output
	env.gopts.Quiet = true
	outQuiet, err := testRunDiffOutput(t, env.gopts, firstSnapshotID, secondSnapshotID)
	rtest.OK(t, err)

	stat = DiffStatsContainer{}
	rtest.OK(t, json.Unmarshal([]byte(outQuiet), &stat))
	rtest.Assert(t, stat.Added.Files == 2 && stat.Added.Dirs == 3 && stat.Added.DataBlobs == 2 &&
		stat.Removed.Files == 1 && stat.Removed.Dirs == 2 && stat.Removed.DataBlobs == 1 &&
		stat.ChangedFiles == 1, "unexpected statistics")
	rtest.Assert(t, stat.SourceSnapshot == firstSnapshotID && stat.TargetSnapshot == secondSnapshotID, "unexpected snapshot ids")
}

func TestDiffSetsJSON(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	testSetupBackupData(t, env)
	opts := BackupOptions{}

	testRunBackup(t, "", []string{filepath.Join(env.testdata, "0", "0", "9", "1")}, opts, env.gopts)
	list := testListSnapshotsSort(t, env.gopts, 1)
	snapshotID1 := list[0].String()

	testRunBackup(t, "", []string{filepath.Join(env.testdata, "0", "0", "9", "2")}, opts, env.gopts)
	list = testListSnapshotsSort(t, env.gopts, 2)
	snapshotID2 := list[1].String()

	testRunBackup(t, "", []string{filepath.Join(env.testdata, "0", "0", "9", "3")}, opts, env.gopts)
	list = testListSnapshotsSort(t, env.gopts, 3)
	snapshotID3 := list[2].String()

	testRunBackup(t, "", []string{filepath.Join(env.testdata, "0", "0", "9", "4")}, opts, env.gopts)
	list = testListSnapshotsSort(t, env.gopts, 4)
	snapshotID4 := list[3].String()

	testRunBackup(t, "", []string{filepath.Join(env.testdata, "0", "0", "9", "5")}, opts, env.gopts)
	list = testListSnapshotsSort(t, env.gopts, 5)
	snapshotID5 := list[4].String()

	// this is a trivial test, but we need to extract some numbers
	// Common.DataSizeCompressed and check Common.DataCount == 1
	// also check Percentages.CommonPercent == 100.0 and Percentages.ExclusiveAPercent == 0.0
	buf, err := testRunDiffSetsMayFail(t, env.gopts,
		[]string{snapshotID3},
		[]string{snapshotID3})
	rtest.OK(t, err)

	v := outputJSON{}
	rtest.OK(t, json.Unmarshal(buf, &v))

	dataSize3 := v.Common.DataSizeCompressed
	rtest.Assert(t, v.Common.DataCount == 1, "expected common.data_count==1")
	rtest.Assert(t, v.Percentages.CommonPercent == 100.0,
		"expected common percentage to be 100.0, but got %v", v.Percentages.CommonPercent)
	rtest.Assert(t, v.Percentages.ExclusiveAPercent == 0.0,
		"expected exclusive A percentage to be 0.0, but got %v", v.Percentages.ExclusiveAPercent)
	rtest.Assert(t, v.Percentages.ExclusiveBPercent == 0.0,
		"expected exclusive B to be 0.0, but got %v", v.Percentages.ExclusiveBPercent)

	buf, err = testRunDiffSetsMayFail(t, env.gopts,
		[]string{snapshotID1, snapshotID2, snapshotID3},
		[]string{snapshotID3, snapshotID4, snapshotID5})
	rtest.OK(t, err)

	rtest.OK(t, json.Unmarshal(buf, &v))
	rtest.Assert(t, v.Common.DataCount == 1,
		"expected common.data_count==1, but got %v", v.Common.DataCount)
	rtest.Assert(t, dataSize3 == v.Common.DataSizeCompressed,
		"expecteCommon.DataCountd size to be equal, but exp=%v, actual=%v",
		dataSize3, v.Common.DataSizeCompressed)
}

func TestDiffHostsJSON(t *testing.T) {
	env, cleanup, firstSnapshotID, secondSnapshotID := setupDiffRepo(t)
	defer cleanup()

	// rename both hosts, since the default seems to be ""
	optsRewrite := RewriteOptions{
		Metadata: snapshotMetadataArgs{
			Hostname: "end-of-universe",
		},
		Forget: true,
	}
	rtest.OK(t, testRunRewriteWithOpts(t, optsRewrite, env.gopts, []string{firstSnapshotID}))

	optsRewrite = RewriteOptions{
		Metadata: snapshotMetadataArgs{
			Hostname: "Douglas-Adams",
		},
		Forget: true,
	}
	rtest.OK(t, testRunRewriteWithOpts(t, optsRewrite, env.gopts, []string{secondSnapshotID}))

	// extract hostnames from first and second snapshot
	snapshotIDs := testListSnapshots(t, env.gopts, 2)
	hostnameA := testLoadSnapshot(t, env.gopts, snapshotIDs[0]).Hostname
	hostnameB := testLoadSnapshot(t, env.gopts, snapshotIDs[1]).Hostname

	env.gopts.Quiet = false
	env.gopts.JSON = true
	optsDiff := DiffOptions{
		diffHosts: true,
	}
	// the only file which has not changed between the two snapshots is
	// "testdir/testfile", which 250KiB long, it is also called "moddir/submoddir/modfile"
	output, err := testRunDiffOutputWithOpts(t, optsDiff, env.gopts, hostnameA, hostnameB)
	rtest.OK(t, err)

	// get hold of JSON output
	statsDiffHosts := outputJSON{}
	rtest.OK(t, json.Unmarshal(output.Bytes(), &statsDiffHosts))

	rtest.Assert(t, statsDiffHosts.MessageType == "set_differences", "expected `set_differences`, got %q",
		statsDiffHosts.MessageType)
	rtest.Assert(t, statsDiffHosts.Common.DataCount == 1,
		"expected one shared blob, got %d", statsDiffHosts.Common.DataCount)
}

func TestDiffErrorExits(t *testing.T) {
	env, cleanup, _, _ := setupDiffRepo(t)
	defer cleanup()

	// test 4 error exits
	tests := []struct {
		opts    DiffOptions
		args    []string
		wantErr string
	}{
		{
			opts: DiffOptions{
				setBSlice: []string{"4711beef"},
			},
			wantErr: "--set-b-snapshots cannot be used unless --set-a-snapshots is used",
		},
		{
			opts: DiffOptions{
				diffHosts: true,
				setASlice: []string{"4711beef"},
			},
			wantErr: "you cannot specify --diff-hosts and --set-a-snapshots together",
		},
		{
			args:    []string{"12345678"},
			wantErr: "specify two snapshot IDs",
		},
		{
			opts: DiffOptions{
				diffHosts: true,
			},
			args:    []string{"Douglas"},
			wantErr: "specify two host names",
		},
	}

	for _, tc := range tests {
		t.Run(tc.wantErr, func(t *testing.T) {
			_, err := testRunDiffMayFail(t, env.gopts, tc.opts, tc.args)
			rtest.Assert(t, err != nil, "expected an error")
			rtest.Assert(t, strings.Contains(err.Error(), tc.wantErr),
				"expected %q, got %q", tc.wantErr, err.Error())
		})
	}
}
