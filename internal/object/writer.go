package object

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"github.com/restic/restic/internal/restic"
)

// Writer writes data as blobs to a repository using chunker to split the data
// into chunks. It must either be completed to get the chunk IDs or cancelled
// to free the buffer.
type Writer struct {
	ctx    context.Context
	tpe    restic.BlobType
	chnker restic.Chunker
	saver  restic.BlobSaverAsync

	buf *restic.BlobBuffer

	lock              sync.Mutex
	content           restic.IDs
	remaining         int
	completionStarted atomic.Bool // completion was requested by user
	completed         bool        // completion callback was called
	completeErr       error

	// statistics
	blobs        int
	size         uint64
	sizeInRepo   uint64
	CompleteBlob func(uint64)
	completeCb   func(ids restic.IDs, err error)
}

var _ io.Writer = &Writer{}

func NewWriter(ctx context.Context, tpe restic.BlobType, chnker restic.Chunker, saver restic.BlobSaverAsync) *Writer {
	w := &Writer{
		ctx:          ctx,
		tpe:          tpe,
		chnker:       chnker,
		saver:        saver,
		content:      restic.IDs{},
		CompleteBlob: func(uint64) {},
	}
	chnker.Reset()
	return w
}

func (w *Writer) Write(data []byte) (int, error) {
	if w.completionStarted.Load() {
		return 0, errors.New("writer already completed")
	}

	n := len(data)
	for len(data) > 0 {
		if w.ctx.Err() != nil {
			w.releaseBuffer()
			return n - len(data), w.ctx.Err()
		}

		split := w.chnker.NextSplitPoint(data)
		if w.buf == nil {
			w.acquireBuffer()
		}

		if split == -1 {
			w.buf.Data = append(w.buf.Data, data...)
			break
		}

		w.buf.Data = append(w.buf.Data, data[:split]...)
		w.submitBuffer()
		data = data[split:]
	}

	return n, nil
}

func (w *Writer) acquireBuffer() {
	w.buf = w.saver.BlobBufferPool().Get()
}

func (w *Writer) releaseBuffer() {
	if w.buf != nil {
		w.buf.Release()
		w.buf = nil
	}
}

func (w *Writer) submitBuffer() {
	if w.buf == nil {
		return
	} else if len(w.buf.Data) == 0 {
		w.buf.Release()
		w.buf = nil
		return
	}

	size := len(w.buf.Data)
	w.lock.Lock()
	index := len(w.content)
	w.content = append(w.content, restic.ID{})
	w.remaining++
	w.lock.Unlock()
	w.saver.SaveBlobAsync(w.ctx, w.tpe, w.buf, restic.ID{}, false, w.blobSaved(index, size))
	w.buf = nil
	w.CompleteBlob(uint64(size))
}

func (w *Writer) blobSaved(index, size int) func(newID restic.ID, known bool, sizeInRepo int, err error) {
	return func(newID restic.ID, known bool, sizeInRepo int, err error) {
		w.lock.Lock()
		if w.completed {
			w.lock.Unlock()
			return
		}

		if err != nil {
			if w.completeErr == nil {
				w.completeErr = err
			}
		} else {
			w.content[index] = newID
			if !known {
				w.blobs++
				w.size += uint64(size)
				w.sizeInRepo += uint64(sizeInRepo)
			}
		}

		w.remaining--
		complete := w.tryComplete()
		w.lock.Unlock()
		if complete != nil {
			ids, completeErr := w.completionResult()
			complete(ids, completeErr)
		}
	}
}

// tryComplete returns the completion callback once all submitted blobs have
// finished. It must be called with w.lock held.
func (w *Writer) tryComplete() func(restic.IDs, error) {
	if !w.completionStarted.Load() || w.remaining != 0 || w.completed {
		return nil
	}
	w.completed = true
	return w.completeCb
}

func (w *Writer) completionResult() (restic.IDs, error) {
	w.lock.Lock()
	defer w.lock.Unlock()
	if w.completeErr != nil {
		return nil, w.completeErr
	}
	for _, id := range w.content {
		if id.IsNull() {
			panic("completed object with null ID")
		}
	}
	return w.content, nil
}

// Complete finishes writing the object and waits for all submitted blobs.
func (w *Writer) Complete() (restic.IDs, error) {
	var result restic.IDs
	var completeErr error
	ch := make(chan struct{})
	w.CompleteAsync(func(ids restic.IDs, err error) {
		result = ids
		completeErr = err
		close(ch)
	})
	<-ch
	return result, completeErr
}

// Cancel stops writing the object and releases buffers.
func (w *Writer) Cancel() {
	if w.completionStarted.Load() {
		panic("writer already completed")
	}

	w.releaseBuffer()
	w.lock.Lock()
	w.completionStarted.Store(true)
	w.completed = true
	w.lock.Unlock()
}

// CompleteAsync finishes writing the object and calls cb when all submitted
// blobs have finished.
func (w *Writer) CompleteAsync(cb func(ids restic.IDs, err error)) {
	if w.completionStarted.Load() {
		panic("writer already completed")
	}

	// can be written without a lock because tryComplete cannot complete yet
	w.completeCb = cb
	w.submitBuffer()
	w.lock.Lock()
	w.completionStarted.Store(true)
	complete := w.tryComplete()
	w.lock.Unlock()
	if complete != nil {
		ids, completeErr := w.completionResult()
		complete(ids, completeErr)
	}
}

// Stats returns the number of blobs, total size, and total size in the repo.
// It must only be called after Complete() has returned or after the CompleteAsync()
// callback was called.
func (w *Writer) Stats() (int, uint64, uint64) {
	return w.blobs, w.size, w.sizeInRepo
}
