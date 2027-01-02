package index

import (
	"context"
	"fmt"
	"iter"
	"runtime"
	"sync"

	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/repository/pack"
	"github.com/restic/restic/internal/restic"
	"golang.org/x/sync/errgroup"
)

// MasterIndex is a collection of indexes and IDs of chunks that are in the process of being saved.
type MasterIndex struct {
	idx          []*Index
	pendingBlobs map[restic.BlobHandle]uint
	idxMutex     sync.RWMutex
}

// NewMasterIndex creates a new master index.
func NewMasterIndex() *MasterIndex {
	mi := &MasterIndex{}
	mi.clear()
	return mi
}

func (mi *MasterIndex) clear() {
	// Always add an empty final index, such that MergeFinalIndexes can merge into this.
	mi.idx = []*Index{NewIndex()}
	mi.idx[0].Finalize()
	mi.clearPendingBlobs()
}

func (mi *MasterIndex) clearPendingBlobs() {
	mi.pendingBlobs = make(map[restic.BlobHandle]uint)
}

// Lookup queries all known Indexes for the ID and returns all matches.
func (mi *MasterIndex) Lookup(bh restic.BlobHandle) []*pack.PackedBlob {
	mi.idxMutex.RLock()
	defer mi.idxMutex.RUnlock()

	var pbs []*pack.PackedBlob
	for _, idx := range mi.idx {
		pbs = idx.Lookup(bh, pbs)
	}

	return pbs
}

// LookupSize queries all known Indexes for the ID and returns the first match.
// Also returns true if the ID is pending.
func (mi *MasterIndex) LookupSize(bh restic.BlobHandle) (uint, bool) {
	mi.idxMutex.RLock()
	defer mi.idxMutex.RUnlock()

	// also return true if blob is pending
	if size, ok := mi.pendingBlobs[bh]; ok {
		return size, true
	}

	for _, idx := range mi.idx {
		if size, found := idx.LookupSize(bh); found {
			return size, found
		}
	}

	return 0, false
}

// AddPending adds a given blob to list of pending Blobs
// Before doing so it checks if this blob is already known.
// Returns true if adding was successful and false if the blob
// was already known
func (mi *MasterIndex) AddPending(bh restic.BlobHandle, size uint) bool {

	mi.idxMutex.Lock()
	defer mi.idxMutex.Unlock()

	// Check if blob is pending or in index
	if _, ok := mi.pendingBlobs[bh]; ok {
		return false
	}

	for _, idx := range mi.idx {
		if idx.Has(bh) {
			return false
		}
	}

	// really not known -> insert
	mi.pendingBlobs[bh] = size
	return true
}

// IDs returns the IDs of all indexes contained in the index.
func (mi *MasterIndex) IDs() restic.IDSet {
	mi.idxMutex.RLock()
	defer mi.idxMutex.RUnlock()

	ids := restic.NewIDSet()
	for _, idx := range mi.idx {
		if !idx.Final() {
			continue
		}
		indexIDs, err := idx.IDs()
		if err != nil {
			debug.Log("not using index, ID() returned error %v", err)
			continue
		}
		for _, id := range indexIDs {
			ids.Insert(id)
		}
	}
	return ids
}

// Packs returns all packs that are covered by the index.
// If packBlacklist is given, those packs are only contained in the
// resulting IDSet if they are contained in a non-final (newly written) index.
func (mi *MasterIndex) Packs(packBlacklist restic.IDSet) restic.IDSet {
	mi.idxMutex.RLock()
	defer mi.idxMutex.RUnlock()

	packs := restic.NewIDSet()
	for _, idx := range mi.idx {
		idxPacks := idx.Packs()
		if idx.final && len(packBlacklist) > 0 {
			idxPacks = idxPacks.Sub(packBlacklist)
		}
		packs.Merge(idxPacks)
	}

	return packs
}

// Insert adds a new index to the MasterIndex.
func (mi *MasterIndex) Insert(idx *Index) {
	mi.idxMutex.Lock()
	defer mi.idxMutex.Unlock()

	mi.idx = append(mi.idx, idx)
}

