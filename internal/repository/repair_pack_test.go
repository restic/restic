package repository_test

import (
	"bytes"
	"context"
	"math/rand"
	"testing"
	"time"

	"github.com/restic/restic/internal/backend"
	backendtest "github.com/restic/restic/internal/backend/test"
	"github.com/restic/restic/internal/repository"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

func listBlobs(repo restic.Repository) restic.BlobSet {
	blobs := restic.NewBlobSet()
	for pb := range repo.ListBlobs() {
		blobs.Insert(pb.Handle())
	}
	return blobs
}

func replaceFile(t *testing.T, be backend.Backend, h backend.Handle, damage func([]byte) []byte) {
	buf, err := backendtest.LoadAll(context.TODO(), be, h)
	rtest.OK(t, err)
	buf = damage(buf)
	rtest.OK(t, be.Remove(context.TODO(), h))
	rtest.OK(t, be.Save(context.TODO(), h, backend.NewByteReader(buf, be.Hasher())))
}

func TestRepairBrokenPack(t *testing.T) {
	repository.TestAllVersions(t, testRepairBrokenPack)
}

func testRepairBrokenPack(t *testing.T, version uint) {
	tests := []struct {
		name   string
		damage func(t *testing.T, random *rand.Rand, repo *repository.Repository, be backend.Backend, packsBefore restic.IDSet) (toRepair restic.IDSet, expectedMissing restic.BlobSet, expectedNew restic.BlobSet)
	}{
		{
			"valid pack",
			func(t *testing.T, random *rand.Rand, repo *repository.Repository, be backend.Backend, packsBefore restic.IDSet) (restic.IDSet, restic.BlobSet, restic.BlobSet) {
				return packsBefore, restic.NewBlobSet(), restic.NewBlobSet()
			},
		},
		{
			"broken pack",
			func(t *testing.T, random *rand.Rand, repo *repository.Repository, be backend.Backend, packsBefore restic.IDSet) (restic.IDSet, restic.BlobSet, restic.BlobSet) {
				wrongBlob, salvagedBlob := createRandomWrongBlob(t, random, repo)
				damagedPacks := findPacksForBlobs(t, repo, restic.NewBlobSet(wrongBlob))
				// the original blob ID is lost, the corrupted data is salvaged under its actual hash
				return damagedPacks, restic.NewBlobSet(wrongBlob), restic.NewBlobSet(salvagedBlob)
			},
		},
		{
			"partially broken pack",
			func(t *testing.T, random *rand.Rand, repo *repository.Repository, be backend.Backend, packsBefore restic.IDSet) (restic.IDSet, restic.BlobSet, restic.BlobSet) {
				// damage one of the pack files
				damagedID := packsBefore.List()[0]
				replaceFile(t, be, backend.Handle{Type: backend.PackFile, Name: damagedID.String()},
					func(buf []byte) []byte {
						buf[0] ^= 0xff
						return buf
					})

				// find blob that starts at offset 0
				var damagedBlob restic.BlobHandle
				for _, blob := range repository.BlobsInPack(repo, damagedID) {
					if blob.Offset == 0 {
						damagedBlob = blob.BlobHandle
						break
					}
				}

				return restic.NewIDSet(damagedID), restic.NewBlobSet(damagedBlob), restic.NewBlobSet()
			},
		}, {
			"truncated pack",
			func(t *testing.T, random *rand.Rand, repo *repository.Repository, be backend.Backend, packsBefore restic.IDSet) (restic.IDSet, restic.BlobSet, restic.BlobSet) {
				// damage one of the pack files
				damagedID := packsBefore.List()[0]
				replaceFile(t, be, backend.Handle{Type: backend.PackFile, Name: damagedID.String()},
					func(buf []byte) []byte {
						buf = buf[0:10]
						return buf
					})

				// all blobs in the file are broken
				damagedBlobs := restic.NewBlobSet()
				for pb := range repo.ListBlobs() {
					if pb.PackID().Equal(damagedID) {
						damagedBlobs.Insert(pb.Handle())
					}
				}
				return restic.NewIDSet(damagedID), damagedBlobs, restic.NewBlobSet()
			},
		}, {
			"unindexed pack",
			func(t *testing.T, random *rand.Rand, repo *repository.Repository, be backend.Backend, packsBefore restic.IDSet) (restic.IDSet, restic.BlobSet, restic.BlobSet) {
				// remove one pack file from the index
				unindexID := packsBefore.List()[0]
				h := backend.Handle{Type: backend.PackFile, Name: unindexID.String()}

				buf, err := backendtest.LoadAll(context.TODO(), be, h)
				rtest.OK(t, err)
				rtest.OK(t, be.Remove(context.TODO(), h))
				rtest.OK(t, repository.RepairIndex(context.TODO(), repo, repository.RepairIndexOptions{}, restic.NewNoopPrinter()))

				rtest.OK(t, be.Save(context.TODO(), h, backend.NewByteReader(buf, be.Hasher())))

				return restic.NewIDSet(unindexID), restic.NewBlobSet(), restic.NewBlobSet()
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// disable verification to allow adding corrupted blobs to the repository
			repo, be := repository.TestRepositoryWithBackend(t, nil, version, repository.Options{NoExtraVerify: true})

			seed := time.Now().UnixNano()
			random := rand.New(rand.NewSource(seed))
			t.Logf("rand seed is %v", seed)

			createRandomBlobs(t, random, repo, 5, 0.7, true)
			packsBefore := listPacks(t, repo)
			blobsBefore := listBlobs(repo)

			toRepair, expectedMissing, expectedNew := test.damage(t, random, repo, be, packsBefore)

			rtest.OK(t, repository.RepairPacks(context.TODO(), repo, toRepair, restic.NewNoopPrinter()))
			// reload index
			rtest.OK(t, repo.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory))

			packsAfter := listPacks(t, repo)
			blobsAfter := listBlobs(repo)

			rtest.Assert(t, len(packsAfter.Intersect(toRepair)) == 0, "some damaged packs were not removed")
			rtest.Assert(t, len(packsBefore.Sub(toRepair).Sub(packsAfter)) == 0, "not-damaged packs were removed")

			// build the expected blob set: remove missing blobs, add salvaged blobs
			expected := blobsBefore.Sub(expectedMissing)
			expected.Merge(expectedNew)
			rtest.Assert(t, expected.Equals(blobsAfter), "diverging blob lists")
		})
	}
}

