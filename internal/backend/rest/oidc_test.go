package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/errors"
	rtest "github.com/restic/restic/internal/test"
)

const (
	testClientID = "restic-backup"
	// contains characters which are changed by URL encoding
	testSecret = "s3cr3t/with+special&chars=="
	testUser   = "service-account-restic-backup"
)

// fakeClock is shared by the mocked identity provider, the mocked gatekeeper
// and the client, so that tests can move time forward.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Now()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// mockIDP is a token endpoint which implements the client credentials grant.
// Tokens are opaque strings; the gatekeeper below looks them up in issued.
type mockIDP struct {
	clock *fakeClock
	srv   *httptest.Server

	mu       sync.Mutex
	n        int
	issued   map[string]time.Time // token -> expiry enforced by the gatekeeper
	requests []url.Values

	// expiresIn is returned to the client as expires_in, 0 omits the field
	expiresIn time.Duration
	// validFor is how long the gatekeeper accepts a token. It defaults to
	// expiresIn; a smaller value simulates a token that expires (or is
	// revoked) earlier than the client expects.
	validFor time.Duration
	// forge makes the endpoint return tokens the gatekeeper does not know
	forge bool
	// handler replaces the token endpoint entirely
	handler http.HandlerFunc
}

func newMockIDP(t *testing.T, clock *fakeClock) *mockIDP {
	idp := &mockIDP{
		clock:     clock,
		issued:    make(map[string]time.Time),
		expiresIn: 300 * time.Second,
	}
	idp.srv = httptest.NewServer(http.HandlerFunc(idp.serveHTTP))
	t.Cleanup(idp.srv.Close)
	return idp
}

func (idp *mockIDP) tokenURL() string {
	return idp.srv.URL + "/realms/lab/protocol/openid-connect/token"
}

func (idp *mockIDP) serveHTTP(w http.ResponseWriter, r *http.Request) {
	idp.mu.Lock()
	h := idp.handler
	idp.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}

	if r.Method != http.MethodPost || r.ParseForm() != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.requests = append(idp.requests, r.PostForm)

	w.Header().Set("Content-Type", "application/json")
	if r.PostForm.Get("grant_type") != "client_credentials" ||
		r.PostForm.Get("client_id") != testClientID ||
		r.PostForm.Get("client_secret") != testSecret {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized_client","error_description":"Invalid client or Invalid client credentials"}`))
		return
	}

	idp.n++
	tok := fmt.Sprintf("token-%d", idp.n)
	validFor := idp.validFor
	if validFor == 0 {
		validFor = idp.expiresIn
	}
	if !idp.forge {
		idp.issued[tok] = idp.clock.Now().Add(validFor)
	}

	resp := map[string]any{"access_token": tok, "token_type": "Bearer"}
	if idp.expiresIn > 0 {
		resp["expires_in"] = int(idp.expiresIn / time.Second)
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (idp *mockIDP) tokenRequests() int {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	return len(idp.requests)
}

func (idp *mockIDP) revoke(tok string) {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	delete(idp.issued, tok)
}

// valid is what the gatekeeper (oauth2-proxy in production) checks.
func (idp *mockIDP) valid(tok string) bool {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	exp, ok := idp.issued[tok]
	return ok && idp.clock.Now().Before(exp)
}

// mockServer is a gatekeeper in front of an in-memory REST server. It
// accepts only requests with a valid bearer token and records the
// Authorization header of every request it sees.
type mockServer struct {
	idp *mockIDP
	srv *httptest.Server

	mu       sync.Mutex
	files    map[string][]byte
	auth     []string // Authorization header of every request
	accepted int      // requests passed on to the REST server
	// basicOnly turns off the token check and requires this basic auth
	// user:password instead, like a rest-server with a htpasswd file
	basicOnly string
	// reject, if set, writes the response for a rejected token
	reject http.HandlerFunc
}

func newMockServer(t *testing.T, idp *mockIDP) *mockServer {
	s := &mockServer{idp: idp, files: make(map[string][]byte)}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serveHTTP))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *mockServer) url() *url.URL {
	u, err := url.Parse(s.srv.URL + "/" + testUser + "/")
	if err != nil {
		panic(err)
	}
	return u
}

func (s *mockServer) authHeaders() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.auth...)
}

func (s *mockServer) acceptedRequests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accepted
}

