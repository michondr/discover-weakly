package spotify

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

// scrapeHTTP is the client used to fetch public open.spotify.com pages. It is
// separate from the authenticated API client because these requests carry no
// token and need a browser-like User-Agent so Spotify serves the server-rendered
// track list rather than a bare app shell.
var scrapeHTTP = &http.Client{Timeout: 30 * time.Second}

// trackIDRe matches a Spotify track ID as it appears in the rendered playlist
// page — both as an open.spotify.com URL path (/track/<id>) and as a URI
// (spotify:track:<id>), including inside hydrated JSON in <script> blobs. IDs
// are 22 base62 characters.
var trackIDRe = regexp.MustCompile(`(?:/track/|spotify:track:)([A-Za-z0-9]{22})`)

// scrapeURLs are the public pages tried in order for a playlist's track IDs.
// The embed page is tried first: it's built for cross-origin iframes, skips the
// cookie-consent wall that replaces the playlist page for EU IPs, and hydrates
// the track list (with spotify:track:<id> URIs) into a <script> blob our regex
// picks up. The playlist page is a fallback (it server-renders /track/<id>
// links for SEO where the consent wall isn't shown).
var scrapeURLs = []string{
	"https://open.spotify.com/embed/playlist/%s",
	"https://open.spotify.com/playlist/%s",
}

// ScrapePlaylistTrackIDs fetches the public playlist page(s) on
// open.spotify.com and returns the track IDs in listing order, de-duplicated.
//
// This exists because Spotify's Web API returns 404 for "Made for You"
// playlists (Discover Weekly, Release Radar, …) for some accounts, yet the
// share page is publicly viewable. Callers should enrich the IDs via the
// official /v1/tracks endpoint to get full metadata (duration, album, cover).
func ScrapePlaylistTrackIDs(ctx context.Context, playlistID string) ([]string, error) {
	var lastErr error
	for _, tmpl := range scrapeURLs {
		ids, err := scrapeTrackIDs(ctx, fmt.Sprintf(tmpl, playlistID))
		if err != nil {
			lastErr = err
			continue
		}
		if len(ids) > 0 {
			return ids, nil
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("fetch playlist pages: %w", lastErr)
	}
	return nil, nil
}

func scrapeTrackIDs(ctx context.Context, url string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	// A desktop browser UA + English locale gets the server-rendered HTML with
	// the track list rather than a bare/consent shell.
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := scrapeHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned %s", url, resp.Status)
	}

	seen := make(map[string]struct{})
	var ids []string
	for _, m := range trackIDRe.FindAllStringSubmatch(string(body), -1) {
		id := m[1]
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, nil
}