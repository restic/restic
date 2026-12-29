package repository

import (
	"context"
	"io"
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"

	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

// TestPruneMaxUnusedDuplicate checks that MaxUnused correctly accounts for duplicates.
//
// Create a repository containing blobs a to d that are stored in packs as follows:
// - a, d
// - b, d
// - c, d
// All blobs should be kept during prune, but the duplicates should be gone afterwards.
// The special construction ensures that each pack contains a used, non-duplicate blob.
// This ensures that special cases that delete completely duplicate packs files do not
// apply.
func TestPruneMaxUnusedDuplicate(t *testing.T) {
	seed := time.Now().UnixNano()
	random := rand.New(rand.NewSource(seed))
	t.Logf("rand initialized with seed %d", seed)

	repo, _, _ := TestRepositoryWithVersion(t, 0)
	// ensure blobs are assembled into packs as expected
	repo.packerCount = 1
	// large blobs to prevent repacking due to too small packsize
	const blobSize = 1024 * 1024

	bufs := [][]byte{}
	for range 4 {
		// use uniform length for simpler control via MaxUnusedBytes
		buf := make([]byte, blobSize)
		random.Read(buf)
		bufs = append(bufs, buf)
	}
	keep := restic.NewBlobSet()

	for _, blobs := range [][][]byte{
		{bufs[0], bufs[3]},
		{bufs[1], bufs[3]},
		{bufs[2], bufs[3]},
	} {
		rtest.OK(t, repo.WithBlobUploader(context.TODO(), func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
			for _, blob := range blobs {
				id, _, _, err := uploader.SaveBlob(ctx, restic.DataBlob, blob, restic.ID{}, true)
				keep.Insert(restic.BlobHandle{Type: restic.DataBlob, ID: id})
				rtest.OK(t, err)
			}
			return nil
		}))
	}

	opts := PruneOptions{
		MaxRepackBytes: math.MaxUint64,
		// non-zero number of unused bytes, that is nevertheless smaller than a single blob
		// setting this to zero would bypass the unused/duplicate size accounting that should
		// be tested here
		MaxUnusedBytes: func(used uint64) (unused uint64) { return blobSize / 2 },
	}

	plan, err := PlanPrune(context.TODO(), opts, repo, func(ctx context.Context, repo restic.Repository, usedBlobs restic.FindBlobSet) error {
		for blob := range keep {
			usedBlobs.Insert(blob)
		}
		return nil
	}, restic.NewNoopPrinter())
	rtest.OK(t, err)

	rtest.OK(t, plan.Execute(context.TODO(), restic.NewNoopPrinter()))

	rsize := plan.Stats().Size
	remainingUnusedSize := rsize.Duplicate + rsize.Unused - rsize.Remove - rsize.Repackrm
	maxUnusedSize := opts.MaxUnusedBytes(rsize.Used)
	rtest.Assert(t, remainingUnusedSize <= maxUnusedSize, "too much unused data remains got %v, expected less than %v", remainingUnusedSize, maxUnusedSize)

	// divide by blobSize to ignore pack file overhead
	rtest.Equals(t, rsize.Used/blobSize, uint64(4))
	rtest.Equals(t, rsize.Duplicate/blobSize, uint64(2))
	rtest.Equals(t, rsize.Unused, uint64(0))
	rtest.Equals(t, rsize.Remove, uint64(0))
	rtest.Equals(t, rsize.Repack/blobSize, uint64(4))
	rtest.Equals(t, rsize.Repackrm/blobSize, uint64(2))
	rtest.Equals(t, rsize.Unref, uint64(0))
	rtest.Equals(t, rsize.Uncompressed, uint64(0))
}

// saveBlobsInPacks stores each list of blobs in a separate pack file and
// returns the IDs of these pack files.
func saveBlobsInPacks(t *testing.T, repo *Repository, packBlobs [][][]byte) restic.IDs {
	// ensure blobs are assembled into packs as expected
	repo.packerCount = 1

	var packs restic.IDs
	for _, blobs := range packBlobs {
		rtest.OK(t, repo.WithBlobUploader(context.TODO(), func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
			for _, blob := range blobs {
				_, _, _, err := uploader.SaveBlob(ctx, restic.DataBlob, blob, restic.ID{}, true)
				rtest.OK(t, err)
			}
			return nil
		}))
		for pb := range repo.ListBlobs() {
			if !slices.Contains(packs, pb.PackID()) {
				packs = append(packs, pb.PackID())
			}
		}
	}
	rtest.Equals(t, len(packBlobs), len(packs))
	return packs
}

