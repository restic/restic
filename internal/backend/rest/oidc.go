package rest

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/restic/restic/internal/errors"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// OIDCConfig holds the settings for authenticating against a REST server with
// an OAuth2 access token obtained via the client credentials grant (RFC 6749,
// section 4.4), for example from Keycloak. The client secret is never stored
// here, only the path of the file that contains it.
type OIDCConfig struct {
	TokenURL         string
	ClientID         string
	ClientSecretFile string
	Scope            string
}

// enabled reports whether any OIDC setting was given.
func (c OIDCConfig) enabled() bool {
	return c.TokenURL != "" || c.ClientID != "" || c.ClientSecretFile != "" || c.Scope != ""
}

// validate checks that the configuration is complete and that the token
// endpoint does not receive the client secret over an unencrypted connection.
func (c OIDCConfig) validate() error {
	var missing []string
	if c.TokenURL == "" {
		missing = append(missing, "RESTIC_REST_OIDC_TOKEN_URL")
	}
	if c.ClientID == "" {
		missing = append(missing, "RESTIC_REST_OIDC_CLIENT_ID")
	}
	if c.ClientSecretFile == "" {
		missing = append(missing, "RESTIC_REST_OIDC_CLIENT_SECRET_FILE")
	}
	if len(missing) > 0 {
		return errors.Fatalf("rest: incomplete OIDC configuration, missing %s", strings.Join(missing, ", "))
	}

	// The URL is not part of these messages, it might contain credentials.
	u, err := url.Parse(c.TokenURL)
	if err != nil || u.Host == "" {
		return errors.Fatal("rest: RESTIC_REST_OIDC_TOKEN_URL is not a valid URL")
	}
	if u.User != nil {
		return errors.Fatal("rest: RESTIC_REST_OIDC_TOKEN_URL must not contain a user name or password")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && isLoopback(u.Hostname()):
	default:
		return errors.Fatal("rest: RESTIC_REST_OIDC_TOKEN_URL must use https (plain http is only allowed for localhost)")
	}
	return nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// readClientSecret reads the client secret from the file at path. Surrounding
// whitespace, such as a trailing newline, is removed. The secret itself never
// appears in an error message.
func readClientSecret(path string) (string, error) {
	buf, err := os.ReadFile(path)
	if err != nil {
		return "", errors.Fatalf("rest: cannot read RESTIC_REST_OIDC_CLIENT_SECRET_FILE: %v", err)
	}
	secret := strings.TrimSpace(string(buf))
	if secret == "" {
		return "", errors.Fatalf("rest: RESTIC_REST_OIDC_CLIENT_SECRET_FILE %q is empty", path)
	}
	return secret, nil
}

const (
	// oidcRefreshMargin is how long before its expiry a cached token is
	// replaced, so that a token does not expire while a request is in flight.
	// For tokens that live less than twice as long, half the lifetime is used.
	oidcRefreshMargin = 30 * time.Second
	// oidcDefaultLifetime is assumed when the token endpoint does not return
	// expires_in, so that such a token is not cached forever.
	oidcDefaultLifetime = 60 * time.Second
	// oidcTokenTimeout bounds a single request to the token endpoint.
	oidcTokenTimeout = time.Minute
)

// bearerTokenRE is the b64token syntax of RFC 6750, section 2.1.
var bearerTokenRE = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

// oauth2ErrorCodes are the error codes of RFC 6749, sections 4.1.2.1 and
// 5.2. Only these are shown to the user: any other text from the token
// endpoint could echo the request, including the client secret.
var oauth2ErrorCodes = map[string]bool{
	"invalid_request":         true,
	"invalid_client":          true,
	"invalid_grant":           true,
	"unauthorized_client":     true,
	"unsupported_grant_type":  true,
	"invalid_scope":           true,
	"server_error":            true,
	"temporarily_unavailable": true,
}

// oidcTokenError is returned when no access token could be obtained. No
// request is sent to the REST server in that case.
type oidcTokenError struct {
	msg string
	// permanent is set when the token endpoint rejected the request (HTTP
	// 4xx), e.g. because of a wrong client id or secret. Retrying will not
	// help then.
	permanent bool
	// cause is set when the request's context ended, so that callers can
	// still detect a cancellation with errors.Is.
	cause error
}

func (e *oidcTokenError) Error() string {
	return "rest: cannot obtain OIDC access token, no request was sent: " + e.msg
}

func (e *oidcTokenError) Unwrap() error {
	return e.cause
}

// cachedToken is an access token together with the time at which it must no
// longer be sent.
type cachedToken struct {
	value     string
	refreshAt time.Time
}

// oidcTransport is an http.RoundTripper which adds an OAuth2 bearer token to
// every request sent to the REST server. Tokens are obtained with the client
// credentials grant, cached until shortly before they expire, and refreshed
// once if the server answers 401 Unauthorized.
type oidcTransport struct {
	rt     http.RoundTripper
	conf   *clientcredentials.Config
	origin string // origin of the repository, see originOf

	now func() time.Time
	// fetchTimeout bounds a single request to the token endpoint
	fetchTimeout time.Duration

	// fetch is held while a token is requested, so that concurrent requests
	// wait for one token instead of requesting their own. It is a channel so
	// that a waiting request can give up when its context is cancelled.
	fetch chan struct{}

	mu  sync.Mutex
	tok *cachedToken
}

func newOIDCTransport(rt http.RoundTripper, cfg OIDCConfig, repo *url.URL) (*oidcTransport, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	secret, err := readClientSecret(cfg.ClientSecretFile)
	if err != nil {
		return nil, err
	}

	conf := &clientcredentials.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: secret,
		TokenURL:     cfg.TokenURL,
		// send client_id and client_secret in the request body
		// ("client_secret_post"), which Keycloak accepts for confidential
		// clients. This avoids the extra round trip of auto detection.
		AuthStyle: oauth2.AuthStyleInParams,
	}
	if cfg.Scope != "" {
		conf.Scopes = strings.Fields(cfg.Scope)
	}

	return &oidcTransport{
		rt:           rt,
		conf:         conf,
		origin:       originOf(repo),
		now:          time.Now,
		fetchTimeout: oidcTokenTimeout,
		fetch:        make(chan struct{}, 1),
	}, nil
}

