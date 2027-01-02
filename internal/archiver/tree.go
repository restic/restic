package archiver

import (
	"fmt"
	"sort"
	"strings"

	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/fs"
)

// tree recursively defines how a snapshot should look like when
// archived.
//
// When `Path` is set, this is a leaf node and the contents of `Path` should be
// inserted at this point in the tree.
//
// The attribute `Root` is used to distinguish between files/dirs which have
// the same name, but live in a separate directory on the local file system.
//
// `FileInfoPath` is used to extract metadata for intermediate (=non-leaf)
// trees.
type tree struct {
	Nodes        map[string]tree
	Path         string // where the files/dirs to be saved are found
	FileInfoPath string // where the dir can be found that is not included itself, but its subdirs
	Root         string // parent directory of the tree
	Explicit     bool   // Explicit is true when Path was passed as a backup target
	Virtual      bool   // Virtual marks a directory without a counterpart on the file system (UNC host name on Windows)
}

// splitUNCVolume splits a UNC volume name such as `\\host\share` into host and
// share. ok is false if volume is not a UNC volume name. DOS device paths
// (`\\?\...` and `\\.\...`) are not treated as UNC volume names.
func splitUNCVolume(volume string) (host, share string, ok bool) {
	isSep := func(c byte) bool { return c == '\\' || c == '/' }

	if len(volume) < 5 || !isSep(volume[0]) || !isSep(volume[1]) {
		return "", "", false
	}

	rest := volume[2:]
	if (rest[0] == '?' || rest[0] == '.') && len(rest) > 1 && isSep(rest[1]) {
		return "", "", false
	}

	i := strings.IndexAny(rest, `\/`)
	if i <= 0 || i == len(rest)-1 || strings.ContainsAny(rest[i+1:], `\/`) {
		return "", "", false
	}

	return rest[:i], rest[i+1:], true
}

// pathComponents returns all path components of p. If a virtual directory
// (volume name on Windows) is added, virtualPrefix is set to true. A UNC volume
// name `\\host\share` is returned as the two components "host" and "share". See
// the tests for examples.
func pathComponents(fs fs.FS, p string, includeRelative bool) (components []string, virtualPrefix bool) {
	volume := fs.VolumeName(p)

	if !fs.IsAbs(p) {
		if !includeRelative {
			p = fs.Join(fs.Separator(), p)
		}
	}

	p = fs.Clean(p)

	for {
		dir, file := fs.Dir(p), fs.Base(p)

		if p == dir {
			break
		}

		components = append(components, file)
		p = dir
	}

	// reverse components
	for i := len(components)/2 - 1; i >= 0; i-- {
		opp := len(components) - 1 - i
		components[i], components[opp] = components[opp], components[i]
	}

	if volume != "" {
		if host, share, ok := splitUNCVolume(volume); ok {
			// a node name must not contain a path separator, thus split the
			// UNC volume name into separate directories for host and share
			components = append([]string{host, share}, components...)
		} else {
			// strip colon
			if len(volume) == 2 && volume[1] == ':' {
				volume = volume[:1]
			}

			components = append([]string{volume}, components...)
		}
		virtualPrefix = true
	}

	return components, virtualPrefix
}

// rootDirectory returns the directory which contains the first element of target.
// For a UNC path `\\host\share\dir` it returns `\\host`, so that all targets on
// the same host share the virtual directory for the host name.
func rootDirectory(fs fs.FS, target string) string {
	if target == "" {
		return ""
	}

	if fs.IsAbs(target) {
		volume := fs.VolumeName(target)
		if host, _, ok := splitUNCVolume(volume); ok {
			return fs.Separator() + fs.Separator() + host
		}
		return fs.Join(volume, fs.Separator())
	}

	target = fs.Clean(target)
	pc, _ := pathComponents(fs, target, true)

	rel := "."
	for _, c := range pc {
		if c == ".." {
			rel = fs.Join(rel, c)
		}
	}

	return rel
}

// Add adds a new file or directory to the tree. explicit marks a path the user
// named as a backup target (see BackupTarget.Explicit).
func (t *tree) Add(fs fs.FS, path string, explicit bool) error {
	if path == "" {
		panic("invalid path (empty string)")
	}

	if t.Nodes == nil {
		t.Nodes = make(map[string]tree)
	}

	pc, virtualPrefix := pathComponents(fs, path, false)
	if len(pc) == 0 {
		return errors.New("invalid path (no path components)")
	}

	name := pc[0]
	root := rootDirectory(fs, path)
	tree := tree{Root: root}

	origName := name
	i := 0
	for {
		other, ok := t.Nodes[name]
		if !ok {
			break
		}

		i++
		if other.Root == root {
			tree = other
			break
		}

		// resolve conflict and try again
		name = fmt.Sprintf("%s-%d", origName, i)
		continue
	}

	if _, _, unc := splitUNCVolume(fs.VolumeName(path)); unc {
		// UNC path: pc[0] is the host name, which cannot be accessed as a
		// directory, and pc[1] the share whose root directory provides the
		// metadata for the next level.
		tree.Virtual = true
		err := tree.add(fs, path, root, pc[1:], explicit)
		if err != nil {
			return err
		}
	} else if len(pc) > 1 {
		subroot := fs.Join(root, origName)
		if virtualPrefix {
			// use the original root dir if this is a virtual directory (volume name on Windows)
			subroot = root
		}
		err := tree.add(fs, path, subroot, pc[1:], explicit)
		if err != nil {
			return err
		}
		tree.FileInfoPath = subroot
	} else {
		tree.Path = path
		tree.Explicit = explicit
	}

	t.Nodes[name] = tree
	return nil
}