func (s *mockServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	authz := r.Header.Get("Authorization")
	s.mu.Lock()
	s.auth = append(s.auth, authz)
	basicOnly := s.basicOnly
	s.mu.Unlock()

	if basicOnly != "" {
		user, pass, ok := r.BasicAuth()
		if !ok || user+":"+pass != basicOnly {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	} else {
		tok, ok := strings.CutPrefix(authz, "Bearer ")
		if !ok || !s.idp.valid(tok) {
			s.mu.Lock()
			reject := s.reject
			s.mu.Unlock()
			if reject != nil {
				reject(w, r)
				return
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}

	s.mu.Lock()
	s.accepted++
	s.mu.Unlock()
	s.serveREST(w, r)
}

// serveREST implements the parts of the REST protocol used in these tests.
func (s *mockServer) serveREST(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case r.Method == http.MethodPost && r.URL.Query().Get("create") == "true":
		w.WriteHeader(http.StatusOK)
	case strings.HasSuffix(path, "/") && r.Method == http.MethodGet:
		type entry struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		}
		list := []entry{}
		for name, data := range s.files {
			if dir, file := filepath.Split(name); dir == path {
				list = append(list, entry{file, int64(len(data))})
			}
		}
		w.Header().Set("Content-Type", ContentTypeV2)
		_ = json.NewEncoder(w).Encode(list)
	case r.Method == http.MethodPost:
		data, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.files[path] = data
	case r.Method == http.MethodHead || r.Method == http.MethodGet:
		data, ok := s.files[path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	case r.Method == http.MethodDelete:
		delete(s.files, path)
	default:
		http.Error(w, "unsupported", http.StatusMethodNotAllowed)
	}
}

func writeSecretFile(t *testing.T, content string) string {
	path := filepath.Join(t.TempDir(), "client-secret")
	rtest.OK(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// setOIDCEnv sets the environment variables a user would set.
func setOIDCEnv(t *testing.T, idp *mockIDP, secretFile string) {
	t.Setenv("RESTIC_REST_USERNAME", "")
	t.Setenv("RESTIC_REST_PASSWORD", "")
	t.Setenv("RESTIC_REST_OIDC_TOKEN_URL", idp.tokenURL())
	t.Setenv("RESTIC_REST_OIDC_CLIENT_ID", testClientID)
	t.Setenv("RESTIC_REST_OIDC_CLIENT_SECRET_FILE", secretFile)
	t.Setenv("RESTIC_REST_OIDC_SCOPE", "")
}

// configFromEnv goes through the same steps as restic itself: parse the
// repository string, then apply the environment.
func configFromEnv(t *testing.T, repo *url.URL) Config {
	cfg, err := ParseConfig("rest:" + repo.String())
	rtest.OK(t, err)
	cfg.ApplyEnvironment("")
	return *cfg
}

type oidcEnv struct {
	clock  *fakeClock
	idp    *mockIDP
	server *mockServer
	be     *Backend
}

// newOIDCEnv opens a REST backend configured from the environment, with the
// clock of its OIDC transport replaced by the fake clock.
func newOIDCEnv(t *testing.T) *oidcEnv {
	clock := newFakeClock()
	idp := newMockIDP(t, clock)
	server := newMockServer(t, idp)
	setOIDCEnv(t, idp, writeSecretFile(t, testSecret+"\n"))

	be, err := Open(context.TODO(), configFromEnv(t, server.url()), http.DefaultTransport, nil)
	rtest.OK(t, err)
	oidcTransportOf(t, be).now = clock.Now

	return &oidcEnv{clock: clock, idp: idp, server: server, be: be}
}

func oidcTransportOf(t *testing.T, be *Backend) *oidcTransport {
	ort, ok := be.client.Transport.(*oidcTransport)
	if !ok {
		t.Fatalf("transport is %T, not *oidcTransport", be.client.Transport)
	}
	return ort
}

func (e *oidcEnv) stat(t *testing.T) error {
	t.Helper()
	_, err := e.be.Stat(context.TODO(), backend.Handle{Type: backend.ConfigFile})
	return err
}

func (e *oidcEnv) save(t *testing.T, data string) error {
	t.Helper()
	return e.be.Save(context.TODO(), backend.Handle{Type: backend.ConfigFile},
		backend.NewByteReader([]byte(data), nil))
}

func countToken(headers []string, tok string) int {
	n := 0
	for _, h := range headers {
		if h == "Bearer "+tok {
			n++
		}
	}
	return n
}

func TestOIDCHappyPath(t *testing.T) {
	e := newOIDCEnv(t)
	ctx := context.TODO()

	be, err := Create(ctx, configFromEnv(t, e.server.url()), http.DefaultTransport, nil)
	rtest.OK(t, err)
	oidcTransportOf(t, be).now = e.clock.Now

	data := []byte("repository config")
	h := backend.Handle{Type: backend.ConfigFile}
	rtest.OK(t, be.Save(ctx, h, backend.NewByteReader(data, nil)))

	fi, err := be.Stat(ctx, h)
	rtest.OK(t, err)
	rtest.Equals(t, int64(len(data)), fi.Size)

	var loaded []byte
	rtest.OK(t, be.Load(ctx, h, 0, 0, func(rd io.Reader) error {
		loaded, err = io.ReadAll(rd)
		return err
	}))
	rtest.Equals(t, data, loaded)

	key := backend.Handle{Type: backend.KeyFile, Name: "0123456789abcdef"}
	rtest.OK(t, be.Save(ctx, key, backend.NewByteReader([]byte("key"), nil)))
	var names []string
	rtest.OK(t, be.List(ctx, backend.KeyFile, func(fi backend.FileInfo) error {
		names = append(names, fi.Name)
		return nil
	}))
	rtest.Equals(t, []string{key.Name}, names)

	// every request carried the same bearer token, so it was fetched once
	headers := e.server.authHeaders()
	rtest.Assert(t, len(headers) >= 6, "expected at least 6 requests, got %d", len(headers))
	for _, h := range headers {
		rtest.Equals(t, "Bearer token-1", h)
	}
	rtest.Equals(t, len(headers), e.server.acceptedRequests())
	rtest.Equals(t, 1, e.idp.tokenRequests())

	form := e.idp.requests[0]
	rtest.Equals(t, "client_credentials", form.Get("grant_type"))
	rtest.Equals(t, testClientID, form.Get("client_id"))
	// the trailing newline of the secret file was removed
	rtest.Equals(t, testSecret, form.Get("client_secret"))
	rtest.Equals(t, "", form.Get("scope"))
}

func TestOIDCScope(t *testing.T) {
	clock := newFakeClock()
	idp := newMockIDP(t, clock)
	server := newMockServer(t, idp)
	setOIDCEnv(t, idp, writeSecretFile(t, testSecret))
	t.Setenv("RESTIC_REST_OIDC_SCOPE", "restic  backup")

	be, err := Open(context.TODO(), configFromEnv(t, server.url()), http.DefaultTransport, nil)
	rtest.OK(t, err)
	_, err = be.Stat(context.TODO(), backend.Handle{Type: backend.ConfigFile})
	rtest.Assert(t, be.IsNotExist(err), "unexpected error %v", err)
	rtest.Equals(t, "restic backup", idp.requests[0].Get("scope"))
}

func TestOIDCRefreshBeforeExpiry(t *testing.T) {
	e := newOIDCEnv(t)
	e.idp.expiresIn = 120 * time.Second
	rtest.OK(t, e.save(t, "config"))

	// well before expiry: the cached token is used
	e.clock.Advance(60 * time.Second)
	rtest.OK(t, e.stat(t))
	rtest.Equals(t, 1, e.idp.tokenRequests())

	// within the refresh margin: a new token is fetched before the old one
	// expires, the old one is never sent again
	e.clock.Advance(35 * time.Second)
	rtest.OK(t, e.stat(t))
	rtest.OK(t, e.stat(t))
	rtest.Equals(t, 2, e.idp.tokenRequests())

	headers := e.server.authHeaders()
	rtest.Equals(t, 2, countToken(headers, "token-1"))
	rtest.Equals(t, 2, countToken(headers, "token-2"))
	rtest.Equals(t, "Bearer token-2", headers[len(headers)-1])
}

func TestOIDCNoExpiresIn(t *testing.T) {
	e := newOIDCEnv(t)
	e.idp.expiresIn = 0
	e.idp.validFor = time.Hour
	rtest.OK(t, e.save(t, "config"))
	rtest.OK(t, e.stat(t))
	rtest.Equals(t, 1, e.idp.tokenRequests())

	// a token without expires_in is not cached forever
	e.clock.Advance(oidcDefaultLifetime)
	rtest.OK(t, e.stat(t))
	rtest.Equals(t, 2, e.idp.tokenRequests())
}

func TestOIDCTokenEndpointDown(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, e *oidcEnv)
		permanent bool
	}{
		{"unreachable", func(_ *testing.T, e *oidcEnv) { e.idp.srv.Close() }, false},
		{"server error", func(_ *testing.T, e *oidcEnv) {
			e.idp.handler = func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}
		}, false},
		{"no access token", func(_ *testing.T, e *oidcEnv) {
			e.idp.handler = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"token_type":"Bearer","expires_in":300}`))
			}
		}, false},
		{"wrong secret", func(t *testing.T, e *oidcEnv) {
			oidcTransportOf(t, e.be).conf.ClientSecret = "wrong"
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newOIDCEnv(t)
			tc.setup(t, e)

			err := e.stat(t)
			rtest.Assert(t, err != nil, "expected an error")
			rtest.Assert(t, strings.Contains(err.Error(), "cannot obtain OIDC access token, no request was sent"),
				"unexpected error message %q", err)
			rtest.Equals(t, tc.permanent, e.be.IsPermanentError(err))
			rtest.Assert(t, !e.be.IsNotExist(err), "token error must not look like a missing file")

			// fail closed: nothing reached the REST server
			rtest.Equals(t, 0, len(e.server.authHeaders()))

			// an upload fails the same way
			rtest.Assert(t, e.save(t, "data") != nil, "expected an error")
			rtest.Equals(t, 0, len(e.server.authHeaders()))
		})
	}
}

func TestOIDCWrongSecretMessage(t *testing.T) {
	clock := newFakeClock()
	idp := newMockIDP(t, clock)
	server := newMockServer(t, idp)
	setOIDCEnv(t, idp, writeSecretFile(t, "not-the-secret"))

	be, err := Open(context.TODO(), configFromEnv(t, server.url()), http.DefaultTransport, nil)
	rtest.OK(t, err)
	_, err = be.Stat(context.TODO(), backend.Handle{Type: backend.ConfigFile})
	rtest.Assert(t, err != nil, "expected an error")
	msg := err.Error()
	rtest.Assert(t, strings.Contains(msg, "returned HTTP status 401 (unauthorized_client)"),
		"error message lacks the reason: %q", msg)
	// free text from the token endpoint is not passed on
	rtest.Assert(t, !strings.Contains(msg, "Invalid client"), "free text in error: %q", msg)
	rtest.Assert(t, !strings.Contains(msg, "not-the-secret"), "secret leaked: %q", msg)
	rtest.Assert(t, be.IsPermanentError(err), "a rejected client must not be retried")
}

func TestOIDCSecretEqualsErrorCode(t *testing.T) {
	// The error code is left out if the secret is that very word.
	clock := newFakeClock()
	idp := newMockIDP(t, clock)
	server := newMockServer(t, idp)
	setOIDCEnv(t, idp, writeSecretFile(t, "unauthorized_client"))

	be, err := Open(context.TODO(), configFromEnv(t, server.url()), http.DefaultTransport, nil)
	rtest.OK(t, err)
	_, err = be.Stat(context.TODO(), backend.Handle{Type: backend.ConfigFile})
	rtest.Assert(t, err != nil, "expected an error")
	msg := err.Error()
	rtest.Assert(t, strings.Contains(msg, "returned HTTP status 401"), "error message lacks the status: %q", msg)
	rtest.Assert(t, !strings.Contains(msg, "unauthorized_client"), "secret leaked: %q", msg)
}

func TestOIDCUnauthorizedRefreshOnce(t *testing.T) {
	e := newOIDCEnv(t)
	rtest.OK(t, e.save(t, "config"))

	// the server stops accepting the cached token (e.g. it was revoked); the
	// client fetches a new one and repeats the request once
	e.idp.revoke("token-1")
	rtest.OK(t, e.stat(t))
	rtest.Equals(t, 2, e.idp.tokenRequests())

	headers := e.server.authHeaders()
	rtest.Equals(t, []string{"Bearer token-1", "Bearer token-1", "Bearer token-2"}, headers)

	// the rejected token is not used again
	rtest.OK(t, e.stat(t))
	rtest.Equals(t, 2, countToken(e.server.authHeaders(), "token-2"))
	rtest.Equals(t, 2, countToken(e.server.authHeaders(), "token-1"))
}

func TestOIDCUnauthorizedTwiceFails(t *testing.T) {
	// The token endpoint issues tokens the gatekeeper does not accept, like a
	// forged token or one signed by a different realm. The client must try
	// exactly one refresh and then fail with the server's 401.
	e := newOIDCEnv(t)
	e.idp.forge = true

	err := e.stat(t)
	rtest.Assert(t, err != nil, "expected an error")
	var rerr *restError
	rtest.Assert(t, errors.As(err, &rerr) && rerr.StatusCode == http.StatusUnauthorized, "unexpected error %v", err)
	rtest.Assert(t, e.be.IsPermanentError(err), "401 must be a permanent error")

	rtest.Equals(t, 2, e.idp.tokenRequests())
	rtest.Equals(t, []string{"Bearer token-1", "Bearer token-2"}, e.server.authHeaders())
	rtest.Equals(t, 0, e.server.acceptedRequests())

	// the next operation does not start with the token rejected last
	_ = e.stat(t)
	rtest.Equals(t, []string{"Bearer token-1", "Bearer token-2", "Bearer token-3", "Bearer token-4"}, e.server.authHeaders())
}

func TestOIDCUnauthorizedUploadReplayed(t *testing.T) {
	// Save makes its body replayable (req.GetBody rewinds the reader), so an
	// upload rejected with 401 is sent once more with a fresh token. The
	// gatekeeper answers before reading the large body, so the transport may
	// still be sending the first copy when the 401 arrives; the stored data
	// must still be exactly what was uploaded.
	e := newOIDCEnv(t)
	rtest.OK(t, e.save(t, "config"))
	e.idp.revoke("token-1")

	data := bytes.Repeat([]byte("0123456789abcdef"), 4<<20/16)
	h := backend.Handle{Type: backend.PackFile, Name: "00112233445566778899aabbccddeeff"}
	rtest.OK(t, e.be.Save(context.TODO(), h, backend.NewByteReader(data, nil)))

	rtest.Equals(t, 2, e.idp.tokenRequests())
	rtest.Equals(t, []string{"Bearer token-1", "Bearer token-1", "Bearer token-2"}, e.server.authHeaders())

	var stored []byte
	rtest.OK(t, e.be.Load(context.TODO(), h, 0, 0, func(rd io.Reader) (err error) {
		stored, err = io.ReadAll(rd)
		return err
	}))
	rtest.Assert(t, bytes.Equal(data, stored), "stored data differs: got %d bytes, want %d", len(stored), len(data))
}

func TestOIDCUnauthorizedNonReplayableBody(t *testing.T) {
	// A request body which cannot be sent again is not retried. The 401 is
	// returned, and the rejected token is dropped.
	e := newOIDCEnv(t)
	rtest.OK(t, e.save(t, "config"))
	e.idp.revoke("token-1")

	ctx := context.TODO()
	u := e.be.Filename(backend.Handle{Type: backend.KeyFile, Name: "abc"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, io.NopCloser(strings.NewReader("key")))
	rtest.OK(t, err)
	rtest.Assert(t, req.GetBody == nil, "body must not be replayable for this test")

	resp, err := e.be.client.Do(req)
	rtest.OK(t, err)
	rtest.OK(t, resp.Body.Close())
	rtest.Equals(t, http.StatusUnauthorized, resp.StatusCode)
	rtest.Equals(t, 1, e.idp.tokenRequests())

	rtest.OK(t, e.stat(t))
	rtest.Equals(t, 2, e.idp.tokenRequests())
	rtest.Equals(t, []string{"Bearer token-1", "Bearer token-1", "Bearer token-2"}, e.server.authHeaders())
}

func TestOIDCExpiredTokenNotReplayed(t *testing.T) {
	// The gatekeeper considers the token expired earlier than the client
	// expects (clock skew). The client must recover with a fresh token and
	// never send the expired one again.
	e := newOIDCEnv(t)
	e.idp.validFor = 10 * time.Second
	rtest.OK(t, e.save(t, "config"))

	e.clock.Advance(20 * time.Second)
	rtest.OK(t, e.stat(t))
	rtest.OK(t, e.stat(t))
	rtest.OK(t, e.stat(t))

	headers := e.server.authHeaders()
	rtest.Equals(t, 2, countToken(headers, "token-1")) // the save, then the one rejected stat
	rtest.Equals(t, 3, countToken(headers, "token-2"))
	rtest.Equals(t, 2, e.idp.tokenRequests())
}

func TestOIDCTokenPastExpiryNeverSent(t *testing.T) {
	// Even if the server would still accept it, the client never sends a
	// token whose expiry (minus the refresh margin) has passed.
	e := newOIDCEnv(t)
	e.idp.expiresIn = 60 * time.Second
	e.idp.validFor = time.Hour
	rtest.OK(t, e.save(t, "config"))

	e.clock.Advance(2 * time.Minute)
	rtest.OK(t, e.stat(t))
	headers := e.server.authHeaders()
	rtest.Equals(t, []string{"Bearer token-1", "Bearer token-2"}, headers)
}

func TestOIDCConcurrentRequestsShareToken(t *testing.T) {
	e := newOIDCEnv(t)
	rtest.OK(t, e.save(t, "config"))
	e.idp.revoke("token-1")

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.be.Stat(context.TODO(), backend.Handle{Type: backend.ConfigFile})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		rtest.OK(t, err)
	}
	// all requests which got a 401 for token-1 share one refreshed token
	rtest.Equals(t, 2, e.idp.tokenRequests())
}

func TestOIDCNoTokenOnRedirectToOtherHost(t *testing.T) {
	e := newOIDCEnv(t)

	var otherAuth []string
	var mu sync.Mutex
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		otherAuth = append(otherAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		http.NotFound(w, r)
	}))
	defer other.Close()

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		otherAuth = append(otherAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirect.Close()

	// the gatekeeper accepts the token, then the server redirects elsewhere
	e.server.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !e.idp.valid(tok) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, redirect.URL+r.URL.Path, http.StatusFound)
	})

	err := e.stat(t)
	rtest.Assert(t, e.be.IsNotExist(err), "unexpected error %v", err)
	mu.Lock()
	defer mu.Unlock()
	// both off-origin hops were reached, neither got the token
	rtest.Equals(t, []string{"", ""}, otherAuth)
}

func TestOIDCSecretNotLeaked(t *testing.T) {
	echo := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		// a broken endpoint which echoes the request in its error message,
		// once as plain text and once in the JSON error description
		if strings.Contains(r.URL.RawQuery, "json") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "invalid_request " + testSecret,
				"error_description": "got " + string(body) + " secret " + testSecret,
			})
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("got " + string(body) + " secret " + testSecret))
	}

	for _, query := range []string{"", "?json"} {
		e := newOIDCEnv(t)
		e.idp.handler = echo
		oidcTransportOf(t, e.be).conf.TokenURL = e.idp.tokenURL() + query

		err := e.stat(t)
		rtest.Assert(t, err != nil, "expected an error")
		msg := fmt.Sprintf("%v %+v", err, err)
		for _, s := range []string{testSecret, url.QueryEscape(testSecret), url.PathEscape(testSecret)} {
			rtest.Assert(t, !strings.Contains(msg, s), "secret %q leaked in error %q", s, msg)
		}
		rtest.Assert(t, strings.Contains(msg, "returned HTTP status 400"), "unexpected error %q", msg)
	}

	// Errors from the oauth2 library and from net/http can quote the
	// response. None of that text is used.
	quoted := strings.ReplaceAll(testSecret, `"`, `\"`)
	for name, h := range map[string]http.HandlerFunc{
		"secret in invalid expires_in": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"access_token":"abc","token_type":"Bearer","expires_in":"%s"}`, testSecret)
		},
		"secret as error code": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"echoed_lowercase_text"}`))
		},
		"secret in malformed response": func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("HTTP/1.1 200 " + testSecret + "\r\nbroken header " + testSecret + "\r\n\r\n"))
			_ = conn.Close()
		},
	} {
		e := newOIDCEnv(t)
		e.idp.handler = h
		err := e.stat(t)
		rtest.Assert(t, err != nil, "%s: expected an error", name)
		msg := fmt.Sprintf("%v %+v", err, err)
		for _, s := range []string{testSecret, quoted, url.QueryEscape(testSecret), url.PathEscape(testSecret), "echoed_lowercase_text"} {
			rtest.Assert(t, !strings.Contains(msg, s), "%s: %q leaked in error %q", name, s, msg)
		}
		rtest.Equals(t, 0, len(e.server.authHeaders()))
	}

	// Errors from before the request is sent are kept, they cannot contain
	// anything the token endpoint sent.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	rtest.OK(t, err)
	closed := "http://" + l.Addr().String()
	rtest.OK(t, l.Close())
	e := newOIDCEnv(t)
	oidcTransportOf(t, e.be).conf.TokenURL = closed + "/token"
	err = e.stat(t)
	rtest.Assert(t, err != nil && strings.Contains(err.Error(), "cannot reach token endpoint: dial tcp"),
		"unexpected error %v", err)

	// printing the transport or the backend (e.g. in a debug log) does not
	// reveal the secret or the token
	e = newOIDCEnv(t)
	rtest.OK(t, e.save(t, "config"))
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, v := range []any{e.be, oidcTransportOf(t, e.be), e.be.client} {
			out := fmt.Sprintf(format, v)
			rtest.Assert(t, !strings.Contains(out, testSecret), "secret leaked with %s: %s", format, out)
			rtest.Assert(t, !strings.Contains(out, "token-1"), "token leaked with %s: %s", format, out)
		}
	}
	// the configuration only holds the path of the secret file
	cfg := configFromEnv(t, e.server.url())
	rtest.Assert(t, !strings.Contains(fmt.Sprintf("%#v", cfg), testSecret), "secret in config")
}

