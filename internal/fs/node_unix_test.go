//go:build !windows

package fs

import (
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/errors"
	rtest "github.com/restic/restic/internal/test"
)

func stat(t testing.TB, filename string) (fi os.FileInfo, ok bool) {
	fi, err := os.Lstat(filename)
	if err != nil && os.IsNotExist(err) {
		return fi, false
	}

	if err != nil {
		t.Fatal(err)
	}

	return fi, true
}

func checkFile(t testing.TB, fi fs.FileInfo, node *data.Node) {
	t.Helper()

	stat := fi.Sys().(*syscall.Stat_t)

	if uint32(node.Mode.Perm()) != uint32(stat.Mode&0777) {
		t.Errorf("Mode does not match, want %v, got %v", stat.Mode&0777, node.Mode)
	}

	if node.Inode != uint64(stat.Ino) {
		t.Errorf("Inode does not match, want %v, got %v", stat.Ino, node.Inode)
	}

	if node.DeviceID != uint64(stat.Dev) {
		t.Errorf("Dev does not match, want %v, got %v", stat.Dev, node.DeviceID)
	}

	if node.Size != uint64(stat.Size) && node.Type != data.NodeTypeSymlink {
		t.Errorf("Size does not match, want %v, got %v", stat.Size, node.Size)
	}

	if node.Links != uint64(stat.Nlink) {
		t.Errorf("Links does not match, want %v, got %v", stat.Nlink, node.Links)
	}

	if node.UID != stat.Uid {
		t.Errorf("UID does not match, want %v, got %v", stat.Uid, node.UID)
	}

	if node.GID != stat.Gid {
		t.Errorf("UID does not match, want %v, got %v", stat.Gid, node.GID)
	}

	// use the os dependent function to compare the timestamps
	s := ExtendedStat(fi)
	if node.ModTime != s.ModTime {
		t.Errorf("ModTime does not match, want %v, got %v", s.ModTime, node.ModTime)
	}
	if node.ChangeTime != s.ChangeTime {
		t.Errorf("ChangeTime does not match, want %v, got %v", s.ChangeTime, node.ChangeTime)
	}
	if node.AccessTime != s.AccessTime {
		t.Errorf("AccessTime does not match, want %v, got %v", s.AccessTime, node.AccessTime)
	}
}

func checkDevice(t testing.TB, fi fs.FileInfo, node *data.Node) {
	stat := fi.Sys().(*syscall.Stat_t)
	if node.Device != uint64(stat.Rdev) {
		t.Errorf("Rdev does not match, want %v, got %v", stat.Rdev, node.Device)
	}
}

func TestNodeFromFileInfo(t *testing.T) {
	tmp := t.TempDir()
	symlink := filepath.Join(tmp, "symlink")
	rtest.OK(t, os.Symlink("target", symlink))

	type Test struct {
		filename string
		canSkip  bool
	}
	var tests = []Test{
		{"node_test.go", false},
		{"/dev/sda", true},
		{symlink, false},
	}

	// on darwin, users are not permitted to list the extended attributes of
	// /dev/null, therefore skip it.
	// on solaris, /dev/null is a symlink to a device node in /devices
	// which does not support extended attributes, therefore skip it.
	if runtime.GOOS != "darwin" && runtime.GOOS != "solaris" {
		tests = append(tests, Test{"/dev/null", true})
	}

	for _, test := range tests {
		t.Run("", func(t *testing.T) {
			fi, found := stat(t, test.filename)
			if !found && test.canSkip {
				t.Skipf("%v not found in filesystem", test.filename)
				return
			}

			fs := NewLocal()
			meta, err := fs.OpenFile(test.filename, O_NOFOLLOW, true)
			rtest.OK(t, err)
			node, err := meta.ToNode(false, t.Logf)
			rtest.OK(t, err)
			rtest.OK(t, meta.Close())

			rtest.OK(t, err)

			switch node.Type {
			case data.NodeTypeFile, data.NodeTypeSymlink:
				checkFile(t, fi, node)
			case data.NodeTypeDev, data.NodeTypeCharDev:
				checkFile(t, fi, node)
				checkDevice(t, fi, node)
			default:
				t.Fatalf("invalid node type %q", node.Type)
			}
		})
	}
}