// StorePack remembers the id and pack in the index.
func (mi *MasterIndex) StorePack(ctx context.Context, id restic.ID, blobs pack.Blobs, r restic.SaverUnpacked[restic.FileType]) error {
	mi.storePack(id, blobs)
	return mi.saveFullIndex(ctx, r)
}

func (mi *MasterIndex) storePack(id restic.ID, blobs pack.Blobs) {
	mi.idxMutex.Lock()
	defer mi.idxMutex.Unlock()

	// delete blobs from pending
	for _, blob := range blobs {
		delete(mi.pendingBlobs, restic.BlobHandle{Type: blob.Type, ID: blob.ID})
	}

	for _, idx := range mi.idx {
		if !idx.Final() {
			idx.StorePack(id, blobs)
			return
		}
	}

	newIdx := NewIndex()
	newIdx.StorePack(id, blobs)
	mi.idx = append(mi.idx, newIdx)
}

// finalizeNotFinalIndexes finalizes all indexes that
// have not yet been saved and returns that list
func (mi *MasterIndex) finalizeNotFinalIndexes() []*Index {
	mi.idxMutex.Lock()
	defer mi.idxMutex.Unlock()

	var list []*Index

	for _, idx := range mi.idx {
		if !idx.Final() {
			idx.Finalize()
			list = append(list, idx)
		}
	}

	debug.Log("return %d indexes", len(list))
	return list
}

// finalizeFullIndexes finalizes all indexes that are full and returns that list.
func (mi *MasterIndex) finalizeFullIndexes() []*Index {
	mi.idxMutex.Lock()
	defer mi.idxMutex.Unlock()

	var list []*Index

	debug.Log("checking %d indexes", len(mi.idx))
	for _, idx := range mi.idx {
		if idx.Final() {
			continue
		}

		if Full(idx) {
			debug.Log("index %p is full", idx)
			idx.Finalize()
			list = append(list, idx)
		} else {
			debug.Log("index %p not full", idx)
		}
	}

	debug.Log("return %d indexes", len(list))
	return list
}

// Values returns an iterator over all blobs known to the index. This blocks any
// modification of the index.
func (mi *MasterIndex) Values() iter.Seq[*pack.PackedBlob] {
	return func(yield func(*pack.PackedBlob) bool) {
		mi.idxMutex.RLock()
		defer mi.idxMutex.RUnlock()

		for _, idx := range mi.idx {
			for pb := range idx.Values() {
				if !yield(pb) {
					return
				}
			}
		}
	}
}

// PackBlobSeq adapts an iterator of index entries to restic.PackBlob.
func PackBlobSeq(blobs iter.Seq[*pack.PackedBlob]) iter.Seq[restic.PackBlob] {
	return func(yield func(restic.PackBlob) bool) {
		for blob := range blobs {
			if !yield(blob) {
				return
			}
		}
	}
}

// MergeFinalIndexes merges all final indexes together.
// After calling, there will be only one big final index in MasterIndex
// containing all final index contents.
// Indexes that are not final are left untouched.
// This merging can only be called after all index files are loaded - as
// removing of superseded index contents is only possible for unmerged indexes.
func (mi *MasterIndex) MergeFinalIndexes() error {
	mi.idxMutex.Lock()
	defer mi.idxMutex.Unlock()

	if len(mi.idx) == 0 {
		return nil
	}

	// preallocate space for all blob types
	for typ := range restic.NumBlobTypes {
		size := 0
		for _, idx := range mi.idx {
			size += int(idx.Len(typ))
		}

		mi.idx[0].Preallocate(typ, size)
	}

	// The first index is always final and the one to merge into
	newIdx := mi.idx[:1]
	for i := 1; i < len(mi.idx); i++ {
		idx := mi.idx[i]
		// clear reference in masterindex as it may become stale
		mi.idx[i] = nil
		// do not merge indexes that have no id set
		ids, _ := idx.IDs()
		if !idx.Final() || len(ids) == 0 {
			newIdx = append(newIdx, idx)
		} else {
			err := mi.idx[0].merge(idx)
			if err != nil {
				return fmt.Errorf("MergeFinalIndexes: %w", err)
			}
		}
	}
	mi.idx = newIdx

	return nil
}