func TestBasicAuthUnchangedWithoutOIDC(t *testing.T) {
	clock := newFakeClock()
	idp := newMockIDP(t, clock)
	server := newMockServer(t, idp)
	server.basicOnly = "alice:pa55"

	t.Setenv("RESTIC_REST_USERNAME", "alice")
	t.Setenv("RESTIC_REST_PASSWORD", "pa55")
	for _, name := range []string{"TOKEN_URL", "CLIENT_ID", "CLIENT_SECRET_FILE", "SCOPE"} {
		t.Setenv("RESTIC_REST_OIDC_"+name, "")
	}

	cfg := configFromEnv(t, server.url())
	rtest.Equals(t, OIDCConfig{}, cfg.OIDC)

	be, err := Open(context.TODO(), cfg, http.DefaultTransport, nil)
	rtest.OK(t, err)
	_, isOIDC := be.client.Transport.(*oidcTransport)
	rtest.Assert(t, !isOIDC, "OIDC transport used without OIDC configuration")

	rtest.OK(t, be.Save(context.TODO(), backend.Handle{Type: backend.ConfigFile}, backend.NewByteReader([]byte("x"), nil)))
	_, err = be.Stat(context.TODO(), backend.Handle{Type: backend.ConfigFile})
	rtest.OK(t, err)

	for _, h := range server.authHeaders() {
		rtest.Assert(t, strings.HasPrefix(h, "Basic "), "unexpected Authorization header %q", h)
	}
	rtest.Equals(t, 2, server.acceptedRequests())
	rtest.Equals(t, 0, idp.tokenRequests())
}

