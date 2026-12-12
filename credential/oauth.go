package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// oauthDocument is a credential value that refreshes itself. A plain string
// is not this shape and is injected unchanged.
type oauthDocument struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenURL     string `json:"token_url"`
	// ClientID and ClientSecret identify the client to the token endpoint.
	// A public client (PKCE, no secret) still has to send its id when it
	// refreshes; a confidential client sends both. They are stored next to the
	// tokens because a refresh without them is a 400, not a refresh.
	ClientID     string    `json:"client_id,omitempty"`
	ClientSecret string    `json:"client_secret,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (d oauthDocument) valid() bool {
	return d.AccessToken != "" && d.RefreshToken != "" && d.TokenURL != ""
}

// OAuthValue is the exported shape of a self-refreshing credential, written by
// the login flow (`lipstick connectors login`) and read back by WithOAuth.
//
// It exists so the token-endpoint details stay in this package: a caller
// decides where the tokens came from, not how they are stored or refreshed.
type OAuthValue struct {
	AccessToken  string
	RefreshToken string
	TokenURL     string
	ClientID     string
	ClientSecret string
	ExpiresAt    time.Time
}

// Encode renders the value as the JSON document WithOAuth recognizes.
func (v OAuthValue) Encode() (string, error) {
	if v.AccessToken == "" {
		return "", errors.New("credential: oauth value has no access token")
	}
	data, err := json.Marshal(oauthDocument{
		AccessToken:  v.AccessToken,
		RefreshToken: v.RefreshToken,
		TokenURL:     v.TokenURL,
		ClientID:     v.ClientID,
		ClientSecret: v.ClientSecret,
		ExpiresAt:    v.ExpiresAt,
	})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// ParseOAuth reads a stored value back as a self-refreshing credential.
//
// It is the read half of OAuthValue: a status command needs the expiry to say
// "renews in 40 minutes", and a plain token has none.
func ParseOAuth(raw string) (OAuthValue, bool) {
	var doc oauthDocument
	if json.Unmarshal([]byte(raw), &doc) != nil || !doc.valid() {
		return OAuthValue{}, false
	}
	return OAuthValue{
		AccessToken:  doc.AccessToken,
		RefreshToken: doc.RefreshToken,
		TokenURL:     doc.TokenURL,
		ClientID:     doc.ClientID,
		ClientSecret: doc.ClientSecret,
		ExpiresAt:    doc.ExpiresAt,
	}, true
}

// IsOAuth reports whether a stored value refreshes itself. A plain token — the
// `lipstick secrets set` path — is not this shape and says so.
func IsOAuth(raw string) bool {
	_, ok := ParseOAuth(raw)
	return ok
}

// WithOAuth wraps a store so an OAuth document is refreshed before it is
// injected. Get returns the access token, never the document. A value that
// is not an OAuth document is returned as stored.
func WithOAuth(inner Store, client *http.Client) Store {
	return WithOAuthClock(inner, client, time.Now)
}

// WithOAuthClock is WithOAuth with an injectable clock, for tests.
func WithOAuthClock(inner Store, client *http.Client, now func() time.Time) Store {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	if now == nil {
		now = time.Now
	}
	return &oauthStore{inner: inner, client: client, now: now}
}

type oauthStore struct {
	inner  Store
	client *http.Client
	now    func() time.Time
	mu     sync.Mutex
}

func (s *oauthStore) Get(ctx context.Context, name string) (string, error) {
	raw, err := s.inner.Get(ctx, name)
	if err != nil {
		return "", err
	}
	var doc oauthDocument
	if json.Unmarshal([]byte(raw), &doc) != nil || !doc.valid() {
		return raw, nil
	}
	if doc.ExpiresAt.After(s.now().Add(time.Minute)) {
		return doc.AccessToken, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err = s.inner.Get(ctx, name)
	if err != nil {
		return "", err
	}
	if json.Unmarshal([]byte(raw), &doc) != nil || !doc.valid() {
		return raw, nil
	}
	if doc.ExpiresAt.After(s.now().Add(time.Minute)) {
		return doc.AccessToken, nil
	}
	next, err := s.refresh(ctx, doc)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return "", err
	}
	if err := s.inner.Set(ctx, name, string(encoded)); err != nil {
		return "", err
	}
	return next.AccessToken, nil
}

func (s *oauthStore) Set(ctx context.Context, name, value string) error {
	return s.inner.Set(ctx, name, value)
}
func (s *oauthStore) Delete(ctx context.Context, name string) error {
	return s.inner.Delete(ctx, name)
}
func (s *oauthStore) Names(ctx context.Context) ([]string, error) {
	return s.inner.Names(ctx)
}

func (s *oauthStore) refresh(ctx context.Context, doc oauthDocument) (oauthDocument, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", doc.RefreshToken)
	if doc.ClientID != "" {
		form.Set("client_id", doc.ClientID)
	}
	if doc.ClientSecret != "" {
		form.Set("client_secret", doc.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, doc.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthDocument{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.client.Do(req)
	if err != nil {
		return oauthDocument{}, fmt.Errorf("credential: refresh: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return oauthDocument{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return oauthDocument{}, fmt.Errorf("credential: refresh: %s", resp.Status)
	}
	var got struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		return oauthDocument{}, fmt.Errorf("credential: refresh: %w", err)
	}
	if got.AccessToken == "" {
		return oauthDocument{}, fmt.Errorf("credential: refresh: no access_token")
	}
	if got.RefreshToken != "" {
		doc.RefreshToken = got.RefreshToken
	}
	doc.AccessToken = got.AccessToken
	ttl := time.Duration(got.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	doc.ExpiresAt = s.now().Add(ttl)
	return doc, nil
}
