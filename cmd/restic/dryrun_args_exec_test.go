package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/restic/restic/internal/backend/all"
	"github.com/restic/restic/internal/global"
	"github.com/restic/restic/internal/ui/termstatus"
)

func executeReordered(t *testing.T, args []string) (string, error) {
	t.Helper()

	var stdout, stderr bytes.Buffer
	term, cancel := termstatus.Setup(io.NopCloser(&bytes.Buffer{}), &stdout, &stderr, true)
	defer cancel()

	gopts := &global.Options{
		Term:     term,
		Backends: all.Backends(),
	}
	cmd := newRootCommand(gopts)
	cmd.SetArgs(reorderDryRunFlag(args))
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	return stdout.String() + stderr.String(), err
}

func TestDryRunAcceptedBeforeCommand(t *testing.T) {
	for _, args := range [][]string{
		{"--dry-run", "backup", "--help"},
		{"--repo", "/tmp/restic-repo", "--dry-run", "forget", "--help"},
		{"-n", "--json", "prune", "--help"},
		{"--dry-run=false", "restore", "--help"},
		{"repair", "snapshots", "--dry-run", "--help"},
		{"rewrite", "-n", "--help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			out, err := executeReordered(t, args)
			if err != nil {
				t.Fatalf("args %v: %v\n%s", args, err, out)
			}
			if strings.Contains(out, "unknown flag") {
				t.Fatalf("args %v still reported an unknown flag:\n%s", args, out)
			}
		})
	}
}

func TestUnknownFlagStillRejected(t *testing.T) {
	for _, args := range [][]string{
		{"--not-a-real-flag", "version"},
		{"--dry-run", "--not-a-real-flag", "backup", "--help"},
		{"backup", "--not-a-real-flag"},
		{"version", "--dry-run"},
		{"repair", "index", "--dry-run"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			_, err := executeReordered(t, args)
			if err == nil || !strings.Contains(err.Error(), "unknown flag") {
				t.Fatalf("args %v: got %v, want unknown flag", args, err)
			}
		})
	}
}
