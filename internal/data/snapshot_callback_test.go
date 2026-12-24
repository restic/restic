package data_test

import (
	"context"
	"errors"
	"testing"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

type twoSnapshotLoader struct {
	loaded chan struct{}
}

func (l twoSnapshotLoader) Connections() uint { return 2 }

func (l twoSnapshotLoader) List(_ context.Context, _ restic.FileType, fn func(restic.ID, int64) error) error {
	for _, id := range []restic.ID{{1}, {2}} {
		if err := fn(id, 0); err != nil {
			return err
		}
	}
	return nil
}

func (l twoSnapshotLoader) LoadUnpacked(_ context.Context, _ restic.FileType, _ restic.ID) ([]byte, error) {
	l.loaded <- struct{}{}
	return []byte(`{}`), nil
}

func TestForAllSnapshotsStopsAfterCallbackError(t *testing.T) {
	loader := twoSnapshotLoader{loaded: make(chan struct{}, 2)}
	callbackErr := errors.New("cannot rewrite snapshot")
	calls := 0
	err := data.ForAllSnapshots(context.Background(), loader, loader, nil, func(_ restic.ID, _ *data.Snapshot, err error) error {
		rtest.OK(t, err)
		calls++
		if calls == 1 {
			// Both workers have accepted a snapshot before the first callback fails.
			<-loader.loaded
			<-loader.loaded
		}
		return callbackErr
	})
	rtest.Assert(t, errors.Is(err, callbackErr), "expected callback error, got %v", err)
	rtest.Equals(t, 1, calls)
}
