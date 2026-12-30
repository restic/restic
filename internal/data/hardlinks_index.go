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

// Add adds a link to the index.
func (idx *HardlinkIndex[T]) Add(node *Node, value T) {
	if node.Inode == 0 {
		// inode 0 is used as invalid value and thus must not be added to the hardlink index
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

// LookupEqual returns the value stored for node's key and whether the stored
// node equals node; false if the key is absent or the nodes differ, e.g. after
// inode reuse during backup.
func (idx *HardlinkIndex[T]) LookupEqual(node *Node) (T, bool) {
	idx.m.Lock()
	defer idx.m.Unlock()
	entry, ok := idx.index[newHardlinkKey(node)]
	if !ok {
		var zero T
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
