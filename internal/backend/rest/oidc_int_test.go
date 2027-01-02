package rest

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/restic/restic/internal/backend/test"
	rtest "github.com/restic/restic/internal/test"
)

// startProxyAuthRESTServer starts rest-server the way it is deployed behind
// an authenticating proxy: it trusts the user name in X-Forwarded-User and
// only serves that user's own repository.
func startProxyAuthRESTServer(t *testing.T, args ...string) *url.URL {
	srv, err := exec.LookPath("rest-server")
	if err != nil {
		t.Skip(err)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	rtest.OK(t, err)
	addr := l.Addr().String()
	rtest.OK(t, l.Close())

	args = append([]string{"--path", t.TempDir(), "--listen", addr,
		"--proxy-auth-username", "X-Forwarded-User", "--private-repos"}, args...)
	cmd := exec.Command(srv, args...)
	rtest.OK(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
	})

	u, err := url.Parse("http://" + addr + "/")
	rtest.OK(t, err)
	for start := time.Now(); time.Since(start) < 5*time.Second; time.Sleep(20 * time.Millisecond) {
		if c, err := net.Dial("tcp", addr); err == nil {
			_ = c.Close()
			return u
		}
	}
	t.Fatalf("rest-server did not start listening on %v", addr)
	return nil
}

// gatekeeper plays the part of oauth2-proxy: it rejects requests without a
// valid bearer token and otherwise passes them on with X-Forwarded-User set,
// overwriting any value the client sent.
type gatekeeper struct {
	idp *mockIDP

	mu       sync.Mutex
	accepted int
	rejected int
}

func (g *gatekeeper) handler(upstream *url.URL) http.Handler {
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		g.mu.Lock()
		if !ok || !g.idp.valid(tok) {
			g.rejected++
			g.mu.Unlock()
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		g.accepted++
		g.mu.Unlock()

		r.Header.Del("Authorization")
		r.Header.Set("X-Forwarded-User", testUser)
		proxy.ServeHTTP(w, r)
	})
}

// TestBackendRESTOIDC runs the complete backend test suite against a real
// rest-server behind a token-checking gatekeeper, with the REST backend
// configured for OIDC.
func TestBackendRESTOIDC(t *testing.T) {
	restURL := startProxyAuthRESTServer(t)

	clock := newFakeClock()
	idp := newMockIDP(t, clock)
	gk := &gatekeeper{idp: idp}
	front := newHTTPServer(t, gk.handler(restURL))
	secretFile := writeSecretFile(t, testSecret)

	repo, err := url.Parse(front + "/" + testUser + "/")
	rtest.OK(t, err)

	suite := &test.Suite[Config]{
		NewConfig: func() (*Config, error) {
			cfg := NewConfig()
			cfg.URL = repo
			cfg.OIDC = OIDCConfig{
				TokenURL:         idp.tokenURL(),
				ClientID:         testClientID,
				ClientSecretFile: secretFile,
			}
			return &cfg, nil
		},
		Factory: NewFactory(),
	}
	suite.RunTests(t)

	gk.mu.Lock()
	defer gk.mu.Unlock()
	rtest.Assert(t, gk.accepted > 100, "expected the suite to send many requests, got %d", gk.accepted)
	rtest.Equals(t, 0, gk.rejected)
	rtest.Assert(t, idp.tokenRequests() >= 1, "no token was requested")
}

// TestRESTOIDCGatekeeperRejects checks the other side of the contract with
// the same rest-server setup: without a valid token nothing gets through,
// and a client cannot pick the user name itself.
func TestRESTOIDCGatekeeperRejects(t *testing.T) {
	restURL := startProxyAuthRESTServer(t)
	clock := newFakeClock()
	idp := newMockIDP(t, clock)
	gk := &gatekeeper{idp: idp}
	front := newHTTPServer(t, gk.handler(restURL))

	get := func(authz, user string) int {
		req, err := http.NewRequestWithContext(context.TODO(), http.MethodGet, front+"/"+testUser+"/keys/", nil)
		rtest.OK(t, err)
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
		if user != "" {
			req.Header.Set("X-Forwarded-User", user)
		}
		resp, err := http.DefaultClient.Do(req)
		rtest.OK(t, err)
		rtest.OK(t, resp.Body.Close())
		return resp.StatusCode
	}

	// forged, missing and spoofed credentials are rejected by the gatekeeper
	rtest.Equals(t, http.StatusUnauthorized, get("", ""))
	rtest.Equals(t, http.StatusUnauthorized, get("Bearer forged-token", ""))
	rtest.Equals(t, http.StatusUnauthorized, get("", testUser))
	rtest.Equals(t, http.StatusUnauthorized, get("Basic "+testUser, testUser))

	// an expired token is rejected
	idp.expiresIn = 60 * time.Second
	cfg := Config{URL: parseURL(front + "/" + testUser + "/"), Connections: 1, OIDC: OIDCConfig{
		TokenURL: idp.tokenURL(), ClientID: testClientID, ClientSecretFile: writeSecretFile(t, testSecret),
	}}
	be, err := Create(context.TODO(), cfg, http.DefaultTransport, nil)
	rtest.OK(t, err)
	rtest.OK(t, be.Close())
	rtest.Equals(t, 1, idp.tokenRequests())
	clock.Advance(2 * time.Minute)
	rtest.Equals(t, http.StatusUnauthorized, get("Bearer token-1", ""))

	// a valid token for user A does not open the repository of user B: the
	// gatekeeper sets the user name, rest-server enforces --private-repos
	idp.expiresIn = time.Hour
	be, err = Open(context.TODO(), cfg, http.DefaultTransport, nil)
	rtest.OK(t, err)
	tok, err := oidcTransportOf(t, be).token(context.TODO(), "")
	rtest.OK(t, err)
	req, err := http.NewRequestWithContext(context.TODO(), http.MethodGet, front+"/someone-else/keys/", nil)
	rtest.OK(t, err)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("X-Forwarded-User", "someone-else")
	resp, err := http.DefaultClient.Do(req)
	rtest.OK(t, err)
	rtest.OK(t, resp.Body.Close())
	rtest.Assert(t, resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden,
		"access to another user's repository: %v", resp.Status)
}

func newHTTPServer(t *testing.T, h http.Handler) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	rtest.OK(t, err)
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return fmt.Sprintf("http://%s", l.Addr())
}
