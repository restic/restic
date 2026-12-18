package data

import (
	"context"
	"runtime"
	"slices"

	"github.com/restic/restic/internal/restic"
)

// LoadingTree is a tree being loaded by a TreeLoader.
type LoadingTree struct {
	done  chan struct{}
	nodes []NodeOrError
	err   error
}

// Wait returns the nodes of the tree once it is loaded, or the error loading
// it. It returns the context's error if ctx is cancelled first.
func (t *LoadingTree) Wait(ctx context.Context) ([]NodeOrError, error) {
	select {
	case <-t.done:
		return t.nodes, t.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TreeLoader loads and decodes trees in parallel, for a traversal that visits
// them depth-first and in order in one goroutine. Such a traversal spends most
// of its time loading and decoding one tree after the other, and with a cold
// cache each tree is also a download in turn. With a TreeLoader, the trees of
// the folders in a tree are loaded a few at a time, ahead of the traversal
// reaching them; see Lookahead.
type TreeLoader struct {
	ctx     context.Context
	repo    restic.BlobLoader
	running chan struct{}
}

// NewTreeLoader returns a TreeLoader that loads trees from repo until ctx is
// cancelled. Cancel ctx once the traversal is done.
func NewTreeLoader(ctx context.Context, repo restic.BlobLoader) *TreeLoader {
	workers := max(2*runtime.GOMAXPROCS(0), 4)
	return &TreeLoader{ctx: ctx, repo: repo, running: make(chan struct{}, workers)}
}

// Load starts loading the tree id.
func (l *TreeLoader) Load(id restic.ID) *LoadingTree {
	tree := &LoadingTree{done: make(chan struct{})}
	go func() {
		defer close(tree.done)
		select {
		case l.running <- struct{}{}:
		case <-l.ctx.Done():
			tree.err = l.ctx.Err()
			return
		}
		defer func() { <-l.running }()
		nodes, err := LoadTree(l.ctx, l.repo, id)
		if err != nil {
			tree.err = err
			return
		}
		tree.nodes = slices.Collect(nodes)
	}()
	return tree
}

// Lookahead loads the trees of a folder's folders in the order a traversal
// reaches them. At most twice as many trees as the loader loads at once are
// held ahead of the traversal, so a folder with many folders does not hold
// all their trees in memory.
type Lookahead struct {
	loader *TreeLoader
	items  []int
	ids    []restic.ID
	next   int
	trees  map[int]*LoadingTree
}

// Lookahead returns an empty Lookahead. Add the trees the traversal will
// enter, then call Start.
func (l *TreeLoader) Lookahead() *Lookahead {
	return &Lookahead{loader: l, trees: make(map[int]*LoadingTree)}
}

// Add registers the tree of the folder at position item. Items must be added
// in increasing order.
func (a *Lookahead) Add(item int, id restic.ID) {
	a.items = append(a.items, item)
	a.ids = append(a.ids, id)
}

// Start begins loading the first trees.
func (a *Lookahead) Start() {
	for a.next < len(a.items) && len(a.trees) < 2*cap(a.loader.running) {
		a.trees[a.items[a.next]] = a.loader.Load(a.ids[a.next])
		a.next++
	}
}

// Take returns the tree of the folder at position item, or nil if it was not
// added or had not started loading yet, and starts loading the next trees.
// The traversal must take items in increasing order: the trees of the items
// it passed over are let go.
func (a *Lookahead) Take(item int) *LoadingTree {
	tree := a.trees[item]
	for k := range a.trees {
		if k <= item {
			delete(a.trees, k)
		}
	}
	// item was reached before its tree started loading: skip past it.
	for a.next < len(a.items) && a.items[a.next] <= item {
		a.next++
	}
	a.Start()
	return tree
}
