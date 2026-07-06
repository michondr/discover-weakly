package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Config holds all runtime configuration, sourced from environment variables.
type Config struct {
	// Spotify OAuth (refresh-token grant). Access tokens are short-lived, so we
	// store a long-lived refresh token and mint access tokens on demand.
	ClientID     string
	ClientSecret string
	RefreshToken string

	// Behaviour.
	Timezone           string        // IANA name, e.g. "Europe/Prague"
	Location           *time.Location
	CheckInterval      time.Duration // how often the sync loop runs
	DiscoverWeeklyName string        // name of the source playlist
	PlaylistPrefix     string        // prefix for archived playlists, e.g. "DW - "

	// Health HTTP server.
	HealthAddr string

	// SMTP / email. Email is enabled only when SMTPHost and MailTo are set.
	SMTPHost     string
	SMTPPort     string
	SMTPUser     string
	SMTPPassword string
	MailFrom     string
	MailTo       string
}

// EmailEnabled reports whether enough SMTP config was provided to send mail.
func (c *Config) EmailEnabled() bool {
	return c.SMTPHost != "" && c.MailTo != ""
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
		RefreshToken:       os.Getenv("SPOTIFY_REFRESH_TOKEN"),
		Timezone:           getenv("TZ", "Europe/Prague"),
		DiscoverWeeklyName: getenv("DISCOVER_WEEKLY_NAME", "Discover Weekly"),
		PlaylistPrefix:     getenv("PLAYLIST_PREFIX", "DW -"),
		HealthAddr:         getenv("HEALTH_ADDR", ":8080"),
		SMTPHost:           os.Getenv("SMTP_HOST"),
		SMTPPort:           getenv("SMTP_PORT", "587"),
		SMTPUser:           os.Getenv("SMTP_USER"),
		SMTPPassword:       os.Getenv("SMTP_PASSWORD"),
		MailFrom:           os.Getenv("MAIL_FROM"),
		MailTo:             os.Getenv("MAIL_TO"),
	}

	var missing []string
	if c.ClientID == "" {
		missing = append(missing, "SPOTIFY_CLIENT_ID")
	}
	if c.ClientSecret == "" {
		missing = append(missing, "SPOTIFY_CLIENT_SECRET")
	}
	if c.RefreshToken == "" {
		missing = append(missing, "SPOTIFY_REFRESH_TOKEN")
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

	// MailFrom defaults to the SMTP user when not given explicitly.
	if c.MailFrom == "" {
		c.MailFrom = c.SMTPUser
	}

	return c, nil
}
