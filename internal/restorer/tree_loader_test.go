package restorer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/restic/restic/internal/repository"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

// treeCountingRepo counts the trees loaded from the repository.
type treeCountingRepo struct {
	restic.Repository
	mu    sync.Mutex
	trees map[restic.ID]int
}

func (r *treeCountingRepo) LoadBlob(ctx context.Context, bh restic.BlobHandle, buf []byte) ([]byte, error) {
	if bh.Type == restic.TreeBlob {
		r.mu.Lock()
		r.trees[bh.ID]++
		r.mu.Unlock()
	}
	return r.Repository.LoadBlob(ctx, bh, buf)
}

func treeLoaderSnapshot() Snapshot {
	nodes := map[string]Node{
		"keep": Dir{Nodes: map[string]Node{"a": File{Data: "content of keep/a"}}},
		"skip": Dir{Nodes: map[string]Node{
			"deep": Dir{Nodes: map[string]Node{"file": File{Data: "content of skip/deep/file"}}},
		}},
	}
	for i := 0; i < 30; i++ {
		nodes[fmt.Sprintf("d%02d", i)] = Dir{Nodes: map[string]Node{
			fmt.Sprintf("f%02d", i): File{Data: fmt.Sprintf("content %02d", i)},
			"sub":                   Dir{Nodes: map[string]Node{"g": File{Data: fmt.Sprintf("deeper %02d", i)}}},
		}}
	}
	return Snapshot{Nodes: nodes}
}

// The trees of the folders a restore enters load ahead of it; a folder the
// selection leaves out is not read, as before.
func TestRestorerLoadsOnlyTheTreesItEnters(t *testing.T) {
	base := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, base, treeLoaderSnapshot(), noopGetGenericAttributes)
	repo := &treeCountingRepo{Repository: base, trees: map[restic.ID]int{}}

	res := NewRestorer(repo, sn, Options{})
	res.SelectFilter = func(item string, isDir bool) (bool, bool) {
		switch filepath.ToSlash(item) {
		case "/keep":
			return true, true
		case "/keep/a":
			return true, false
		}
		return false, false
	}
	tempdir := rtest.TempDir(t)
	_, err := res.RestoreTo(context.Background(), tempdir)
	rtest.OK(t, err)

	content, err := os.ReadFile(filepath.Join(tempdir, "keep", "a"))
	rtest.OK(t, err)
	rtest.Equals(t, "content of keep/a", string(content))
	_, err = os.Stat(filepath.Join(tempdir, "skip"))
	rtest.Assert(t, os.IsNotExist(err), "skip was restored")
	// The snapshot's root and keep: nothing under skip or the other folders.
	rtest.Equals(t, 2, len(repo.trees))
}

// A whole snapshot restores as before, every tree loaded, many at once.
func TestRestorerRestoresEverythingWithTreesLoadedAhead(t *testing.T) {
	base := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, base, treeLoaderSnapshot(), noopGetGenericAttributes)
	repo := &treeCountingRepo{Repository: base, trees: map[restic.ID]int{}}

	res := NewRestorer(repo, sn, Options{})
	tempdir := rtest.TempDir(t)
	ctx := context.Background()
	count, err := res.RestoreTo(ctx, tempdir)
	rtest.OK(t, err)
	_, err = res.VerifyFiles(ctx, tempdir, count, restic.NoopCounter)
	rtest.OK(t, err)

	for i := 0; i < 30; i++ {
		content, err := os.ReadFile(filepath.Join(tempdir, fmt.Sprintf("d%02d", i), fmt.Sprintf("f%02d", i)))
		rtest.OK(t, err)
		rtest.Equals(t, fmt.Sprintf("content %02d", i), string(content))
		content, err = os.ReadFile(filepath.Join(tempdir, fmt.Sprintf("d%02d", i), "sub", "g"))
		rtest.OK(t, err)
		rtest.Equals(t, fmt.Sprintf("deeper %02d", i), string(content))
	}
	content, err := os.ReadFile(filepath.Join(tempdir, "skip", "deep", "file"))
	rtest.OK(t, err)
	rtest.Equals(t, "content of skip/deep/file", string(content))
	// The root, keep, skip, skip/deep and 30 folders with a subfolder each,
	// all different: each loaded as often as the root, once per traversal.
	rtest.Equals(t, 64, len(repo.trees))
	for id, n := range repo.trees {
		rtest.Equals(t, repo.trees[*sn.Tree], n, "loads of tree %v", id.Str())
	}
}

// A restore stopped while trees load ahead stops cleanly.
func TestRestorerStopsWhileTreesLoadAhead(t *testing.T) {
	base := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, base, treeLoaderSnapshot(), noopGetGenericAttributes)
	res := NewRestorer(base, sn, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := res.RestoreTo(ctx, rtest.TempDir(t))
	rtest.Assert(t, err != nil, "a cancelled restore reported no error")
}
