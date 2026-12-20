package rechunker

import (
	"context"
	"fmt"
	"math"
	"sync"

	"github.com/hashicorp/golang-lru/v2/simplelru"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/restic"
	"golang.org/x/sync/errgroup"
)

type BlobCache struct {
	mu sync.RWMutex
	c  *simplelru.LRU[restic.ID, []byte]

	idx Index

	free, size int

	waitingPacks restic.IDSet                // set of packs waiting for download
	queuedBlobs  map[restic.ID]chan struct{} // blob ready event channel; open by requestDownload(), closed by downloaders
	downloadCh   chan restic.ID              // pack download request channel; produced by requestDownload(), consumed by downloaders

	changeStream       chan BlobCacheChangeStream
	changeStreamDone   chan struct{}
	changeStreamClosed bool

	ignored restic.IDSet // set of ignored blobs; blobs in this set are excluded from download

	wg *errgroup.Group

	closed bool
	done   chan struct{}
}

type BlobCacheConfig struct {
	size           int
	numDownloaders int

	repo PackLoader
	idx  Index

	enableChangeStream     bool
	changeStreamBufferSize int
}

type BlobCacheChangeStream struct {
	blobsReady   restic.IDs
	blobsEvicted restic.IDs
}

const overhead = len(restic.ID{}) + 64

func NewBlobCache(ctx context.Context, wg *errgroup.Group, cfg BlobCacheConfig) *BlobCache {
	if cfg.size < 256*(1<<20) {
		panic("blob cache size should be at least 256 MiB")
	}
	debug.Log("Creating blob cache of size %v", cfg.size)

	c := &BlobCache{
		idx: cfg.idx,

		size: cfg.size,
		free: cfg.size,

		waitingPacks: restic.NewIDSet(),
		queuedBlobs:  map[restic.ID]chan struct{}{},
		downloadCh:   make(chan restic.ID),

		ignored: restic.NewIDSet(),

		wg: wg,

		done: make(chan struct{}),
	}

	if cfg.enableChangeStream {
		c.changeStream = make(chan BlobCacheChangeStream, cfg.changeStreamBufferSize)
		c.changeStreamDone = make(chan struct{})
	}

	lru, err := simplelru.NewLRU(math.MaxInt, func(_ restic.ID, v []byte) {
		c.free += cap(v) + overhead
	})
	if err != nil {
		panic(err)
	}
	c.c = lru

	download := createDownloadFn(ctx, cfg.repo)
	c.startDownloaders(ctx, cfg.numDownloaders, download)

	return c
}

type blobBucket = map[restic.ID][]byte
type downloadFn func(packID restic.ID, blobs []restic.BlobHandle) (blobBucket, error)

func createDownloadFn(ctx context.Context, repo PackLoader) downloadFn {
	return func(packID restic.ID, blobs []restic.BlobHandle) (blobBucket, error) {
		bb := blobBucket{}
		err := repo.LoadBlobsFromPack(ctx, packID, blobs,
			func(blob restic.BlobHandle, buf []byte, err error) error {
				if err != nil {
					return err
				}
				newBuf := make([]byte, len(buf))
				copy(newBuf, buf)
				bb[blob.ID] = newBuf

				return nil
			})
		if err != nil {
			return blobBucket{}, err
		}
		return bb, nil
	}
}

func (c *BlobCache) startDownloaders(ctx context.Context, numDownloaders int,
	download downloadFn) {
	downloader := func() error {
		debug.Log("Starting blob cache downloader")
		defer debug.Log("Stopping blob cache downloader")

		for {
			// listen to pack download request
			var packID restic.ID
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-c.done:
				return nil
			case packID = <-c.downloadCh:
			}

			// determine which blobs to download,
			// ensure those blobs are queued,
			// and pop the pack from the waiting set
			c.mu.Lock()
			var filtered []restic.BlobHandle
			for _, blob := range c.idx.PackToBlobs(packID) {
				ignored := c.ignored.Has(blob.ID)
				ready := c.c.Contains(blob.ID)
				if !ignored && !ready {
					filtered = append(filtered, blob)
				}
			}

			for _, blob := range filtered {
				if _, ok := c.queuedBlobs[blob.ID]; !ok {
					c.queuedBlobs[blob.ID] = make(chan struct{})
				}
			}
			delete(c.waitingPacks, packID)
			c.mu.Unlock()

			// skip if no blobs to download
			if len(filtered) == 0 {
				continue
			}

			// download blobs from the repo
			debug.Log("Starting download of %v blobs in pack %v", len(filtered), packID.Str())
			blobs, err := download(packID, filtered)
			if err != nil {
				return err
			}

			// store downloaded blobs to the cache,
			// and notify that blobs are ready
			var ready, evicted restic.IDs
			c.mu.Lock()
			for id, data := range blobs {
				size := cap(data) + overhead
				for size > c.free { // evict old blobs if there is not enough free space
					id, _, ok := c.c.RemoveOldest()
					if ok {
						evicted = append(evicted, id)
					} else {
						defer c.mu.Unlock()
						return fmt.Errorf("not enough cache size to store a blob; needs at least %d bytes, but has only %d bytes", size, c.free)
					}
				}
				if !c.c.Contains(id) {
					// add to the cache only if the blob does not exist
					c.c.Add(id, data)
					c.free -= size
				}
				if _, ok := c.queuedBlobs[id]; ok {
					close(c.queuedBlobs[id])
					delete(c.queuedBlobs, id)
				}
				ready = append(ready, id)
			}
			currentCacheUsage := c.size - c.free // for debug logging
			c.mu.Unlock()

			debug.Log("%v blobs are evicted.", len(evicted))
			debug.Log("Pack %v loaded. Current cache usage: %v", packID.Str(), currentCacheUsage)
			debug.Log("Pack %v includes the following blobs: \n%v", packID.Str(), ready.String())

			if c.changeStream != nil {
				change := BlobCacheChangeStream{
					blobsReady:   ready,
					blobsEvicted: evicted,
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-c.changeStreamDone:
				case c.changeStream <- change:
				}
			}

			// debugStats: track maximum memory usage
			if debugStats != nil {
				debugStats.UpdateMax("max_cache_usage", currentCacheUsage)
			}
		}
	}

	for range numDownloaders {
		c.wg.Go(downloader)
	}
}

