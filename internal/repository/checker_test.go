package repository

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/feature"
	"github.com/restic/restic/internal/repository/pack"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

var checkerTestData = filepath.Join("..", "data", "checker", "testdata", "checker-test-repo.tar.gz")

func testWrapCheckPack(ctx context.Context, t *testing.T, repo *Repository,
	packID restic.ID, blobs pack.Blobs, size int64,
) error {
	t.Helper()
	bufRd := bufio.NewReaderSize(nil, maxStreamBufferSize)
	dec, err := zstd.NewReader(nil)
	rtest.OK(t, err)

	return checkPack(ctx, repo, packID, blobs, size, bufRd, dec)
}

// TestGapInBlobs creates a gap in the blob list by omitting the first entry before passing it to checkPack
func TestGapInBlobs(t *testing.T) {
	TestInjectKey(t, restic.TestParseID("7bb3065bfb17da7430dc4dde4741d6db3dd83fdb0829500cf105755e067f879a"), `{"mac":{"k":"W1Y8bmQNJg6TAmuDt7lbpQ==","r":"r43DBmAdmwtQneoBTGAABQ=="},"encrypt":"JuZGBs6joRiLzqkyMWhmbZMLHe8+5oH6MDE5I6M8R/I="}`)
	repo, _ := TestFromFixture(t, checkerTestData)

	err := repo.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	rtest.OK(t, err)

	repoPacks, err := pack.Size(context.TODO(), repo.ListBlobs(), false)
	rtest.OK(t, err)

	packID := restic.TestParseID("19a731a515618ec8b75fc0ff3b887d8feb83aef1001c9899f6702761142ed068")
	_, ok := repoPacks[packID]
	rtest.Assert(t, ok, "expected pack 19a731a515618ec8b75fc0ff3b887d8feb83aef1001c9899f6702761142ed068")

	blobs := pack.Blobs{}
	pb := <-repo.listPacksFromIndex(context.TODO(), restic.NewIDSet(packID))
	blobs = append(blobs, pb.Blobs...)

	// assertion for clarity, actually can't fail as the packfile content is fixed
	rtest.Assert(t, len(blobs) >= 2, "need at least 2 blobs in packfile 19a731a51")
	blobs = blobs[1:]
	err = testWrapCheckPack(context.TODO(), t, repo, packID, blobs, repoPacks[packID])

	var packErr *ErrPackData
	rtest.Assert(t, errors.As(err, &packErr), "expected ErrPackData, got: %T %v", err, err)
	rtest.Equals(t, packID, packErr.PackID)

	errText := err.Error()
	rtest.Assert(t, strings.Contains(errText, "gaps") || strings.Contains(errText, "overlapping"),
		"expected gap/overlap error in: %v", errText)
	rtest.Assert(t, strings.Contains(errText, "pack header size does not match"),
		"expected header size mismatch error in: %v", errText)
}

// helper functions for backend error fails

// collectErrors collects errors from checker methods
func collectErrors(ctx context.Context, f func(context.Context, chan<- error)) (errs []error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	errChan := make(chan error)

	go f(ctx, errChan)

	for err := range errChan {
		errs = append(errs, err)
	}

	return errs
}

// runReadPacks calls ReadPacks which loads data from specified packs and checks the integrity
func runReadPacks(chkr *Checker) []error {
	return collectErrors(context.TODO(),
		func(ctx context.Context, errCh chan<- error) {
			chkr.ReadPacks(ctx, func(packs map[restic.ID]int64) map[restic.ID]int64 {
				return packs
			}, restic.NewNoopPrinter(), errCh)
		})
}

// lastByteFlipBackend flips the last byte of every pack file on read,
// causing the SHA-256 hash computed by checkPackInner to differ from the
// content-addressed pack ID stored in the filename.
type lastByteFlipBackend struct {
	backend.Backend
}

func (b *lastByteFlipBackend) Load(ctx context.Context, h backend.Handle, length int, offset int64, consumer func(rd io.Reader) error) error {
	if h.Type != backend.PackFile {
		return b.Backend.Load(ctx, h, length, offset, consumer)
	}
	return b.Backend.Load(ctx, h, length, offset, func(rd io.Reader) error {
		buf, err := io.ReadAll(rd)
		if err != nil {
			return err
		}
		if len(buf) > 0 {
			buf[len(buf)-1] ^= 0xff
		}
		return consumer(bytes.NewReader(buf))
	})
}

