package data

import (
	"context"
	"errors"
	"testing"

	"github.com/restic/restic/internal/restic"
)

// noTrees fails every load at once.
type noTrees struct{}

func (noTrees) LoadBlob(context.Context, restic.BlobHandle, []byte) ([]byte, error) {
	return nil, errors.New("no trees")
}

// A folder with many folders loads only a few of their trees ahead of the
// traversal, not all of them at once, and hands each one over in order.
func TestLookaheadLoadsAFewTreesAhead(t *testing.T) {
	loader := NewTreeLoader(context.Background(), noTrees{})
	most := 2 * cap(loader.running)

	ahead := loader.Lookahead()
	for i := 0; i < 10*most; i += 2 {
		ahead.Add(i, restic.ID{byte(i)})
	}
	ahead.Start()
	if len(ahead.trees) != most {
		t.Fatalf("loading %d trees at the start, want %d", len(ahead.trees), most)
	}
	for i := 0; i < 10*most; i++ {
		tree := ahead.Take(i)
		if (i%2 == 0) != (tree != nil) {
			t.Fatalf("item %d: tree %v", i, tree)
		}
		if tree != nil {
			if _, err := tree.Wait(context.Background()); err == nil {
				t.Fatalf("item %d: no error from a failing load", i)
			}
		}
		if len(ahead.trees) > most {
			t.Fatalf("item %d: %d trees loading, at most %d", i, len(ahead.trees), most)
		}
	}
	if len(ahead.trees) != 0 {
		t.Fatalf("%d trees left", len(ahead.trees))
	}
}

// An item the traversal reaches before its tree started loading is passed
// over, and the trees after it still load.
func TestLookaheadPassesOverAnItemReachedEarly(t *testing.T) {
	loader := NewTreeLoader(context.Background(), noTrees{})
	most := 2 * cap(loader.running)

	ahead := loader.Lookahead()
	for i := 0; i < 3*most; i++ {
		ahead.Add(i, restic.ID{byte(i)})
	}
	ahead.Start()
	if ahead.Take(2*most) != nil {
		t.Fatal("a tree that had not started loading was handed over")
	}
	if ahead.Take(2*most+1) == nil {
		t.Fatal("the tree after it did not load")
	}
}

// blocked never finishes loading until its context is cancelled.
type blocked struct{}

func (blocked) LoadBlob(ctx context.Context, _ restic.BlobHandle, _ []byte) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// Cancelling the loader's context ends the loads, waiting or running.
func TestTreeLoaderStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	loader := NewTreeLoader(ctx, blocked{})
	var trees []*LoadingTree
	for i := 0; i < 3*cap(loader.running); i++ {
		trees = append(trees, loader.Load(restic.ID{byte(i)}))
	}
	cancel()
	for i, tree := range trees {
		if _, err := tree.Wait(context.Background()); !errors.Is(err, context.Canceled) {
			t.Fatalf("tree %d: %v, want %v", i, err, context.Canceled)
		}
	}
}