func TestMknodError(t *testing.T) {
	d := t.TempDir()
	// Call mkfifo, which calls mknod, as mknod may give
	// "operation not permitted" on Mac.
	err := mkfifo(d, 0)
	rtest.Assert(t, errors.Is(err, os.ErrExist), "want ErrExist, got %q", err)
	rtest.Assert(t, strings.Contains(err.Error(), d), "filename not in %q", err)
}

func TestLchown(t *testing.T) {
	usr, err := user.Current()
	rtest.OK(t, err)

	uid, err := strconv.Atoi(usr.Uid)
	rtest.OK(t, err)

	gid, err := strconv.Atoi(usr.Gid)
	rtest.OK(t, err)

	d := t.TempDir()
	f := d + "/test.txt"
	err = os.WriteFile(f, []byte(""), 0o700)
	rtest.OK(t, err)

	t.Run("by UID/GID", func(t *testing.T) {
		n := &data.Node{
			UID: uint32(uid),
			GID: uint32(gid),
		}

		err = lchown(f, n, false, nil)
		rtest.OK(t, err)
	})

	t.Run("by user name and group name", func(t *testing.T) {
		group, err := user.LookupGroupId(strconv.Itoa(gid))
		rtest.OK(t, err)

		n := &data.Node{
			User:  usr.Username,
			Group: group.Name,
		}

		err = lchown(f, n, true, nil)
		rtest.OK(t, err)
	})

	t.Run("unresolvable names fall back to UID/GID", func(t *testing.T) {
		n := &data.Node{
			UID:   uint32(uid),
			GID:   uint32(gid),
			User:  "restic-no-such-user",
			Group: "restic-no-such-group",
		}

		var warnings []string
		err = lchown(f, n, true, func(msg string) { warnings = append(warnings, msg) })
		rtest.OK(t, err)
		rtest.Equals(t, 2, len(warnings))

		fi, err := os.Lstat(f)
		rtest.OK(t, err)
		st := fi.Sys().(*syscall.Stat_t)
		rtest.Equals(t, uint32(uid), st.Uid)
		rtest.Equals(t, uint32(gid), st.Gid)
	})

	t.Run("empty names fall back to UID/GID", func(t *testing.T) {
		n := &data.Node{
			UID: uint32(uid),
			GID: uint32(gid),
		}

		err = lchown(f, n, true, func(msg string) { t.Errorf("unexpected warning: %v", msg) })
		rtest.OK(t, err)
	})
}