// alwaysFailBackend returns a hard, non-partial error for every pack file
// load, simulating a complete download failure (e.g. network unreachable).

type alwaysFailBackend struct {
	backend.Backend
}

func (b *alwaysFailBackend) Load(ctx context.Context, h backend.Handle, length int, offset int64, consumer func(rd io.Reader) error) error {
	if h.Type == backend.PackFile {
		return errors.New("simulated total download failure")
	}
	return b.Backend.Load(ctx, h, length, offset, consumer)
}

// truncatingBackend returns only the first 8 bytes of every pack file,
// guaranteeing io.ErrUnexpectedEOF inside checkPackInner (a partial read).
type truncatingBackend struct {
	backend.Backend
}

func (b *truncatingBackend) Load(ctx context.Context, h backend.Handle, length int, offset int64, consumer func(rd io.Reader) error) error {
	if h.Type != backend.PackFile {
		return b.Backend.Load(ctx, h, length, offset, consumer)
	}
	return b.Backend.Load(ctx, h, length, offset, func(rd io.Reader) error {
		buf := make([]byte, 8)
		n, _ := io.ReadFull(rd, buf)
		return consumer(bytes.NewReader(buf[:n]))
	})
}

// setupChecker creates a repository with one snapshot, then re-opens the
// same backend through the given wrapper for use by the checker.
func setupChecker(t *testing.T, wrap func(backend.Backend) backend.Backend) *Checker {
	t.Helper()
	// Write a snapshot into a fresh in-memory repository.
	repo, be := TestRepositoryWithBackend(t, nil, 0, Options{})
	data.TestCreateSnapshot(t, repo, time.Unix(1470492820, 207401672), 2)

	// Re-open the same backend (now containing real pack files) through
	// the corruption wrapper so the checker reads corrupted data.
	checkRepo := TestOpenBackend(t, wrap(be))
	chkr := newChecker(checkRepo)

	// make sure the index is loaded
	err := checkRepo.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	rtest.OK(t, err)

	return chkr
}

// TestCheckPackHashMismatch verifies that checkPackInner detects when the
// bytes stored in the backend don't hash to the pack's content-addressed ID.
// Covers the `!hash.Equal(id)` branch → ErrPackData "unexpected pack id".
func TestCheckPackHashMismatch(t *testing.T) {
	chkr := setupChecker(t, func(be backend.Backend) backend.Backend {
		return &lastByteFlipBackend{Backend: be}
	})

	found := false
	dataErrs := runReadPacks(chkr)
	for _, err := range dataErrs {
		if strings.Contains(err.Error(), "unexpected pack id") {
			found = true
		}
	}
	rtest.Assert(t, found, "expected 'unexpected pack id' error, got: %v", dataErrs)
}

// TestCheckPackDownloadError verifies that a complete (non-partial) backend
// load failure is returned as a plain "download error" and NOT as ErrPackData.
func TestCheckPackDownloadError(t *testing.T) {
	chkr := setupChecker(t, func(be backend.Backend) backend.Backend {
		return &alwaysFailBackend{Backend: be}
	})

	dataErrs := runReadPacks(chkr)
	rtest.Assert(t, len(dataErrs) > 0, "expected download errors, got none")

	for _, err := range dataErrs {
		var packErr *ErrPackData
		rtest.Assert(t, !errors.As(err, &packErr),
			"complete download failure must NOT produce ErrPackData, got: %v", err)
		rtest.Assert(t, strings.Contains(err.Error(), "download error"),
			"expected 'download error' in message, got: %v", err)
	}
}

// TestCheckPackPartialDownloadError verifies that a partial read (truncated
// response) is returned as ErrPackData, so the check command can suggest
// `restic repair packs` for the affected pack.
// Covers the partialReadError branch of the be.Load error path.
func TestCheckPackPartialDownloadError(t *testing.T) {
	chkr := setupChecker(t, func(be backend.Backend) backend.Backend {
		return &truncatingBackend{Backend: be}
	})

	dataErrs := runReadPacks(chkr)
	rtest.Assert(t, len(dataErrs) > 0, "expected errors from truncated reads, got none")

	for _, err := range dataErrs {
		var packErr *ErrPackData
		rtest.Assert(t, errors.As(err, &packErr),
			"partial read must produce ErrPackData, got: %T %v", err, err)
	}
}

