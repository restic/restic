package data

import (
	"strings"
	"testing"

	"github.com/restic/restic/internal/restic"
	"github.com/restic/restic/internal/test"
)

func TestSubtreesCollector(t *testing.T) {
	newCollector := func(t *testing.T) (TreeNodeIterator, func() restic.IDs, restic.IDs) {
		t.Helper()
		subtreeA := restic.TestParseID("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		subtreeB := restic.TestParseID("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
		content := `{"nodes":[` +
			`{"name":"a","type":"dir","subtree":"` + subtreeA.String() + `"},` +
			`{"name":"b","type":"dir","subtree":"` + subtreeB.String() + `"},` +
			`{"name":"c","type":"file","content":[]}` +
			`]}`
		raw, err := NewTreeNodeIterator(strings.NewReader(content))
		test.OK(t, err)
		tree, collect := subtreesCollector(raw)
		return tree, collect, restic.IDs{subtreeA, subtreeB}
	}

	t.Run("full read", func(t *testing.T) {
		tree, collect, want := newCollector(t)
		for range tree {
		}
		test.Equals(t, want, collect())
	})

	t.Run("early stop", func(t *testing.T) {
		tree, collect, want := newCollector(t)
		// The consumer stops reading after the first node. Collecting must
		// not panic and must still return all subtrees, as the collector
		// keeps draining the wrapped iterator on its own.
		var seen []string
		for item := range tree {
			seen = append(seen, item.Node.Name)
			break
		}
		test.Equals(t, []string{"a"}, seen)
		test.Equals(t, want, collect())
	})

	t.Run("never started", func(t *testing.T) {
		_, collect, _ := newCollector(t)
		// A consumer that never reads the iterator at all is a programming
		// error and must panic instead of silently yielding no subtrees.
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic when collecting from a never-started iterator")
			}
		}()
		collect()
	})
}
