package restore

import (
	"fmt"
	"time"

	"github.com/restic/restic/internal/restic"
	"github.com/restic/restic/internal/restorer"
	"github.com/restic/restic/internal/ui"
	"github.com/restic/restic/internal/ui/progress"
	"github.com/restic/restic/internal/ui/quote"
)

type textPrinter struct {
	restic.Printer

	terminal ui.Terminal
}

func NewTextProgress(terminal ui.Terminal, verbosity uint) ProgressPrinter {
	return &textPrinter{
		Printer:  progress.NewTerminalPrinter(false, verbosity, terminal),
		terminal: terminal,
	}
}

func (t *textPrinter) Update(p State, duration time.Duration) {
	timeLeft := ui.FormatDuration(duration)
	formattedAllBytesWritten := ui.FormatBytes(p.AllBytesWritten)
	formattedAllBytesTotal := ui.FormatBytes(p.AllBytesTotal)
	allPercent := ui.FormatPercent(p.AllBytesWritten, p.AllBytesTotal)
	progress := fmt.Sprintf("[%s] %s  %v files/dirs %s, total %v files/dirs %s",
		timeLeft, allPercent, p.FilesFinished, formattedAllBytesWritten, p.FilesTotal, formattedAllBytesTotal)
	if p.FilesSkipped > 0 {
		progress += fmt.Sprintf(", skipped %v files/dirs %s", p.FilesSkipped, ui.FormatBytes(p.AllBytesSkipped))
	}
	if p.FilesDeleted > 0 {
		progress += fmt.Sprintf(", deleted %v files/dirs", p.FilesDeleted)
	}
	if p.FilesCloned > 0 {
		progress += fmt.Sprintf(", cloned %v files %s", p.FilesCloned, ui.FormatBytes(p.AllBytesCloned))
	}
	if p.FilesCopied > 0 {
		progress += fmt.Sprintf(", copied %v files %s", p.FilesCopied, ui.FormatBytes(p.AllBytesCopied))
	}

	t.terminal.SetStatus([]string{progress})
}

func (t *textPrinter) Error(item string, err error) error {
	t.E("ignoring error for %s: %s\n", quote.String(item), err)
	return nil
}

func (t *textPrinter) CompleteItem(messageType restorer.ItemAction, item string, size uint64) {
	var action string
	switch messageType {
	case restorer.ActionDirRestored:
		action = "restored"
	case restorer.ActionFileRestored:
		action = "restored"
	case restorer.ActionOtherRestored:
		action = "restored"
	case restorer.ActionFileCloned:
		action = "cloned"
	case restorer.ActionFileUpdated:
		action = "updated"
	case restorer.ActionFileUnchanged:
		action = "unchanged"
	case restorer.ActionDeleted:
		action = "deleted"
	default:
		panic("unknown message type")
	}

	if messageType == restorer.ActionDirRestored || messageType == restorer.ActionOtherRestored || messageType == restorer.ActionDeleted {
		t.VV("%-9v %v", action, quote.String(item))
	} else {
		t.VV("%-9v %v with size %v", action, quote.String(item), ui.FormatBytes(size))
	}
}

func (t *textPrinter) Finish(p State, duration time.Duration) {
	t.terminal.SetStatus(nil)

	timeLeft := ui.FormatDuration(duration)
	formattedAllBytesTotal := ui.FormatBytes(p.AllBytesTotal)

	var summary string
	if p.FilesFinished == p.FilesTotal && p.AllBytesWritten == p.AllBytesTotal {
		summary = fmt.Sprintf("Summary: Restored %d files/dirs (%s) in %s", p.FilesTotal, formattedAllBytesTotal, timeLeft)
	} else {
		formattedAllBytesWritten := ui.FormatBytes(p.AllBytesWritten)
		summary = fmt.Sprintf("Summary: Restored %d / %d files/dirs (%s / %s) in %s",
			p.FilesFinished, p.FilesTotal, formattedAllBytesWritten, formattedAllBytesTotal, timeLeft)
	}
	if p.FilesSkipped > 0 {
		summary += fmt.Sprintf(", skipped %v files/dirs (%s)", p.FilesSkipped, ui.FormatBytes(p.AllBytesSkipped))
	}
	if p.FilesDeleted > 0 {
		summary += fmt.Sprintf(", deleted %v files/dirs", p.FilesDeleted)
	}
	if p.FilesCloned > 0 {
		summary += fmt.Sprintf(", cloned %v files (%s)", p.FilesCloned, ui.FormatBytes(p.AllBytesCloned))
	}
	if p.FilesCopied > 0 {
		summary += fmt.Sprintf(", copied %v files (%s)", p.FilesCopied, ui.FormatBytes(p.AllBytesCopied))
	}

	t.terminal.Print(summary)
}
