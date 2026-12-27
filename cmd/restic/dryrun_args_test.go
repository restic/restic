package main

import (
	"testing"

	rtest "github.com/restic/restic/internal/test"
)

func TestReorderDryRunFlag(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{
			name: "before command",
			in:   []string{"--dry-run", "backup", "/data"},
			want: []string{"backup", "--dry-run", "/data"},
		},
		{
			name: "between global flags and command",
			in:   []string{"--repo", "/repo", "--dry-run", "backup", "/data"},
			want: []string{"--repo", "/repo", "backup", "--dry-run", "/data"},
		},
		{
			name: "after another global flag value",
			in:   []string{"-r", "/repo", "--json", "--dry-run", "snapshots"},
			want: []string{"-r", "/repo", "--json", "snapshots", "--dry-run"},
		},
		{
			name: "repeated dry-run is left for the parser",
			in:   []string{"--dry-run", "-n", "backup"},
			want: []string{"--dry-run", "-n", "backup"},
		},
		{
			name: "explicit value before nested command",
			in:   []string{"--dry-run=false", "repair", "snapshots"},
			want: []string{"repair", "--dry-run=false", "snapshots"},
		},
		{
			name: "short flag after global option",
			in:   []string{"-n", "--repo", "local:/repo", "forget", "latest"},
			want: []string{"--repo", "local:/repo", "forget", "-n", "latest"},
		},
		{
			name: "short flag with attached value",
			in:   []string{"-n=true", "-r", "/repo", "prune"},
			want: []string{"-r", "/repo", "prune", "-n=true"},
		},
		{
			name: "already on the command",
			in:   []string{"backup", "--dry-run", "/data"},
			want: []string{"backup", "--dry-run", "/data"},
		},
		{
			name: "after the command stays put",
			in:   []string{"backup", "/data", "--dry-run"},
			want: []string{"backup", "/data", "--dry-run"},
		},
		{
			name: "only before the separator",
			in:   []string{"backup", "--", "--dry-run"},
			want: []string{"backup", "--", "--dry-run"},
		},
		{
			name: "not across the separator",
			in:   []string{"--dry-run", "--", "backup"},
			want: []string{"--dry-run", "--", "backup"},
		},
		{
			name: "unknown flag is not reordered away",
			in:   []string{"--dry-run", "--not-a-flag", "backup"},
			want: []string{"--not-a-flag", "backup", "--dry-run"},
		},
		{
			name: "global flag value is not treated as the command",
			in:   []string{"--dry-run", "--option", "key=value", "backup"},
			want: []string{"--option", "key=value", "backup", "--dry-run"},
		},
		{
			name: "no command",
			in:   []string{"--dry-run"},
			want: []string{"--dry-run"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rtest.Equals(t, tc.want, reorderDryRunFlag(append([]string(nil), tc.in...)))
		})
	}
}
