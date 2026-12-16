//go:build !windows

package archiver

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/restic/restic/internal/fs"
	"golang.org/x/sys/unix"
)

func TestIsExcludedByFileNonRegularTagfile(t *testing.T) {
	const header = "Signature: 8a477f597d28d172789f06886806bc55"

	tests := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{"fifo", func(t *testing.T, dir string) {
			if err := unix.Mkfifo(filepath.Join(dir, "CACHEDIR.TAG"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink to fifo", func(t *testing.T, dir string) {
			target := filepath.Join(dir, "realfifo")
			if err := unix.Mkfifo(target, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, "CACHEDIR.TAG")); err != nil {
				t.Fatal(err)
			}
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			test.setup(t, dir)

			done := make(chan bool, 1)
			go func() {
				done <- isExcludedByFile(filepath.Join(dir, "data"), "CACHEDIR.TAG", header, newRejectionCache(), fs.NewLocal(), func(string, ...any) {})
			}()

			select {
			case excluded := <-done:
				if excluded {
					t.Error("directory with a non-regular tag file must not be excluded")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("isExcludedByFile blocked on a non-regular tag file")
			}
		})
	}
}
