package checker_test

import (
	"context"
	"io"
	"math/rand"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/data/checker"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/repository"
	"github.com/restic/restic/internal/restic"
	"github.com/restic/restic/internal/test"
)

var checkerTestData = filepath.Join("testdata", "checker-test-repo.tar.gz")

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

func checkPacks(chkr *repository.Checker) []error {
	return collectErrors(context.TODO(), chkr.Packs)
}

func checkStruct(chkr *checker.Checker) []error {
	err := chkr.LoadSnapshots(context.TODO(), &data.SnapshotFilter{}, nil)
	if err != nil {
		return []error{err}
	}
	return collectErrors(context.TODO(), func(ctx context.Context, errChan chan<- error) {
		chkr.Structure(ctx, restic.NoopCounter, errChan)
	})
}

func checkData(chkr *repository.Checker) []error {
	return collectErrors(
		context.TODO(),
		func(ctx context.Context, errCh chan<- error) {
			chkr.ReadPacks(ctx, func(packs map[restic.ID]int64) map[restic.ID]int64 {
				return packs
			}, restic.NewNoopPrinter(), errCh)
		},
	)
}

func assertOnlyMixedPackHints(t *testing.T, hints []error) {
	for _, err := range hints {
		if _, ok := err.(*repository.ErrMixedPack); !ok {
			t.Fatalf("expected mixed pack hint, got %v", err)
		}
	}
}

func TestCheckRepo(t *testing.T) {
	repository.TestInjectKey(t, restic.TestParseID("7bb3065bfb17da7430dc4dde4741d6db3dd83fdb0829500cf105755e067f879a"), `{"mac":{"k":"W1Y8bmQNJg6TAmuDt7lbpQ==","r":"r43DBmAdmwtQneoBTGAABQ=="},"encrypt":"JuZGBs6joRiLzqkyMWhmbZMLHe8+5oH6MDE5I6M8R/I="}`)
	repo, _ := repository.TestFromFixture(t, checkerTestData)

	chkr := checker.New(repo, false)
	packChkr := repo.Checker()
	hints, errs := packChkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	if len(errs) > 0 {
		t.Fatalf("expected no errors, got %v: %v", len(errs), errs)
	}
	assertOnlyMixedPackHints(t, hints)
	if len(hints) == 0 {
		t.Fatal("expected mixed pack warnings, got none")
	}

	test.OKs(t, checkPacks(packChkr))
	test.OKs(t, checkStruct(chkr))
}

func TestMissingPack(t *testing.T) {
	repository.TestInjectKey(t, restic.TestParseID("7bb3065bfb17da7430dc4dde4741d6db3dd83fdb0829500cf105755e067f879a"), `{"mac":{"k":"W1Y8bmQNJg6TAmuDt7lbpQ==","r":"r43DBmAdmwtQneoBTGAABQ=="},"encrypt":"JuZGBs6joRiLzqkyMWhmbZMLHe8+5oH6MDE5I6M8R/I="}`)
	repo, be := repository.TestFromFixture(t, checkerTestData)

	packID := restic.TestParseID("657f7fb64f6a854fff6fe9279998ee09034901eded4e6db9bcee0e59745bbce6")
	test.OK(t, be.Remove(context.TODO(), backend.Handle{Type: backend.PackFile, Name: packID.String()}))

	packChkr := repo.Checker()
	hints, errs := packChkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	if len(errs) > 0 {
		t.Fatalf("expected no errors, got %v: %v", len(errs), errs)
	}
	assertOnlyMixedPackHints(t, hints)

	errs = checkPacks(packChkr)

	test.Assert(t, len(errs) == 1,
		"expected exactly one error, got %v", len(errs))

	if err, ok := errs[0].(*repository.ErrPackMetadata); ok {
		test.Equals(t, packID, err.ID)
	} else {
		t.Errorf("expected error returned by checker.Packs() to be PackError, got %v", err)
	}
}

