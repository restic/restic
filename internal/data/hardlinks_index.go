package data

import (
	"sync"
	"time"
)

// hardlinkKey is a composed key for finding inodes on a specific device.
// The change time catches inode reuse, e.g. while a backup is running.
type hardlinkKey struct {
	Inode, Device uint64
	ChangeTime    int64
}

func newHardlinkKey(node *Node) hardlinkKey {
	return hardlinkKey{
		Inode:      node.Inode,
		Device:     node.DeviceID,
		ChangeTime: node.ChangeTime.UnixNano(),
	}
}

// hardlinkCandidate reports whether node can be a member of a hard link
// group: inode 0 is used as invalid value and a node with at most one link
// cannot have hard links.
func hardlinkCandidate(node *Node) bool {
	return node.Inode != 0 && node.Links > 1
}

// hardlinkEntry keeps the first node stored for a key.
type hardlinkEntry[T any] struct {
	node  Node
	value T
}

// HardlinkIndex maps hard link candidates, keyed by inode, device and change
// time, to associated values. Each entry keeps the first node stored for its
// key, which LookupEqual compares against later candidates.
type HardlinkIndex[T any] struct {
	m     sync.Mutex
	index map[hardlinkKey]hardlinkEntry[T]
}

// NewHardlinkIndex creates a new index for hard links
func NewHardlinkIndex[T any]() *HardlinkIndex[T] {
	return &HardlinkIndex[T]{
		index: make(map[hardlinkKey]hardlinkEntry[T]),
	}
}

// Add adds a link to the index if node is a hard link candidate and its key
// is not yet present.
func (idx *HardlinkIndex[T]) Add(node *Node, value T) {
	if !hardlinkCandidate(node) {
		return
	}

	idx.m.Lock()
	defer idx.m.Unlock()
	key := newHardlinkKey(node)
	_, ok := idx.index[key]

	if !ok {
		idx.index[key] = hardlinkEntry[T]{node: *node, value: value}
	}
}

// LookupEqual returns the value stored for node's key if a matching node
// was found; the second return value is false if no match was found.
func (idx *HardlinkIndex[T]) LookupEqual(node *Node) (T, bool) {
	var zero T
	if !hardlinkCandidate(node) {
		return zero, false
	}

	idx.m.Lock()
	defer idx.m.Unlock()
	entry, ok := idx.index[newHardlinkKey(node)]
	if !ok {
		return zero, false
	}

	if !equalHardlinkNodes(node, &entry.node) {
		return zero, false
	}

	return entry.value, true
}

// equalHardlinkNodes compares copies of a and b via Node.Equals, masking
// fields that can differ between two references to the same inode: Name
// (different paths) and AccessTime (reading a file can bump atime without
// changing ctime).
func equalHardlinkNodes(a, b *Node) bool {
	ac, bc := *a, *b
	ac.Name, bc.Name = "", ""
	ac.AccessTime, bc.AccessTime = time.Time{}, time.Time{}
	return ac.Equals(bc)
}