func (mi *MasterIndex) Load(ctx context.Context, r restic.ListerLoaderUnpacked, p restic.Counter, cb func(id restic.ID, idx *Index, err error) error) error {
	defer p.Done()
	indexList, err := restic.MemorizeList(ctx, r, restic.IndexFile)
	if err != nil {
		return err
	}
	loadedIDs, err := mi.prepareIncrementalLoad(ctx, indexList)
	if err != nil {
		return err
	}
	var numIndexFiles uint64
	err = indexList.List(ctx, restic.IndexFile, func(id restic.ID, _ int64) error {
		if loadedIDs.Has(id) {
			// skip already loaded indexes
			return nil
		}
		numIndexFiles++
		return nil
	})
	if err != nil {
		return err
	}
	p.SetMax(numIndexFiles)

	err = ForAllIndexes(ctx, indexList, r, func(id restic.ID, idx *Index, err error) error {
		if loadedIDs.Has(id) {
			// skip already loaded indexes
			return nil
		}
		p.Add(1)
		if cb != nil {
			err = cb(id, idx, err)
		}
		if err != nil {
			return err
		}
		// special case to allow check to ignore index loading errors
		if idx == nil {
			return nil
		}
		mi.Insert(idx)
		return nil
	})

	if err != nil {
		return err
	}

	return mi.MergeFinalIndexes()
}

func (mi *MasterIndex) prepareIncrementalLoad(ctx context.Context, indexList restic.Lister) (restic.IDSet, error) {
	mi.idxMutex.Lock()
	// support incremental loading, while also ensuring that the result is identical to the result of a full load into a new MasterIndex
	mi.clearPendingBlobs()
	defer mi.idxMutex.Unlock()

	// the first index is always final so this can't actually fail
	loadedIDList, err := mi.idx[0].IDs()
	if err != nil {
		panic("internal error - failed to get index IDs")
	}
	loadedIDs := restic.NewIDSet(loadedIDList...)

	indexFiles := restic.NewIDSet()
	err = indexList.List(ctx, restic.IndexFile, func(id restic.ID, _ int64) error {
		indexFiles.Insert(id)
		return nil
	})
	if err != nil {
		return nil, err
	}

	if len(loadedIDs.Sub(indexFiles)) > 0 {
		// indexes can only be removed by prune, which shouldn't happen concurrently, but behave correctly anyways
		mi.clear()
		loadedIDs = nil
	}

	return loadedIDs, nil
}

type MasterIndexRewriteOpts struct {
	SaveProgress   restic.Counter
	DeleteProgress func() restic.Counter
	DeleteReport   func(id restic.ID, err error)
}