func TestUnreferencedPack(t *testing.T) {
	repository.TestInjectKey(t, restic.TestParseID("7bb3065bfb17da7430dc4dde4741d6db3dd83fdb0829500cf105755e067f879a"), `{"mac":{"k":"W1Y8bmQNJg6TAmuDt7lbpQ==","r":"r43DBmAdmwtQneoBTGAABQ=="},"encrypt":"JuZGBs6joRiLzqkyMWhmbZMLHe8+5oH6MDE5I6M8R/I="}`)
	repo, be := repository.TestFromFixture(t, checkerTestData)

	// index 3f1a only references pack 60e0
	packID := "60e0438dcb978ec6860cc1f8c43da648170ee9129af8f650f876bad19f8f788e"
	indexID := restic.TestParseID("3f1abfcb79c6f7d0a3be517d2c83c8562fba64ef2c8e9a3544b4edaf8b5e3b44")
	test.OK(t, be.Remove(context.TODO(), backend.Handle{Type: backend.IndexFile, Name: indexID.String()}))

	packChkr := repo.Checker()
	hints, errs := packChkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	if len(errs) > 0 {
		t.Fatalf("expected no errors, got %v: %v", len(errs), errs)
	}
	assertOnlyMixedPackHints(t, hints)

	errs = checkPacks(packChkr)

	test.Assert(t, len(errs) == 1,
		"expected exactly one error, got %v", len(errs))

	if err, ok := errs[0].(*repository.ErrPackMetadata); ok {
		test.Equals(t, packID, err.ID.String())
	} else {
		t.Errorf("expected error returned by checker.Packs() to be PackError, got %v", err)
	}
}

func TestUnreferencedBlobs(t *testing.T) {
	repository.TestInjectKey(t, restic.TestParseID("7bb3065bfb17da7430dc4dde4741d6db3dd83fdb0829500cf105755e067f879a"), `{"mac":{"k":"W1Y8bmQNJg6TAmuDt7lbpQ==","r":"r43DBmAdmwtQneoBTGAABQ=="},"encrypt":"JuZGBs6joRiLzqkyMWhmbZMLHe8+5oH6MDE5I6M8R/I="}`)
	repo, be := repository.TestFromFixture(t, checkerTestData)

	snapshotID := restic.TestParseID("51d249d28815200d59e4be7b3f21a157b864dc343353df9d8e498220c2499b02")
	test.OK(t, be.Remove(context.TODO(), backend.Handle{Type: backend.SnapshotFile, Name: snapshotID.String()}))

	unusedBlobsBySnapshot := restic.BlobHandles{
		restic.TestParseHandle("58c748bbe2929fdf30c73262bd8313fe828f8925b05d1d4a87fe109082acb849", restic.DataBlob),
		restic.TestParseHandle("988a272ab9768182abfd1fe7d7a7b68967825f0b861d3b36156795832c772235", restic.DataBlob),
		restic.TestParseHandle("c01952de4d91da1b1b80bc6e06eaa4ec21523f4853b69dc8231708b9b7ec62d8", restic.TreeBlob),
		restic.TestParseHandle("bec3a53d7dc737f9a9bee68b107ec9e8ad722019f649b34d474b9982c3a3fec7", restic.TreeBlob),
		restic.TestParseHandle("2a6f01e5e92d8343c4c6b78b51c5a4dc9c39d42c04e26088c7614b13d8d0559d", restic.TreeBlob),
		restic.TestParseHandle("18b51b327df9391732ba7aaf841a4885f350d8a557b2da8352c9acf8898e3f10", restic.DataBlob),
	}

	sort.Sort(unusedBlobsBySnapshot)

	chkr := checker.New(repo, true)
	packChkr := repo.Checker()
	hints, errs := packChkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	if len(errs) > 0 {
		t.Fatalf("expected no errors, got %v: %v", len(errs), errs)
	}
	assertOnlyMixedPackHints(t, hints)

	test.OKs(t, checkPacks(packChkr))
	test.OKs(t, checkStruct(chkr))

	blobs, err := chkr.UnusedBlobs(context.TODO())
	test.OK(t, err)
	sort.Sort(blobs)

	test.Equals(t, unusedBlobsBySnapshot, blobs)
}