func randomBlobs(random *rand.Rand, count int) ([][]byte, []restic.BlobHandle) {
	bufs := [][]byte{}
	handles := []restic.BlobHandle{}
	for range count {
		buf := make([]byte, 100*1024)
		random.Read(buf)
		bufs = append(bufs, buf)
		handles = append(handles, restic.BlobHandle{Type: restic.DataBlob, ID: restic.Hash(buf)})
	}
	return bufs, handles
}

func listBlobHandles(repo *Repository) restic.BlobSet {
	blobs := restic.NewBlobSet()
	for pb := range repo.ListBlobs() {
		blobs.Insert(pb.Handle())
	}
	return blobs
}

// TestPruneRepackMissingDuplicate checks that prune does not drop a used blob from a
// repacked pack if the index lists another copy in a pack file that does not exist.
//
// Create a repository containing blobs a to d that are stored in packs as follows:
// - a, b, c
// - a, d
// Blobs a and b are used. The second pack file is missing, but still listed in the index.
// It is not needed as the first pack contains another used blob and is thus selected
// to keep blob a.
func TestPruneRepackMissingDuplicate(t *testing.T) {
	seed := time.Now().UnixNano()
	random := rand.New(rand.NewSource(seed))
	t.Logf("rand initialized with seed %d", seed)

	repo, _, be := TestRepositoryWithVersion(t, 0)
	bufs, blobs := randomBlobs(random, 4)
	packs := saveBlobsInPacks(t, repo, [][][]byte{
		{bufs[0], bufs[1], bufs[2]},
		{bufs[0], bufs[3]},
	})
	repackPack, missingPack := packs[0], packs[1]
	keep := restic.NewBlobSet(blobs[0], blobs[1])

	rtest.OK(t, be.Remove(context.TODO(), backend.Handle{Type: backend.PackFile, Name: missingPack.String()}))

	opts := PruneOptions{
		MaxRepackBytes: math.MaxUint64,
		MaxUnusedBytes: func(used uint64) (unused uint64) { return 0 },
	}
	plan, err := PlanPrune(context.TODO(), opts, repo, func(ctx context.Context, repo restic.Repository, usedBlobs restic.FindBlobSet) error {
		for blob := range keep {
			usedBlobs.Insert(blob)
		}
		return nil
	}, restic.NewNoopPrinter())
	rtest.OK(t, err)
	rtest.Equals(t, restic.NewIDSet(repackPack), plan.repackPacks)
	rtest.Equals(t, restic.NewIDSet(missingPack), plan.ignorePacks)

	rtest.OK(t, plan.Execute(context.TODO(), restic.NewNoopPrinter()))

	repo = TestOpenBackend(t, be)
	rtest.OK(t, repo.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory))
	TestCheckRepo(t, repo)
	rtest.Assert(t, listBlobHandles(repo).Equals(keep), "unexpected blobs, wanted %v got %v", keep, listBlobHandles(repo))
	for i, blob := range blobs[:2] {
		buf, err := repo.LoadBlob(context.TODO(), blob, nil)
		rtest.OK(t, err)
		rtest.Equals(t, bufs[i], buf)
	}
}

func listPackFiles(t *testing.T, be backend.Backend) restic.IDSet {
	packs := restic.NewIDSet()
	rtest.OK(t, be.List(context.TODO(), backend.PackFile, func(fi backend.FileInfo) error {
		id, err := restic.ParseID(fi.Name)
		packs.Insert(id)
		return err
	}))
	return packs
}

