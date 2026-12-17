package backup

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/test"
	"github.com/restic/restic/internal/ui"
)

func createJSONProgress() (*ui.MockTerminal, ProgressPrinter) {
	term := &ui.MockTerminal{}
	printer := NewJSONProgress(term, 3)
	return term, printer
}

func TestJSONError(t *testing.T) {
	term, printer := createJSONProgress()
	test.Equals(t, printer.Error("/path", errors.New("error \"message\"")), nil)
	test.Equals(t, []string{"{\"message_type\":\"error\",\"error\":{\"message\":\"error \\\"message\\\"\"},\"during\":\"archival\",\"item\":\"/path\"}\n"}, term.Errors)
}

func TestJSONScannerError(t *testing.T) {
	term, printer := createJSONProgress()
	test.Equals(t, printer.ScannerError("/path", errors.New("error \"message\"")), nil)
	test.Equals(t, []string{"{\"message_type\":\"error\",\"error\":{\"message\":\"error \\\"message\\\"\"},\"during\":\"scan\",\"item\":\"/path\"}\n"}, term.Errors)
}

func TestJSONPercentDone(t *testing.T) {
	term, printer := createJSONProgress()
	start := time.Now()

	printer.Update(Counter{Bytes: 100}, Counter{Bytes: 50}, 0, nil, start, 0)
	var status statusUpdate
	if err := json.Unmarshal([]byte(term.Output[0]), &status); err != nil {
		t.Fatal(err)
	}
	if status.PercentDone != 0.5 {
		t.Fatalf("expected percent_done 0.5, got %v", status.PercentDone)
	}

	// a file can grow while it is backed up, which results in more processed
	// bytes than the scanner counted
	printer.Update(Counter{Bytes: 100}, Counter{Bytes: 150}, 0, nil, start, 0)
	if err := json.Unmarshal([]byte(term.Output[len(term.Output)-1]), &status); err != nil {
		t.Fatal(err)
	}
	if status.PercentDone != 1 {
		t.Fatalf("expected percent_done to be capped at 1, got %v", status.PercentDone)
	}
}