// TestRepairPacksWrongBlobLength checks that RepairPacks recovers a blob whose
// content is intact but whose length differs from the index entry.
func TestRepairPacksWrongBlobLength(t *testing.T) {
	repo, _ := repository.TestRepositoryWithBackend(t, nil, 0, repository.Options{NoExtraVerify: true})
	ctx := context.TODO()

	// save a control blob with correct length
	controlData := bytes.Repeat([]byte("control data "), 50)
	var controlID restic.ID
	rtest.OK(t, repo.WithBlobUploader(ctx, func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
		var err error
		controlID, _, _, err = uploader.SaveBlob(ctx, restic.DataBlob, controlData, restic.ID{}, false)
		return err
	}))

	// save a blob with wrong uncompressed length in the index
	wrongData := bytes.Repeat([]byte("wrong length data "), 50)
	wrongID, wrongPackID := repository.TestSaveBlobWithUncompressedLength(t, repo, wrongData, len(wrongData)-10)

	// verify that LoadBlob fails before repair
	_, err := repo.LoadBlob(ctx, restic.BlobHandle{Type: restic.DataBlob, ID: wrongID}, nil)
	rtest.Assert(t, err != nil, "expected LoadBlob to fail before repair, got nil")

	// run repair packs on the affected pack
	rtest.OK(t, repository.RepairPacks(ctx, repo, restic.NewIDSet(wrongPackID), restic.NewNoopPrinter()))

	// reload index
	rtest.OK(t, repo.LoadIndex(ctx, restic.NoopTerminalCounterFactory))

	// verify that LoadBlob now succeeds
	buf, err := repo.LoadBlob(ctx, restic.BlobHandle{Type: restic.DataBlob, ID: wrongID}, nil)
	rtest.OK(t, err)
	rtest.Assert(t, bytes.Equal(buf, wrongData), "recovered data mismatch: got %d bytes, want %d", len(buf), len(wrongData))

	// verify the control blob is still intact
	buf, err = repo.LoadBlob(ctx, restic.BlobHandle{Type: restic.DataBlob, ID: controlID}, nil)
	rtest.OK(t, err)
	rtest.Assert(t, bytes.Equal(buf, controlData), "control data mismatch")

	// verify the old pack is gone
	packsAfter := listPacks(t, repo)
	rtest.Assert(t, !packsAfter.Has(wrongPackID), "damaged pack %v was not removed", wrongPackID)
}
