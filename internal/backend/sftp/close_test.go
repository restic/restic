package sftp

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"

	rtest "github.com/restic/restic/internal/test"
)

type testSFTPStdio struct{}

func (testSFTPStdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (testSFTPStdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (testSFTPStdio) Close() error                { return nil }

func TestStalledSFTPHelper(t *testing.T) {
	if os.Getenv("TEST_RESTIC_STALLED_SFTP_HELPER") != "1" {
		return
	}
	server, err := sftp.NewServer(testSFTPStdio{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = server.Serve()
	// Retain stdout after stdin closes, as an unresponsive SSH process can.
	time.Sleep(15 * time.Second)
	os.Exit(0)
}

func TestCloseTerminatesClientWithOpenStdout(t *testing.T) {
	t.Setenv("TEST_RESTIC_STALLED_SFTP_HELPER", "1")
	executable, err := os.Executable()
	rtest.OK(t, err)
	be, err := startClient(Config{Command: fmt.Sprintf("%q -test.run=^TestStalledSFTPHelper$", filepath.ToSlash(executable))}, t.Logf)
	rtest.OK(t, err)

	done := make(chan struct{})
	var closeErr error
	go func() {
		defer close(done)
		closeErr = be.Close()
	}()
	t.Cleanup(func() {
		_ = be.cmd.Process.Kill()
		<-done
	})

	select {
	case <-done:
		rtest.OK(t, closeErr)
	case <-time.After(closeTimeout + 4*time.Second):
		t.Fatal("Close did not terminate the SFTP subprocess holding stdout open")
	}
}
