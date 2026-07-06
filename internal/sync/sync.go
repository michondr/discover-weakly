// Package sync contains the weekly archival logic: find Discover Weekly, and
// once per week copy it into a dated playlist, emailing on first creation.
package sync

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/michondr/spotify-discover-weekly-sync/internal/mailer"
	"github.com/michondr/spotify-discover-weekly-sync/internal/spotify"
)

// Syncer wires together the Spotify client and (optional) mailer.
type Syncer struct {
	client *spotify.Client
	mailer *mailer.Mailer // nil when email is disabled
	logger *slog.Logger

	loc                *time.Location
	discoverWeeklyName string
	prefix             string
}

// New builds a Syncer. mailer may be nil to disable email.
func New(client *spotify.Client, m *mailer.Mailer, logger *slog.Logger, loc *time.Location, dwName, prefix string) *Syncer {
	return &Syncer{
		client:             client,
		mailer:             m,
		logger:             logger,
		loc:                loc,
		discoverWeeklyName: dwName,
		prefix:             prefix,
	}
}

// Run performs one idempotent sync pass. Safe to call any number of times per
// day: it only creates a playlist (and sends an email) the first time it sees a
// new week.
func (s *Syncer) Run(ctx context.Context) error {
	now := time.Now().In(s.loc)
	monday := mondayOf(now)
	weekLabel := monday.Format("2006-01-02")
	targetName := s.playlistName(weekLabel)

	log := s.logger.With("week", weekLabel, "target_playlist", targetName)
	log.Info("starting sync pass", "now", now.Format(time.RFC3339))

	playlists, err := s.client.CurrentUserPlaylists(ctx)
	if err != nil {
		return fmt.Errorf("list playlists: %w", err)
	}
	log.Debug("fetched playlists", "count", len(playlists))

	// Already archived this week? Nothing to do, no email.
	if existing := findByName(playlists, targetName); existing != nil {
		log.Info("playlist for this week already exists, nothing to do", "playlist_id", existing.ID)
		return nil
	}

	// Locate the source Discover Weekly playlist (owned by Spotify).
	dw := findByName(playlists, s.discoverWeeklyName)
	if dw == nil {
		return fmt.Errorf("could not find a playlist named %q among %d playlists; "+
			"make sure the account follows Discover Weekly", s.discoverWeeklyName, len(playlists))
	}
	log.Info("found Discover Weekly source", "playlist_id", dw.ID, "owner", dw.Owner.ID)

	uris, err := s.client.PlaylistTracks(ctx, dw.ID)
	if err != nil {
		return fmt.Errorf("read Discover Weekly tracks: %w", err)
	}
	if len(uris) == 0 {
		// Don't create an empty archive — likely a transient/empty state.
		return fmt.Errorf("Discover Weekly returned 0 tracks; skipping creation this pass")
	}
	log.Info("read Discover Weekly tracks", "track_count", len(uris))

	me, err := s.client.Me(ctx)
	if err != nil {
		return fmt.Errorf("get current user: %w", err)
	}

	desc := fmt.Sprintf("Discover Weekly archived on %s by spotify-discover-weekly-sync.", weekLabel)
	newPl, err := s.client.CreatePlaylist(ctx, me.ID, targetName, desc)
	if err != nil {
		return fmt.Errorf("create playlist: %w", err)
	}
	log.Info("created playlist", "playlist_id", newPl.ID, "url", newPl.URL())

	if err := s.client.AddTracks(ctx, newPl.ID, uris); err != nil {
		return fmt.Errorf("add tracks to new playlist: %w", err)
	}
	log.Info("added tracks to new playlist", "track_count", len(uris))

	// Find last week's archive to link to in the email.
	prevName := s.playlistName(mondayOf(monday.AddDate(0, 0, -1)).Format("2006-01-02"))
	prevURL := ""
	if prev := findByName(playlists, prevName); prev != nil {
		prevURL = prev.URL()
		log.Debug("found previous week's playlist", "name", prevName, "url", prevURL)
	} else {
		log.Debug("no previous week's playlist found", "name", prevName)
	}

	if s.mailer == nil {
		log.Info("email disabled; skipping notification")
		return nil
	}

	if err := s.mailer.SendNewPlaylist(mailer.NewPlaylistData{
		WeekLabel:  weekLabel,
		NewURL:     newPl.URL(),
		PrevURL:    prevURL,
		TrackCount: len(uris),
	}); err != nil {
		// Don't fail the whole run over email; the archive already succeeded.
		log.Error("failed to send notification email", "error", err)
		return nil
	}
	log.Info("sent notification email")
	return nil
}

// playlistName builds the archived playlist name, e.g. "DW - 2026-06-15",
// joining the prefix and date with a single space regardless of how the prefix
// was trimmed from the environment.
func (s *Syncer) playlistName(weekLabel string) string {
	return strings.TrimRight(s.prefix, " ") + " " + weekLabel
}

// findByName returns the first playlist whose name matches (case-insensitive,
// trimmed), or nil.
func findByName(playlists []spotify.Playlist, name string) *spotify.Playlist {
	want := strings.ToLower(strings.TrimSpace(name))
	for i := range playlists {
		if strings.ToLower(strings.TrimSpace(playlists[i].Name)) == want {
			return &playlists[i]
		}
	}
	return nil
}

// mondayOf returns midnight (in t's location) on the Monday of t's week.
func mondayOf(t time.Time) time.Time {
	wd := int(t.Weekday()) // Sunday == 0
	if wd == 0 {
		wd = 7
	}
	m := t.AddDate(0, 0, -(wd - 1))
	return time.Date(m.Year(), m.Month(), m.Day(), 0, 0, 0, 0, t.Location())
}
