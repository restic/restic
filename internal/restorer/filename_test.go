package restorer

import (
	"testing"

	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/text/unicode/norm"
)

func TestComparableFilename(t *testing.T) {
	nfc := norm.NFC.String("café")
	nfd := norm.NFD.String("café")
	rtest.Assert(t, nfc != nfd, "test requires distinct NFC and NFD spellings")

	rtest.Equals(t, "Report.txt", comparableFilename("Report.txt", false, false))
	rtest.Assert(t, comparableFilename("Report.txt", false, false) != comparableFilename("report.txt", false, false),
		"exact comparison must keep case")
	rtest.Assert(t, comparableFilename(nfc, false, false) != comparableFilename(nfd, false, false),
		"exact comparison must keep normalization")

	rtest.Equals(t, comparableFilename("Report.txt", true, false), comparableFilename("report.txt", true, false))
	rtest.Assert(t, comparableFilename(nfc, true, false) != comparableFilename(nfd, true, false),
		"case folding alone must keep normalization")

	rtest.Equals(t, comparableFilename(nfc, false, true), comparableFilename(nfd, false, true))
	rtest.Assert(t, comparableFilename("Report.txt", false, true) != comparableFilename("report.txt", false, true),
		"normalization alone must keep case")

	rtest.Equals(t, comparableFilename("Café", true, true), comparableFilename(norm.NFD.String("café"), true, true))
}
