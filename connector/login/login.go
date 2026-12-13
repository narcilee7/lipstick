// Package login is the half of OAuth a stored refresh token cannot do for you.
//
// The credential store already refreshes an access token (credential.WithOAuth).
// Refreshing presupposes that someone once authorized this client; this package
// performs that authorization against a hosted MCP server:
//
//	discover  the resource's authorization server   (RFC 9728, RFC 8414)
//	register  a loopback client, dynamically        (RFC 7591)
//	authorize with the authorization-code flow      (RFC 6749)
//	          bound by PKCE                          (RFC 7636)
//	store     the result as a self-refreshing value (credential.OAuthValue)
//
// Why dynamic registration and not a shipped client id: an MCP server that
// accepts OAuth publishes a registration endpoint, and the MCP authorization
// spec expects clients to use it. Shipping one client id per provider would
// mean lipstick pretending to be an application none of those providers
// approved.
//
// Everything external is injectable — HTTP client, clock, browser opener,
// pasted input — because a flow nobody can test without a browser and a human
// is a flow nobody tests (ADR-0041).
package login

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/lipstick-dev/lipstick/credential"
)

// Request is one sign-in.
type Request struct {
	// Type is the preset name, used in messages ("notion: …").
	Type string
	// Endpoint is the MCP server URL that needs the token. It is both the
	// resource whose authorization server is discovered (RFC 9728) and the
	// resource indicator sent to the authorization server when one is
	// advertised (RFC 8707).
	Endpoint string
	// Secret is the credential-store name to write. Defaults to Type.
	Secret string
	// Scopes overrides the preset's scopes.
	Scopes []string
	// ClientID and ClientSecret skip dynamic registration. They exist for
	// servers that do not publish a registration endpoint, and for someone who
	// registered an app by hand.
	ClientID     string
	ClientSecret string
}

// Options are the seams. Zero values are usable: a real HTTP client, a real
// clock, a real browser attempt, and a loopback listener on a free port.
type Options struct {
	HTTP   *http.Client
	Store  credential.Store
	Open   func(url string) error
	Out    io.Writer
	Paste  io.Reader // non-nil: read the redirect URL from here instead of waiting on the loopback
	Now    func() time.Time
	Addr   string        // loopback address; defaults to 127.0.0.1:0
	Wait   time.Duration // how long to wait for the callback; defaults to 5m
	OnURL  func(string)  // observes the authorization URL (alternative to Open)
	NoWait bool          // return the URL without blocking (tests, scripts)
}

// Result is what was stored.
type Result struct {
	Type        string
	Issuer      string
	ClientID    string
	Secret      string
	Scopes      []string
	ExpiresAt   time.Time
	Refreshable bool
}

