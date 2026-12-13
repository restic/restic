package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
	"github.com/spf13/pflag"
)

// Regression test for #2979: no snapshots should print as [], not null.
func TestSnapshotsEmptySnapshotGroupJSON(t *testing.T) {
	for _, grouped := range []bool{false, true} {
		var w strings.Builder
		err := printSnapshotGroupJSON(&w, nil, grouped)
		rtest.OK(t, err)

		rtest.Equals(t, "[]", strings.TrimSpace(w.String()))
	}
}

// TestSnapshotsPrintSnapshotsSortsAscending verifies that PrintSnapshots always sorts its
// input so that the oldest snapshot is listed first, regardless of the given order.
func TestSnapshotsPrintSnapshotsSortsAscending(t *testing.T) {
	now := time.Now()
	list := data.Snapshots{
		{Time: now.Add(2 * time.Hour), Hostname: "host1", Paths: []string{"/data"}},
		{Time: now, Hostname: "host1", Paths: []string{"/data"}},
		{Time: now.Add(1 * time.Hour), Hostname: "host1", Paths: []string{"/data"}},
	}

	var buf bytes.Buffer
	err := PrintSnapshots(&buf, list, nil, true)
	rtest.OK(t, err)

	rtest.Assert(t, list[0].Time.Equal(now), "expected oldest snapshot first, got %v", list[0].Time)
	rtest.Assert(t, list[1].Time.Equal(now.Add(1*time.Hour)), "expected second-oldest snapshot second, got %v", list[1].Time)
	rtest.Assert(t, list[2].Time.Equal(now.Add(2*time.Hour)), "expected newest snapshot last, got %v", list[2].Time)
}

// TestSnapshotsPrintSnapshotsKeepReasons verifies that PrintSnapshots maps keep
// reasons to the matching snapshot ID even after sorting snapshots ascending.
func TestSnapshotsPrintSnapshotsKeepReasons(t *testing.T) {
	snOld := &data.Snapshot{
		Time:     time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC),
		Hostname: "host1",
		Paths:    []string{"/data"},
	}
	idOld := restic.TestParseID("1111111111111111111111111111111111111111111111111111111111111111")
	data.TestSetSnapshotID(t, snOld, idOld)

	snMid := &data.Snapshot{
		Time:     time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC),
		Hostname: "host1",
		Paths:    []string{"/data"},
	}
	idMid := restic.TestParseID("2222222222222222222222222222222222222222222222222222222222222222")
	data.TestSetSnapshotID(t, snMid, idMid)

	snNew := &data.Snapshot{
		Time:     time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		Hostname: "host1",
		Paths:    []string{"/data"},
	}
	idNew := restic.TestParseID("3333333333333333333333333333333333333333333333333333333333333333")
	data.TestSetSnapshotID(t, snNew, idNew)

	keep, remove, reasons := data.ApplyPolicy(data.Snapshots{snOld, snMid, snNew}, data.ExpirePolicy{
		Last:   1,
		Yearly: 3,
	})
	rtest.Equals(t, 3, len(keep))
	rtest.Equals(t, 0, len(remove))
	rtest.Equals(t, 3, len(reasons))

	var buf bytes.Buffer
	rtest.OK(t, PrintSnapshots(&buf, keep, reasons, false))

	blocks := make(map[string]string)
	rowOrder := make([]string, 0, 3)
	currentID := ""
	for _, line := range strings.Split(buf.String(), "\n") {
		switch {
		case strings.HasPrefix(line, idOld.Str()):
			currentID = idOld.Str()
			rowOrder = append(rowOrder, currentID)
			blocks[currentID] = line
		case strings.HasPrefix(line, idMid.Str()):
			currentID = idMid.Str()
			rowOrder = append(rowOrder, currentID)
			blocks[currentID] = line
		case strings.HasPrefix(line, idNew.Str()):
			currentID = idNew.Str()
			rowOrder = append(rowOrder, currentID)
			blocks[currentID] = line
		case strings.HasPrefix(line, "---"):
			currentID = ""
		case currentID != "" && strings.HasPrefix(line, " "):
			blocks[currentID] += "\n" + line
		}
	}

	rtest.Equals(t, []string{idOld.Str(), idMid.Str(), idNew.Str()}, rowOrder)

	oldBlock := blocks[idOld.Str()]
	midBlock := blocks[idMid.Str()]
	newBlock := blocks[idNew.Str()]

	rtest.Assert(t, !strings.Contains(oldBlock, "last snapshot"), "oldest snapshot should not have 'last snapshot' reason:\n%s", oldBlock)
	rtest.Assert(t, strings.Contains(oldBlock, "yearly snapshot"), "oldest snapshot missing 'yearly snapshot' reason:\n%s", oldBlock)
	rtest.Assert(t, !strings.Contains(midBlock, "last snapshot"), "middle snapshot should not have 'last snapshot' reason:\n%s", midBlock)
	rtest.Assert(t, strings.Contains(midBlock, "yearly snapshot"), "middle snapshot missing 'yearly snapshot' reason:\n%s", midBlock)
	rtest.Assert(t, strings.Contains(newBlock, "last snapshot"), "newest snapshot missing 'last snapshot' reason:\n%s", newBlock)
	rtest.Assert(t, strings.Contains(newBlock, "yearly snapshot"), "newest snapshot missing 'yearly snapshot' reason:\n%s", newBlock)
}

// TestSnapshotsReverseFlag verifies that the --reverse flag defaults to false.
func TestSnapshotsReverseFlag(t *testing.T) {
	var opts SnapshotOptions
	opts.AddFlags(pflag.NewFlagSet("snapshots", pflag.ContinueOnError))
	rtest.Equals(t, false, opts.Reverse)
}
