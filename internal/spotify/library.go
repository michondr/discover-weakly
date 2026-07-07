package spotify

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// TrackID extracts the base-62 id from a "spotify:track:<id>" URI. Non-URI input
// is returned unchanged so callers can pass either form.
func TrackID(uri string) string {
	if i := strings.LastIndex(uri, ":"); i >= 0 {
		return uri[i+1:]
	}
	return uri
}

// ContainsTracks reports whether each track id is in the user's library ("liked
// songs"). The Web API accepts up to 50 ids per request and returns a JSON array
// of booleans in the same order; longer lists are batched.
func (c *Client) ContainsTracks(ctx context.Context, ids []string) ([]bool, error) {
	var out []bool
	for i := 0; i < len(ids); i += 50 {
		end := i + 50
		if end > len(ids) {
			end = len(ids)
		}
		path := "/v1/me/tracks/contains?ids=" + strings.Join(ids[i:end], ",")
		var page []bool
		if err := c.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page...)
	}
	return out, nil
}

// SaveTracks adds the given track ids to the user's library (likes them).
func (c *Client) SaveTracks(ctx context.Context, ids []string) error {
	body, _ := json.Marshal(map[string][]string{"ids": ids})
	return c.doJSON(ctx, http.MethodPut, "/v1/me/tracks", body, nil)
}

// RemoveTracks removes the given track ids from the user's library (un-likes).
func (c *Client) RemoveTracks(ctx context.Context, ids []string) error {
	body, _ := json.Marshal(map[string][]string{"ids": ids})
	return c.doJSON(ctx, http.MethodDelete, "/v1/me/tracks", body, nil)
}