// Rewrite removes packs whose ID is in excludePacks from all known indexes.
// It also removes the rewritten index files and those listed in extraObsolete.
// If oldIndexes is not nil, then only the indexes in this set are processed.
// This is used by repair index to only rewrite and delete the old indexes.
//
// Must not be called concurrently to any other MasterIndex operation.
func (mi *MasterIndex) Rewrite(ctx context.Context, repo restic.Unpacked[restic.FileType], excludePacks restic.IDSet, oldIndexes restic.IDSet, extraObsolete restic.IDs, opts MasterIndexRewriteOpts) error {
	for _, idx := range mi.idx {
		if !idx.Final() {
			panic("internal error - index must be saved before calling MasterIndex.Rewrite")
		}
	}

	var indexes restic.IDSet
	if oldIndexes != nil {
		// repair index adds new index entries for already existing pack files
		// only remove the old (possibly broken) entries by only processing old indexes
		indexes = oldIndexes
	} else {
		indexes = mi.IDs()
	}

	p := opts.SaveProgress
	if p == nil {
		p = restic.NoopCounter
	}
	p.SetMax(uint64(len(indexes)))

	// reset state which is not necessary for Rewrite and just consumes a lot of memory
	// the index state would be invalid after Rewrite completes anyways
	mi.clear()
	runtime.GC()

	// copy excludePacks to prevent unintended sideeffects
	excludePacks = excludePacks.Clone()
	if excludePacks == nil {
		excludePacks = restic.NewIDSet()
	}
	debug.Log("start rebuilding index of %d indexes, excludePacks: %v", len(indexes), excludePacks)
	wg, wgCtx := errgroup.WithContext(ctx)

	idxCh := make(chan restic.ID)
	wg.Go(func() error {
		defer close(idxCh)
		for id := range indexes {
			select {
			case idxCh <- id:
			case <-wgCtx.Done():
				return wgCtx.Err()
			}
		}
		return nil
	})

	var rewriteWg sync.WaitGroup
	type rewriteTask struct {
		idx *Index
	}
	rewriteCh := make(chan rewriteTask)
	loader := func() error {
		defer rewriteWg.Done()
		for id := range idxCh {
			buf, err := repo.LoadUnpacked(wgCtx, restic.IndexFile, id)
			if err != nil {
				return fmt.Errorf("LoadUnpacked(%v): %w", id.Str(), err)
			}
			idx, err := DecodeIndex(buf, id)
			if err != nil {
				return err
			}

			select {
			case rewriteCh <- rewriteTask{idx}:
			case <-wgCtx.Done():
				return wgCtx.Err()
			}

		}
		return nil
	}
	// loading an index can take quite some time such that this is probably CPU-bound
	// the index files are probably already cached at this point
	loaderCount := runtime.GOMAXPROCS(0)
	// run workers on ch
	for range loaderCount {
		rewriteWg.Add(1)
		wg.Go(loader)
	}
	wg.Go(func() error {
		rewriteWg.Wait()
		close(rewriteCh)
		return nil
	})

	obsolete := restic.NewIDSet(extraObsolete...)
	saveCh := make(chan *Index)

	wg.Go(func() error {
		defer close(saveCh)
		// duplicate packs must be tracked separately to allow the `EachByPack` loop to check
		// for duplicate index entries with different blobs.
		// this is necessary to work around a bug in restic < 0.10.0 where the blobs of
		// a pack file could be split over multiple indexes.
		packBlobsIDSet := restic.NewIDSet()
		newIndex := NewIndex()
		for task := range rewriteCh {
			// always rewrite indexes that include a pack that must be removed or is a duplicate or that are not full
			if len(task.idx.Packs().Intersect(excludePacks)) == 0 && Full(task.idx) && !Oversized(task.idx) {
				// check that no pack index entry is a duplicate of an already processed one
				idxPackBlobsIDSet := restic.NewIDSet()
				for pbs := range task.idx.EachByPack(wgCtx, excludePacks) {
					idxPackBlobsIDSet.Insert(PackBlobsHash(pbs))
				}
				if len(idxPackBlobsIDSet.Intersect(packBlobsIDSet)) == 0 {
					// index is already up to date
					// make sure that each pack is only stored exactly once in the index
					packBlobsIDSet.Merge(idxPackBlobsIDSet)
					p.Add(1)
					continue
				}
			}

			ids, err := task.idx.IDs()
			if err != nil || len(ids) != 1 {
				panic("internal error, index has no ID")
			}
			obsolete.Merge(restic.NewIDSet(ids...))

			for pbs := range task.idx.EachByPack(wgCtx, excludePacks) {
				// only filter pack blobs with matching packID and blobs
				packBlobsID := PackBlobsHash(pbs)
				if packBlobsIDSet.Has(packBlobsID) {
					continue
				}
				packBlobsIDSet.Insert(packBlobsID)

				newIndex.StorePack(pbs.PackID, pbs.Blobs)
				if Full(newIndex) {
					select {
					case saveCh <- newIndex:
					case <-wgCtx.Done():
						return wgCtx.Err()
					}
					newIndex = NewIndex()
				}
			}
			if wgCtx.Err() != nil {
				return wgCtx.Err()
			}
			p.Add(1)
		}

		select {
		case saveCh <- newIndex:
		case <-wgCtx.Done():
		}
		return nil
	})

	var savers errgroup.Group
	// encoding an index can take quite some time such that this can be CPU- or IO-bound
	// do not add repo.Connections() here as there are already the loader goroutines.
	savers.SetLimit(runtime.GOMAXPROCS(0))

	for idx := range saveCh {
		savers.Go(func() error {
			idx.Finalize()
			if len(idx.packs) == 0 {
				return nil
			}
			_, err := idx.SaveIndex(wgCtx, repo)
			return err
		})
	}

	wg.Go(savers.Wait)

	err := wg.Wait()
	p.Done()
	if err != nil {
		return fmt.Errorf("failed to rewrite indexes: %w", err)
	}

	p = restic.NoopCounter
	if opts.DeleteProgress != nil {
		p = opts.DeleteProgress()
	}
	defer p.Done()
	return restic.ParallelRemove(ctx, repo, obsolete, restic.IndexFile, func(id restic.ID, err error) error {
		if opts.DeleteReport != nil {
			opts.DeleteReport(id, err)
		}
		return err
	}, p)
}