// originOf returns scheme, host and port of u, with the default port filled
// in. For a unix socket URL (http+unix:///path/to/socket:/repo/) the socket
// path is part of the origin.
func originOf(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	if strings.HasSuffix(scheme, "+unix") {
		socket, _, _ := strings.Cut(u.Path, ":")
		return scheme + "://" + socket
	}

	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	// Host names are case insensitive, the zone of an IPv6 address
	// (fe80::1%eth0) is an interface name and is not.
	host, zone, hasZone := strings.Cut(u.Hostname(), "%")
	host = strings.ToLower(host)
	if hasZone {
		host += "%" + zone
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// String and GoString make sure that printing the transport (e.g. in a debug
// log) never reveals the client secret or the access token.
func (t *oidcTransport) String() string {
	return fmt.Sprintf("oidcTransport{ClientID: %q}", t.conf.ClientID)
}

func (t *oidcTransport) GoString() string { return t.String() }

// cached returns the cached token if it can still be sent and is not the
// rejected one.
func (t *oidcTransport) cached(rejected string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tok != nil && t.tok.value != rejected && t.now().Before(t.tok.refreshAt) {
		return t.tok.value
	}
	return ""
}

// drop removes tok from the cache, if it is still cached.
func (t *oidcTransport) drop(tok string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tok != nil && t.tok.value == tok {
		t.tok = nil
	}
}

// token returns a cached token or fetches a new one. If rejected is not
// empty, it is the access token the server just refused: it is never returned
// again, even if it has not expired yet.
func (t *oidcTransport) token(ctx context.Context, rejected string) (string, error) {
	if tok := t.cached(rejected); tok != "" {
		return tok, nil
	}

	select {
	case t.fetch <- struct{}{}:
		defer func() { <-t.fetch }()
	case <-ctx.Done():
		return "", &oidcTokenError{msg: ctx.Err().Error(), cause: ctx.Err()}
	}

	// another request may have fetched a token in the meantime
	if tok := t.cached(rejected); tok != "" {
		return tok, nil
	}

	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, t.fetchTimeout)
	defer cancel()
	// Use the same transport (and thus TLS settings) for the token endpoint,
	// but never follow a redirect: it could send the client secret elsewhere.
	client := &http.Client{
		Transport: t.rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, client)
	tok, err := t.conf.Token(ctx)
	if err != nil {
		if parent.Err() != nil {
			return "", &oidcTokenError{msg: parent.Err().Error(), cause: parent.Err()}
		}
		return "", tokenError(err, t.conf.ClientSecret)
	}
	if !bearerTokenRE.MatchString(tok.AccessToken) {
		return "", &oidcTokenError{msg: "token endpoint returned an invalid access token"}
	}
	if tok.AccessToken == rejected {
		return "", &oidcTokenError{msg: "token endpoint returned the token the server just rejected"}
	}

	// The oauth2 library computes the expiry from expires_in and the wall
	// clock. Convert it to a lifetime and use the transport's clock instead.
	lifetime := oidcDefaultLifetime
	if !tok.Expiry.IsZero() {
		lifetime = time.Until(tok.Expiry)
	}
	margin := min(oidcRefreshMargin, lifetime/2)

	t.mu.Lock()
	t.tok = &cachedToken{value: tok.AccessToken, refreshAt: t.now().Add(lifetime - margin)}
	t.mu.Unlock()
	return tok.AccessToken, nil
}

// tokenError builds an error message for a failed token request. No text
// that the token endpoint could control is used: the errors of the oauth2
// library and of net/http can quote the response, which a broken or
// malicious endpoint could use to echo the request with the client secret.
// Only the HTTP status, a known OAuth2 error code, and errors from before
// the request was sent (name resolution, connecting) are shown.
func tokenError(err error, secret string) error {
	var rerr *oauth2.RetrieveError
	if errors.As(err, &rerr) && rerr.Response != nil {
		code := rerr.Response.StatusCode
		msg := fmt.Sprintf("token endpoint returned HTTP status %d", code)
		// The code is only shown if it is a known OAuth2 error code. It is
		// left out if the client secret happens to be that same word.
		if oauth2ErrorCodes[rerr.ErrorCode] && rerr.ErrorCode != secret {
			msg += fmt.Sprintf(" (%s)", rerr.ErrorCode)
		}
		return &oidcTokenError{msg: msg, permanent: code >= 400 && code < 500}
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return &oidcTokenError{msg: "cannot reach token endpoint: " + dnsErr.Error()}
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return &oidcTokenError{msg: "cannot reach token endpoint: " + opErr.Error()}
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Timeout() {
		return &oidcTokenError{msg: "token endpoint did not answer in time"}
	}
	return &oidcTokenError{msg: "invalid response from token endpoint"}
}

func withBearer(req *http.Request, tok string) *http.Request {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// discard closes the body of a response which is not passed on, without
// reading it, so that a server which stalls or sends an endless body cannot
// block.
func discard(resp *http.Response) {
	_ = resp.Body.Close()
}

// canonicalStatus replaces the reason phrase of the server, which ends up in
// error messages, by the standard one. A server could otherwise put the
// token there.
func canonicalStatus(resp *http.Response) *http.Response {
	if resp != nil {
		resp.Status = fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	return resp
}

// RoundTrip implements http.RoundTripper.
func (t *oidcTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The token is only ever sent to the repository server, never to another
	// host the server might redirect to.
	if originOf(req.URL) != t.origin {
		return t.rt.RoundTrip(req)
	}

	tok, err := t.token(req.Context(), "")
	if err != nil {
		closeBody(req)
		return nil, err
	}

	first := withBearer(req, tok)
	hasBody := req.Body != nil && req.Body != http.NoBody
	var bodies *bodyTracker
	if hasBody && req.GetBody != nil {
		bodies = &bodyTracker{}
		first.Body = bodies.wrap(req.Body)
		// the transport may get a new copy of the body itself, e.g. to
		// retry on another connection
		first.GetBody = func() (io.ReadCloser, error) {
			rc, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			return bodies.wrap(rc), nil
		}
	}

	resp, err := t.rt.RoundTrip(first)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return canonicalStatus(resp), err
	}

	// The server rejected the token, e.g. because it was revoked or the
	// clocks differ. Do not use it again, fetch a new one and try exactly once
	// more.
	t.drop(tok)

	if hasBody && req.GetBody == nil {
		// the body cannot be sent again
		return canonicalStatus(resp), nil
	}
	discard(resp)

	retry := req.Clone(req.Context())
	if hasBody {
		// The server may have answered before it read the whole body, so the
		// transport may still be sending it. Wait until the transport is done
		// with the body before rewinding it.
		if err := bodies.wait(req.Context()); err != nil {
			return nil, err
		}
		rd, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		retry.Body = rd
	}

	tok2, err := t.token(req.Context(), tok)
	if err != nil {
		closeBody(retry)
		return nil, err
	}

	resp, err = t.rt.RoundTrip(withBearer(retry, tok2))
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		t.drop(tok2)
	}
	return canonicalStatus(resp), err
}

// bodyTracker wraps the body of a request and every copy of it the transport
// gets from GetBody, so that the body is only rewound once the transport does
// not read any of them any more.
type bodyTracker struct {
	mu  sync.Mutex
	all []*closeNotifier
}

func (b *bodyTracker) wrap(rc io.ReadCloser) io.ReadCloser {
	n := newCloseNotifier(rc)
	b.mu.Lock()
	b.all = append(b.all, n)
	b.mu.Unlock()
	return n
}

// wait closes all bodies and returns when no Read on them is running any
// more. The bodies are closed here because the transport does not close every
// copy it obtained from GetBody, for example when it gives up on a connection.
func (b *bodyTracker) wait(ctx context.Context) error {
	b.mu.Lock()
	all := append([]*closeNotifier(nil), b.all...)
	b.mu.Unlock()
	for _, n := range all {
		_ = n.Close()
	}
	for _, n := range all {
		select {
		case <-n.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// closeNotifier wraps a request body. Its channel done is closed once the
// body was closed and no Read is running any more, i.e. when the transport
// will not touch the underlying reader again.
type closeNotifier struct {
	rc   io.ReadCloser
	done chan struct{}

	mu       sync.Mutex
	active   int  // number of running Read calls
	closing  bool // Close was called, no new Read starts
	closed   bool // the underlying Close has returned
	signaled bool
}

func newCloseNotifier(rc io.ReadCloser) *closeNotifier {
	return &closeNotifier{rc: rc, done: make(chan struct{})}
}

// signal closes done when nothing uses the underlying reader any more. c.mu
// must be held.
func (c *closeNotifier) signal() {
	if c.closed && c.active == 0 && !c.signaled {
		c.signaled = true
		close(c.done)
	}
}

func (c *closeNotifier) Read(p []byte) (int, error) {
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	c.active++
	c.mu.Unlock()

	n, err := c.rc.Read(p)

	c.mu.Lock()
	c.active--
	c.signal()
	c.mu.Unlock()
	return n, err
}

func (c *closeNotifier) Close() error {
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return nil
	}
	c.closing = true
	c.mu.Unlock()

	err := c.rc.Close()

	c.mu.Lock()
	c.closed = true
	c.signal()
	c.mu.Unlock()
	return err
}