func TestModifiedIndex(t *testing.T) {
	repository.TestInjectKey(t, restic.TestParseID("7bb3065bfb17da7430dc4dde4741d6db3dd83fdb0829500cf105755e067f879a"), `{"mac":{"k":"W1Y8bmQNJg6TAmuDt7lbpQ==","r":"r43DBmAdmwtQneoBTGAABQ=="},"encrypt":"JuZGBs6joRiLzqkyMWhmbZMLHe8+5oH6MDE5I6M8R/I="}`)
	repo, be := repository.TestFromFixture(t, checkerTestData)

	done := make(chan struct{})
	defer close(done)

	h := backend.Handle{
		Type: backend.IndexFile,
		Name: "90f838b4ac28735fda8644fe6a08dbc742e57aaf81b30977b4fefa357010eafd",
	}
	var data []byte
	test.OK(t, be.Load(context.TODO(), h, 0, 0, func(rd io.Reader) error {
		var err error
		data, err = io.ReadAll(rd)
		return err
	}))
	// save the index again with a modified name so that the hash doesn't match
	// the content any more
	h2 := backend.Handle{
		Type: backend.IndexFile,
		Name: "80f838b4ac28735fda8644fe6a08dbc742e57aaf81b30977b4fefa357010eafd",
	}
	test.OK(t, be.Save(context.TODO(), h2, backend.NewByteReader(data, be.Hasher())))

	packChkr := repo.Checker()
	hints, errs := packChkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	if len(errs) == 0 {
		t.Fatalf("expected errors not found")
	}

	for _, err := range errs {
		t.Logf("found expected error %v", err)
	}

	assertOnlyMixedPackHints(t, hints)
}

var checkerDuplicateIndexTestData = filepath.Join("testdata", "duplicate-packs-in-index-test-repo.tar.gz")

func TestDuplicatePacksInIndex(t *testing.T) {
	repository.TestInjectKey(t, restic.TestParseID("b9883c60bed42db51be171ca52f055104b6ea7cfa2bc381c05b2b1f78231280c"), `{"mac":{"k":"maQ4ILA872XnDxHVEno94A==","r":"OptMBABwkgIsMQcHME8cBw=="},"encrypt":"janrR1efN7HyQ8kOZ9zhHixooZ/e+WelH0mT4v9WskQ="}`)
	repo, _ := repository.TestFromFixture(t, checkerDuplicateIndexTestData)

	packChkr := repo.Checker()
	hints, errs := packChkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	if len(hints) == 0 {
		t.Fatalf("did not get expected checker hints for duplicate packs in indexes")
	}

	found := false
	for _, hint := range hints {
		if _, ok := hint.(*repository.ErrDuplicatePacks); ok {
			found = true
		} else {
			t.Errorf("got unexpected hint: %v", hint)
		}
	}

	if !found {
		t.Fatalf("did not find hint ErrDuplicatePacks")
	}

	if len(errs) > 0 {
		t.Errorf("expected no errors, got %v: %v", len(errs), errs)
	}
}

// errorBackend randomly modifies data after reading.
type errorBackend struct {
	backend.Backend
	ProduceErrors bool
}

func (b errorBackend) Load(ctx context.Context, h backend.Handle, length int, offset int64, consumer func(rd io.Reader) error) error {
	return b.Backend.Load(ctx, h, length, offset, func(rd io.Reader) error {
		if b.ProduceErrors {
			return consumer(errorReadCloser{Reader: rd})
		}
		return consumer(rd)
	})
}

type errorReadCloser struct {
	io.Reader
	shortenBy      int
	maxErrorOffset int // if 0, the error can be injected at any offset
}

func (erd errorReadCloser) Read(p []byte) (int, error) {
	n, err := erd.Reader.Read(p)
	if n > 0 {
		maxOffset := n
		if erd.maxErrorOffset > 0 {
			maxOffset = min(erd.maxErrorOffset, maxOffset)
		}
		induceError(p[:maxOffset])
	}
	if n > erd.shortenBy {
		n -= erd.shortenBy
	}
	return n, err
}

// induceError flips a bit in the slice.
func induceError(data []byte) {
	pos := rand.Intn(len(data))
	data[pos] ^= 1
}