func (c *BlobCache) Get(ctx context.Context, id restic.ID, buf []byte) ([]byte, <-chan []byte) {
	c.mu.Lock()
	blob, ok := c.c.Get(id) // try to retrieve blob, with recency update
	c.mu.Unlock()

	if ok { // case 1: cache hit. return that blob immediately
		if cap(buf) < len(blob) {
			debug.Log("Allocating new buf, as it has smaller capacity than chunk size.")
			buf = make([]byte, len(blob))
		} else {
			buf = buf[:len(blob)]
		}
		copy(buf, blob)

		debug.Log("Cache hit. Returning blob %v", id.Str())
		return buf, nil
	}

	// case 2: cache miss. return chOut (where downloaded blob will be delivered)
	debug.Log("Cache miss. Requesting async get for blob %v", id.Str())
	chOut := c.asyncGet(ctx, id, buf)

	return nil, chOut
}

func (c *BlobCache) asyncGet(ctx context.Context, id restic.ID, buf []byte) <-chan []byte {
	out := make(chan []byte, 1)

	c.wg.Go(func() error {
		for {
			c.mu.RLock()
			blob, ready := c.c.Peek(id)
			finish, queued := c.queuedBlobs[id]
			c.mu.RUnlock()

			if ready { // case A: blob is now ready in the cache
				if cap(buf) < len(blob) {
					debug.Log("Allocating new buf, as it has smaller capacity than chunk size.")
					buf = make([]byte, len(blob))
				} else {
					buf = buf[:len(blob)]
				}
				copy(buf, blob)

				debug.Log("Blob %v is now ready in the cache. Passing blob data to channel.", id.Str())
				out <- buf
				return nil
			}
			if queued { // case B: blob is queued, but not yet ready
				debug.Log("Waiting for blob %v to be ready in the cache.", id.Str())
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-finish: // wait until download complete
					continue
				}
			}

			// case C: blob is not queued
			// add to the download queue
			debug.Log("Requesting download of the pack containing blob %v", id.Str())
			err := c.requestPackDownload(ctx, id)
			if err != nil {
				return err
			}
		}
	})

	return out
}

func (c *BlobCache) requestPackDownload(ctx context.Context, id restic.ID) error {
	packID := c.idx.BlobToPack(id)
	if packID.IsNull() {
		return fmt.Errorf("unknown blob: %v", id.Str())
	}

	var isFollower, queued bool
	c.mu.Lock()
	// it is not impossible that the blob wasn't ready nor queued at asyncGet check time,
	// but ready at this moment; though it is highly unlikely.
	if c.c.Contains(id) {
		c.mu.Unlock()
		return nil
	}
	// if the blob is already queued, it is likely that the pack is being downloaded
	if _, queued = c.queuedBlobs[id]; !queued {
		c.queuedBlobs[id] = make(chan struct{})
	}
	// the first one to request a pack (leader) has responsibility to initiate the pack download;
	// others (follower) wait until their requested blobs are ready in the cache
	isFollower = c.waitingPacks.Has(packID)
	if !queued && !isFollower {
		// leader does the job (1): mark the pack in the waiting set
		c.waitingPacks.Insert(packID)
	}
	c.mu.Unlock()

	if isFollower || queued { // follower has nothing to do
		return nil
	}

	// leader does the job (2): send packID to inform the downloader
	select {
	case <-ctx.Done():
		return ctx.Err()
	case c.downloadCh <- packID:
		return nil
	}
}

func (c *BlobCache) GetChangeStream() <-chan BlobCacheChangeStream {
	return c.changeStream
}

func (c *BlobCache) CloseChangeStream() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.changeStreamClosed && c.changeStream != nil {
		c.changeStreamClosed = true
		close(c.changeStreamDone)
	}
}

func (c *BlobCache) Ignore(ids restic.IDs) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, id := range ids {
		c.ignored.Insert(id)
		_ = c.c.Remove(id)
	}

	if debugStats != nil {
		debugStats.Add("ignored_blob_count", len(ids))
	}
}

func (c *BlobCache) Close() {
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.done)
	}
}

type BlobLoaderWithCache struct {
	repo  PackLoader
	cache *BlobCache
}

func (l *BlobLoaderWithCache) LoadBlob(ctx context.Context, h restic.BlobHandle, buf []byte) ([]byte, error) {
	blob, ch := l.cache.Get(ctx, h.ID, buf)
	if blob == nil { // wait for blob to be downloaded
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case blob = <-ch:
		}
	}
	return blob, nil
}

type PackLoader interface {
	LoadBlobsFromPack(context.Context, restic.ID, []restic.BlobHandle, func(restic.BlobHandle, []byte, error) error) error
}

func WrapWithCache(ctx context.Context, wg *errgroup.Group, cfg BlobCacheConfig) (*BlobLoaderWithCache, *BlobCache) {
	r := &BlobLoaderWithCache{
		repo:  cfg.repo,
		cache: NewBlobCache(ctx, wg, cfg),
	}

	debug.Log("Wrapped the repository with blob cache.")
	return r, r.cache
}
