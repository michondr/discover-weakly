// Package spotify is a tiny, dependency-free client for the subset of the
// Spotify Web API this app needs: the authorization-code OAuth flow, refreshing
// tokens, reading playlists and their tracks, and controlling playback on the
// user's devices (Spotify Connect).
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

// Client talks to the Spotify Web API using the refresh-token grant, acting as
// one Spotify user.
type Client struct {
	clientID     string
	clientSecret string

	http   *http.Client
	logger *slog.Logger

	mu           sync.Mutex
	refreshToken string
	token        string
	tokenExp     time.Time

	// onRotate, when set, is called (in a goroutine) after Spotify rotates the
	// refresh token, so the new one can be persisted.
	onRotate func(oldToken, newToken string)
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

// APIError is a non-2xx response from the Spotify Web API. Message and Reason
// are extracted from Spotify's error envelope
// ({"error":{"status","message","reason"}}) when the body parses; Body keeps
// the raw response for diagnostics. The Error string is unchanged from the
// previous fmt.Errorf form so logs and callers that string-match keep working.
type APIError struct {
	Method     string
	Path       string
	Status     string
	StatusCode int
	Message    string // Spotify's human-readable message, when available
	Reason     string // Spotify's machine reason code, when available
	Body       string // raw response body, trimmed
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s %s failed: %s: %s", e.Method, e.Path, e.Status, e.Body)
}

// User is the minimal shape of the current-user object.
type User struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

// Playlist is the minimal shape of a playlist object.
type Playlist struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Owner struct {
		ID string `json:"id"`
	} `json:"owner"`
}

// Track is the subset of track metadata the app stores and displays.
type Track struct {
	URI        string `json:"uri"`
	Name       string `json:"name"`
	Artists    string `json:"artists"`
	Album      string `json:"album"`
	CoverURL   string `json:"cover_url"`
	DurationMs int    `json:"duration_ms"`
}

// --- auth ---

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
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
	if tr.RefreshToken != "" && tr.RefreshToken != c.refreshToken {
		// Spotify occasionally rotates refresh tokens; keep using the new one
		// and let the app persist it (the old one may stop working).
		old := c.refreshToken
		c.refreshToken = tr.RefreshToken
		if c.onRotate != nil {
			go c.onRotate(old, tr.RefreshToken)
		}
	}
	c.logger.Debug("refreshed spotify access token", "expires_in_s", tr.ExpiresIn)
	return c.token, nil
}

// seedToken primes the client with an access token already obtained elsewhere
// (e.g. from the authorization-code exchange), saving one refresh round-trip.
func (c *Client) seedToken(token string, expiresIn int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = token
	c.tokenExp = time.Now().Add(time.Duration(expiresIn) * time.Second)
}

// doJSON performs an authenticated request and decodes a JSON response into out
// (which may be nil). It refreshes the token and retries once on 401. The body
// is passed as bytes so the retry can resend it.
func (c *Client) doJSON(ctx context.Context, method, path string, body []byte, out any) error {
	return c.doJSONWithRetry(ctx, method, path, body, out, true)
}

