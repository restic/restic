package data_test

import (
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

func testHardlinkNode(name string, inode, device uint64, ctime time.Time) *data.Node {
	return &data.Node{
		Name:       name,
		Type:       data.NodeTypeFile,
		Mode:       0644,
		ModTime:    ctime,
		ChangeTime: ctime,
		Inode:      inode,
		DeviceID:   device,
		Links:      2,
	}
}

// TestHardLinks contains various tests for HardlinkIndex.
func TestHardLinks(t *testing.T) {
	ctime := time.Now()

	idx := data.NewHardlinkIndex[string]()

	idx.Add(testHardlinkNode("file1", 1, 2, ctime), "inode1-file1-on-device2")
	idx.Add(testHardlinkNode("file2", 2, 3, ctime), "inode2-file2-on-device3")

	value, equal := idx.LookupEqual(testHardlinkNode("file1", 1, 2, ctime))
	rtest.Equals(t, equal, true)
	rtest.Equals(t, value, "inode1-file1-on-device2")

	value, equal = idx.LookupEqual(testHardlinkNode("file2", 2, 3, ctime))
	rtest.Equals(t, equal, true)
	rtest.Equals(t, value, "inode2-file2-on-device3")

	// same inode and device, but a different ctime is a different key
	_, equal = idx.LookupEqual(testHardlinkNode("file1", 1, 2, ctime.Add(time.Second)))
	rtest.Equals(t, equal, false)

	_, equal = idx.LookupEqual(testHardlinkNode("file1", 1, 3, ctime))
	rtest.Equals(t, equal, false)
}

func TestHardlinkIndexInodeZero(t *testing.T) {
	idx := data.NewHardlinkIndex[string]()
	node := testHardlinkNode("file", 0, 2, time.Now())
	idx.Add(node, "value")
	_, equal := idx.LookupEqual(node)
	rtest.Equals(t, equal, false)
}

func TestHardlinkIndexLinkCount(t *testing.T) {
	ctime := time.Now()

	// a node with at most one link is neither stored nor matched
	idx := data.NewHardlinkIndex[string]()
	single := testHardlinkNode("file1", 1, 2, ctime)
	single.Links = 1
	idx.Add(single, "location")
	_, equal := idx.LookupEqual(single)
	rtest.Equals(t, equal, false)

	// this also holds if a hard-linked node with the same key exists
	idx = data.NewHardlinkIndex[string]()
	linked := testHardlinkNode("file1", 1, 2, ctime)
	idx.Add(linked, "location")
	other := testHardlinkNode("file2", 1, 2, ctime)
	other.Links = 1
	idx.Add(other, "other")
	_, equal = idx.LookupEqual(other)
	rtest.Equals(t, equal, false)
	value, equal := idx.LookupEqual(linked)
	rtest.Equals(t, equal, true)
	rtest.Equals(t, value, "location")
}

func TestHardlinkIndexAddKeepsFirstNode(t *testing.T) {
	ctime := time.Now()
	idx := data.NewHardlinkIndex[string]()
	idx.Add(testHardlinkNode("file1", 1, 2, ctime), "first")
	other := testHardlinkNode("file2", 1, 2, ctime)
	other.Mode = 0600
	idx.Add(other, "second")
	value, equal := idx.LookupEqual(testHardlinkNode("file1", 1, 2, ctime))
	rtest.Equals(t, equal, true)
	rtest.Equals(t, value, "first")
}

func TestHardlinkIndexLookupEqual(t *testing.T) {
	ctime := time.Now()
	idx := data.NewHardlinkIndex[string]()
	idx.Add(testHardlinkNode("file1", 1, 2, ctime), "location")

	// different name and atime are masked
	other := testHardlinkNode("file2", 1, 2, ctime)
	other.AccessTime = ctime.Add(time.Hour)
	value, equal := idx.LookupEqual(other)
	rtest.Equals(t, equal, true)
	rtest.Equals(t, value, "location")

	other = testHardlinkNode("file2", 1, 2, ctime)
	other.Mode = 0600
	_, equal = idx.LookupEqual(other)
	rtest.Equals(t, equal, false)

	other = testHardlinkNode("file2", 1, 2, ctime)
	other.UID = 1000
	_, equal = idx.LookupEqual(other)
	rtest.Equals(t, equal, false)

	other = testHardlinkNode("file2", 1, 2, ctime)
	other.Content = []restic.ID{{1}}
	_, equal = idx.LookupEqual(other)
	rtest.Equals(t, equal, false)

	// a different ctime is a different key
	_, equal = idx.LookupEqual(testHardlinkNode("file2", 1, 2, ctime.Add(time.Second)))
	rtest.Equals(t, equal, false)

	_, equal = idx.LookupEqual(testHardlinkNode("file3", 3, 4, ctime))
	rtest.Equals(t, equal, false)
}
