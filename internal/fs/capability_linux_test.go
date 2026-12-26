//go:build linux

package fs

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/restic/restic/internal/data"
	rtest "github.com/restic/restic/internal/test"
)

// capEffFromStatus extracts the effective capability set from the content of
// /proc/self/status.
func capEffFromStatus(status string) (uint64, bool) {
	scanner := bufio.NewScanner(strings.NewReader(status))
	for scanner.Scan() {
		value, found := strings.CutPrefix(scanner.Text(), "CapEff:")
		if !found {
			continue
		}
		parsed, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

// TestEffectiveCapabilitiesMatchesProc compares the effective capability set
// reported by capget(2) with the one listed in /proc/self/status.
func TestEffectiveCapabilitiesMatchesProc(t *testing.T) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skipf("cannot read /proc/self/status: %v", err)
	}

	expected, ok := capEffFromStatus(string(status))
	if !ok {
		t.Skip("no CapEff line in /proc/self/status")
	}

	set, err := effectiveCapabilities()
	rtest.OK(t, err)
	rtest.Equals(t, expected, set)
}

// TestHasCapability checks that hasCapability agrees with the effective
// capability set of the process.
func TestHasCapability(t *testing.T) {
	set, err := effectiveCapabilities()
	rtest.OK(t, err)

	rtest.Equals(t, set&(1<<capChown) != 0, hasCapability(capChown))
	rtest.Equals(t, set&(1<<capFowner) != 0, hasCapability(capFowner))
}

// TestNodeOwnershipNeedsRestoreWithCapability checks that a process with
// CAP_CHOWN may change the owner of a file it does not own.
func TestNodeOwnershipNeedsRestoreWithCapability(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the superuser may change the owner of any file")
	}
	if !hasCapability(capChown) {
		t.Skip("requires CAP_CHOWN")
	}

	fi := &ExtendedFileInfo{UID: 12345, GID: 12345}
	node := &data.Node{UID: 0, GID: 0}

	differs, appliable := nodeOwnershipNeedsRestore(node, fi, false)
	rtest.Assert(t, differs, "the owner of the file differs")
	rtest.Assert(t, appliable, "CAP_CHOWN allows changing the owner")
}