// errorOnceBackend randomly modifies data when reading a file for the first time.
type errorOnceBackend struct {
	backend.Backend
	m              sync.Map
	shortenBy      int
	maxErrorOffset int
}

func (b *errorOnceBackend) Load(ctx context.Context, h backend.Handle, length int, offset int64, consumer func(rd io.Reader) error) error {
	_, isRetry := b.m.LoadOrStore(h, struct{}{})
	err := b.Backend.Load(ctx, h, length, offset, func(rd io.Reader) error {
		if !isRetry && h.Type != backend.ConfigFile {
			return consumer(errorReadCloser{Reader: rd, shortenBy: b.shortenBy, maxErrorOffset: b.maxErrorOffset})
		}
		return consumer(rd)
	})
	if err == nil {
		return nil
	}
	// retry if the consumer returned an error
	return b.Backend.Load(ctx, h, length, offset, func(rd io.Reader) error {
		return consumer(rd)
	})
}

func TestCheckerModifiedData(t *testing.T) {
	repo, _, be := repository.TestRepositoryWithVersion(t, 0)
	sn := data.TestCreateSnapshot(t, repo, time.Unix(1470492820, 207401672), 2)
	t.Logf("archived as %v", sn.ID().Str())

	errBe := &errorBackend{Backend: be}

	for _, test := range []struct {
		name   string
		be     backend.Backend
		damage func()
		check  func(t *testing.T, err error)
	}{
		{
			"errorBackend",
			errBe,
			func() {
				errBe.ProduceErrors = true
			},
			func(t *testing.T, err error) {
				if err == nil {
					t.Fatal("no error found, checker is broken")
				}
			},
		},
		{
			"errorOnceBackend",
			&errorOnceBackend{Backend: be},
			func() {},
			func(t *testing.T, err error) {
				if !strings.Contains(err.Error(), "check successful on second attempt, original error pack") {
					t.Fatalf("wrong error found, got %v", err)
				}
			},
		},
		{
			// ignore if a backend returns incomplete garbled data on the first try
			"corruptPartialOnceBackend",
			&errorOnceBackend{Backend: be, shortenBy: 10, maxErrorOffset: 100},
			func() {},
			func(t *testing.T, err error) {
				test.Assert(t, err == nil, "unexpected error found, got %v", err)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkRepo := repository.TestOpenBackend(t, test.be)

			chkr := checker.New(checkRepo, false)
			packChkr := checkRepo.Checker()

			hints, errs := packChkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
			if len(errs) > 0 {
				t.Fatalf("expected no errors, got %v: %v", len(errs), errs)
			}

			if len(hints) > 0 {
				t.Errorf("expected no hints, got %v: %v", len(hints), hints)
			}

			test.damage()
			var err error
			for _, err := range checkPacks(packChkr) {
				t.Logf("pack error: %v", err)
			}

			for _, err := range checkStruct(chkr) {
				t.Logf("struct error: %v", err)
			}

			for _, cerr := range checkData(packChkr) {
				t.Logf("data error: %v", cerr)
				if err == nil {
					err = cerr
				}
			}

			test.check(t, err)
		})
	}
}

// loadTreesOnceRepository allows each tree to be loaded only once
type loadTreesOnceRepository struct {
	*repository.Repository
	loadedTrees   restic.IDSet
	mutex         sync.Mutex
	DuplicateTree bool
}

func (r *loadTreesOnceRepository) LoadBlob(ctx context.Context, bh restic.BlobHandle, buf []byte) ([]byte, error) {
	if bh.Type != restic.TreeBlob {
		return r.Repository.LoadBlob(ctx, bh, buf)
	}
	r.mutex.Lock()
	defer r.mutex.Unlock()

	if r.loadedTrees.Has(bh.ID) {
		// additionally store error to ensure that it cannot be swallowed
		r.DuplicateTree = true
		return nil, errors.Errorf("trying to load tree with id %v twice", bh.ID)
	}
	r.loadedTrees.Insert(bh.ID)
	return r.Repository.LoadBlob(ctx, bh, buf)
}

