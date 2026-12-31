package repository

import (
	"github.com/restic/restic/internal/debug"
	"golang.org/x/sys/windows"
)

// stillActive is the exit code GetExitCodeProcess reports for a process
// that is still running (STILL_ACTIVE).
const stillActive = 259

// checkProcess will check if the process retaining the lock exists.
// Returns true if the process exists.
//
// Windows keeps a process that has ended for as long as any program holds
// a handle to it (an antivirus scan, the program that started it), so
// opening it is not enough: a process that has ended does not hold the lock.
func (l *lockHandle) processExists() bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(l.PID))
	if err == windows.ERROR_ACCESS_DENIED {
		// Another account's process: it exists, this one may not ask about it.
		return true
	}
	if err != nil {
		debug.Log("error searching for process %d: %v\n", l.PID, err)
		return false
	}
	defer func() {
		if err := windows.CloseHandle(h); err != nil {
			debug.Log("error releasing process %d: %v\n", l.PID, err)
		}
	}()

	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err == nil && code != stillActive {
		debug.Log("process %d has ended (exit code %d)\n", l.PID, code)
		return false
	}

	return true
}
