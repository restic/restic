package checker

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/repository"
	"github.com/restic/restic/internal/restic"
	"github.com/restic/restic/internal/ui"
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
	trackUnused bool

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

func (c *Checker) LoadSnapshots(ctx context.Context, snapshotFilter *data.SnapshotFilter, args []string) error {
	var err error
	c.snapshots, err = restic.MemorizeList(ctx, c.repo, restic.SnapshotFile)
	if err != nil {
		return err
	}

	c.args = args
	c.snapshotFilter = snapshotFilter
	return nil
}

// IsFiltered returns true if snapshot filtering is active
func (c *Checker) IsFiltered() bool {
	return len(c.args) != 0 || !c.snapshotFilter.Empty()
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

func (c *Checker) loadSnapshotTreeIDs(ctx context.Context, lister restic.Lister, repo restic.LoaderUnpacked) (ids restic.IDs, errs []error) {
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

func (c *Checker) streamTrees(ctx context.Context, p restic.Counter, errChan chan<- error, trees []restic.ID) error {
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

	return err
}

// Structure checks that all snapshots, all referenced data blobs and
// subtrees are available in the index. errChan is closed after all trees have
// been traversed.
// Structure always checks the full repository - no filter processing here
func (c *Checker) Structure(ctx context.Context, p restic.Counter, errChan chan<- error) {
	c.trackUnused = true
	trees, errs := c.loadSnapshotTreeIDs(ctx, c.snapshots, c.repo)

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

	err := c.streamTrees(ctx, p, errChan, trees)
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
// used only in test environments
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

// selectPacksByBucket selects subsets of packs by ranges of buckets.
func selectPacksByBucket(allPacks map[restic.ID]int64, bucket, totalBuckets uint) map[restic.ID]int64 {
	packs := make(map[restic.ID]int64)
	for pack, size := range allPacks {
		// If we ever check more than the first byte
		// of pack, update totalBucketsMax.
		if (uint(pack[0]) % totalBuckets) == (bucket - 1) {
			packs[pack] = size
		}
	}
	return packs
}

// selectRandomPacksByPercentage selects the given percentage of packs which are randomly chosen.
func selectRandomPacksByPercentage(allPacks map[restic.ID]int64, percentage float64) map[restic.ID]int64 {
	packCount := len(allPacks)
	packsToCheck := int(float64(packCount) * (percentage / 100.0))
	if packCount > 0 && packsToCheck < 1 {
		packsToCheck = 1
	}
	timeNs := time.Now().UnixNano()
	r := rand.New(rand.NewSource(timeNs))
	idx := r.Perm(packCount)

	var keys []restic.ID
	for k := range allPacks {
		keys = append(keys, k)
	}

	packs := make(map[restic.ID]int64)

	for i := 0; i < packsToCheck; i++ {
		id := keys[idx[i]]
		packs[id] = allPacks[id]
	}
	return packs
}

func selectRandomPacksByFileSize(allPacks map[restic.ID]int64, subsetSize int64, repoSize int64) map[restic.ID]int64 {
	subsetPercentage := (float64(subsetSize) / float64(repoSize)) * 100.0
	packs := selectRandomPacksByPercentage(allPacks, subsetPercentage)
	return packs
}

// BuildPacksFilter is called from 'runCheck()' in preparation of reading
// packfiles and chececking them for logical and physical errors
// 'runCheck()' calls ReadPacks() after this function
func (c *Checker) BuildPacksFilter(
	ctx context.Context,
	args []string,
	readData bool,
	readDataSubset string,
	stringToIntSlice func(string) ([]uint, error),
	parsePercentage func(string) (float64, error),
	snapshotFilter *data.SnapshotFilter,
	printer restic.Printer,
) (func(packs map[restic.ID]int64) map[restic.ID]int64, error) {
	typeData := ""
	if c.IsFiltered() {
		typeData = "filtered "
	}
	readSomeData := readData || readDataSubset != ""

	// build list of snapshots to be read
	if len(args) > 0 {
		treesToCheck := make([]restic.ID, 0, len(args))
		err := snapshotFilter.FindAll(ctx, c.snapshots, c.repo, args, func(id string, sn *data.Snapshot, err error) error {
			if err != nil {
				printer.E("snapshot %v ignored - reason %v", id, err)
				return nil
			}
			treesToCheck = append(treesToCheck, *sn.Tree)
			return nil
		})
		if err != nil {
			return nil, err
		}

		if len(treesToCheck) == 0 {
			if readSomeData {
				return nil, errors.Fatal("no trees to check, abort!")
			}
			return nil, errors.Fatal("non existent snapshots found")
		}

		// reset c.BlobRefs.M, so the used blobs can be calculated again
		for key := range c.blobRefs.M.Keys() {
			c.blobRefs.M.Delete(key)
		}

		// rerun data.StreamTrees() for selected trees
		// and set c.blobRefs.M as side effect
		errChan := make(chan error)
		err = c.streamTrees(ctx, restic.NewNoopPrinter().NewCounter(""), errChan, treesToCheck)
		close(errChan)
		if err != nil {
			// should not happen
			panic("streamTrees 2")
		}
		for range errChan {
		}
	}

	switch {
	case readData:
		return func(packs map[restic.ID]int64) map[restic.ID]int64 {
			printer.P("read all %sdata", typeData)
			return packs
		}, nil
	case readDataSubset != "":
		dataSubset, err := stringToIntSlice(readDataSubset)
		if err == nil {
			bucket := dataSubset[0]
			totalBuckets := dataSubset[1]
			return func(packs map[restic.ID]int64) map[restic.ID]int64 {
				packCount := uint64(len(packs))
				packs = selectPacksByBucket(packs, bucket, totalBuckets)
				printer.P("read group #%d of %d %sdata packs (out of total %d packs in %d groups", bucket, len(packs), typeData, packCount, totalBuckets)
				return packs
			}, nil
		} else if strings.HasSuffix(readDataSubset, "%") {
			percentage, err := parsePercentage(readDataSubset)
			if err != nil {
				return nil, err
			}
			return func(packs map[restic.ID]int64) map[restic.ID]int64 {
				printer.P("read %.1f%% of %spackfiles", percentage, typeData)
				return selectRandomPacksByPercentage(packs, percentage)
			}, nil
		}

		repoSize := int64(0)
		return func(packs map[restic.ID]int64) map[restic.ID]int64 {
			for _, size := range packs {
				repoSize += size
			}
			subsetSize, _ := ui.ParseBytes(readDataSubset)
			if subsetSize > repoSize {
				subsetSize = repoSize
			}
			if repoSize > 0 {
				packs = selectRandomPacksByFileSize(packs, subsetSize, repoSize)
			}
			percentage := float64(subsetSize) / float64(repoSize) * 100.0
			if repoSize == 0 {
				percentage = 100
			}
			printer.P("read %d bytes (%.1f%%) of %sdata packs\n", subsetSize, percentage, typeData)
			return packs
		}, nil
	}

	return nil, nil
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
