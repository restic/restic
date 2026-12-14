package repository

import (
	"os"
	"os/exec"
	"testing"
	"time"

	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/windows"
)

// A process that has ended stays listed while a handle to it is open (an
// antivirus scan, the program that started it); its lock is still stale.
func TestLockStaleProcessEndedWithHandleOpen(t *testing.T) {
	hostname, err := os.Hostname()
	rtest.OK(t, err)

	cmd := exec.Command("cmd", "/c", "exit", "0")
	rtest.OK(t, cmd.Start())
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
	rtest.OK(t, err)
	defer func() { _ = windows.CloseHandle(h) }()
	lock := lockHandle{Lock: Lock{Time: time.Now(), PID: cmd.Process.Pid, Hostname: hostname}}
	rtest.OK(t, cmd.Wait())

	rtest.Assert(t, lock.stale(), "the lock of a process that has ended is not stale while a handle to it is open")
}