// Metadata is the subset of RFC 8414 authorization-server metadata this flow
// needs. Unknown fields are ignored: servers add fields freely.
type Metadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	ScopesSupported                   []string `json:"scopes_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
}

// Resource is the protected-resource metadata of an MCP endpoint (RFC 9728).
type Resource struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

// Run performs the flow and writes the credential.
//
// The store is only touched at the end: a failed or aborted sign-in must not
// leave a half-written credential that later looks like a signed-in connector.
func Run(ctx context.Context, req Request, opts Options) (Result, error) {
	opts = withDefaults(opts)
	secret := req.Secret
	if secret == "" {
		secret = req.Type
	}
	res := Result{Type: req.Type, Secret: secret}

	md, resource, err := Discover(ctx, opts.HTTP, req.Endpoint)
	if err != nil {
		return res, fmt.Errorf("%s: %w", req.Type, err)
	}
	res.Issuer = md.Issuer
	if !supportsS256(md.CodeChallengeMethodsSupported) {
		return res, fmt.Errorf("%s: %s offers no PKCE S256 (advertised: %v); refusing a flow without it",
			req.Type, md.Issuer, md.CodeChallengeMethodsSupported)
	}
	if md.TokenEndpoint == "" {
		return res, fmt.Errorf("%s: %s has no token endpoint", req.Type, md.Issuer)
	}

	// Listen before registering: the redirect URI is part of the registration,
	// and a loopback port is only knowable once bound.
	ln, err := net.Listen("tcp", opts.Addr)
	if err != nil {
		return res, fmt.Errorf("%s: cannot listen for the callback: %w", req.Type, err)
	}
	defer ln.Close()
	redirectURI := "http://" + ln.Addr().String() + "/callback"

	clientID, clientSecret, err := client(ctx, opts.HTTP, md, redirectURI, req, opts)
	if err != nil {
		return res, fmt.Errorf("%s: %w", req.Type, err)
	}
	res.ClientID = clientID

	verifier, err := randomString()
	if err != nil {
		return res, err
	}
	state, err := randomString()
	if err != nil {
		return res, err
	}
	// Only an explicit request is sent: an authorization server that advertises
	// scopes still has a default, and asking for every advertised scope is not
	// least privilege, it is all of it.
	scopes := req.Scopes
	res.Scopes = scopes

	authURL, err := authorizeURL(md, resource, redirectURI, clientID, state, verifier, scopes)
	if err != nil {
		return res, fmt.Errorf("%s: %w", req.Type, err)
	}

	// The callback server is serving before the browser opens: a fast browser
	// must not race a listener that is not accepting yet.
	cb := startCallback(ln, state, opts.Paste != nil)
	defer cb.Close()

	if opts.Open != nil {
		if openErr := opts.Open(authURL); openErr != nil {
			fmt.Fprintf(opts.Out, "could not open a browser (%v).\n", openErr)
		}
	}
	if opts.OnURL != nil {
		opts.OnURL(authURL)
	}
	fmt.Fprintf(opts.Out, "sign in as the owner of this account:\n\n  %s\n\n", authURL)
	if opts.NoWait {
		return res, nil
	}

	code, err := cb.wait(ctx, opts)
	if err != nil {
		return res, fmt.Errorf("%s: %w", req.Type, err)
	}

	tok, err := exchange(ctx, opts.HTTP, md.TokenEndpoint, redirectURI, clientID, clientSecret, code, verifier, resource)
	if err != nil {
		return res, fmt.Errorf("%s: %w", req.Type, err)
	}
	res.ExpiresAt = opts.Now().Add(tok.ttl())
	res.Refreshable = tok.RefreshToken != ""

	value := credential.OAuthValue{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		TokenURL:     md.TokenEndpoint,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		ExpiresAt:    res.ExpiresAt,
	}
	if !res.Refreshable {
		// No refresh token: store the access token as a plain value. It works
		// until it expires, and WithOAuth will inject it unchanged — which is
		// the honest behavior, and the caller is told to sign in again.
		if storeErr := opts.Store.Set(ctx, secret, tok.AccessToken); storeErr != nil {
			return res, storeErr
		}
		fmt.Fprintf(opts.Out, "signed in, but the server returned no refresh token: the credential expires at %s and then you sign in again.\n",
			res.ExpiresAt.Format(time.RFC3339))
		return res, nil
	}
	encoded, err := value.Encode()
	if err != nil {
		return res, err
	}
	if err := opts.Store.Set(ctx, secret, encoded); err != nil {
		return res, err
	}
	fmt.Fprintf(opts.Out, "signed in; credential %q refreshes itself (expires %s)\n", secret, res.ExpiresAt.Format(time.RFC3339))
	return res, nil
}

func withDefaults(opts Options) Options {
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 20 * time.Second}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	if opts.Addr == "" {
		opts.Addr = "127.0.0.1:0"
	}
	if opts.Wait == 0 {
		opts.Wait = 5 * time.Minute
	}
	return opts
}

// Discover finds the authorization server for an MCP endpoint.
//
// Two shapes exist in the wild, and both are correct: a server that publishes
// protected-resource metadata (RFC 9728) and points at an authorization server
// elsewhere, and a server that is its own authorization server and publishes
// only RFC 8414 metadata. The fallback chain handles both without a table of
// per-provider special cases.
func Discover(ctx context.Context, c *http.Client, endpoint string) (Metadata, string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return Metadata{}, "", fmt.Errorf("endpoint %q is not a URL", endpoint)
	}
	var tried []string

	as, resource := "", ""
	for _, cand := range wellKnown(u, "oauth-protected-resource") {
		var pr Resource
		tried = append(tried, cand)
		if getErr := getJSON(ctx, c, cand, &pr); getErr != nil {
			continue
		}
		if len(pr.AuthorizationServers) > 0 {
			as = pr.AuthorizationServers[0]
			resource = pr.Resource
			break
		}
	}
	if as == "" {
		// No resource metadata: the endpoint's own origin is the authorization
		// server (the shape Sentry and Atlassian publish).
		as = u.Scheme + "://" + u.Host
	}

	asURL, err := url.Parse(as)
	if err != nil {
		return Metadata{}, "", fmt.Errorf("authorization server %q is not a URL", as)
	}
	for _, cand := range wellKnown(asURL, "oauth-authorization-server") {
		var md Metadata
		tried = append(tried, cand)
		if err := getJSON(ctx, c, cand, &md); err != nil {
			continue
		}
		if md.AuthorizationEndpoint != "" && md.TokenEndpoint != "" {
			return md, resource, nil
		}
	}
	return Metadata{}, "", fmt.Errorf("no authorization-server metadata found (tried %s)", strings.Join(tried, ", "))
}

// wellKnown builds the metadata URLs for a base, path-aware first (RFC 8414
// §3.1 / RFC 9728 §3): an issuer with a path serves its metadata under that
// path, and a host-root document is the fallback.
func wellKnown(u *url.URL, name string) []string {
	origin := u.Scheme + "://" + u.Host
	path := strings.TrimSuffix(u.Path, "/")
	if path == "" || path == "/" {
		return []string{origin + "/.well-known/" + name}
	}
	return []string{
		origin + "/.well-known/" + name + path,
		origin + "/.well-known/" + name,
	}
}

func getJSON(ctx context.Context, c *http.Client, rawurl string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", rawurl, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func supportsS256(methods []string) bool {
	for _, m := range methods {
		if strings.EqualFold(m, "S256") {
			return true
		}
	}
	return false
}

// client decides who the client is: an explicit id, or a dynamic registration.
func client(ctx context.Context, c *http.Client, md Metadata, redirectURI string, req Request, opts Options) (string, string, error) {
	if req.ClientID != "" {
		return req.ClientID, req.ClientSecret, nil
	}
	if md.RegistrationEndpoint == "" {
		return "", "", fmt.Errorf("%s publishes no registration endpoint; pass --client-id (and --client-secret) from an app registered by hand", md.Issuer)
	}
	body := map[string]any{
		"client_name":                "lipstick",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": authMethod(md),
	}
	if len(req.Scopes) > 0 {
		body["scope"] = strings.Join(req.Scopes, " ")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return "", "", err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, md.RegistrationEndpoint, strings.NewReader(string(data)))
	if err != nil {
		return "", "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	resp, err := c.Do(httpReq)
	if err != nil {
		return "", "", fmt.Errorf("register: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode/100 != 2 {
		return "", "", fmt.Errorf("register: %s: %s", resp.Status, truncate(string(raw), 300))
	}
	var reg struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(raw, &reg); err != nil {
		return "", "", fmt.Errorf("register: %w", err)
	}
	if reg.ClientID == "" {
		return "", "", errors.New("register: no client_id in the registration response")
	}
	return reg.ClientID, reg.ClientSecret, nil
}

// authMethod picks the weakest method the server accepts: a loopback client is
// a public client, and a secret on this machine protects nothing.
func authMethod(md Metadata) string {
	for _, m := range md.TokenEndpointAuthMethodsSupported {
		if m == "none" {
			return "none"
		}
	}
	return "client_secret_post"
}

func authorizeURL(md Metadata, resource, redirectURI, clientID, state, verifier string, scopes []string) (string, error) {
	u, err := url.Parse(md.AuthorizationEndpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", challenge(verifier))
	q.Set("code_challenge_method", "S256")
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	if resource != "" {
		// RFC 8707: the token is for this resource, not for the provider in
		// general. Servers that ignore the parameter still work.
		q.Set("resource", resource)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// callback is the loopback endpoint the authorization server redirects to.
//
// It is a type rather than a function so that it is serve-ready before the
// browser opens, and closed exactly once afterwards.
type callback struct {
	ln      net.Listener
	srv     *http.Server
	state   string
	results chan callbackResult
	done    chan struct{}
}

type callbackResult struct {
	code string
	err  error
}

func startCallback(ln net.Listener, state string, noServer bool) *callback {
	c := &callback{ln: ln, state: state, results: make(chan callbackResult, 1), done: make(chan struct{})}
	if noServer {
		// Pasted redirect: nobody will call back on this socket.
		return c
	}
	c.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/callback" {
				http.NotFound(w, r)
				return
			}
			q := r.URL.Query()
			if e := q.Get("error"); e != "" {
				desc := q.Get("error_description")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, callbackPage("Authorization failed", e+": "+desc))
				c.send(callbackResult{err: fmt.Errorf("authorization failed: %s %s", e, desc)})
				return
			}
			if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, callbackPage("Wrong state", "This redirect does not belong to the sign-in that started here."))
				c.send(callbackResult{err: errors.New("callback state mismatch; the redirect belongs to another sign-in")})
				return
			}
			fmt.Fprint(w, callbackPage("Signed in", "You can close this window and return to the terminal."))
			c.send(callbackResult{code: q.Get("code")})
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = c.srv.Serve(ln) }()
	return c
}

func (c *callback) send(r callbackResult) {
	select {
	case c.results <- r:
	case <-c.done:
	}
}

// wait returns the authorization code, from the pasted redirect or the callback.
func (c *callback) wait(ctx context.Context, opts Options) (string, error) {
	if opts.Paste != nil {
		raw, err := io.ReadAll(io.LimitReader(opts.Paste, 1<<16))
		if err != nil {
			return "", err
		}
		return codeFromPaste(strings.TrimSpace(string(raw)), c.state)
	}

	waitCtx, cancel := context.WithTimeout(ctx, opts.Wait)
	defer cancel()
	select {
	case <-waitCtx.Done():
		return "", fmt.Errorf("timed out after %s waiting for the sign-in to finish", opts.Wait)
	case r := <-c.results:
		if r.err != nil {
			return "", r.err
		}
		if r.code == "" {
			return "", errors.New("callback carried no authorization code")
		}
		return r.code, nil
	}
}

// Close stops the loopback server. It is safe to call more than once.
func (c *callback) Close() {
	if c.srv != nil {
		_ = c.srv.Close()
	}
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	_ = c.ln.Close()
}

// codeFromPaste accepts either the whole redirect URL or a bare code, because
// both are what a person can copy from a browser on another machine.
func codeFromPaste(raw, state string) (string, error) {
	if raw == "" {
		return "", errors.New("no pasted redirect URL")
	}
	u, err := url.Parse(raw)
	if err == nil && u.RawQuery != "" {
		q := u.Query()
		if e := q.Get("error"); e != "" {
			return "", fmt.Errorf("authorization failed: %s %s", e, q.Get("error_description"))
		}
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			return "", errors.New("pasted redirect has a different state; it belongs to another sign-in")
		}
		return q.Get("code"), nil
	}
	return raw, nil // a bare code
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func (t tokenResponse) ttl() time.Duration {
	if t.ExpiresIn <= 0 {
		return time.Hour
	}
	return time.Duration(t.ExpiresIn) * time.Second
}

func exchange(ctx context.Context, c *http.Client, tokenURL, redirectURI, clientID, clientSecret, code, verifier, resource string) (tokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", clientID)
	form.Set("code_verifier", verifier)
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	if resource != "" {
		form.Set("resource", resource)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("token: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return tokenResponse{}, err
	}
	var tok tokenResponse
	if err := json.Unmarshal(raw, &tok); err != nil {
		return tokenResponse{}, fmt.Errorf("token: %s: %s", resp.Status, truncate(string(raw), 300))
	}
	if tok.Error != "" {
		return tokenResponse{}, fmt.Errorf("token: %s %s", tok.Error, tok.ErrorDesc)
	}
	if tok.AccessToken == "" {
		return tokenResponse{}, fmt.Errorf("token: %s: no access_token", resp.Status)
	}
	return tok, nil
}

// OpenBrowser opens a URL with the platform launcher. It is best-effort: the
// URL is always printed, so a headless machine loses nothing.
func OpenBrowser(rawurl string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawurl)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawurl)
	default:
		cmd = exec.Command("xdg-open", rawurl)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func randomString() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func callbackPage(title, body string) string {
	return "<!doctype html><meta charset=utf-8><title>" + title + "</title>" +
		"<h1>" + title + "</h1><p>" + body + "</p>"
}
