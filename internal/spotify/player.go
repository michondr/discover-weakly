package spotify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// Device is a Spotify Connect playback target.
type Device struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Type          string `json:"type"`
	IsActive      bool   `json:"is_active"`
	VolumePercent int    `json:"volume_percent"`
}

// Devices lists the user's available Spotify Connect devices.
func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	var out struct {
		Devices []Device `json:"devices"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/v1/me/player/devices", nil, &out)
	return out.Devices, err
}

// PlaybackItem is the currently playing track.
type PlaybackItem struct {
	URI        string `json:"uri"`
	Name       string `json:"name"`
	DurationMs int    `json:"duration_ms"`
}

// PlaybackState is the current playback situation across the user's devices.
type PlaybackState struct {
	Device      Device        `json:"device"`
	IsPlaying   bool          `json:"is_playing"`
	ProgressMs  int           `json:"progress_ms"`
	RepeatState string        `json:"repeat_state"`
	Item        *PlaybackItem `json:"item"`
}

// PlaybackState returns the current state, or nil when nothing is active
// (Spotify answers 204 with an empty body in that case).
func (c *Client) PlaybackState(ctx context.Context) (*PlaybackState, error) {
	var st PlaybackState
	if err := c.doJSON(ctx, http.MethodGet, "/v1/me/player", nil, &st); err != nil {
		return nil, err
	}
	if st.Device.ID == "" && st.Item == nil {
		return nil, nil
	}
	return &st, nil
}

// PlayRequest describes what to play and where. With no URIs it resumes the
// current context on the (optional) device.
type PlayRequest struct {
	DeviceID   string   `json:"device_id"`
	URIs       []string `json:"uris"`
	OffsetPos  *int     `json:"offset_pos"`
	PositionMs int      `json:"position_ms"`
}

// Play starts or resumes playback.
func (c *Client) Play(ctx context.Context, pr PlayRequest) error {
	path := "/v1/me/player/play"
	if pr.DeviceID != "" {
		path += "?device_id=" + url.QueryEscape(pr.DeviceID)
	}
	var body []byte
	if len(pr.URIs) > 0 {
		payload := map[string]any{"uris": pr.URIs}
		if pr.OffsetPos != nil {
			payload["offset"] = map[string]int{"position": *pr.OffsetPos}
		}
		if pr.PositionMs > 0 {
			payload["position_ms"] = pr.PositionMs
		}
		body, _ = json.Marshal(payload)
	}
	return c.doJSON(ctx, http.MethodPut, path, body, nil)
}

// Pause pauses playback on the given (or current) device.
func (c *Client) Pause(ctx context.Context, deviceID string) error {
	path := "/v1/me/player/pause"
	if deviceID != "" {
		path += "?device_id=" + url.QueryEscape(deviceID)
	}
	return c.doJSON(ctx, http.MethodPut, path, nil, nil)
}

// QueueInfo is the user's live playback queue: what's playing plus what's next.
type QueueInfo struct {
	CurrentlyPlaying *PlaybackItem  `json:"currently_playing"`
	Queue            []PlaybackItem `json:"queue"`
}

// Queue returns the currently-playing track and the upcoming queue.
func (c *Client) Queue(ctx context.Context) (*QueueInfo, error) {
	var q QueueInfo
	if err := c.doJSON(ctx, http.MethodGet, "/v1/me/player/queue", nil, &q); err != nil {
		return nil, err
	}
	return &q, nil
}

// Next skips to the next track in the current playback queue/context.
func (c *Client) Next(ctx context.Context, deviceID string) error {
	path := "/v1/me/player/next"
	if deviceID != "" {
		path += "?device_id=" + url.QueryEscape(deviceID)
	}
	return c.doJSON(ctx, http.MethodPost, path, nil, nil)
}

// Previous skips to the previous track in the current playback queue/context.
func (c *Client) Previous(ctx context.Context, deviceID string) error {
	path := "/v1/me/player/previous"
	if deviceID != "" {
		path += "?device_id=" + url.QueryEscape(deviceID)
	}
	return c.doJSON(ctx, http.MethodPost, path, nil, nil)
}

// SetRepeat sets the repeat mode: "track", "context" or "off".
func (c *Client) SetRepeat(ctx context.Context, state, deviceID string) error {
	q := url.Values{}
	q.Set("state", state)
	if deviceID != "" {
		q.Set("device_id", deviceID)
	}
	return c.doJSON(ctx, http.MethodPut, "/v1/me/player/repeat?"+q.Encode(), nil, nil)
}
