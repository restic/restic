package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/restic/restic/internal/backend"
	rtest "github.com/restic/restic/internal/test"

	"github.com/cenkalti/backoff/v4"
)

func TestNoSpacePermanent(t *testing.T) {
	oldTempFile := tempFile
	defer func() {
		tempFile = oldTempFile
	}()

	tempFile = func(_, _ string) (*os.File, error) {
		return nil, fmt.Errorf("not creating tempfile, %w", syscall.ENOSPC)
	}

	dir := rtest.TempDir(t)

	be, err := Open(context.Background(), Config{Path: dir, Connections: 2}, t.Logf)
	rtest.OK(t, err)
	defer func() {
		rtest.OK(t, be.Close())
	}()

	h := backend.Handle{Type: backend.ConfigFile}
	err = be.Save(context.Background(), h, nil)
	_, ok := err.(*backoff.PermanentError)
	rtest.Assert(t, ok,
		"error type should be backoff.PermanentError, got %T", err)
	rtest.Assert(t, errors.Is(err, syscall.ENOSPC),
		"could not recover original ENOSPC error")
}

func TestRemoveSyncsParentDirectory(t *testing.T) {
	var syncedDirs []string
	oldFsyncDirectory := fsyncDirectory
	defer func() {
		fsyncDirectory = oldFsyncDirectory
	}()
	fsyncDirectory = func(dir string) error {
		syncedDirs = append(syncedDirs, dir)
		return nil
	}

	dir := rtest.TempDir(t)
	be, err := Open(context.Background(), Config{Path: dir, Connections: 2}, t.Logf)
	rtest.OK(t, err)
	defer func() {
		rtest.OK(t, be.Close())
	}()

	h := backend.Handle{Type: backend.LockFile, Name: "test-lock"}
	fn := be.Filename(h)
	rtest.OK(t, os.MkdirAll(filepath.Dir(fn), 0700))
	rtest.OK(t, os.WriteFile(fn, []byte("lock"), 0600))

	rtest.OK(t, be.Remove(context.Background(), h))
	_, err = os.Stat(fn)
	rtest.Assert(t, os.IsNotExist(err),
		"expected removed file to be gone, got %v", err)
	rtest.Assert(t, len(syncedDirs) == 1 && syncedDirs[0] == filepath.Dir(fn),
		"expected parent directory %v to be synced once, got %v", filepath.Dir(fn), syncedDirs)

	// A failure to sync the parent directory must be reported, as the
	// removal may not be durable.
	fsyncDirectory = func(string) error {
		return syscall.EIO
	}
	rtest.OK(t, os.WriteFile(fn, []byte("lock"), 0600))
	err = be.Remove(context.Background(), h)
	rtest.Assert(t, errors.Is(err, syscall.EIO),
		"expected EIO from directory sync, got %v", err)
}
