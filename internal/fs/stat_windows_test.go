package fs_test

import (
	iofs "io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/restic/restic/internal/fs"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/windows"
)

func TestRecallOnDataAccessRealFile(t *testing.T) {
	// create a temp file for testing
	tempdir := rtest.TempDir(t)
	filename := filepath.Join(tempdir, "regular-file")
	err := os.WriteFile(filename, []byte("foobar"), 0640)
	rtest.OK(t, err)

	fi, err := os.Stat(filename)
	rtest.OK(t, err)

	xs := fs.ExtendedStat(fi)

	// ensure we can check attrs without error
	recall, err := xs.RecallOnDataAccess()
	rtest.Assert(t, err == nil, "err should be nil", err)
	rtest.Assert(t, recall == false, "RecallOnDataAccess should be false")
}

// mockFileInfo implements os.FileInfo for mocking file attributes
type mockFileInfo struct {
	FileAttributes uint32
	mode           iofs.FileMode
}

func (m mockFileInfo) IsDir() bool {
	return m.mode.IsDir()
}
func (m mockFileInfo) ModTime() time.Time {
	return time.Now()
}
func (m mockFileInfo) Mode() iofs.FileMode {
	return m.mode
}
func (m mockFileInfo) Name() string {
	return "test"
}
func (m mockFileInfo) Size() int64 {
	return 0
}
func (m mockFileInfo) Sys() any {
	return &syscall.Win32FileAttributeData{
		FileAttributes: m.FileAttributes,
	}
}

func TestRecallOnDataAccessMockCloudFile(t *testing.T) {
	fi := mockFileInfo{
		FileAttributes: windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS,
	}
	xs := fs.ExtendedStat(fi)

	recall, err := xs.RecallOnDataAccess()
	rtest.Assert(t, err == nil, "err should be nil", err)
	rtest.Assert(t, recall, "RecallOnDataAccess should be true")
}

func TestRecallOnDataAccessMockRegularFile(t *testing.T) {
	fi := mockFileInfo{
		FileAttributes: windows.FILE_ATTRIBUTE_ARCHIVE,
	}
	xs := fs.ExtendedStat(fi)

	recall, err := xs.RecallOnDataAccess()
	rtest.Assert(t, err == nil, "err should be nil", err)
	rtest.Assert(t, recall == false, "RecallOnDataAccess should be false")
}

func TestRecallOnDataAccessMockPlaceholders(t *testing.T) {
	const pinned = 0x00080000 // FILE_ATTRIBUTE_PINNED
	for _, test := range []struct {
		name  string
		attrs uint32
		mode  iofs.FileMode
		cloud bool
	}{
		// A Dropbox online-only file as an ordinary process sees it:
		// ARCHIVE | SPARSE_FILE | REPARSE_POINT | OFFLINE, an irregular file.
		{"dropbox online-only", 0x1620, iofs.ModeIrregular, true},
		{"offline reparse point", windows.FILE_ATTRIBUTE_OFFLINE | windows.FILE_ATTRIBUTE_REPARSE_POINT, iofs.ModeIrregular, true},
		{"recall on open", windows.FILE_ATTRIBUTE_RECALL_ON_OPEN, 0, true},
		{"onedrive online-only", windows.FILE_ATTRIBUTE_ARCHIVE | windows.FILE_ATTRIBUTE_REPARSE_POINT |
			windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS, iofs.ModeIrregular, true},
		{"folder recall on data access", windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS, iofs.ModeDir, true},
		// Not online-only.
		{"regular", windows.FILE_ATTRIBUTE_ARCHIVE, 0, false},
		{"sparse", windows.FILE_ATTRIBUTE_ARCHIVE | windows.FILE_ATTRIBUTE_SPARSE_FILE, 0, false},
		{"downloaded placeholder", windows.FILE_ATTRIBUTE_ARCHIVE | windows.FILE_ATTRIBUTE_REPARSE_POINT, iofs.ModeIrregular, false},
		{"pinned", windows.FILE_ATTRIBUTE_ARCHIVE | pinned, 0, false},
		// OFFLINE set by a program on an ordinary file: its data is local.
		{"offline", windows.FILE_ATTRIBUTE_OFFLINE, 0, false},
		// READONLY | HIDDEN | SYSTEM | ARCHIVE | OFFLINE | NOT_CONTENT_INDEXED |
		// NO_SCRUB_DATA | PINNED | UNPINNED, set by a program on an ordinary local file.
		{"local file marked offline, pinned and unpinned", 0x1A3027, 0, false},
		{"symlink", windows.FILE_ATTRIBUTE_ARCHIVE | windows.FILE_ATTRIBUTE_REPARSE_POINT, iofs.ModeSymlink, false},
		{"folder offline", windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_OFFLINE, iofs.ModeDir, false},
		{"folder recall on open", windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_RECALL_ON_OPEN, iofs.ModeDir, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			xs := fs.ExtendedStat(mockFileInfo{FileAttributes: test.attrs, mode: test.mode})
			recall, err := xs.RecallOnDataAccess()
			rtest.OK(t, err)
			rtest.Equals(t, test.cloud, recall)
			rtest.Equals(t, test.cloud, fs.IsCloudPlaceholder(test.attrs, test.mode.IsDir()))
		})
	}
}

func TestRecallOnDataAccessOfflineRealFile(t *testing.T) {
	// A local file marked offline keeps its data here: it is backed up.
	tempdir := rtest.TempDir(t)
	filename := filepath.Join(tempdir, "offline-file")
	rtest.OK(t, os.WriteFile(filename, []byte("foobar"), 0640))
	name, err := windows.UTF16PtrFromString(filename)
	rtest.OK(t, err)
	rtest.OK(t, windows.SetFileAttributes(name, windows.FILE_ATTRIBUTE_OFFLINE))

	fi, err := os.Lstat(filename)
	rtest.OK(t, err)
	recall, err := fs.ExtendedStat(fi).RecallOnDataAccess()
	rtest.OK(t, err)
	rtest.Assert(t, !recall, "a local file marked offline should not be online-only")
}
