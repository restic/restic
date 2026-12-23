package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/global"
	rtest "github.com/restic/restic/internal/test"
)

func testRunCheck(t testing.TB, gopts global.Options) {
	t.Helper()
	stdout, stderr, err := testRunCheckOutput(t, gopts, true)
	if err != nil {
		t.Error(stdout)
		t.Error(stderr)
		t.Fatalf("unexpected error: %+v", err)
	}
}

func testRunCheckMustFail(t testing.TB, gopts global.Options) {
	t.Helper()
	_, _, err := testRunCheckOutput(t, gopts, false)
	rtest.Assert(t, err != nil, "expected non nil error after check of damaged repository")
}

func testRunCheckOutput(t testing.TB, gopts global.Options, checkUnused bool) (string, string, error) {
	stdout, stderr, err := withCaptureStdoutStderr(t, gopts, func(ctx context.Context, gopts global.Options) error {
		opts := CheckOptions{
			ReadData:    true,
			CheckUnused: checkUnused,
		}
		_, err := runCheck(ctx, opts, gopts, nil, gopts.Term)
		return err
	})
	return stdout.String(), stderr.String(), err
}

func testRunCheckOutputStderrWithOpts(t testing.TB, gopts global.Options, opts CheckOptions, args []string) (string, string, error) {
	bufStdout, bufStderr, err := withCaptureStdoutStderr(t, gopts, func(ctx context.Context, gopts global.Options) error {
		gopts.Verbosity = 2
		_, err := runCheck(ctx, opts, gopts, args, gopts.Term)
		return err
	})
	return bufStdout.String(), bufStderr.String(), err
}

func TestCheckWithSnaphotFilter(t *testing.T) {
	testCases := []struct {
		name           string
		opts           CheckOptions
		args           []string
		expectedOutput string
		expectedError  string
		absentMessage  string
	}{
		{
			"full --read-data, all snapshots - packs",
			CheckOptions{ReadData: true},
			nil,
			"4 / 4 packs",
			"",
			"",
		},
		{
			"full --read-data, all snapshots - snapshots",
			CheckOptions{ReadData: true},
			nil,
			"2 / 2 snapshots",
			"",
			"",
		},
		{
			"full --read-data, latest snapshot - packs",
			CheckOptions{ReadData: true},
			[]string{"latest"},
			"2 / 2 packs",
			"",
			"",
		},
		{
			"full --read-data, latest snapshot - snapshots",
			CheckOptions{ReadData: true},
			[]string{"latest"},
			"2 / 2 snapshots",
			"",
			"",
		},
		{
			"--read-data-subset 1%, latest snapshot - packs",
			CheckOptions{ReadDataSubset: "1%"},
			[]string{"latest"},
			"1 / 1 packs",
			"",
			"",
		},
		{
			"--read-data-subset 1%, latest snapshot - filtered",
			CheckOptions{ReadDataSubset: "1%"},
			[]string{"latest"},
			"filtered",
			"",
			"",
		},
		{
			"full --read-data,  snapshot 1234567890 - error",
			CheckOptions{ReadData: true},
			[]string{"1234567890"},
			"stop reading data",
			"no matching ID found for prefix",
			"restic repair snapshots",
		},
		{
			"full --read-data,  snapshot full ID - error",
			CheckOptions{ReadData: true},
			[]string{"1d20477115fb872069a28a80ffb95a82cb8b1b1920de046a68c0195da63f30ca"},
			"stop reading data",
			"ignored",
			"restic repair snapshots",
		},
	}

	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	testSetupBackupData(t, env)
	opts := BackupOptions{}
	testRunBackup(t, env.testdata+"/0", []string{"for_cmd_ls"}, opts, env.gopts)
	testRunBackup(t, env.testdata+"/0", []string{"0/9"}, opts, env.gopts)

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			stdout, stderr, err := testRunCheckOutputStderrWithOpts(t, env.gopts, testCase.opts, testCase.args)
			if err == nil {
				rtest.Assert(t, strings.Contains(stdout, testCase.expectedOutput),
					`expected to find substring %q, but found %q`,
					testCase.expectedOutput, stdout)
			} else if testCase.expectedError != "" {
				rtest.Assert(t, strings.Contains(stderr, testCase.expectedError),
					`expected to find substring %q, but found %q`,
					testCase.expectedError, stderr)
			}
			if testCase.absentMessage != "" {
				rtest.Assert(t, !strings.Contains(stderr, testCase.absentMessage),
					`NOT expected to find substring %q, but found %q`,
					testCase.absentMessage, stderr)
			}
		})
	}
}

