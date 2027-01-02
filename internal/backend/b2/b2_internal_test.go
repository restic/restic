package b2

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/options"
)

// failThenHangRoundTripper fails the first request with failErr and makes
// every later request wait until its context ends.
type failThenHangRoundTripper struct {
	calls   atomic.Int32
	failErr error
}

func (rt *failThenHangRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.calls.Add(1) == 1 {
		return nil, rt.failErr
	}
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestNewClientReportsCauseWhenDeadlineCutsOffRequest(t *testing.T) {
	failErr := errors.New("proxyconnect tcp: 502 Bad Gateway")
	rt := &failThenHangRoundTripper{failErr: failErr}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cfg := Config{AccountID: "id", Key: options.NewSecretString("key")}
	_, err := newClient(ctx, cfg, rt)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, failErr) {
		t.Fatalf("expected the connection error %q, got %q", failErr, err)
	}
}

func TestSniffingRoundTripperIgnoresContextErrors(t *testing.T) {
	failErr := errors.New("dial tcp: i/o timeout")
	sniffer := &sniffingRoundTripper{RoundTripper: &failThenHangRoundTripper{failErr: failErr}}

	req, err := http.NewRequest(http.MethodGet, "https://example.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sniffer.RoundTrip(req)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = sniffer.RoundTrip(req.WithContext(ctx))

	if sniffer.lastErr != failErr {
		t.Fatalf("expected lastErr %q, got %q", failErr, sniffer.lastErr)
	}
}

type hangRoundTripper struct{}

func (hangRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestNewClientFallsBackWhenNoRequestFailed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cfg := Config{AccountID: "id", Key: options.NewSecretString("key")}
	_, err := newClient(ctx, cfg, hangRoundTripper{})
	if err == nil || err.Error() != "connection to B2 failed" {
		t.Fatalf(`expected "connection to B2 failed", got %v`, err)
	}
}
