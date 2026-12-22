package checker

import (
	"context"
	"fmt"
	"sync"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/repository"
	"github.com/restic/restic/internal/restic"
)

// Checker runs various checks on a repository. It is advisable to create an
// exclusive Lock in the repository before running any checks.
//
// A Checker only tests for internal errors within the data structures of the
// repository (e.g. missing blobs), and needs a valid Repository to work on.
type Checker struct {
	*repository.Checker
	blobRefs struct {
		sync.Mutex
		M restic.AssociatedBlobSet
	}
	trackUnused     bool
	lenOriginalArgs int

	snapshots restic.Lister

	repo restic.Repository

	// when snapshot filtering is being used
	snapshotFilter *data.SnapshotFilter
	args           []string
}

type checkerRepository interface {
	restic.Repository
	Checker() *repository.Checker
}

// New returns a new checker which runs on repo.
func New(repo checkerRepository, trackUnused bool) *Checker {
	c := &Checker{
		Checker:     repo.Checker(),
		repo:        repo,
		trackUnused: trackUnused,
	}

	c.blobRefs.M = c.repo.NewAssociatedBlobSet()

	return c
}

func (c *Checker) LoadSnapshots(ctx context.Context, snapshotFilter *data.SnapshotFilter, args []string, printer restic.Printer) error {
	var err error
	c.lenOriginalArgs = len(args)
	c.snapshots, err = restic.MemorizeList(ctx, c.repo, restic.SnapshotFile)
	if err != nil {
		return err
	}

	if len(args) > 0 {
		// extract all snapshots into a Set
		snaphotsIDs := restic.NewIDSet()
		err := c.snapshots.List(ctx, restic.SnapshotFile, func(id restic.ID, _ int64) error {
			snaphotsIDs.Insert(id)
			return nil
		})
		if err != nil {
			return err
		}

		argsNew := make([]string, 0, len(args))
		for _, idStr := range args {
			idTest, err := restic.ParseID(idStr)
			if err != nil {
				argsNew = append(argsNew, idStr)
				continue
			}

			// compare with repository snapshots
			if !snaphotsIDs.Has(idTest) {
				printer.E("warning: %v not found in repository, ignored", idStr)
				continue
			}
			argsNew = append(argsNew, idStr)
		}
		args = argsNew
	}
	c.args = args
	c.snapshotFilter = snapshotFilter
	return nil
}

// IsFiltered returns true if snapshot filtering is active
func (c *Checker) IsFiltered() bool {
	return c.lenOriginalArgs != 0 || !c.snapshotFilter.Empty()
}

func (c *Checker) DontReadData() bool {
	return c.lenOriginalArgs != len(c.args)
}

// Error is an error that occurred while checking a repository.
type Error struct {
	TreeID restic.ID
	Err    error
}

func (e *Error) Error() string {
	if !e.TreeID.IsNull() {
		return "tree " + e.TreeID.String() + ": " + e.Err.Error()
	}

	return e.Err.Error()
}

// TreeError collects several errors that occurred while processing a tree.
type TreeError struct {
	ID     restic.ID
	Errors []error
}

func (e *TreeError) Error() string {
	return fmt.Sprintf("tree %v: %v", e.ID, e.Errors)
}

type SnapshotError struct {
	ID      string
	Message error
}

func (e *SnapshotError) Error() string {
	return fmt.Sprintf("snapshot %v: %v", e.ID, e.Message)
}

func loadSnapshotTreeIDs(ctx context.Context, lister restic.Lister, repo restic.LoaderUnpacked) (ids restic.IDs, errs []error) {
	err := data.ForAllSnapshots(ctx, lister, repo, nil, func(id restic.ID, sn *data.Snapshot, err error) error {
		if err != nil {
			errs = append(errs, &SnapshotError{ID: id.String(), Message: err})
			return nil
		}
		treeID := *sn.Tree
		debug.Log("snapshot %v has tree %v", id, treeID)
		ids = append(ids, treeID)
		return nil
	})
	if err != nil {
		errs = append(errs, err)
	}

	return ids, errs
}