func TestOIDCConfigErrors(t *testing.T) {
	clock := newFakeClock()
	idp := newMockIDP(t, clock)
	server := newMockServer(t, idp)
	secretFile := writeSecretFile(t, testSecret)

	for _, tc := range []struct {
		name    string
		env     map[string]string
		repo    string
		wantErr string
	}{
		{"missing client id", map[string]string{"RESTIC_REST_OIDC_CLIENT_ID": ""}, "",
			"missing RESTIC_REST_OIDC_CLIENT_ID"},
		{"only scope", map[string]string{"RESTIC_REST_OIDC_TOKEN_URL": "", "RESTIC_REST_OIDC_CLIENT_ID": "",
			"RESTIC_REST_OIDC_CLIENT_SECRET_FILE": "", "RESTIC_REST_OIDC_SCOPE": "x"}, "",
			"missing RESTIC_REST_OIDC_TOKEN_URL, RESTIC_REST_OIDC_CLIENT_ID, RESTIC_REST_OIDC_CLIENT_SECRET_FILE"},
		{"plain http to remote host", map[string]string{"RESTIC_REST_OIDC_TOKEN_URL": "http://keycloak.example.com/token"}, "",
			"must use https"},
		{"invalid url", map[string]string{"RESTIC_REST_OIDC_TOKEN_URL": "::"}, "",
			"RESTIC_REST_OIDC_TOKEN_URL is not a valid URL"},
		{"credentials in token url", map[string]string{"RESTIC_REST_OIDC_TOKEN_URL": "https://user:hunter2@keycloak.example.com/t"}, "",
			"must not contain a user name or password"},
		{"missing secret file", map[string]string{"RESTIC_REST_OIDC_CLIENT_SECRET_FILE": filepath.Join(t.TempDir(), "nope")}, "",
			"cannot read RESTIC_REST_OIDC_CLIENT_SECRET_FILE"},
		{"empty secret file", map[string]string{"RESTIC_REST_OIDC_CLIENT_SECRET_FILE": writeSecretFile(t, " \n")}, "",
			"is empty"},
		{"combined with basic auth env", map[string]string{"RESTIC_REST_USERNAME": "alice"}, "",
			"cannot be combined with a username or password"},
		{"combined with basic auth url", nil, "http://alice:pw@localhost/",
			"cannot be combined with a username or password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setOIDCEnv(t, idp, secretFile)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			repo := server.url()
			if tc.repo != "" {
				repo = parseURL(tc.repo)
			}
			_, err := Open(context.TODO(), configFromEnv(t, repo), http.DefaultTransport, nil)
			rtest.Assert(t, err != nil && strings.Contains(err.Error(), tc.wantErr),
				"want error containing %q, got %v", tc.wantErr, err)
			rtest.Assert(t, errors.IsFatal(err), "config errors must be fatal: %v", err)
			rtest.Assert(t, !strings.Contains(err.Error(), "hunter2"), "credentials in error: %v", err)
		})
	}

	// loopback over plain http and https anywhere are accepted
	for _, u := range []string{"http://127.0.0.1:8080/t", "http://[::1]/t", "http://localhost/t", "https://keycloak.example.com/t"} {
		rtest.OK(t, OIDCConfig{TokenURL: u, ClientID: "c", ClientSecretFile: "f"}.validate())
	}
	rtest.Equals(t, 0, idp.tokenRequests())
}

