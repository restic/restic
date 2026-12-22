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
	dir := rtest.TempDir(t)
	be, err := Open(context.Background(), Config{Path: dir, Connections: 2}, t.Logf)
	rtest.OK(t, err)

	h := backend.Handle{Type: backend.ConfigFile}
	fn := be.Filename(h)
	rtest.OK(t, os.WriteFile(fn, []byte("test"), 0600))

	oldFsyncDir := fsyncDir
	defer func() {
		fsyncDir = oldFsyncDir
	}()

	var synced []string
	syncErr := errors.New("sync failed")
	fsyncDir = func(dir string) error {
		synced = append(synced, dir)
		return syncErr
	}

	err = be.Remove(context.Background(), h)
	rtest.Assert(t, errors.Is(err, syncErr), "expected sync error, got %v", err)
	rtest.Equals(t, []string{filepath.Dir(fn)}, synced)
}
