//go:build selfupdate

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/global"
	rtest "github.com/restic/restic/internal/test"
	"github.com/restic/restic/internal/ui/termstatus"
)

func TestSelfUpdateTransportOptions(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "restic-bin")
	rtest.OK(t, os.WriteFile(outPath, []byte("old"), 0600))

	term, cancel := termstatus.Setup(io.NopCloser(bytes.NewReader(nil)), &bytes.Buffer{}, &bytes.Buffer{}, false)
	defer cancel()

	gopts := global.Options{
		TransportOptions: backend.TransportOptions{
			RootCertFilenames: []string{filepath.Join(dir, "missing-ca.pem")},
		},
	}

	ctx, ctxCancel := context.WithCancel(context.Background())
	ctxCancel()

	err := runSelfUpdate(ctx, SelfUpdateOptions{Output: outPath}, gopts, nil, term)
	rtest.Assert(t, err != nil, "expected error for unreadable --cacert file")
	rtest.Assert(t, strings.Contains(err.Error(), "unable to read root certificate"), "unexpected error: %v", err)
}