// TestPruneVerifyDuplicates checks that prune only removes a copy of a duplicate blob
// if the copy that is kept can be read.
//
// Create a repository containing blobs a and b that are stored in packs as follows:
// - a, b
// - a
// Only blob a is used. As the first pack also contains an unused blob, prune keeps
// the second pack and removes the first one.
func TestPruneVerifyDuplicates(t *testing.T) {
	TestAllVersions(t, func(t *testing.T, version uint) {
		for _, test := range []struct {
			name         string
			damageKept   bool
			damageRemove bool
			dryRun       bool
		}{
			{name: "valid"},
			{name: "damaged-kept-pack", damageKept: true},
			{name: "damaged-removed-pack", damageRemove: true},
			{name: "damaged-kept-pack-dry-run", damageKept: true, dryRun: true},
		} {
			t.Run(test.name, func(t *testing.T) {
				testPruneVerifyDuplicates(t, version, test.damageKept, test.damageRemove, test.dryRun)
			})
		}
	})
}

func testPruneVerifyDuplicates(t *testing.T, version uint, damageKept bool, damageRemove bool, dryRun bool) {
	seed := time.Now().UnixNano()
	random := rand.New(rand.NewSource(seed))
	t.Logf("rand initialized with seed %d", seed)

	repo, _, be := TestRepositoryWithVersion(t, version)
	bufs, blobs := randomBlobs(random, 2)
	packs := saveBlobsInPacks(t, repo, [][][]byte{
		{bufs[0], bufs[1]},
		{bufs[0]},
	})
	removePack, keepPack := packs[0], packs[1]
	keep := restic.NewBlobSet(blobs[0])

	damage := func(id restic.ID) {
		h := backend.Handle{Type: backend.PackFile, Name: id.String()}
		var buf []byte
		rtest.OK(t, be.Load(context.TODO(), h, 0, 0, func(rd io.Reader) (err error) {
			buf, err = io.ReadAll(rd)
			return err
		}))
		// the pack file keeps its size, but the first blob can no longer be decrypted
		buf[0] ^= 0xff
		rtest.OK(t, be.Remove(context.TODO(), h))
		rtest.OK(t, be.Save(context.TODO(), h, backend.NewByteReader(buf, be.Hasher())))
	}
	if damageKept {
		damage(keepPack)
	}
	if damageRemove {
		damage(removePack)
	}

	opts := PruneOptions{
		DryRun:         dryRun,
		MaxRepackBytes: math.MaxUint64,
		MaxUnusedBytes: func(used uint64) (unused uint64) { return 0 },
	}
	plan, err := PlanPrune(context.TODO(), opts, repo, func(ctx context.Context, repo restic.Repository, usedBlobs restic.FindBlobSet) error {
		for blob := range keep {
			usedBlobs.Insert(blob)
		}
		return nil
	}, restic.NewNoopPrinter())
	rtest.OK(t, err)
	rtest.Equals(t, restic.NewIDSet(removePack), plan.removePacks)
	rtest.Equals(t, restic.NewIDSet(keepPack), plan.verifyPacks)
	rtest.Equals(t, uint(1), plan.Stats().Packs.Verify)
	rtest.Assert(t, plan.Stats().Size.Verify > uint64(len(bufs[0])), "unexpected size of packs to verify: %v", plan.Stats().Size.Verify)

	err = plan.Execute(context.TODO(), restic.NewNoopPrinter())
	remainingPacks := listPackFiles(t, be)

	repo = TestOpenBackend(t, be)
	rtest.OK(t, repo.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory))
	switch {
	case dryRun:
		// the packs to verify are only reported
		rtest.OK(t, err)
		rtest.Equals(t, restic.NewIDSet(removePack, keepPack), remainingPacks)
	case damageKept:
		rtest.Assert(t, errors.Is(err, ErrDuplicateVerification), "expected prune to refuse to remove the valid copy, got %v", err)
		rtest.Equals(t, restic.NewIDSet(removePack, keepPack), remainingPacks)
	default:
		rtest.OK(t, err)
		rtest.Equals(t, restic.NewIDSet(keepPack), remainingPacks)
		TestCheckRepo(t, repo)
	}

	// the used blob must still be readable
	buf, err := repo.LoadBlob(context.TODO(), blobs[0], nil)
	rtest.OK(t, err)
	rtest.Equals(t, bufs[0], buf)
}
