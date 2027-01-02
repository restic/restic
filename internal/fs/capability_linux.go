//go:build linux

package fs

import (
	"golang.org/x/sys/unix"
)

// hasCapability reports whether the calling process has the given capability
// in its effective capability set.
func hasCapability(cap uint) bool {
	set, err := effectiveCapabilities()
	if err != nil {
		// The effective capability set is unknown. Assume that the capability
		// is present: letting the kernel reject the operation is safer than
		// skipping a restore that would have succeeded.
		return true
	}
	return set&(1<<cap) != 0
}

// effectiveCapabilities returns the effective capability set of the calling
// process as a bit mask.
func effectiveCapabilities() (uint64, error) {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	data := [2]unix.CapUserData{}
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return 0, err
	}
	return uint64(data[0].Effective) | uint64(data[1].Effective)<<32, nil
}
