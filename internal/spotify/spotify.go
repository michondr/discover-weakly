// Package spotify is a tiny, dependency-free client for the subset of the
// Spotify Web API this app needs: refreshing tokens, listing the current
// user's playlists, reading playlist tracks, and creating/populating playlists.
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

const (
	accountsBase = "https://accounts.spotify.com"
	apiBase      = "https://api.spotify.com"
)

// Client talks to the Spotify Web API using the refresh-token grant.
type Client struct {
	clientID     string
	clientSecret string
	refreshToken string

	http   *http.Client
	logger *slog.Logger

	mu       sync.Mutex
	token    string
	tokenExp time.Time
}

// New builds a client. logger may be nil.
func New(clientID, clientSecret, refreshToken string, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		clientID:     clientID,
		clientSecret: clientSecret,
		refreshToken: refreshToken,
		http:         &http.Client{Timeout: 30 * time.Second},
		logger:       logger,
	}
}

// --- types ---

// User is the minimal shape of the current-user object.
type User struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

// Playlist is the minimal shape of a playlist object.
type Playlist struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Owner        struct {
		ID string `json:"id"`
	} `json:"owner"`
	ExternalURLs struct {
		Spotify string `json:"spotify"`
	} `json:"external_urls"`
}

// URL returns the public Spotify URL for the playlist.
func (p *Playlist) URL() string { return p.ExternalURLs.Spotify }

// --- auth ---

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
}

// accessToken returns a valid access token, refreshing it when needed. A 60s
// safety margin avoids using a token that expires mid-request.
func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.token != "" && time.Now().Before(c.tokenExp.Add(-60*time.Second)) {
		return c.token, nil
	}

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", c.refreshToken)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		accountsBase+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(c.clientID, c.clientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token request failed: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", fmt.Errorf("decode token: %w", err)
	}
	c.token = tr.AccessToken
	c.tokenExp = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	c.logger.Debug("refreshed spotify access token", "expires_in_s", tr.ExpiresIn)
	return c.token, nil
}

// doJSON performs an authenticated request and decodes a JSON response into out
// (which may be nil). It refreshes the token and retries once on 401.
func (c *Client) doJSON(ctx context.Context, method, path string, body io.Reader, out any) error {
	return c.doJSONWithRetry(ctx, method, path, body, out, true)
}

func (c *Client) doJSONWithRetry(ctx context.Context, method, path string, body io.Reader, out any, retry bool) error {
	tok, err := c.accessToken(ctx)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, method, apiBase+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	if resp.StatusCode == http.StatusUnauthorized && retry {
		// Force a refresh and try again once.
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
		c.logger.Warn("got 401 from spotify, retrying after token refresh", "path", path)
		return c.doJSONWithRetry(ctx, method, path, body, out, false)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s failed: %s: %s", method, path, resp.Status, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s response: %w", path, err)
		}
	}
	return nil
}

// Me returns the current user.
func (c *Client) Me(ctx context.Context) (User, error) {
	var u User
	err := c.doJSON(ctx, http.MethodGet, "/v1/me", nil, &u)
	return u, err
}

// Ping checks API reachability cheaply. Used by the health endpoint.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Me(ctx)
	return err
}

// CurrentUserPlaylists returns all playlists owned or followed by the user,
// following pagination. Discover Weekly (owned by "spotify") shows up here too.
func (c *Client) CurrentUserPlaylists(ctx context.Context) ([]Playlist, error) {
	var all []Playlist
	path := "/v1/me/playlists?limit=50"
	for path != "" {
		var page struct {
			Items []Playlist `json:"items"`
			Next  string     `json:"next"`
		}
		if err := c.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		path = relativePath(page.Next)
	}
	return all, nil
}

// PlaylistTracks returns the track URIs of a playlist, skipping local files and
// any null tracks, following pagination.
func (c *Client) PlaylistTracks(ctx context.Context, playlistID string) ([]string, error) {
	var uris []string
	path := fmt.Sprintf("/v1/playlists/%s/tracks?limit=100&fields=items(is_local,track(uri,type)),next", playlistID)
	for path != "" {
		var page struct {
			Items []struct {
				IsLocal bool `json:"is_local"`
				Track   *struct {
					URI  string `json:"uri"`
					Type string `json:"type"`
				} `json:"track"`
			} `json:"items"`
			Next string `json:"next"`
		}
		if err := c.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			if it.IsLocal || it.Track == nil || it.Track.URI == "" || it.Track.Type != "track" {
				continue
			}
			uris = append(uris, it.Track.URI)
		}
		path = relativePath(page.Next)
	}
	return uris, nil
}

// CreatePlaylist creates a private playlist for the user and returns it.
func (c *Client) CreatePlaylist(ctx context.Context, userID, name, description string) (Playlist, error) {
	payload, _ := json.Marshal(map[string]any{
		"name":        name,
		"description": description,
		"public":      false,
	})
	var pl Playlist
	err := c.doJSON(ctx, http.MethodPost,
		fmt.Sprintf("/v1/users/%s/playlists", userID), strings.NewReader(string(payload)), &pl)
	return pl, err
}

// AddTracks adds the given track URIs to a playlist, in chunks of 100 (the API
// limit per request).
func (c *Client) AddTracks(ctx context.Context, playlistID string, uris []string) error {
	const chunk = 100
	for i := 0; i < len(uris); i += chunk {
		end := i + chunk
		if end > len(uris) {
			end = len(uris)
		}
		payload, _ := json.Marshal(map[string]any{"uris": uris[i:end]})
		if err := c.doJSON(ctx, http.MethodPost,
			fmt.Sprintf("/v1/playlists/%s/tracks", playlistID),
			strings.NewReader(string(payload)), nil); err != nil {
			return err
		}
	}
	return nil
}

// relativePath converts an absolute "next" URL from the API into the path+query
// form doJSON expects, or "" when there is no next page.
func relativePath(next string) string {
	if next == "" {
		return ""
	}
	u, err := url.Parse(next)
	if err != nil {
		return ""
	}
	if u.RawQuery == "" {
		return u.Path
	}
	return u.Path + "?" + u.RawQuery
}