func TestCheckNonExistingSnapshot(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	// test local backend
	testSetupBackupData(t, env)
	testRunBackup(t, env.testdata+"/0", []string{"0/9"}, BackupOptions{}, env.gopts)

	err := withTermStatus(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		_, err := runCheck(ctx, CheckOptions{}, gopts, []string{"deadbeef"}, gopts.Term)
		return err
	})
	rtest.Assert(t, err != nil, "expected error message")
	rtest.Assert(t, strings.Contains(err.Error(), "non existent snapshots found"),
		`expected "non existent snapshots found", got %v`, err.Error())

	err = withTermStatus(t, env.gopts, func(ctx context.Context, gopts global.Options) error {
		_, err := runCheck(ctx, CheckOptions{}, gopts, []string{"1d20477115fb872069a28a80ffb95a82cb8b1b1920de046a68c0195da63f30ca"}, gopts.Term)
		return err
	})
	rtest.Assert(t, err != nil, "expected error message")
	rtest.Assert(t, strings.Contains(err.Error(), "non existent snapshots found"),
		`expected "non existent snapshots found", got %v`, err.Error())
}

// TestCheckSnapshotSelection - thanks to user01010111 for the following test
func TestCheckSnapshotSelection(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()
	testSetupBackupData(t, env)
	testRunBackup(t, env.testdata+"/0", []string{"0/9"}, BackupOptions{}, env.gopts)
	env.gopts.NoCache = true

	id := testListSnapshots(t, env.gopts, 1)[0]
	filename := filepath.Join(env.repo, "snapshots", id.String())
	missing := id
	missing[0] ^= 1 // Both the full ID and its prefix are absent.

	t.Run("unfiltered", func(t *testing.T) {
		stdout, _, err := testRunCheckOutputStderrWithOpts(t, env.gopts, CheckOptions{ReadData: true}, nil)
		rtest.OK(t, err)
		if !strings.Contains(stdout, "1 / 1 snapshots") || !strings.Contains(stdout, "2 / 2 packs") {
			t.Fatalf("expected the whole repository to be checked:\n%s", stdout)
		}
	})

	checkMissing := func(t *testing.T) {
		for _, arg := range []string{missing.String(), missing.Str()} {
			t.Run(fmt.Sprintf("missing-%v", arg), func(t *testing.T) {
				_, _, err := testRunCheckOutputStderrWithOpts(t, env.gopts, CheckOptions{ReadData: true}, []string{arg})
				rtest.Assert(t, err != nil, "expected an error message")
				rtest.Assert(t, strings.Contains(err.Error(), "no trees to check"),
					`expected "no trees to check, got '%v'"`, err.Error())
			})
		}
	}
	t.Run("missing", checkMissing)

	t.Run("permission", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Skipping test on windows, os.Chmod() not supported")
		}
		info, err := os.Stat(filename)
		rtest.OK(t, err)
		rtest.OK(t, os.Chmod(filename, 0))
		defer func() {
			rtest.OK(t, os.Chmod(filename, info.Mode()))
		}()

		if _, err := os.ReadFile(filename); err == nil {
			t.Skip("snapshot is still readable with mode 000")
		} else if !errors.Is(err, os.ErrPermission) {
			t.Fatal(err)
		}

		for _, arg := range []string{id.Str(), id.String()} {
			t.Run(fmt.Sprintf("permission-%v", arg), func(t *testing.T) {
				_, stderr, err := testRunCheckOutputStderrWithOpts(t, env.gopts, CheckOptions{}, []string{arg})
				rtest.Assert(t, err != nil, "expected a read failure")
				rtest.Assert(t, strings.Contains(stderr, "permission denied"), "permission error: %s", stderr)
			})
		}
	})

	// Damage the only snapshot. A missing ID must still select nothing.
	rtest.OK(t, os.Chmod(filename, 0o600))
	rtest.OK(t, os.Truncate(filename, 0)) // << this ruins snapshot ID
	// this test does not make sense, since a damaged repository always take precedence
	//t.Run("unrelated-damage", checkMissing)
	t.Run("selected-damage", func(t *testing.T) {
		_, stderr, err := testRunCheckOutputStderrWithOpts(t, env.gopts, CheckOptions{ReadData: true}, []string{id.String()})
		rtest.Assert(t, err != nil, "expected a damaged snapshot error")
		rtest.Assert(t, strings.Contains(stderr, "restic repair snapshots --forget "+id.String()), "missing repair advice: %s", stderr)
	})
}
