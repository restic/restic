package walker

import (
	"context"
	"path"
	"slices"

	"github.com/pkg/errors"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/restic"
)

// ErrSkipNode is returned by WalkFunc when a dir node should not be walked.
var ErrSkipNode = errors.New("skip this node")

// WalkFunc is the type of the function called for each node visited by Walk.
// Path is the slash-separated path from the root node. If there was a problem
// loading a node, err is set to a non-nil error. WalkFunc can choose to ignore
// it by returning nil.
//
// When the special value ErrSkipNode is returned and node is a dir node, it is
// not walked. When the node is not a dir node, the remaining items in this
// tree are skipped.
type WalkFunc func(parentTreeID restic.ID, path string, node *data.Node, nodeErr error) (err error)

type WalkVisitor struct {
	// If the node is a `dir`, it will be entered afterwards unless `ErrSkipNode`
	// was returned. This function is mandatory
	ProcessNode WalkFunc
	// Optional callback
	LeaveDir func(path string) error
	// If true, out-of-order nodes are reported with ErrTreeNotOrdered.
	EnforceTreeOrder bool
}

// Walk calls walkFn recursively for each node in root. If walkFn returns an
// error, it is passed up the call stack. The trees in ignoreTrees are not
// walked. If walkFn ignores trees, these are added to the set.
func Walk(ctx context.Context, repo restic.BlobLoader, root restic.ID, visitor WalkVisitor) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	loader := data.NewTreeLoader(ctx, repo)

	tree, err := loader.Load(root).Wait(ctx)
	err = visitor.ProcessNode(root, "/", nil, err)

	if err != nil {
		if err == ErrSkipNode {
			err = nil
		}
		return err
	}

	return walk(ctx, loader, "/", root, tree, visitor)
}

// walk recursively traverses the tree, ignoring subtrees when the ID of the
// subtree is in ignoreTrees. If err is nil and ignore is true, the subtree ID
// will be added to ignoreTrees by walk.
func walk(ctx context.Context, loader *data.TreeLoader, prefix string, parentTreeID restic.ID, tree []data.NodeOrError, visitor WalkVisitor) (err error) {
	if visitor.EnforceTreeOrder {
		tree = slices.Collect(data.EnforceTreeOrder(slices.Values(tree)))
	}
	// Load the trees of the folders in this one ahead of the walk reaching
	// them. The walk loads the tree of every folder it reaches, before asking
	// whether to enter it.
	subtrees := loader.Lookahead()
	for i, item := range tree {
		if item.Error == nil && item.Node.Type == data.NodeTypeDir && item.Node.Subtree != nil {
			subtrees.Add(i, *item.Node.Subtree)
		}
	}
	subtrees.Start()
	for i, item := range tree {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(item.Error, data.ErrTreeNotOrdered) {
			p := path.Join(prefix, item.Node.Name)
			err = visitor.ProcessNode(parentTreeID, p, item.Node, item.Error)
			if err == ErrSkipNode {
				if item.Node.Type == data.NodeTypeDir {
					continue
				}
				// skip the remaining entries in this tree
				break
			} else if err != nil {
				return err
			}
			continue
		} else if item.Error != nil {
			return item.Error
		}
		node := item.Node

		p := path.Join(prefix, node.Name)

		if node.Type == data.NodeTypeInvalid {
			return errors.Errorf("node type is empty for node %q", node.Name)
		}

		if node.Type != data.NodeTypeDir {
			err := visitor.ProcessNode(parentTreeID, p, node, nil)
			if err != nil {
				if err == ErrSkipNode {
					// skip the remaining entries in this tree
					break
				}

				return err
			}

			continue
		}

		if node.Subtree == nil {
			return errors.Errorf("subtree for node %q in tree %q is nil", node.Name, p)
		}

		loading := subtrees.Take(i)
		if loading == nil {
			loading = loader.Load(*node.Subtree)
		}
		subtree, err := loading.Wait(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err = visitor.ProcessNode(parentTreeID, p, node, err)
		if err != nil {
			if err == ErrSkipNode {
				continue
			}

			return err
		}

		err = walk(ctx, loader, p, *node.Subtree, subtree, visitor)
		if err != nil {
			return err
		}
	}

	if visitor.LeaveDir != nil {
		return visitor.LeaveDir(prefix)
	}

	return nil
}
