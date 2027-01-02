package b2

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"
)

type failingTransport struct {
	err error
}

func (f *failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, f.err
}

func TestTransportErrorAfterDeadline(t *testing.T) {
	transport := &failingTransport{}
	sniffer := &sniffingRoundTripper{RoundTripper: transport}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	// A transport timeout can occur while the request context is still live.
	transport.err = fmt.Errorf("proxy dial: %w", context.DeadlineExceeded)
	want := transport.err
	_, _ = sniffer.RoundTrip(req)

	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	transport.err = fmt.Errorf("request interrupted: %w", expired.Err())
	_, err = sniffer.RoundTrip(req.WithContext(expired))
	if !errors.Is(err, expired.Err()) || sniffer.lastErr != want {
		t.Fatalf("RoundTrip returned %v, stored cause %v, want %v", err, sniffer.lastErr, want)
	}
}
