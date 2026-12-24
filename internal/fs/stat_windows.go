//go:build windows

package fs

import (
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// extendedStat extracts info into an ExtendedFileInfo for Windows.
func extendedStat(fi os.FileInfo) *ExtendedFileInfo {
	s, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		panic(fmt.Sprintf("conversion to syscall.Win32FileAttributeData failed, type is %T", fi.Sys()))
	}

	extFI := ExtendedFileInfo{
		Name: fi.Name(),
		Mode: fi.Mode(),

		Size: int64(s.FileSizeLow) | (int64(s.FileSizeHigh) << 32),
		sys:  fi.Sys(),
	}

	atime := syscall.NsecToTimespec(s.LastAccessTime.Nanoseconds())
	extFI.AccessTime = time.Unix(atime.Unix())

	mtime := syscall.NsecToTimespec(s.LastWriteTime.Nanoseconds())
	extFI.ModTime = time.Unix(mtime.Unix())

	// Windows does not have the concept of a "change time" in the sense Unix uses it, so we're using the LastWriteTime here.
	extFI.ChangeTime = extFI.ModTime

	return &extFI
}

// RecallOnDataAccess checks if a file is available locally on the disk or if the file is
// just a placeholder which must be downloaded from a remote server. This is typically used
// in cloud syncing services (e.g. OneDrive, Dropbox) to prevent downloading files from cloud
// storage until they are accessed. Only the attributes Lstat has already read are used: the
// file's data is never opened.
func (fi *ExtendedFileInfo) RecallOnDataAccess() (bool, error) {
	attrs, ok := fi.sys.(*syscall.Win32FileAttributeData)
	if !ok {
		return false, fmt.Errorf("could not determine file attributes: %q", fi.Name)
	}

	return IsCloudPlaceholder(attrs.FileAttributes, fi.Mode.IsDir()), nil
}

// IsCloudPlaceholder reports whether file attributes describe an online-only
// cloud file, whose data is not on this computer.
//
// FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS marks such files and folders for
// processes that see Cloud Files placeholders as they are (OneDrive). Most
// processes see them disguised: Dropbox's online-only files then carry
// FILE_ATTRIBUTE_OFFLINE without RECALL_ON_DATA_ACCESS (0x1620: ARCHIVE |
// SPARSE_FILE | REPARSE_POINT | OFFLINE), and Go reports them as irregular
// files, which a backup cannot store. So a file (not a folder) that is a
// reparse point marked OFFLINE, or marked FILE_ATTRIBUTE_RECALL_ON_OPEN, is
// online-only as well. For folders only RECALL_ON_DATA_ACCESS counts, as
// before.
//
// OFFLINE alone is not enough: any program can set it on an ordinary file,
// whose data is then still on this computer and must be backed up. A cloud
// placeholder is always a reparse point.
//
// The reparse tag alone (IO_REPARSE_TAG_CLOUD_*) is not used: a placeholder
// whose data has been downloaded keeps its tag, and its data is local.
func IsCloudPlaceholder(attributes uint32, isDir bool) bool {
	if attributes&windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS != 0 {
		return true
	}
	if isDir {
		return false
	}
	if attributes&windows.FILE_ATTRIBUTE_RECALL_ON_OPEN != 0 {
		return true
	}
	const offlineReparsePoint = windows.FILE_ATTRIBUTE_OFFLINE | windows.FILE_ATTRIBUTE_REPARSE_POINT
	return attributes&offlineReparsePoint == offlineReparsePoint
}