func TestOIDCShortLifetime(t *testing.T) {
	// A token which lives shorter than twice the refresh margin is used for
	// half its lifetime, instead of being fetched for every request.
	e := newOIDCEnv(t)
	e.idp.expiresIn = 20 * time.Second
	rtest.OK(t, e.save(t, "config"))

	e.clock.Advance(5 * time.Second)
	rtest.OK(t, e.stat(t))
	rtest.Equals(t, 1, e.idp.tokenRequests())

	e.clock.Advance(6 * time.Second)
	rtest.OK(t, e.stat(t))
	rtest.Equals(t, 2, e.idp.tokenRequests())
	rtest.Equals(t, []string{"Bearer token-1", "Bearer token-1", "Bearer token-2"}, e.server.authHeaders())
}

func TestOIDCTokenEndpointRedirectNotFollowed(t *testing.T) {
	// A redirect from the token endpoint is not followed, so the client
	// secret in the request body cannot be sent to another server.
	e := newOIDCEnv(t)

	var mu sync.Mutex
	var reached []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reached = append(reached, string(body))
		mu.Unlock()
	}))
	defer other.Close()

	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		e.idp.handler = func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/token", code)
		}
		err := e.stat(t)
		rtest.Assert(t, err != nil && strings.Contains(err.Error(), fmt.Sprintf("returned HTTP status %d", code)),
			"unexpected error %v", err)
		rtest.Assert(t, e.be.IsPermanentError(err) == false, "a redirect is not a rejection of the client")
	}

	mu.Lock()
	defer mu.Unlock()
	rtest.Equals(t, 0, len(reached))
	rtest.Equals(t, 0, len(e.server.authHeaders()))
}