func (c *Checker) loadActiveTrees(ctx context.Context, snapshotFilter *data.SnapshotFilter, args []string) (trees restic.IDs, errs []error) {
	trees = []restic.ID{}
	errs = []error{}

	if !c.IsFiltered() {
		return loadSnapshotTreeIDs(ctx, c.snapshots, c.repo)
	}

	err := snapshotFilter.FindAll(ctx, c.snapshots, c.repo, args, func(id string, sn *data.Snapshot, err error) error {
		if err != nil {
			errs = append(errs, &SnapshotError{ID: id, Message: err})
			return nil
		} else if sn != nil {
			trees = append(trees, *sn.Tree)
		}
		return nil
	})

	if err != nil {
		errs = append(errs, err)
		return nil, errs
	}

	// track blobs to learn which packs need to be checked
	c.trackUnused = true
	return trees, errs
}

// Structure checks that for all snapshots all referenced data blobs and
// subtrees are available in the index. errChan is closed after all trees have
// been traversed.
func (c *Checker) Structure(ctx context.Context, p restic.Counter, errChan chan<- error) {
	trees, errs := c.loadActiveTrees(ctx, c.snapshotFilter, c.args)
	p.SetMax(uint64(len(trees)))
	debug.Log("need to check %d trees from snapshots, %d errs returned", len(trees), len(errs))

	defer close(errChan)
	for _, err := range errs {
		select {
		case <-ctx.Done():
			return
		case errChan <- err:
		}
	}

	err := data.StreamTrees(ctx, c.repo, trees, p, func(treeID restic.ID) bool {
		// blobRefs may be accessed in parallel by checkTree
		c.blobRefs.Lock()
		h := restic.BlobHandle{ID: treeID, Type: restic.TreeBlob}
		blobReferenced := c.blobRefs.M.Has(h)
		// noop if already referenced
		c.blobRefs.M.Insert(h)
		c.blobRefs.Unlock()
		return blobReferenced
	}, func(treeID restic.ID, err error, nodes data.TreeNodeIterator) error {
		debug.Log("check tree %v (err %v)", treeID, err)

		var errs []error
		if err != nil {
			errs = append(errs, err)
		} else {
			errs = c.checkTree(treeID, nodes)
		}
		if len(errs) == 0 {
			return nil
		}

		treeError := &TreeError{ID: treeID, Errors: errs}
		select {
		case <-ctx.Done():
			return nil
		case errChan <- treeError:
			debug.Log("tree %v: sent %d errors", treeError.ID, len(treeError.Errors))
		}

		return nil
	})

	// StreamTrees should not return an error because no worker returns an
	// error, so panic if that has changed somehow.
	if err != nil {
		panic(err)
	}
}