// SaveFallback saves all known indexes to index files, leaving out any
// packs whose ID is contained in packBlacklist from finalized indexes.
// It is only intended for use by prune with the UnsafeRecovery option.
//
// Must not be called concurrently to any other MasterIndex operation.
func (mi *MasterIndex) SaveFallback(ctx context.Context, repo restic.SaverRemoverUnpacked[restic.FileType], excludePacks restic.IDSet, p restic.Counter) error {
	p.SetMax(uint64(len(mi.Packs(excludePacks))))

	mi.idxMutex.Lock()
	defer mi.idxMutex.Unlock()

	debug.Log("start rebuilding index of %d indexes, excludePacks: %v", len(mi.idx), excludePacks)

	obsolete := restic.NewIDSet()
	wg, wgCtx := errgroup.WithContext(ctx)
	// keep concurrency bounded as we're on a fallback path
	wg.SetLimit(1 + int(repo.Connections()))

	ch := make(chan *Index)
	wg.Go(func() error {
		defer close(ch)
		newIndex := NewIndex()
		for _, idx := range mi.idx {
			if idx.Final() {
				ids, err := idx.IDs()
				if err != nil {
					panic("internal error - finalized index without ID")
				}
				debug.Log("adding index ids %v to supersedes field", ids)
				obsolete.Merge(restic.NewIDSet(ids...))
			}

			for pbs := range idx.EachByPack(wgCtx, excludePacks) {
				newIndex.StorePack(pbs.PackID, pbs.Blobs)
				p.Add(1)
				if Full(newIndex) {
					select {
					case ch <- newIndex:
					case <-wgCtx.Done():
						return wgCtx.Err()
					}
					newIndex = NewIndex()
				}
			}
			if wgCtx.Err() != nil {
				return wgCtx.Err()
			}
		}

		select {
		case ch <- newIndex:
		case <-wgCtx.Done():
		}
		return nil
	})

	for idx := range ch {
		wg.Go(func() error {
			idx.Finalize()
			_, err := idx.SaveIndex(wgCtx, repo)
			return err
		})
	}

	err := wg.Wait()
	p.Done()
	// the index no longer matches to stored state
	mi.clear()

	return err
}

// saveIndex saves all indexes in the backend.
func (mi *MasterIndex) saveIndex(ctx context.Context, r restic.SaverUnpacked[restic.FileType], indexes ...*Index) error {
	for i, idx := range indexes {
		debug.Log("Saving index %d", i)

		sid, err := idx.SaveIndex(ctx, r)
		if err != nil {
			return err
		}

		debug.Log("Saved index %d as %v", i, sid)
	}

	return mi.MergeFinalIndexes()
}

// Flush saves all new indexes in the backend.
func (mi *MasterIndex) Flush(ctx context.Context, r restic.SaverUnpacked[restic.FileType]) error {
	return mi.saveIndex(ctx, r, mi.finalizeNotFinalIndexes()...)
}

// saveFullIndex saves all full indexes in the backend.
func (mi *MasterIndex) saveFullIndex(ctx context.Context, r restic.SaverUnpacked[restic.FileType]) error {
	return mi.saveIndex(ctx, r, mi.finalizeFullIndexes()...)
}

