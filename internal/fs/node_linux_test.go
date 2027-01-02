package fs

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/errors"
	rtest "github.com/restic/restic/internal/test"
)

func TestRestoreSymlinkTimestampsError(t *testing.T) {
	d := t.TempDir()
	node := data.Node{Type: data.NodeTypeSymlink}
	err := nodeRestoreTimestamps(&node, d+"/nosuchfile")
	rtest.Assert(t, errors.Is(err, fs.ErrNotExist), "want ErrNotExist, got %q", err)
	rtest.Assert(t, strings.Contains(err.Error(), d), "filename not in %q", err)
}

func TestLchmod(t *testing.T) {
	const modeMask = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky

	for _, impl := range []struct {
		name   string
		lchmod func(path string, mode uint32) error
	}{
		{"lchmod", lchmod},
		// used if the kernel does not support fchmodat2
		{"lchmodFd", lchmodFd},
	} {
		t.Run(impl.name, func(t *testing.T) {
			tempdir := t.TempDir()
			file := filepath.Join(tempdir, "file")
			rtest.OK(t, os.WriteFile(file, []byte("foo"), 0o600))
			dir := filepath.Join(tempdir, "dir")
			rtest.OK(t, os.Mkdir(dir, 0o700))
			// must not block or open the other end of the fifo
			fifo := filepath.Join(tempdir, "fifo")
			rtest.OK(t, mkfifo(fifo, 0o600))

			for _, test := range []struct {
				path string
				mode os.FileMode
			}{
				{file, 0o640},
				{file, 0o755 | os.ModeSetuid},
				{file, 0o755 | os.ModeSetgid},
				// O_PATH works without read or write permission
				{file, 0},
				{file, 0o600},
				{dir, 0o750},
				{dir, 0o777 | os.ModeSticky},
				{dir, 0o500},
				{dir, 0},
				{dir, 0o700},
				{fifo, 0o644},
				{fifo, 0},
				{fifo, 0o600},
			} {
				rtest.OK(t, impl.lchmod(test.path, syscallMode(test.mode)))
				fi, err := os.Lstat(test.path)
				rtest.OK(t, err)
				rtest.Equals(t, test.mode, fi.Mode()&modeMask)
			}

			for _, target := range []string{file, dir, fifo} {
				before, err := os.Lstat(target)
				rtest.OK(t, err)
				link := filepath.Join(tempdir, "link")
				rtest.OK(t, os.Symlink(target, link))
				err = impl.lchmod(link, 0o666)
				rtest.Assert(t, err == syscall.ELOOP, "want ELOOP, got %v", err)
				after, err := os.Lstat(target)
				rtest.OK(t, err)
				rtest.Equals(t, before.Mode(), after.Mode())
				rtest.OK(t, os.Remove(link))
			}

			err := impl.lchmod(filepath.Join(tempdir, "missing"), 0o600)
			rtest.Assert(t, err == syscall.ENOENT, "want ENOENT, got %v", err)
		})
	}
}