func (c *Checker) checkTree(id restic.ID, tree data.TreeNodeIterator) (errs []error) {
	debug.Log("checking tree %v", id)

	for item := range data.EnforceTreeOrder(tree) {
		if errors.Is(item.Error, data.ErrTreeNotOrdered) {
			errs = append(errs, &Error{TreeID: id, Err: item.Error})
		} else if item.Error != nil {
			errs = append(errs, &Error{TreeID: id, Err: errors.Errorf("failed to decode tree %v: %v", id, item.Error)})
			break
		}

		node := item.Node
		if node == nil {
			continue
		}
		switch node.Type {
		case data.NodeTypeFile:
			if node.Content == nil {
				errs = append(errs, &Error{TreeID: id, Err: errors.Errorf("file %q has nil blob list", node.Name)})
			}

			for b, blobID := range node.Content {
				if blobID.IsNull() {
					errs = append(errs, &Error{TreeID: id, Err: errors.Errorf("file %q blob %d has null ID", node.Name, b)})
					continue
				}
				// Note that we do not use the blob size. The "obvious" check
				// whether the sum of the blob sizes matches the file size
				// unfortunately fails in some cases that are not resolvable
				// by users, so we omit this check, see #1887

				_, found := c.repo.LookupBlobSize(restic.BlobHandle{Type: restic.DataBlob, ID: blobID})
				if !found {
					debug.Log("tree %v references blob %v which isn't contained in index", id, blobID)
					errs = append(errs, &Error{TreeID: id, Err: errors.Errorf("file %q blob %v not found in index", node.Name, blobID)})
				}
			}

			if c.trackUnused {
				// loop a second time to keep the locked section as short as possible
				c.blobRefs.Lock()
				for _, blobID := range node.Content {
					if blobID.IsNull() {
						continue
					}
					h := restic.BlobHandle{ID: blobID, Type: restic.DataBlob}
					c.blobRefs.M.Insert(h)
					debug.Log("blob %v is referenced", blobID)
				}
				c.blobRefs.Unlock()
			}

		case data.NodeTypeDir:
			if node.Subtree == nil {
				errs = append(errs, &Error{TreeID: id, Err: errors.Errorf("dir node %q has no subtree", node.Name)})
				continue
			}

			if node.Subtree.IsNull() {
				errs = append(errs, &Error{TreeID: id, Err: errors.Errorf("dir node %q subtree id is null", node.Name)})
				continue
			}

		case data.NodeTypeSymlink, data.NodeTypeSocket, data.NodeTypeCharDev, data.NodeTypeDev, data.NodeTypeFifo:
			// nothing to check

		default:
			errs = append(errs, &Error{TreeID: id, Err: errors.Errorf("node %q with invalid type %q", node.Name, node.Type)})
		}

		if node.Name == "" {
			errs = append(errs, &Error{TreeID: id, Err: errors.New("node with empty name")})
		}
	}

	return errs
}

// UnusedBlobs returns all blobs that have never been referenced.
func (c *Checker) UnusedBlobs(ctx context.Context) (blobs restic.BlobHandles, err error) {
	if !c.trackUnused {
		panic("only works when tracking blob references")
	}
	c.blobRefs.Lock()
	defer c.blobRefs.Unlock()

	debug.Log("checking %d blobs", c.blobRefs.M.Len())
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	for blob := range c.repo.ListBlobs() {
		if err := ctx.Err(); err != nil {
			return blobs, err
		}
		h := blob.Handle()
		if !c.blobRefs.M.Has(h) {
			debug.Log("blob %v not referenced", h)
			blobs = append(blobs, h)
		}
	}

	return blobs, nil
}

// ReadPacks wraps repository.ReadPacks:
// in case snapshot filtering is not active it calls repository.ReadPacks()
// with an unmodified parameter list
// Otherwise it calculates the packfiles needed, gets their sizes from the full
// packfile set and submits them to repository.ReadPacks()
func (c *Checker) ReadPacks(ctx context.Context, filter func(packs map[restic.ID]int64) map[restic.ID]int64, printer restic.Printer, errChan chan<- error) {
	// no snapshot filtering, pass through
	if !c.IsFiltered() {
		c.Checker.ReadPacks(ctx, filter, printer, errChan)
		return
	}

	packfileFilter := func(allPacks map[restic.ID]int64) map[restic.ID]int64 {
		filteredPacks := make(map[restic.ID]int64)
		c.blobRefs.Lock()
		defer c.blobRefs.Unlock()

		// convert used blobs into their encompassing packfiles
		for bh := range c.blobRefs.M.Keys() {
			for _, pb := range c.repo.LookupBlob(bh) {
				filteredPacks[pb.PackID()] = allPacks[pb.PackID()]
			}
		}

		return filter(filteredPacks)
	}

	c.Checker.ReadPacks(ctx, packfileFilter, printer, errChan)
}