func TestOIDCInvalidAccessToken(t *testing.T) {
	// A token which is not valid bearer token syntax is never sent, so the
	// token endpoint cannot inject header values or send an empty token.
	for _, tok := range []string{" ", "abc def", "abc\r\nX-Injected: 1", "Bearer abc", "ab=c"} {
		e := newOIDCEnv(t)
		e.idp.handler = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": 300})
		}
		err := e.stat(t)
		rtest.Assert(t, err != nil && strings.Contains(err.Error(), "invalid access token"), "token %q: unexpected error %v", tok, err)
		rtest.Equals(t, 0, len(e.server.authHeaders()))
	}
}

func TestOIDCTokenEndpointHangs(t *testing.T) {
	// A token endpoint which accepts the request but never answers must not
	// block requests whose context ends, neither the request waiting for the
	// token endpoint nor the ones waiting for that request.
	e := newOIDCEnv(t)
	release := make(chan struct{})
	defer close(release)
	entered := make(chan struct{}, 10)
	e.idp.handler = func(_ http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}

	stat := func(ctx context.Context) error {
		_, err := e.be.Stat(ctx, backend.Handle{Type: backend.ConfigFile})
		return err
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leader := make(chan error, 1)
	go func() { leader <- stat(leaderCtx) }()
	// wait until the leader is talking to the token endpoint
	<-entered

	var wg sync.WaitGroup
	start := time.Now()
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			err := stat(ctx)
			rtest.Assert(t, errors.Is(err, context.DeadlineExceeded), "unexpected error %v", err)
		}()
	}
	wg.Wait()
	rtest.Assert(t, time.Since(start) < 5*time.Second, "waiting requests blocked for %v", time.Since(start))
	// the waiting requests did not start token requests of their own
	rtest.Equals(t, 0, len(entered))

	cancelLeader()
	select {
	case err := <-leader:
		rtest.Assert(t, errors.Is(err, context.Canceled), "unexpected error %v", err)
		rtest.Assert(t, strings.Contains(err.Error(), "cannot obtain OIDC access token"), "unexpected error %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("request blocked after its context was canceled")
	}
	rtest.Equals(t, 0, len(e.server.authHeaders()))
}

