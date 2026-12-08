package selfupdate

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/restic/restic/internal/backend"
	rtest "github.com/restic/restic/internal/test"
)

func TestNewGitHubRequest(t *testing.T) {
	ctx := context.Background()
	url := "https://api.github.com/repos/restic/restic/releases/latest"
	acceptHeader := "application/vnd.github.v3+json"

	t.Run("With GITHUB_ACCESS_TOKEN", func(t *testing.T) {
		expectedToken := "testtoken123"
		t.Setenv("GITHUB_ACCESS_TOKEN", expectedToken)

		req, err := newGitHubRequest(ctx, url, acceptHeader)
		rtest.OK(t, err)

		rtest.Assert(t, req.Method == http.MethodGet, "expected method %s, got %s", http.MethodGet, req.Method)
		rtest.Assert(t, req.URL.String() == url, "expected URL %s, got %s", url, req.URL.String())
		rtest.Assert(t, req.Header.Get("Accept") == acceptHeader, "expected Accept header %s, got %s", acceptHeader, req.Header.Get("Accept"))
		rtest.Assert(t, req.Header.Get("Authorization") == "token "+expectedToken, "expected Authorization header 'token %s', got %s", expectedToken, req.Header.Get("Authorization"))
	})

	t.Run("Without GITHUB_ACCESS_TOKEN", func(t *testing.T) {
		t.Setenv("GITHUB_ACCESS_TOKEN", "")

		req, err := newGitHubRequest(ctx, url, acceptHeader)
		rtest.OK(t, err)

		rtest.Assert(t, req.Header.Get("Authorization") == "", "expected no Authorization header, got %s", req.Header.Get("Authorization"))
	})
}

func TestGitHubTransportOptions(t *testing.T) {
	var mu sync.Mutex
	var seenUserAgents []string
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenUserAgents = append(seenUserAgents, r.Header.Get("User-Agent"))
		mu.Unlock()
		switch r.URL.Path {
		case "/repos/restic/restic/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			rel := Release{
				TagName: "v0.99.0",
				Assets: []Asset{
					{
						ID:   1,
						Name: "SHA256SUMS",
						URL:  server.URL + "/assets/SHA256SUMS",
					},
				},
			}
			if err := json.NewEncoder(w).Encode(rel); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		case "/assets/SHA256SUMS":
			if _, err := w.Write([]byte("deadbeef  restic\n")); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	certPath := filepath.Join(t.TempDir(), "cacert.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: server.Certificate().Raw,
	})
	rtest.OK(t, os.WriteFile(certPath, certPEM, 0600))

	ctx := context.Background()
	noopPrintf := func(string, ...any) {}

	t.Run("WithoutCACertFails", func(t *testing.T) {
		rt, err := backend.Transport(backend.TransportOptions{})
		rtest.OK(t, err)
		client := &http.Client{Transport: rt}

		_, err = gitHubLatestRelease(ctx, client, server.URL, "restic", "restic")
		rtest.Assert(t, err != nil, "expected TLS error without custom CA certificate")

		_, _, err = getGithubDataFile(ctx, client, []Asset{{Name: "SHA256SUMS", URL: server.URL + "/assets/SHA256SUMS"}}, "SHA256SUMS", noopPrintf)
		rtest.Assert(t, err != nil, "expected TLS error downloading asset without custom CA certificate")
	})

	t.Run("WithCACertSucceeds", func(t *testing.T) {
		rt, err := backend.Transport(backend.TransportOptions{
			RootCertFilenames: []string{certPath},
		})
		rtest.OK(t, err)
		client := &http.Client{Transport: rt}

		rel, err := gitHubLatestRelease(ctx, client, server.URL, "restic", "restic")
		rtest.OK(t, err)
		rtest.Equals(t, "0.99.0", rel.Version)

		name, data, err := getGithubDataFile(ctx, client, rel.Assets, "SHA256SUMS", noopPrintf)
		rtest.OK(t, err)
		rtest.Equals(t, "SHA256SUMS", name)
		rtest.Equals(t, "deadbeef  restic\n", string(data))
	})

	t.Run("WithInsecureTLSAndUserAgent", func(t *testing.T) {
		mu.Lock()
		seenUserAgents = nil
		mu.Unlock()
		rt, err := backend.Transport(backend.TransportOptions{
			InsecureTLS:   true,
			HTTPUserAgent: "restic-selfupdate-test",
		})
		rtest.OK(t, err)
		client := &http.Client{Transport: rt}

		rel, err := gitHubLatestRelease(ctx, client, server.URL, "restic", "restic")
		rtest.OK(t, err)

		_, _, err = getGithubDataFile(ctx, client, rel.Assets, "SHA256SUMS", noopPrintf)
		rtest.OK(t, err)
		mu.Lock()
		gotAgents := append([]string(nil), seenUserAgents...)
		mu.Unlock()
		rtest.Equals(t, []string{"restic-selfupdate-test", "restic-selfupdate-test"}, gotAgents)
	})
}