// add adds a new target path into the tree.
func (t *tree) add(fs fs.FS, target, root string, pc []string, explicit bool) error {
	if len(pc) == 0 {
		return errors.Errorf("invalid path %q", target)
	}

	if t.Nodes == nil {
		t.Nodes = make(map[string]tree)
	}

	name := pc[0]

	if len(pc) == 1 {
		node, ok := t.Nodes[name]

		if !ok {
			t.Nodes[name] = tree{Path: target, Explicit: explicit}
			return nil
		}

		if node.Path != "" {
			return errors.Errorf("path is already set for target %q", target)
		}
		node.Path = target
		node.Explicit = explicit
		t.Nodes[name] = node
		return nil
	}

	node := tree{}
	if other, ok := t.Nodes[name]; ok {
		node = other
	}

	subroot := fs.Join(root, name)
	node.FileInfoPath = subroot

	err := node.add(fs, target, subroot, pc[1:], explicit)
	if err != nil {
		return err
	}
	t.Nodes[name] = node

	return nil
}

func (t tree) String() string {
	return formatTree(t, "")
}

// Leaf returns true if this is a leaf node, which means Path is set to a
// non-empty string and the contents of Path should be inserted at this point
// in the tree.
func (t tree) Leaf() bool {
	return t.Path != ""
}

// NodeNames returns the sorted list of subtree names.
func (t tree) NodeNames() []string {
	// iterate over the nodes of atree in lexicographic (=deterministic) order
	names := make([]string, 0, len(t.Nodes))
	for name := range t.Nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// formatTree returns a text representation of the tree t.
func formatTree(t tree, indent string) (s string) {
	for name, node := range t.Nodes {
		s += fmt.Sprintf("%v/%v, root %q, path %q, meta %q, explicit %v, virtual %v\n", indent, name, node.Root, node.Path, node.FileInfoPath, node.Explicit, node.Virtual)
		s += formatTree(node, indent+"    ")
	}
	return s
}

// unrollTree unrolls the tree so that only leaf nodes have Path set.
func unrollTree(f fs.FS, t *tree) error {
	// if the current tree is a leaf node (Path is set) and has additional
	// nodes, add the contents of Path to the nodes.
	if t.Path != "" && len(t.Nodes) > 0 {
		debug.Log("resolve path %v", t.Path)
		entries, err := fs.Readdirnames(f, t.Path, 0)
		if err != nil {
			return err
		}

		for _, entry := range entries {
			if node, ok := t.Nodes[entry]; ok {
				if node.Path == "" {
					node.Path = f.Join(t.Path, entry)
					t.Nodes[entry] = node
					continue
				}

				if node.Path == f.Join(t.Path, entry) {
					continue
				}

				return errors.Errorf("tree unrollTree: collision on path, node %#v, path %q", node, f.Join(t.Path, entry))
			}
			t.Nodes[entry] = tree{Path: f.Join(t.Path, entry)}
		}
		t.Path = ""
		t.Explicit = false
	}

	for i, subtree := range t.Nodes {
		err := unrollTree(f, &subtree)
		if err != nil {
			return err
		}

		t.Nodes[i] = subtree
	}

	return nil
}

// backupTarget is a resolved backup path and whether the user passed this path
// literally. Paths inserted when expanding a target with no path components
// (for example ".") have Explicit false so include/exclude rules still apply.
type backupTarget struct {
	Path     string
	Explicit bool
}

// newTree creates a Tree from the target files/directories.
func newTree(fs fs.FS, targets []backupTarget) (*tree, error) {
	debug.Log("targets: %v", targets)
	tree := &tree{}
	seen := make(map[string]struct{})
	for _, tgt := range targets {
		target := fs.Clean(tgt.Path)

		// skip duplicate targets
		if _, ok := seen[target]; ok {
			continue
		}
		seen[target] = struct{}{}

		err := tree.Add(fs, target, tgt.Explicit)
		if err != nil {
			return nil, err
		}
	}

	debug.Log("before unroll:\n%v", tree)
	err := unrollTree(fs, tree)
	if err != nil {
		return nil, err
	}

	debug.Log("result:\n%v", tree)
	return tree, nil
}
