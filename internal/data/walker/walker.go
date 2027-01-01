package walker

import (
	"context"
	"path"

	"github.com/pkg/errors"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/restic"
)

// ErrSkipNode is returned by WalkFunc when a dir node should not be walked.
var ErrSkipNode = errors.New("skip this node")

// WalkFunc is the type of the function called for each node visited by Walk.
// parentPath is the slash-separated path of the directory containing the node,
// rooted at the walk root ("/" for direct children of the root); the node's own
// path is path.Join(parentPath, node.Name). For the initial call, node is nil
// and parentPath is "". If there was a problem loading a node, err is set to a
// non-nil error. WalkFunc can choose to ignore it by returning nil.
//
// When the special value ErrSkipNode is returned and node is a dir node, it is
// not walked. When the node is not a dir node, the remaining items in this
// tree are skipped.
type WalkFunc func(parentTreeID restic.ID, parentPath string, node *data.Node, nodeErr error) (err error)

type WalkVisitor struct {
	// If the node is a `dir`, it will be entered afterwards unless `ErrSkipNode`
	// was returned. This function is mandatory
	ProcessNode WalkFunc
	// Optional callback, called with the path of the directory that was left,
	// rooted at the walk root. Unlike the parentPath passed to ProcessNode,
	// this is the directory's own path.
	LeaveDir func(path string) error
	// If true, out-of-order nodes are reported with ErrTreeNotOrdered.
	EnforceTreeOrder bool
}

// Walk calls walkFn recursively for each node in root. If walkFn returns an
// error, it is passed up the call stack. The trees in ignoreTrees are not
// walked. If walkFn ignores trees, these are added to the set.
func Walk(ctx context.Context, repo restic.BlobLoader, root restic.ID, visitor WalkVisitor) error {
	tree, err := data.LoadTree(ctx, repo, root)
	err = visitor.ProcessNode(root, "", nil, err)

	if err != nil {
		if err == ErrSkipNode {
			err = nil
		}
		return err
	}

	return walk(ctx, repo, "/", root, tree, visitor)
}

// walk recursively traverses the tree, ignoring subtrees when the ID of the
// subtree is in ignoreTrees. If err is nil and ignore is true, the subtree ID
// will be added to ignoreTrees by walk.
func walk(ctx context.Context, repo restic.BlobLoader, prefix string, parentTreeID restic.ID, tree data.TreeNodeIterator, visitor WalkVisitor) (err error) {
	if visitor.EnforceTreeOrder {
		tree = data.EnforceTreeOrder(tree)
	}
	for item := range tree {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(item.Error, data.ErrTreeNotOrdered) {
			err = visitor.ProcessNode(parentTreeID, prefix, item.Node, item.Error)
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

		if node.Type == data.NodeTypeInvalid {
			return errors.Errorf("node type is empty for node %q", node.Name)
		}

		if node.Type != data.NodeTypeDir {
			err := visitor.ProcessNode(parentTreeID, prefix, node, nil)
			if err != nil {
				if err == ErrSkipNode {
					// skip the remaining entries in this tree
					break
				}

				return err
			}

			continue
		}

		p := path.Join(prefix, node.Name)
		if node.Subtree == nil {
			return errors.Errorf("subtree for node %q in tree %q is nil", node.Name, p)
		}

		subtree, err := data.LoadTree(ctx, repo, *node.Subtree)
		err = visitor.ProcessNode(parentTreeID, prefix, node, err)
		if err != nil {
			if err == ErrSkipNode {
				continue
			}

			return err
		}

		err = walk(ctx, repo, p, *node.Subtree, subtree, visitor)
		if err != nil {
			return err
		}
	}

	if visitor.LeaveDir != nil {
		return visitor.LeaveDir(prefix)
	}

	return nil
}