func TestCheckerNoDuplicateTreeDecodes(t *testing.T) {
	repository.TestInjectKey(t, restic.TestParseID("7bb3065bfb17da7430dc4dde4741d6db3dd83fdb0829500cf105755e067f879a"), `{"mac":{"k":"W1Y8bmQNJg6TAmuDt7lbpQ==","r":"r43DBmAdmwtQneoBTGAABQ=="},"encrypt":"JuZGBs6joRiLzqkyMWhmbZMLHe8+5oH6MDE5I6M8R/I="}`)
	repo, _ := repository.TestFromFixture(t, checkerTestData)
	checkRepo := &loadTreesOnceRepository{
		Repository:  repo,
		loadedTrees: restic.NewIDSet(),
	}

	chkr := checker.New(checkRepo, false)
	packChkr := repo.Checker()
	hints, errs := packChkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	if len(errs) > 0 {
		t.Fatalf("expected no errors, got %v: %v", len(errs), errs)
	}
	assertOnlyMixedPackHints(t, hints)

	test.OKs(t, checkPacks(packChkr))
	test.OKs(t, checkStruct(chkr))
	test.Assert(t, len(checkRepo.loadedTrees) > 0, "intercepting tree loading did not work")
	test.Assert(t, !checkRepo.DuplicateTree, "detected duplicate tree loading")
}

// delayRepository delays read of a specific handle.
type delayRepository struct {
	*repository.Repository
	DelayTree      restic.ID
	UnblockChannel chan struct{}
	Unblocker      sync.Once
	Triggered      bool
}

func (r *delayRepository) LoadBlob(ctx context.Context, bh restic.BlobHandle, buf []byte) ([]byte, error) {
	if bh.Type == restic.TreeBlob && bh.ID == r.DelayTree {
		<-r.UnblockChannel
	}
	return r.Repository.LoadBlob(ctx, bh, buf)
}

func (r *delayRepository) LookupBlobSize(bh restic.BlobHandle) (uint, bool) {
	if bh.ID == r.DelayTree && bh.Type == restic.DataBlob {
		r.Unblock()
	}
	return r.Repository.LookupBlobSize(bh)
}

func (r *delayRepository) Unblock() {
	r.Unblocker.Do(func() {
		close(r.UnblockChannel)
		r.Triggered = true
	})
}

func TestCheckerBlobTypeConfusion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	repo := repository.TestRepository(t)

	damagedNode := &data.Node{
		Name:    "damaged",
		Type:    data.NodeTypeFile,
		Mode:    0644,
		Size:    42,
		Content: restic.IDs{restic.TestParseID("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")},
	}
	damagedNodes := []*data.Node{damagedNode}

	var id restic.ID
	test.OK(t, repo.WithBlobUploader(ctx, func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
		id = data.TestSaveNodes(t, ctx, uploader, damagedNodes)
		return nil
	}))

	buf, err := repo.LoadBlob(ctx, restic.BlobHandle{Type: restic.TreeBlob, ID: id}, nil)
	test.OK(t, err)

	test.OK(t, repo.WithBlobUploader(ctx, func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
		var err error
		_, _, _, err = uploader.SaveBlob(ctx, restic.DataBlob, buf, id, false)
		return err
	}))

	malNode := &data.Node{
		Name:    "aaaaa",
		Type:    data.NodeTypeFile,
		Mode:    0644,
		Size:    uint64(len(buf)),
		Content: restic.IDs{id},
	}
	dirNode := &data.Node{
		Name:    "bbbbb",
		Type:    data.NodeTypeDir,
		Mode:    0755,
		Subtree: &id,
	}

	rootNodes := []*data.Node{malNode, dirNode}

	var rootID restic.ID
	test.OK(t, repo.WithBlobUploader(ctx, func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
		rootID = data.TestSaveNodes(t, ctx, uploader, rootNodes)
		return nil
	}))

	snapshot, err := data.NewSnapshot([]string{"/damaged"}, []string{"test"}, "foo", time.Now())
	test.OK(t, err)

	snapshot.Tree = &rootID

	snapID, err := data.SaveSnapshot(ctx, repo, snapshot)
	test.OK(t, err)

	t.Logf("saved snapshot %v", snapID.Str())

	delayRepo := &delayRepository{
		Repository:     repo,
		DelayTree:      id,
		UnblockChannel: make(chan struct{}),
	}

	chkr := checker.New(delayRepo, false)
	packChkr := repo.Checker()

	go func() {
		<-ctx.Done()
		delayRepo.Unblock()
	}()

	hints, errs := packChkr.LoadIndex(ctx, restic.NoopTerminalCounterFactory)
	if len(errs) > 0 {
		t.Fatalf("expected no errors, got %v: %v", len(errs), errs)
	}

	if len(hints) > 0 {
		t.Errorf("expected no hints, got %v: %v", len(hints), hints)
	}

	errFound := false

	for _, err := range checkStruct(chkr) {
		t.Logf("struct error: %v", err)
		errFound = true
	}

	test.OK(t, ctx.Err())

	if !errFound {
		t.Fatal("no error found, checker is broken")
	}
	test.Assert(t, delayRepo.Triggered, "delay repository did not trigger")
}

