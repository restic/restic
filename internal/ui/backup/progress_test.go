package backup

import (
	"sync"
	"testing"
	"time"

	"github.com/restic/restic/internal/archiver"
	"github.com/restic/restic/internal/restic"
)

type mockPrinter struct {
	sync.Mutex
	restic.Printer
	dirUnchanged, fileNew bool
	id                    restic.ID
}

func (p *mockPrinter) Update(_, _ Counter, _ uint, _ map[string]struct{}, _ time.Time, _ uint64) {
}
func (p *mockPrinter) Error(_ string, err error) error        { return err }
func (p *mockPrinter) ScannerError(_ string, err error) error { return err }

func (p *mockPrinter) CompleteItem(messageType string, _ string, _ archiver.ItemStats, _ time.Duration) {
	p.Lock()
	defer p.Unlock()

	switch messageType {
	case "dir unchanged":
		p.dirUnchanged = true
	case "file new":
		p.fileNew = true
	}
}

func (p *mockPrinter) ReportTotal(_ time.Time, _ archiver.ScanStats) {}
func (p *mockPrinter) Finish(id restic.ID, _ *archiver.Summary, _ bool) {
	p.Lock()
	defer p.Unlock()

	p.id = id
}

func (p *mockPrinter) Reset()                {}
func (p *mockPrinter) ExcludedItem(_ string) {}

func TestProgress(t *testing.T) {
	t.Parallel()

	prnt := &mockPrinter{Printer: restic.NewNoopPrinter()}
	prog := newProgress(prnt, time.Millisecond)

	prog.StartFile("foo")
	prog.CompleteBlob(1024)

	// "dir unchanged"
	prog.CompleteItem("foo", archiver.ActionDirUnchanged, archiver.ItemStats{}, 0)
	// "file new"
	prog.CompleteItem("foo", archiver.ActionFileNew, archiver.ItemStats{}, 0)

	time.Sleep(10 * time.Millisecond)
	id := restic.NewRandomID()
	prog.Finish(id, nil, false)

	if !prnt.dirUnchanged {
		t.Error(`"dir unchanged" event not seen`)
	}
	if !prnt.fileNew {
		t.Error(`"file new" event not seen`)
	}
	if prnt.id != id {
		t.Errorf("id not stored (has %v)", prnt.id)
	}
}

func TestProgressSecondsRemaining(t *testing.T) {
	start := time.Now()
	newTestProgress := func() *Progress {
		p := &Progress{
			start:        start,
			estimator:    *newRateEstimator(start),
			scanStarted:  true,
			scanFinished: true,
		}
		// one MiB within two seconds is fast enough to get an estimate
		p.estimator.recordBytes(start.Add(time.Second), 1<<20)
		return p
	}

	p := newTestProgress()
	p.total = Counter{Bytes: 2 << 20}
	p.processed = Counter{Bytes: 1 << 20}
	if got := p.secondsRemaining(start.Add(2 * time.Second)); got != 2 {
		t.Fatalf("expected 2 seconds remaining, got %v", got)
	}

	// a file can grow while it is backed up, which results in more processed
	// bytes than the scanner counted
	p = newTestProgress()
	p.total = Counter{Bytes: 1 << 20}
	p.processed = Counter{Bytes: 2 << 20}
	if got := p.secondsRemaining(start.Add(2 * time.Second)); got != 0 {
		t.Fatalf("expected no remaining time estimate, got %v seconds", got)
	}
}