// ListPacks returns the blobs of the specified pack files grouped by pack file.
func (mi *MasterIndex) ListPacks(ctx context.Context, packs restic.IDSet) <-chan PackBlobs {
	out := make(chan PackBlobs)
	go func() {
		defer close(out)
		if len(packs) == 0 {
			return
		}

		// Keep peak memory bounded for large pack sets (same 1/16 bound as
		// before), while scanning the index only once for smaller pack subsets.
		const minPacksPerBatch = 4096
		numBatches := 1
		for numBatches < 16 && len(packs) > numBatches*minPacksPerBatch {
			numBatches *= 2
		}
		batchMask := byte(numBatches - 1)

		batches := make([][]restic.ID, numBatches)
		for packID := range packs {
			b := packID[0] & batchMask
			batches[b] = append(batches[b], packID)
		}

		var packSlot []uint32
		for b, batchPacks := range batches {
			if len(batchPacks) == 0 {
				continue
			}
			if ctx.Err() != nil {
				return
			}

			batchMap := make(map[restic.ID]uint32, len(batchPacks))
			results := make([]PackBlobs, len(batchPacks))
			for i, packID := range batchPacks {
				results[i].PackID = packID
				batchMap[packID] = uint32(i + 1)
			}
			// allow GC of batch ID list once copied into results
			batches[b] = nil

			var ok bool
			packSlot, ok = mi.collectPackBatch(ctx, batchMask, byte(b), batchMap, results, packSlot)
			if !ok {
				return
			}

			// pass on packs
			for i := range results {
				pb := results[i]
				// allow GC
				results[i].Blobs = nil
				select {
				case out <- pb:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out
}

func (mi *MasterIndex) collectPackBatch(ctx context.Context, batchMask, batchID byte, batchMap map[restic.ID]uint32, results []PackBlobs, packSlot []uint32) ([]uint32, bool) {
	mi.idxMutex.RLock()
	defer mi.idxMutex.RUnlock()

	for _, idx := range mi.idx {
		var ok bool
		packSlot, ok = collectIndexPackBatch(ctx, idx, batchMask, batchID, batchMap, results, packSlot)
		if !ok {
			return packSlot, false
		}
	}
	return packSlot, true
}

func collectIndexPackBatch(ctx context.Context, idx *Index, batchMask, batchID byte, batchMap map[restic.ID]uint32, results []PackBlobs, packSlot []uint32) ([]uint32, bool) {
	idx.m.RLock()
	defer idx.m.RUnlock()

	if len(idx.packs) == 0 {
		return packSlot, true
	}

	if cap(packSlot) < len(idx.packs) {
		packSlot = make([]uint32, len(idx.packs))
	} else {
		packSlot = packSlot[:len(idx.packs)]
		clear(packSlot)
	}

	matched := false
	for pIdx, packID := range idx.packs {
		if packID[0]&batchMask != batchID {
			continue
		}
		if slot, ok := batchMap[packID]; ok {
			packSlot[pIdx] = slot
			matched = true
		}
	}
	if !matched {
		return packSlot, true
	}

	for typ := range idx.byType {
		blobType := restic.BlobType(typ)
		for block := range idx.byType[typ].blockList.blocks() {
			if ctx.Err() != nil {
				return packSlot, false
			}
			for i := range block {
				e := &block[i]
				slot := packSlot[e.packIndex]
				if slot == 0 {
					continue
				}
				dst := &results[slot-1].Blobs
				if *dst == nil {
					*dst = make(pack.Blobs, 0, 8)
				}
				*dst = append(*dst, pack.Blob{
					BlobHandle:         restic.BlobHandle{ID: e.id, Type: blobType},
					Length:             uint(e.length),
					Offset:             uint(e.offset),
					UncompressedLength: uint(e.uncompressedLength),
				})
			}
		}
	}

	return packSlot, true
}

// Only for use by AssociatedSet
func (mi *MasterIndex) blobIndex(h restic.BlobHandle) int {
	mi.idxMutex.RLock()
	defer mi.idxMutex.RUnlock()

	// other indexes are ignored as their ids can change when merged into the main index
	return mi.idx[0].BlobIndex(h)
}

// Only for use by AssociatedSet
func (mi *MasterIndex) stableLen(t restic.BlobType) uint {
	mi.idxMutex.RLock()
	defer mi.idxMutex.RUnlock()

	// other indexes are ignored as their ids can change when merged into the main index
	return mi.idx[0].Len(t)
}