func loadBenchRepository(t *testing.B) (*checker.Checker, *repository.Checker, restic.Repository) {
	repository.TestInjectKey(t, restic.TestParseID("7bb3065bfb17da7430dc4dde4741d6db3dd83fdb0829500cf105755e067f879a"), `{"mac":{"k":"W1Y8bmQNJg6TAmuDt7lbpQ==","r":"r43DBmAdmwtQneoBTGAABQ=="},"encrypt":"JuZGBs6joRiLzqkyMWhmbZMLHe8+5oH6MDE5I6M8R/I="}`)
	repo, _ := repository.TestFromFixture(t, checkerTestData)

	chkr := checker.New(repo, false)
	packChkr := repo.Checker()
	hints, errs := packChkr.LoadIndex(context.TODO(), restic.NoopTerminalCounterFactory)
	if len(errs) > 0 {
		t.Fatalf("expected no errors, got %v: %v", len(errs), errs)
	}

	for _, err := range hints {
		if _, ok := err.(*repository.ErrMixedPack); !ok {
			t.Fatalf("expected mixed pack hint, got %v", err)
		}
	}
	return chkr, packChkr, repo
}

func BenchmarkChecker(t *testing.B) {
	chkr, packChkr, _ := loadBenchRepository(t)

	t.ResetTimer()

	for i := 0; i < t.N; i++ {
		test.OKs(t, checkPacks(packChkr))
		test.OKs(t, checkStruct(chkr))
		test.OKs(t, checkData(packChkr))
	}
}

func benchmarkSnapshotScaling(t *testing.B, newSnapshots int) {
	chkr, packChkr, repo := loadBenchRepository(t)

	snID := restic.TestParseID("51d249d28815200d59e4be7b3f21a157b864dc343353df9d8e498220c2499b02")
	sn2, err := data.LoadSnapshot(context.TODO(), repo, snID)
	if err != nil {
		t.Fatal(err)
	}

	treeID := sn2.Tree

	for i := range newSnapshots {
		sn, err := data.NewSnapshot([]string{"test" + strconv.Itoa(i)}, nil, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		sn.Tree = treeID

		_, err = data.SaveSnapshot(context.TODO(), repo, sn)
		if err != nil {
			t.Fatal(err)
		}
	}

	t.ResetTimer()

	for i := 0; i < t.N; i++ {
		test.OKs(t, checkPacks(packChkr))
		test.OKs(t, checkStruct(chkr))
		test.OKs(t, checkData(packChkr))
	}
}

func TestCheckerUnorderedTree(t *testing.T) {
	repo := repository.TestRepository(t)
	ctx := t.Context()

	var rootID restic.ID
	test.OK(t, repo.WithBlobUploader(ctx, func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
		rootID = data.TestSaveUnorderedSampleTree(t, ctx, uploader)
		return nil
	}))

	snapshot, err := data.NewSnapshot([]string{"/"}, nil, "test", time.Now())
	test.OK(t, err)
	snapshot.Tree = &rootID
	_, err = data.SaveSnapshot(ctx, repo, snapshot)
	test.OK(t, err)

	chkr := checker.New(repo, true)
	packChkr := repo.Checker()
	hints, errs := packChkr.LoadIndex(ctx, restic.NoopTerminalCounterFactory)
	if len(errs) > 0 {
		t.Fatalf("expected no index errors, got %v", errs)
	}
	if len(hints) > 0 {
		t.Fatalf("expected no index hints, got %v", hints)
	}

	var unordered int
	for _, err := range checkStruct(chkr) {
		treeErr, ok := err.(*checker.TreeError)
		if !ok {
			t.Fatalf("unexpected error %T %v", err, err)
		}
		for _, treeErr := range treeErr.Errors {
			checkErr, ok := treeErr.(*checker.Error)
			if !ok || !errors.Is(checkErr.Err, data.ErrTreeNotOrdered) {
				t.Fatalf("unexpected tree error %v", treeErr)
			}
			unordered++
		}
	}
	test.Equals(t, 2, unordered)

	unused, err := chkr.UnusedBlobs(ctx)
	test.OK(t, err)
	test.Equals(t, 0, len(unused))
}

