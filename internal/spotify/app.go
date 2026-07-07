package spotify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Scopes are the OAuth scopes the app asks for: reading the user's playlists
// (to locate Discover Weekly) plus reading and controlling playback on the
// user's devices. The app no longer creates or modifies playlists, so no
// playlist-modify scopes are requested.
var Scopes = []string{
	"playlist-read-private",
	"user-read-playback-state",
	"user-modify-playback-state",
	"user-library-read",
	"user-library-modify",
}

// App holds the application credentials. It runs the authorization-code OAuth
// flow and hands out per-user API clients, cached by refresh token so access
// tokens are reused across requests.
type App struct {
	clientID     string
	clientSecret string
	http         *http.Client
	logger       *slog.Logger

	// OnTokenRotated, when set (before the app starts serving), is called
	// whenever Spotify rotates a user's refresh token so the replacement can be
	// persisted. The client cache is re-keyed automatically.
	OnTokenRotated func(oldToken, newToken string)

	mu      sync.Mutex
	clients map[string]*Client
}

// NewApp builds an App. logger may be nil.
func NewApp(clientID, clientSecret string, logger *slog.Logger) *App {
	if logger == nil {
		logger = slog.Default()
	}
	return &App{
		clientID:     clientID,
		clientSecret: clientSecret,
		http:         &http.Client{Timeout: 30 * time.Second},
		logger:       logger,
		clients:      make(map[string]*Client),
	}
}

// AuthorizeURL is where the browser is sent to approve the app.
func (a *App) AuthorizeURL(redirectURI, state string) string {
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", a.clientID)
	q.Set("scope", strings.Join(Scopes, " "))
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	return accountsBase + "/authorize?" + q.Encode()
}

// ExchangeCode swaps an authorization code for a refresh token and returns a
// ready-to-use client for that user.
func (a *App) ExchangeCode(ctx context.Context, code, redirectURI string) (refreshToken string, client *Client, err error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		accountsBase+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", nil, err
	}
	req.SetBasicAuth(a.clientID, a.clientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := a.http.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("code exchange: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("code exchange failed: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", nil, fmt.Errorf("decode token response: %w", err)
	}
	if tr.RefreshToken == "" {
		return "", nil, fmt.Errorf("code exchange returned no refresh token")
	}

	c := a.Client(tr.RefreshToken)
	c.seedToken(tr.AccessToken, tr.ExpiresIn)
	return tr.RefreshToken, c, nil
}

// Client returns a cached API client for the given refresh token.
func (a *App) Client(refreshToken string) *Client {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.clients[refreshToken]; ok {
		return c
	}
	c := New(a.clientID, a.clientSecret, refreshToken, a.logger)
	c.onRotate = func(oldToken, newToken string) {
		// Keep the old key too: the database may still hand out the old token
		// until the rotation is persisted.
		a.mu.Lock()
		a.clients[newToken] = c
		a.mu.Unlock()
		if a.OnTokenRotated != nil {
			a.OnTokenRotated(oldToken, newToken)
		}
	}
	a.clients[refreshToken] = c
	return c
}