// warmupBackend simulates a backend where all handles needs to be warmed up.
type warmupBackend struct {
	backend.Backend
	handlesToWarmup []backend.Handle
	handlesAwaited  []backend.Handle
}

func (be *warmupBackend) Warmup(_ context.Context, h []backend.Handle) ([]backend.Handle, error) {
	be.handlesToWarmup = append(be.handlesToWarmup, h...)
	return h, nil
}

func (be *warmupBackend) WarmupWait(_ context.Context, h []backend.Handle) error {
	be.handlesAwaited = append(be.handlesAwaited, h...)
	return nil
}

func TestCheckerWarmup(t *testing.T) {
	defer feature.TestSetFlag(t, feature.Flag, feature.S3Restore, true)()

	var wBackend *warmupBackend
	chkr := setupChecker(t, func(be backend.Backend) backend.Backend {
		wBackend = &warmupBackend{Backend: be}
		return wBackend
	})

	errs := runReadPacks(chkr)
	rtest.Assert(t, len(errs) == 0, "expected no data error, got %v: %v", len(errs), errs)

	rtest.Assert(t, len(wBackend.handlesToWarmup) > 0, "found no handles to warmup")
	rtest.Equals(t, wBackend.handlesToWarmup, wBackend.handlesAwaited, "expected to wait for all cold handles")
}

// TestCheckPackWrongUncompressedLength checks that reading a pack reports a
// blob whose content is intact but whose length differs from the index entry.
func TestCheckPackWrongUncompressedLength(t *testing.T) {
	repo := TestRepository(t)

	// control: a blob with the correct length is not reported
	buf := bytes.Repeat([]byte("control"), 100)
	TestSaveBlobWithUncompressedLength(t, repo, buf, len(buf))
	errs := runReadPacks(newChecker(repo))
	rtest.Assert(t, len(errs) == 0, "expected no errors, got: %v", errs)

	for _, delta := range []int{-10, 10} {
		buf := bytes.Repeat([]byte(fmt.Sprintf("data%d", delta)), 100)
		blobID, packID := TestSaveBlobWithUncompressedLength(t, repo, buf, len(buf)+delta)

		found := false
		for _, err := range runReadPacks(newChecker(repo)) {
			var packErr *ErrPackData
			rtest.Assert(t, errors.As(err, &packErr), "expected ErrPackData, got: %T %v", err, err)
			if packErr.PackID.Equal(packID) {
				found = true
				want := fmt.Sprintf("has length %d, but the index claims %d", len(buf), len(buf)+delta)
				rtest.Assert(t, strings.Contains(err.Error(), want), "expected %q in: %v", want, err)
				rtest.Assert(t, strings.Contains(err.Error(), blobID.Str()), "expected blob ID %v in: %v", blobID.Str(), err)
			}
		}
		rtest.Assert(t, found, "wrong length %d of blob %v in pack %v not reported", len(buf)+delta, blobID, packID)
	}
}

// TestCheckIndexContradictoryBlobLength checks that LoadIndex reports blobs
// whose index entries disagree on the plaintext length.
func TestCheckIndexContradictoryBlobLength(t *testing.T) {
	repo, be := TestRepositoryWithBackend(t, nil, 0, Options{})

	buf := bytes.Repeat([]byte("contradictory "), 50)
	blobID, packID1 := TestSaveBlobWithUncompressedLength(t, repo, buf, len(buf))
	_, packID2 := TestSaveBlobWithUncompressedLength(t, repo, buf, len(buf)-10)

	// fresh repository: MasterIndex.Load skips already-loaded indexes
	checkRepo := TestOpenBackend(t, be)
	chkr := newChecker(checkRepo)
	hints, errs := chkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	rtest.Assert(t, len(errs) == 0, "expected no errors, got: %v", errs)

	found := false
	for _, hint := range hints {
		var contradictErr *ErrContradictoryBlobLength
		if errors.As(hint, &contradictErr) {
			found = true
			rtest.Equals(t, blobID, contradictErr.Blob.ID)
			rtest.Assert(t, contradictErr.Packs.Has(packID1), "expected pack %v in involved packs", packID1)
			rtest.Assert(t, contradictErr.Packs.Has(packID2), "expected pack %v in involved packs", packID2)
		}
	}
	rtest.Assert(t, found, "expected ErrContradictoryBlobLength hint for blob %v", blobID)
}
