package main

import (
	"context"
	"strings"
	"testing"

	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/global"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

type checkCloseBackend struct {
	backend.Backend
	onClose func()
}

func (b checkCloseBackend) Close() error {
	b.onClose()
	return b.Backend.Close()
}

func TestCheckClosesBackendAfterUnlock(t *testing.T) {
	env, cleanup := withTestEnvironment(t)
	defer cleanup()
	testRunInit(t, env.gopts)

	closes := 0
	env.gopts.BackendTestHook = func(be backend.Backend) (backend.Backend, error) {
		return checkCloseBackend{Backend: be, onClose: func() {
			closes++
			err := be.List(t.Context(), backend.LockFile, func(lock backend.FileInfo) error {
				if _, err := restic.ParseID(lock.Name); err == nil {
					t.Errorf("lock %s was still present when the backend closed", lock.Name)
				}
				return nil
			})
			if err != nil {
				t.Errorf("could not list locks before closing the backend: %v", err)
			}
		}}, nil
	}

	testRunCheck(t, env.gopts)
	if closes != 1 {
		t.Fatalf("check returned after closing the backend %d times, want 1", closes)
	}
}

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

func testRunCheckOutputWithOpts(t testing.TB, gopts global.Options, opts CheckOptions, args []string) (string, error) {
	buf, err := withCaptureStdout(t, gopts, func(ctx context.Context, gopts global.Options) error {
		gopts.Verbosity = 2
		_, err := runCheck(ctx, opts, gopts, args, gopts.Term)
		return err
	})
	return buf.String(), err
}

func TestCheckWithSnaphotFilter(t *testing.T) {
	testCases := []struct {
		opts           CheckOptions
		args           []string
		expectedOutput string
	}{
		{ // full --read-data, all snapshots
			CheckOptions{ReadData: true},
			nil,
			"4 / 4 packs",
		},
		{ // full --read-data, all snapshots
			CheckOptions{ReadData: true},
			nil,
			"2 / 2 snapshots",
		},
		{ // full --read-data, latest snapshot
			CheckOptions{ReadData: true},
			[]string{"latest"},
			"2 / 2 packs",
		},
		{ // full --read-data, latest snapshot
			CheckOptions{ReadData: true},
			[]string{"latest"},
			"1 / 1 snapshots",
		},
		{ // --read-data-subset, latest snapshot
			CheckOptions{ReadDataSubset: "1%"},
			[]string{"latest"},
			"1 / 1 packs",
		},
		{ // --read-data-subset, latest snapshot
			CheckOptions{ReadDataSubset: "1%"},
			[]string{"latest"},
			"filtered",
		},
	}

	env, cleanup := withTestEnvironment(t)
	defer cleanup()

	testSetupBackupData(t, env)
	opts := BackupOptions{}
	testRunBackup(t, env.testdata+"/0", []string{"for_cmd_ls"}, opts, env.gopts)
	testRunBackup(t, env.testdata+"/0", []string{"0/9"}, opts, env.gopts)

	for _, testCase := range testCases {
		output, err := testRunCheckOutputWithOpts(t, env.gopts, testCase.opts, testCase.args)
		rtest.OK(t, err)

		hasOutput := strings.Contains(output, testCase.expectedOutput)
		rtest.Assert(t, hasOutput, `expected to find substring %q, but did not find it`, testCase.expectedOutput)
	}
}
