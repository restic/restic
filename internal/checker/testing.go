package checker

import (
	"context"
	"testing"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/restic"
)

// TestCheckRepo runs the tree checker on repo.
// Pack checks live on repository.TestCheckRepo.
func TestCheckRepo(t testing.TB, repo restic.Repository) {
	chkr := New(repo, true)

	err := chkr.LoadSnapshots(context.TODO(), &data.SnapshotFilter{}, nil)
	if err != nil {
		t.Error(err)
	}

	// structure
	errChan := make(chan error)
	go chkr.Structure(context.TODO(), restic.NoopCounter, errChan)

	for err := range errChan {
		t.Error(err)
	}

	// unused blobs
	blobs, err := chkr.UnusedBlobs(context.TODO())
	if err != nil {
		t.Error(err)
	}
	if len(blobs) > 0 {
		t.Errorf("unused blobs found: %v", blobs)
	}
}