func TestCheckerMalformedTree(t *testing.T) {
	repo := repository.TestRepository(t)
	ctx := t.Context()

	// The tree blob has a valid header, but the second node fails to decode.
	malformedTree := []byte(`{"nodes":[{"name":"a","type":"file","content":[]},broken]}`)

	var rootID restic.ID
	test.OK(t, repo.WithBlobUploader(ctx, func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
		var err error
		rootID, _, _, err = uploader.SaveBlob(ctx, restic.TreeBlob, malformedTree, restic.ID{}, false)
		return err
	}))

	snapshot, err := data.NewSnapshot([]string{"/"}, nil, "test", time.Now())
	test.OK(t, err)
	snapshot.Tree = &rootID
	_, err = data.SaveSnapshot(ctx, repo, snapshot)
	test.OK(t, err)

	// A mid-stream decode error must be reported, not crash the checker.
	chkr := checker.New(repo, true)
	errs := checkStruct(chkr)
	test.Equals(t, 1, len(errs))

	treeErr, ok := errs[0].(*checker.TreeError)
	test.Assert(t, ok, "expected TreeError, got %T", errs[0])
	test.Equals(t, rootID, treeErr.ID)
	test.Equals(t, 1, len(treeErr.Errors))

	checkErr, ok := treeErr.Errors[0].(*checker.Error)
	test.Assert(t, ok, "expected checker.Error, got %T", treeErr.Errors[0])
	test.Assert(t, strings.Contains(checkErr.Error(), "failed to decode tree"),
		"unexpected error message: %v", checkErr)
}

func TestCheckerSnapshotWithoutTree(t *testing.T) {
	repo := repository.TestRepository(t)
	ctx := t.Context()

	// A snapshot without a tree reference still parses correctly, but must
	// not crash the checker.
	snapshot, err := data.NewSnapshot([]string{"/"}, nil, "test", time.Now())
	test.OK(t, err)
	_, err = data.SaveSnapshot(ctx, repo, snapshot)
	test.OK(t, err)

	for _, tc := range []struct {
		name     string
		filtered bool
	}{
		{"unfiltered", false},
		{"filtered", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chkr := checker.New(repo, true)
			filter := &data.SnapshotFilter{}
			if tc.filtered {
				filter.Hosts = []string{"test"}
			}
			test.OK(t, chkr.LoadSnapshots(ctx, filter, nil))
			errs := collectErrors(ctx, func(ctx context.Context, errChan chan<- error) {
				chkr.Structure(ctx, restic.NoopCounter, errChan)
			})
			test.Equals(t, 1, len(errs))

			snapErr, ok := errs[0].(*checker.SnapshotError)
			test.Assert(t, ok, "expected SnapshotError, got %T", errs[0])
			test.Assert(t, strings.Contains(snapErr.Message.Error(), "has no tree"),
				"unexpected error message: %v", snapErr.Message)
		})
	}
}

func BenchmarkCheckerSnapshotScaling(b *testing.B) {
	counts := []int{50, 100, 200}
	for _, count := range counts {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			benchmarkSnapshotScaling(b, count)
		})
	}
}
