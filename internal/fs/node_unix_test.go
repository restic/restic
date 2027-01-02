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

func TestNodeRestoreMetadataSymlinkAtPath(t *testing.T) {
	// the mode of a file or directory node must not be applied to the target
	// of a symlink that exists at the path of the node
	for _, test := range []data.Node{
		{Name: "file", Type: data.NodeTypeFile, Mode: 0o666},
		{Name: "dir", Type: data.NodeTypeDir, Mode: 0o777 | os.ModeDir},
	} {
		t.Run(test.Name, func(t *testing.T) {
			tempdir := t.TempDir()
			target := filepath.Join(tempdir, "target")
			if test.Type == data.NodeTypeDir {
				rtest.OK(t, os.Mkdir(target, 0o700))
			} else {
				rtest.OK(t, os.WriteFile(target, []byte("foo"), 0o600))
			}
			before, err := os.Stat(target)
			rtest.OK(t, err)

			nodePath := filepath.Join(tempdir, test.Name)
			rtest.OK(t, os.Symlink(target, nodePath))

			test.UID = uint32(os.Getuid())
			test.GID = uint32(os.Getgid())
			test.ModTime = before.ModTime()
			test.AccessTime = before.ModTime()
			err = NodeRestoreMetadata(&test, nodePath, func(msg string) { rtest.OK(t, fmt.Errorf("Warning triggered for path: %q: %s", nodePath, msg)) },
				func(_ string) bool { return true }, false)

			after, statErr := os.Stat(target)
			rtest.OK(t, statErr)
			rtest.Equals(t, before.Mode(), after.Mode())
			if runtime.GOOS == "linux" {
				// the mode of a symlink cannot be changed
				rtest.Assert(t, errors.Is(err, syscall.ELOOP), "want ELOOP, got %v", err)
			}
		})
	}
}
