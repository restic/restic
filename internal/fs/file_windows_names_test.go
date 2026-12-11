//go:build windows

package fs

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	rtest "github.com/restic/restic/internal/test"
)

// Names valid on NTFS that GetFullPathNameW (filepath.Abs) changes.
var namesWindowsRewrites = []string{
	"nul", "nul.txt", "CON", "aux.txt", "COM1", "LPT1.log", "CONIN$",
	"notes", "notes.", "notes..", "draft ", "draft. .", "...", "..x",
}

func TestAbsPathKeepsNames(t *testing.T) {
	wd, err := os.Getwd()
	rtest.OK(t, err)
	for _, c := range []struct{ in, want string }{
		{`C:\a\nul`, `C:\a\nul`},
		{`C:\a\con.txt`, `C:\a\con.txt`},
		{`C:\a\b.`, `C:\a\b.`},
		{`C:\a\b `, `C:\a\b `},
		{`C:\a\b.\c`, `C:\a\b.\c`},
		{`C:\a\...\c`, `C:\a\...\c`},
		{`C:\a\...`, `C:\a\...`},
		{`\\?\C:\a\b.`, `\\?\C:\a\b.`},
		{`\\?\UNC\srv\share\nul`, `\\?\UNC\srv\share\nul`},
		{`\\srv\share\a\b.`, `\\srv\share\a\b.`},
		{`\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy1\a\b.`, `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy1\a\b.`},
		// Path syntax is still resolved.
		{`C:/a//b/./c/../d`, `C:\a\b\d`},
		{`C:\a\b\`, `C:\a\b`},
		{`x.`, filepath.Join(wd, "x.")},
		{`sub\nul`, filepath.Join(wd, `sub\nul`)},
		{`.\..\y `, filepath.Join(filepath.Dir(wd), "y ")},
		{`\x.`, filepath.VolumeName(wd) + `\x.`},
	} {
		got, err := absPath(c.in)
		rtest.OK(t, err)
		rtest.Equals(t, c.want, got, "absPath(%q)", c.in)
	}
	// Relative to a drive's working directory.
	drive := filepath.VolumeName(wd)
	base, err := filepath.Abs(drive)
	rtest.OK(t, err)
	got, err := absPath(drive + "x.")
	rtest.OK(t, err)
	rtest.Equals(t, filepath.Join(base, "x."), got)

	// fixpath gives the extended form of the same names.
	rtest.Equals(t, `\\?\C:\a\nul`, fixpath(`C:\a\nul`))
	rtest.Equals(t, `\\?\UNC\srv\share\b.`, fixpath(`\\srv\share\b.`))
	rtest.Equals(t, `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy1\`, fixpath(`\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy1`))
}

// Each name is written, listed, read and its metadata taken through this
// package, as backup and restore do, and checked with the file system's own
// view: every file keeps its name and its contents, none is a device.
func TestNamesWindowsRewritesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "folder.")
	rtest.OK(t, MkdirAll(folder, 0700))
	var want []string
	for _, name := range namesWindowsRewrites {
		for _, parent := range []string{dir, folder} {
			path := filepath.Join(parent, name)
			f, err := OpenFile(path, O_CREATE|O_WRONLY|O_EXCL, 0600)
			rtest.OK(t, err)
			_, err = f.Write([]byte("contents of " + path))
			rtest.OK(t, err)
			rtest.OK(t, f.Close())
		}
		want = append(want, name)
	}
	want = append(want, "folder.")
	sort.Strings(want)

	// The file system's own listing, read through the extended form.
	entries, err := os.ReadDir(`\\?\` + dir)
	rtest.OK(t, err)
	var listed []string
	for _, e := range entries {
		listed = append(listed, e.Name())
	}
	sort.Strings(listed)
	rtest.Equals(t, want, listed)
	inner, err := os.ReadDir(`\\?\` + folder)
	rtest.OK(t, err)
	rtest.Equals(t, len(namesWindowsRewrites), len(inner))
	// And as the archiver lists a folder.
	d, err := local{}.OpenFile(folder, O_RDONLY, false)
	rtest.OK(t, err)
	names, err := d.Readdirnames(-1)
	rtest.OK(t, err)
	rtest.OK(t, d.Close())
	sort.Strings(names)
	wantInner := append([]string(nil), namesWindowsRewrites...)
	sort.Strings(wantInner)
	rtest.Equals(t, wantInner, names)

	lfs := local{}
	for _, name := range namesWindowsRewrites {
		for _, parent := range []string{dir, folder} {
			path := filepath.Join(parent, name)
			fi, err := lfs.Lstat(path)
			rtest.OK(t, err)
			rtest.Assert(t, fi.Mode.IsRegular(), "%s: mode %v, want a regular file", path, fi.Mode)
			rtest.Equals(t, int64(len("contents of "+path)), fi.Size, path)

			// As the archiver reads a file: metadata first, then its contents.
			f, err := lfs.OpenFile(path, O_NOFOLLOW, true)
			rtest.OK(t, err)
			node, err := f.ToNode(false, t.Logf)
			rtest.OK(t, err)
			rtest.OK(t, f.MakeReadable())
			buf := make([]byte, 4096)
			n, _ := f.Read(buf)
			rtest.OK(t, f.Close())
			rtest.Equals(t, "contents of "+path, string(buf[:n]))
			rtest.Equals(t, "file", string(node.Type), path)
			rtest.Equals(t, name, node.Name)
		}
	}

	// Removed by their names too.
	for _, name := range namesWindowsRewrites {
		rtest.OK(t, Remove(filepath.Join(folder, name)))
	}
	inner, err = os.ReadDir(`\\?\` + folder)
	rtest.OK(t, err)
	rtest.Equals(t, 0, len(inner))
}
