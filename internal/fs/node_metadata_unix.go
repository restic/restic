//go:build !windows

package fs

import (
	"os"

	"github.com/restic/restic/internal/data"
	"golang.org/x/sys/unix"
)

// Linux capability numbers that decide whether metadata of a file the process
// does not own can still be restored, see capability(7).
const (
	capChown  = 0 // CAP_CHOWN: change the owner and the group of a file
	capFowner = 3 // CAP_FOWNER: change the mode and the timestamps of a file
)

// nodeOwnershipNeedsRestore reports whether the owner and group stored in node
// differ from those of the file described by fi, mirroring what lchown would
// change, and whether the current process can apply such a change.
func nodeOwnershipNeedsRestore(node *data.Node, fi *ExtendedFileInfo, ownershipByName bool) (differs, appliable bool) {
	uid, gid := node.UID, node.GID
	if ownershipByName {
		// Mirror lchown: fall back to the numeric ids stored in the
		// snapshot when a name is missing or cannot be resolved.
		if node.User != "" {
			if id, ok := lookupUid(node.User); ok {
				uid = id
			}
		}
		if node.Group != "" {
			if id, ok := lookupGid(node.Group); ok {
				gid = id
			}
		}
	}

	if fi.UID == uid && fi.GID == gid {
		return false, true
	}

	// The superuser and processes with CAP_CHOWN may change the owner and the
	// group of any file.
	if os.Geteuid() == 0 || hasCapability(capChown) {
		return true, true
	}

	// An unprivileged process can only change the group of a file it owns to a
	// group it is a member of. Everything else fails with a permission error,
	// which NodeRestoreMetadata suppresses for unprivileged users.
	euid := uint32(os.Geteuid())
	appliable = fi.UID == euid && uid == fi.UID && memberOfGroup(gid)
	return true, appliable
}

// memberOfGroup reports whether the current process is a member of the group
// gid.
//
// The kernel checks the group of an lchown(2) call against the credentials of
// the calling process, that is its effective gid and its list of supplementary
// groups. The user database is deliberately not consulted for this: with CGO
// disabled, which is the default for the release builds, os/user only knows
// the groups listed in /etc/passwd and /etc/group. That misses the groups of a
// process started with an uid that is not listed in /etc/passwd, the groups of
// a user known to LDAP or SSSD, and the additional groups of a process started
// via sg(1), newgrp(1) or sudo -g.
func memberOfGroup(gid uint32) bool {
	if uint32(os.Getegid()) == gid {
		return true
	}

	groups, err := os.Getgroups()
	if err != nil {
		return false
	}
	for _, g := range groups {
		if g >= 0 && uint32(g) == gid {
			return true
		}
	}
	return false
}

// canModifyMetadata reports whether the current process can change the
// metadata (permissions, timestamps, extended attributes) of the file
// described by fi.
func canModifyMetadata(fi *ExtendedFileInfo) bool {
	// The superuser and processes with CAP_FOWNER may change the mode and
	// the timestamps of files they do not own.
	return os.Geteuid() == 0 || hasCapability(capFowner) || fi.UID == uint32(os.Geteuid())
}

// canModifyXattrs reports whether the current process can change the extended
// attributes of the file at path. Ownership is sufficient but not required:
// setting or removing user.* attributes needs write permission on the file or
// directory. Only a sticky directory additionally limits modifications to its
// owner, mirroring xattr_permission in the Linux kernel.
func canModifyXattrs(path string, fi *ExtendedFileInfo) bool {
	if canModifyMetadata(fi) {
		return true
	}
	if fi.Mode&os.ModeDir != 0 && fi.Mode&os.ModeSticky != 0 {
		return false
	}
	return unix.Access(path, unix.W_OK) == nil
}

// nodeGenericAttrsNeedRestore is a no-op: on unix, generic attributes are only
// used to warn about attributes that cannot be restored.
func nodeGenericAttrsNeedRestore(_ *data.Node, _ string, _ *ExtendedFileInfo) (differs, appliable bool) {
	return false, false
}
