package archiver

import (
	iofs "io/fs"
	"syscall"
	"testing"
	"time"

	"github.com/restic/restic/internal/fs"
	rtest "github.com/restic/restic/internal/test"
)

type cloudFileInfo struct {
	attrs uint32
	mode  iofs.FileMode
}

func (m cloudFileInfo) IsDir() bool         { return m.mode.IsDir() }
func (m cloudFileInfo) ModTime() time.Time  { return time.Now() }
func (m cloudFileInfo) Mode() iofs.FileMode { return m.mode }
func (m cloudFileInfo) Name() string        { return "test" }
func (m cloudFileInfo) Size() int64         { return 0 }
func (m cloudFileInfo) Sys() any {
	return &syscall.Win32FileAttributeData{FileAttributes: m.attrs}
}

// A Dropbox online-only file is an irregular file to Go. It is rejected
// before the archiver looks at its type, so it is skipped without an error.
func TestRejectCloudFilesDropboxPlaceholder(t *testing.T) {
	warned := false
	reject, err := RejectCloudFiles(func(string, ...interface{}) { warned = true })
	rtest.OK(t, err)

	placeholder := fs.ExtendedStat(cloudFileInfo{attrs: 0x1620, mode: iofs.ModeIrregular})
	rtest.Assert(t, reject("online-only.txt", placeholder, nil), "online-only file should be rejected")

	local := fs.ExtendedStat(cloudFileInfo{attrs: 0x20})
	rtest.Assert(t, !reject("local.txt", local, nil), "local file should be kept")

	// A local file some program marked offline: its data is here.
	marked := fs.ExtendedStat(cloudFileInfo{attrs: 0x1A3027})
	rtest.Assert(t, !reject("marked.sys", marked, nil), "local file marked offline should be kept")
	rtest.Assert(t, !warned, "no warning expected")
}