func TestOIDCStalled401Body(t *testing.T) {
	// A 401 whose body never ends, or never arrives, does not block the
	// refresh.
	for _, endless := range []bool{false, true} {
		e := newOIDCEnv(t)
		rtest.OK(t, e.save(t, "config"))
		e.idp.revoke("token-1")

		e.server.mu.Lock()
		e.server.reject = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			w.(http.Flusher).Flush()
			buf := bytes.Repeat([]byte("x"), 1024)
			for r.Context().Err() == nil {
				if !endless {
					<-r.Context().Done()
					return
				}
				if _, err := w.Write(buf); err != nil {
					return
				}
				w.(http.Flusher).Flush()
			}
		}
		e.server.mu.Unlock()

		done := make(chan error, 1)
		go func() {
			// GET, a HEAD response cannot carry a body
			done <- e.be.Load(context.TODO(), backend.Handle{Type: backend.ConfigFile}, 0, 0,
				func(rd io.Reader) error {
					buf, err := io.ReadAll(rd)
					if err == nil && string(buf) != "config" {
						err = fmt.Errorf("unexpected content %q", buf)
					}
					return err
				})
		}()
		select {
		case err := <-done:
			rtest.OK(t, err)
		case <-time.After(10 * time.Second):
			t.Fatalf("endless=%v: request blocked on the body of a 401", endless)
		}
		rtest.Equals(t, 2, e.idp.tokenRequests())
	}
}

// countingBody counts Read and Close calls.
type countingBody struct {
	reads, closes int
}

func (c *countingBody) Read(p []byte) (int, error) {
	c.reads++
	return len(p), nil
}

func (c *countingBody) Close() error {
	c.closes++
	return nil
}

func TestOIDCDiscardDoesNotRead(t *testing.T) {
	// The body of a rejected response may never end; it is closed without
	// reading from it.
	body := &countingBody{}
	discard(&http.Response{StatusCode: http.StatusUnauthorized, Body: body})
	rtest.Equals(t, 0, body.reads)
	rtest.Equals(t, 1, body.closes)
}

// blockingReader blocks in Read until released.
type blockingReader struct {
	started  chan struct{}
	release  chan struct{}
	mu       sync.Mutex
	released bool
}

func (b *blockingReader) Read(_ []byte) (int, error) {
	close(b.started)
	<-b.release
	b.mu.Lock()
	b.released = true
	b.mu.Unlock()
	return 0, io.EOF
}