func (c *Client) doJSONWithRetry(ctx context.Context, method, path string, body []byte, out any, retry bool) error {
	tok, err := c.accessToken(ctx)
	if err != nil {
		return err
	}

	var rdr io.Reader
	if body != nil {
		rdr = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, apiBase+path, rdr)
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
		body := strings.TrimSpace(string(raw))
		ae := &APIError{
			Method:     method,
			Path:       path,
			Status:     resp.Status,
			StatusCode: resp.StatusCode,
			Body:       body,
		}
		// Spotify wraps errors as {"error":{"status","message","reason"}};
		// pull the readable fields out so callers can show them directly.
		var env struct {
			Error struct {
				Status  int    `json:"status"`
				Message string `json:"message"`
				Reason  string `json:"reason"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &env) == nil {
			ae.Message = env.Error.Message
			ae.Reason = env.Error.Reason
		}
		return ae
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

// Ping checks API reachability cheaply.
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

// PlaylistTracks returns the tracks of a playlist with display metadata,
// skipping local files and any null tracks, following pagination.
func (c *Client) PlaylistTracks(ctx context.Context, playlistID string) ([]Track, error) {
	var tracks []Track
	path := fmt.Sprintf("/v1/playlists/%s/tracks?limit=100&fields=items(is_local,track(uri,type,name,duration_ms,artists(name),album(name,images(url,width)))),next", playlistID)
	for path != "" {
		var page struct {
			Items []struct {
				IsLocal bool `json:"is_local"`
				Track   *struct {
					URI        string `json:"uri"`
					Type       string `json:"type"`
					Name       string `json:"name"`
					DurationMs int    `json:"duration_ms"`
					Artists    []struct {
						Name string `json:"name"`
					} `json:"artists"`
					Album struct {
						Name   string `json:"name"`
						Images []struct {
							URL   string `json:"url"`
							Width int    `json:"width"`
						} `json:"images"`
					} `json:"album"`
				} `json:"track"`
			} `json:"items"`
			Next string `json:"next"`
		}
		if err := c.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			t := it.Track
			if it.IsLocal || t == nil || t.URI == "" || t.Type != "track" {
				continue
			}
			names := make([]string, 0, len(t.Artists))
			for _, a := range t.Artists {
				names = append(names, a.Name)
			}
			cover := ""
			// Album images come largest-first; pick the one closest to 300px,
			// which is plenty for a list cover on a high-DPI phone.
			best := -1
			for i, img := range t.Album.Images {
				if best == -1 || abs(img.Width-300) < abs(t.Album.Images[best].Width-300) {
					best = i
				}
			}
			if best >= 0 {
				cover = t.Album.Images[best].URL
			}
			tracks = append(tracks, Track{
				URI:        t.URI,
				Name:       t.Name,
				Artists:    strings.Join(names, ", "),
				Album:      t.Album.Name,
				CoverURL:   cover,
				DurationMs: t.DurationMs,
			})
		}
		path = relativePath(page.Next)
	}
	return tracks, nil
}

// Tracks fetches full metadata for the given track IDs via the official
// /v1/tracks endpoint (up to 50 per request), in the same order as ids. It's
// used to enrich IDs scraped from a public playlist page when the playlist's
// own tracks endpoint is inaccessible (e.g. Discover Weekly for some accounts).
// Missing/unplayable tracks come back as null and are skipped.
func (c *Client) Tracks(ctx context.Context, ids []string) ([]Track, error) {
	var out []Track
	for i := 0; i < len(ids); i += 50 {
		end := i + 50
		if end > len(ids) {
			end = len(ids)
		}
		path := "/v1/tracks?ids=" + strings.Join(ids[i:end], ",")
		var resp struct {
			Tracks []*struct {
				URI        string `json:"uri"`
				Type       string `json:"type"`
				Name       string `json:"name"`
				DurationMs int    `json:"duration_ms"`
				Artists    []struct {
					Name string `json:"name"`
				} `json:"artists"`
				Album struct {
					Name   string `json:"name"`
					Images []struct {
						URL   string `json:"url"`
						Width int    `json:"width"`
					} `json:"images"`
				} `json:"album"`
			} `json:"tracks"`
		}
		if err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
			return nil, err
		}
		for _, t := range resp.Tracks {
			if t == nil || t.URI == "" || t.Type != "track" {
				continue
			}
			names := make([]string, 0, len(t.Artists))
			for _, a := range t.Artists {
				names = append(names, a.Name)
			}
			cover := ""
			best := -1
			for i, img := range t.Album.Images {
				if best == -1 || abs(img.Width-300) < abs(t.Album.Images[best].Width-300) {
					best = i
				}
			}
			if best >= 0 {
				cover = t.Album.Images[best].URL
			}
			out = append(out, Track{
				URI:        t.URI,
				Name:       t.Name,
				Artists:    strings.Join(names, ", "),
				Album:      t.Album.Name,
				CoverURL:   cover,
				DurationMs: t.DurationMs,
			})
		}
	}
	return out, nil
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

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
