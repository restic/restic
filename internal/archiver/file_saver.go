package archiver

import (
	"context"
	"fmt"
	"io"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/fs"
	"github.com/restic/restic/internal/object"
	"github.com/restic/restic/internal/restic"
	"golang.org/x/sync/errgroup"
)

// fileSaver concurrently saves incoming files to the repo.
type fileSaver struct {
	uploader restic.BlobSaverAsync

	chunkerFactory restic.ChunkerFactory

	ch chan<- func(ctx context.Context, chunker restic.Chunker)

	CompleteBlob func(bytes uint64)

	NodeFromFileInfo func(snPath, filename string, meta toNoder, ignoreXattrListError bool) (*data.Node, error)
}

// newFileSaver returns a new file saver. A worker pool with fileWorkers is
// started, it is stopped when ctx is cancelled.
func newFileSaver(ctx context.Context, wg *errgroup.Group, uploader restic.BlobSaverAsync, chunkerFactory restic.ChunkerFactory, fileWorkers uint) *fileSaver {
	ch := make(chan func(ctx context.Context, chunker restic.Chunker))
	debug.Log("new file saver with %v file workers", fileWorkers)

	s := &fileSaver{
		uploader:       uploader,
		chunkerFactory: chunkerFactory,
		ch:             ch,

		CompleteBlob: func(uint64) {},
	}

	for range fileWorkers {
		wg.Go(func() error {
			chunker := chunkerFactory.NewChunker()
			for {
				select {
				case <-ctx.Done():
					return nil
				case job, ok := <-ch:
					if !ok {
						return nil
					}
					job(ctx, chunker)
				}
			}
		})
	}

	return s
}

func (s *fileSaver) TriggerShutdown() {
	close(s.ch)
}

// fileCompleteFunc is called when the file has been saved.
type fileCompleteFunc func(*data.Node, ItemStats)

// Save stores the file f and returns the data once it has been completed. The
// file is closed by Save. completeReading is only called if the file was read
// successfully. complete is always called. If completeReading is called, then
// this will always happen before calling complete. The callbacks must not block.
func (s *fileSaver) Save(ctx context.Context, snPath string, target string, file fs.File, start func(), completeReading func(), complete fileCompleteFunc) futureNode {
	fn, ch := newFutureNode()

	select {
	case s.ch <- func(ctx context.Context, chunker restic.Chunker) {
		s.saveFile(ctx, chunker, snPath, target, file, start, func() {
			if completeReading != nil {
				completeReading()
			}
		}, func(res futureNodeResult) {
			if complete != nil {
				complete(res.node, res.stats)
			}
			ch <- res
			close(ch)
		})
	}:
	case <-ctx.Done():
		debug.Log("not sending job, context is cancelled: %v", ctx.Err())
		_ = file.Close()
		close(ch)
	}

	return fn
}

// saveFile stores the file f in the repo, then closes it.
func (s *fileSaver) saveFile(ctx context.Context, chnker restic.Chunker, snPath string, target string, f fs.File, start func(), finishReading func(), finish func(res futureNodeResult)) {
	start()

	fnr := futureNodeResult{
		snPath: snPath,
		target: target,
	}

	completeError := func(err error) {
		fnr.err = fmt.Errorf("failed to save %q: %w", target, err)
		fnr.node = nil
		fnr.stats = ItemStats{}
		finish(fnr)
	}

	debug.Log("%v", snPath)

	node, err := s.NodeFromFileInfo(snPath, target, f, false)
	if err != nil {
		_ = f.Close()
		completeError(err)
		return
	}

	if node.Type != data.NodeTypeFile {
		_ = f.Close()
		completeError(errors.Errorf("node type %q is wrong", node.Type))
		return
	}

	chnker.Reset()
	writer := object.NewWriter(ctx, restic.DataBlob, chnker, s.uploader)
	writer.CompleteBlob = s.CompleteBlob
	size, err := io.Copy(writer, f)
	if err != nil {
		_ = f.Close()
		writer.Cancel()
		completeError(err)
		return
	}
	finishReading()
	err = f.Close()
	if err != nil {
		writer.Cancel()
		completeError(err)
		return
	}
	writer.CompleteAsync(func(ids restic.IDs, err error) {
		if err != nil {
			completeError(err)
			return
		}
		fnr.node = node
		fnr.node.Content = ids
		fnr.node.Size = uint64(size)
		fnr.stats.DataBlobs, fnr.stats.DataSize, fnr.stats.DataSizeInRepo = writer.Stats()
		finish(fnr)
	})
}
