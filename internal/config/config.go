package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Config holds all runtime configuration, sourced from environment variables.
type Config struct {
	// Spotify application credentials. Users log in via OAuth in the app; their
	// refresh tokens are stored in Postgres.
	ClientID     string
	ClientSecret string

	// Postgres connection string.
	DatabaseURL string

	// OAuth callback URL. When empty it is derived from the incoming request
	// (scheme://host/auth/callback), which works for both LAN and proxied
	// deployments as long as the redirect URI is registered with Spotify.
	RedirectURL string

	// Secret for signing session cookies. When empty a stable secret is
	// derived from the client secret.
	SessionSecret string

	// Behaviour.
	Timezone           string // IANA name, e.g. "Europe/Prague"
	Location           *time.Location
	CheckInterval      time.Duration // how often the sync loop runs
	DiscoverWeeklyName string        // name of the source playlist
	DiscoverWeeklyID   string        // playlist ID of the source playlist (optional; bypasses the /me/playlists name lookup)

	// HTTP server (app, API and /health).
	ListenAddr string
}

func getenv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// Load reads configuration from the environment, applying defaults and
// validating the required fields.
func Load() (*Config, error) {
	c := &Config{
		ClientID:           os.Getenv("SPOTIFY_CLIENT_ID"),
		ClientSecret:       os.Getenv("SPOTIFY_CLIENT_SECRET"),
		DatabaseURL:        os.Getenv("DATABASE_URL"),
		RedirectURL:        os.Getenv("SPOTIFY_REDIRECT_URL"),
		SessionSecret:      os.Getenv("SESSION_SECRET"),
		Timezone:           getenv("TZ", "Europe/Prague"),
		DiscoverWeeklyName: getenv("DISCOVER_WEEKLY_NAME", "Discover Weekly"),
		DiscoverWeeklyID:   getenv("DISCOVER_WEEKLY_ID", ""),
		ListenAddr:         getenv("LISTEN_ADDR", getenv("HEALTH_ADDR", ":8080")),
	}

	var missing []string
	if c.ClientID == "" {
		missing = append(missing, "SPOTIFY_CLIENT_ID")
	}
	if c.ClientSecret == "" {
		missing = append(missing, "SPOTIFY_CLIENT_SECRET")
	}
	if c.DatabaseURL == "" {
		missing = append(missing, "DATABASE_URL")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required env vars: %s", strings.Join(missing, ", "))
	}

	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", c.Timezone, err)
	}
	c.Location = loc

	interval := getenv("CHECK_INTERVAL", "6h")
	d, err := time.ParseDuration(interval)
	if err != nil {
		return nil, fmt.Errorf("invalid CHECK_INTERVAL %q: %w", interval, err)
	}
	if d < time.Minute {
		return nil, fmt.Errorf("CHECK_INTERVAL too small: %s (min 1m)", d)
	}
	c.CheckInterval = d

	return c, nil
}