func (b *blockingReader) isReleased() bool {
	select {
	case <-b.release:
	default:
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	// a reader on which Read was never called is released, too
	select {
	case <-b.started:
		return b.released
	default:
		return true
	}
}

// roundTripFunc turns a function into an http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestOIDCRetryWaitsForActiveBodyRead(t *testing.T) {
	// HTTP/2 may close the request body while a Read on it is still running
	// and return the 401 at the same time. The body must not be rewound for
	// the retry before that Read has returned. This also holds for a copy of
	// the body which the transport got from GetBody itself, e.g. to retry on
	// a new connection.
	for _, mode := range []string{"original", "replayed", "abandoned"} {
		replayed := mode != "original"
		clock := newFakeClock()
		idp := newMockIDP(t, clock)
		setOIDCEnv(t, idp, writeSecretFile(t, testSecret))
		repo := parseURL("http://repo.example.com/" + testUser + "/")

		newBody := func() *blockingReader {
			return &blockingReader{started: make(chan struct{}), release: make(chan struct{})}
		}
		original, copied := newBody(), newBody()
		var mu sync.Mutex
		getBodyCalls := 0
		var rewoundEarly bool

		// readAndClose starts a Read on rc which blocks until br is
		// released, then closes rc while that Read is still running
		readAndClose := func(rc io.ReadCloser, br *blockingReader) {
			go func() { _, _ = rc.Read(make([]byte, 10)) }()
			<-br.started
			go func() { _ = rc.Close() }()
			go func() {
				time.Sleep(100 * time.Millisecond)
				close(br.release)
			}()
		}

		var calls int
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "repo.example.com" {
				return http.DefaultTransport.RoundTrip(req)
			}
			calls++
			if calls == 1 {
				if !replayed {
					readAndClose(req.Body, original)
				} else {
					// the first connection fails before the body is read,
					// the transport sends a new copy of the body instead
					_ = req.Body.Close()
					close(original.release)
					rc, err := req.GetBody()
					if err != nil {
						return nil, err
					}
					if mode == "abandoned" {
						// the transport gave up on the copy without
						// closing it
						close(copied.release)
					} else {
						readAndClose(rc, copied)
					}
				}
				return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody, Request: req}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
		})

		be, err := Open(context.TODO(), configFromEnv(t, repo), rt, nil)
		rtest.OK(t, err)

		req, err := http.NewRequestWithContext(context.TODO(), http.MethodPost, repo.String()+"data/abc", io.NopCloser(original))
		rtest.OK(t, err)
		req.GetBody = func() (io.ReadCloser, error) {
			mu.Lock()
			defer mu.Unlock()
			getBodyCalls++
			if replayed && getBodyCalls == 1 {
				// the copy made by the transport
				return io.NopCloser(copied), nil
			}
			rewoundEarly = !original.isReleased() || (replayed && !copied.isReleased())
			return io.NopCloser(strings.NewReader("data")), nil
		}
		type result struct {
			status int
			err    error
		}
		done := make(chan result, 1)
		go func() {
			resp, err := be.client.Do(req)
			if err != nil {
				done <- result{err: err}
				return
			}
			done <- result{status: resp.StatusCode, err: resp.Body.Close()}
		}()
		var res result
		select {
		case res = <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%v: retry blocked", mode)
		}
		rtest.OK(t, res.err)
		rtest.Equals(t, http.StatusOK, res.status)
		rtest.Equals(t, 2, calls)
		mu.Lock()
		rtest.Assert(t, !rewoundEarly, "%v: body was rewound while a Read was still running", mode)
		mu.Unlock()
	}
}

func TestOriginOf(t *testing.T) {
	for _, tc := range []struct{ a, b string }{
		{"https://repo.example.com/x/", "https://repo.example.com:443/y"},
		{"http://repo.example.com/x/", "http://REPO.example.com:80/y"},
		{"http://[::1]/x/", "http://[::1]:80/y"},
		{"http://[FE80::1%25lanA]:8000/x/", "http://[fe80::1%25lanA]:8000/y"},
		{"http+unix:///tmp/a.sock:/repo/", "http+unix:///tmp/a.sock:/repo/config"},
	} {
		rtest.Equals(t, originOf(parseURL(tc.a)), originOf(parseURL(tc.b)))
	}
	for _, tc := range []struct{ a, b string }{
		{"https://repo.example.com/x/", "http://repo.example.com/x/"},
		{"https://repo.example.com/x/", "https://repo.example.com:8443/x/"},
		{"https://repo.example.com/x/", "https://other.example.com/x/"},
		{"http+unix:///tmp/a.sock:/repo/", "http+unix:///tmp/b.sock:/repo/"},
		{"http://[fe80::1%25lanA]:8000/x/", "http://[fe80::1%25lana]:8000/x/"},
	} {
		rtest.Assert(t, originOf(parseURL(tc.a)) != originOf(parseURL(tc.b)), "%s and %s must differ", tc.a, tc.b)
	}
}

func TestOIDCSameTokenAfterRejection(t *testing.T) {
	// A token endpoint which returns the token the server just rejected
	// again (e.g. a cache in front of it) does not make the transport send
	// the rejected token a second time.
	e := newOIDCEnv(t)
	e.idp.handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "same-token", "token_type": "Bearer", "expires_in": 300})
	}
	err := e.stat(t)
	rtest.Assert(t, err != nil && strings.Contains(err.Error(), "the token the server just rejected"), "unexpected error %v", err)
	rtest.Equals(t, []string{"Bearer same-token"}, e.server.authHeaders())
}

func TestOIDCTokenFetchTimeout(t *testing.T) {
	// A request without a deadline does not wait forever for a token
	// endpoint which never answers.
	e := newOIDCEnv(t)
	release := make(chan struct{})
	defer close(release)
	e.idp.handler = func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}
	oidcTransportOf(t, e.be).fetchTimeout = 100 * time.Millisecond

	done := make(chan error, 1)
	go func() { done <- e.stat(t) }()
	select {
	case err := <-done:
		rtest.Assert(t, err != nil && strings.Contains(err.Error(), "token endpoint did not answer in time"),
			"unexpected error %v", err)
		rtest.Assert(t, !e.be.IsPermanentError(err), "a timeout is not permanent")
		rtest.Assert(t, !errors.Is(err, context.DeadlineExceeded), "the caller's context did not end")
	case <-time.After(10 * time.Second):
		t.Fatal("request blocked on a token endpoint which does not answer")
	}
	rtest.Equals(t, 0, len(e.server.authHeaders()))
}

func TestOIDCCanonicalStatus(t *testing.T) {
	// The reason phrase of the server ends up in error messages. It is
	// replaced, so that a server cannot put the token there.
	clock := newFakeClock()
	idp := newMockIDP(t, clock)
	setOIDCEnv(t, idp, writeSecretFile(t, testSecret))
	srvURL := newHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 403 " + r.Header.Get("Authorization") + "\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
		_ = conn.Close()
	}))
	be, err := Open(context.TODO(), configFromEnv(t, parseURL(srvURL+"/"+testUser+"/")), http.DefaultTransport, nil)
	rtest.OK(t, err)
	_, err = be.Stat(context.TODO(), backend.Handle{Type: backend.ConfigFile})
	rtest.Assert(t, err != nil && strings.Contains(err.Error(), "403 Forbidden"), "unexpected error %v", err)
	rtest.Assert(t, !strings.Contains(err.Error(), "token-1"), "token in error %v", err)
}