func TestNodeMetadataNeedsRestore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dir")
	rtest.OK(t, os.Mkdir(dir, 0755))
	// explicitly set mode, the umask may have restricted the permissions
	rtest.OK(t, os.Chmod(dir, 0755))
	modtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	rtest.OK(t, os.Chtimes(dir, modtime, modtime))

	var warnings []string
	warn := func(msg string) { warnings = append(warnings, msg) }
	// exclude all xattrs from the comparison: the test system may attach
	// its own attributes (e.g. security.selinux) which are covered by the
	// xattr-specific tests instead
	noXattrs := func(string) bool { return false }

	matching := &data.Node{
		Name:    "dir",
		Type:    data.NodeTypeDir,
		Mode:    0755 | os.ModeDir,
		ModTime: modtime,
		UID:     uint32(os.Getuid()),
		GID:     uint32(os.Getgid()),
	}

	rtest.Assert(t, !NodeMetadataNeedsRestore(matching, dir, warn, noXattrs, false),
		"matching dir must not need a restore")
	rtest.Equals(t, 0, len(warnings))

	// a node identical except for a zero timestamp (the serialization
	// default) must be detected as different
	changed := *matching
	changed.ModTime = time.Time{}
	rtest.Assert(t, NodeMetadataNeedsRestore(&changed, dir, warn, noXattrs, false),
		"different mtime must need a restore")
	rtest.Equals(t, 0, len(warnings))

	changed = *matching
	changed.Mode = 0700 | os.ModeDir
	rtest.Assert(t, NodeMetadataNeedsRestore(&changed, dir, warn, noXattrs, false),
		"different mode must need a restore")
	rtest.Equals(t, 0, len(warnings))

	// ownership that differs from the desired state
	changed = *matching
	changed.UID = 0
	changed.GID = 0
	needsRestore := NodeMetadataNeedsRestore(&changed, dir, warn, noXattrs, false)
	switch {
	case os.Geteuid() == 0:
		rtest.Assert(t, needsRestore, "root can change the owner, so a restore is needed")
		rtest.Equals(t, 0, len(warnings))
	case hasCapability(capChown):
		rtest.Assert(t, needsRestore, "CAP_CHOWN allows changing the owner, so a restore is needed")
		rtest.Equals(t, 0, len(warnings))
	default:
		rtest.Assert(t, !needsRestore,
			"an unprivileged user cannot change the owner, so no restore is needed")
		rtest.Assert(t, len(warnings) > 0, "expected a warning for the un-appliable ownership change")
	}
	warnings = nil

	// a missing path can never be proven unchanged
	rtest.Assert(t, NodeMetadataNeedsRestore(matching, filepath.Join(dir, "nonexistent"), warn, noXattrs, false),
		"missing path must need a restore")
}

// processGroups returns the ids of the groups the current process is a member
// of, that is its effective gid and its supplementary groups.
func processGroups(t testing.TB) []uint32 {
	t.Helper()

	groups := []uint32{uint32(os.Getegid())}
	supplementary, err := os.Getgroups()
	rtest.OK(t, err)
	for _, g := range supplementary {
		if g >= 0 {
			groups = append(groups, uint32(g))
		}
	}
	return groups
}

// groupWithoutMembership returns a gid that the current process is not a
// member of.
func groupWithoutMembership(t testing.TB) uint32 {
	t.Helper()

	members := processGroups(t)
	for gid := uint32(1); gid < 100000; gid++ {
		found := false
		for _, m := range members {
			if m == gid {
				found = true
				break
			}
		}
		if !found {
			return gid
		}
	}
	t.Fatal("no gid without membership found")
	return 0
}

func TestMemberOfGroup(t *testing.T) {
	// The effective gid and all supplementary groups of the process are
	// groups the process is a member of. These are the groups the kernel
	// accepts when the group of a file is changed.
	for _, gid := range processGroups(t) {
		rtest.Assert(t, memberOfGroup(gid),
			fmt.Sprintf("the process must be a member of group %d", gid))
	}

	// A group the process is not a member of must not be reported as one.
	other := groupWithoutMembership(t)
	rtest.Assert(t, !memberOfGroup(other),
		fmt.Sprintf("the process must not be a member of group %d", other))
}

// TestMemberOfGroupMatchesKernel compares the group membership reported by
// memberOfGroup with the group membership enforced by the kernel: lchown(2)
// only allows changing the group of a file to a group of which the calling
// process is a member.
func TestMemberOfGroupMatchesKernel(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the superuser may change the group of any file")
	}

	file := filepath.Join(t.TempDir(), "file")
	rtest.OK(t, os.WriteFile(file, []byte("content"), 0600))

	candidates := append(processGroups(t), groupWithoutMembership(t))
	for _, gid := range candidates {
		// reset the group of the file, otherwise lchown(2) does not change
		// anything and succeeds without checking the group membership
		rtest.OK(t, os.Lchown(file, os.Geteuid(), os.Getegid()))

		err := os.Lchown(file, os.Geteuid(), int(gid))
		kernelAllows := err == nil
		rtest.Equals(t, kernelAllows, memberOfGroup(gid),
			fmt.Sprintf("membership of group %d must match the kernel", gid))
	}
}
