// Package sync contains the weekly archival logic: for every registered user,
// snapshot the current Discover Weekly into Postgres once per week.
package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/michondr/spotify-discover-weekly-sync/internal/spotify"
	"github.com/michondr/spotify-discover-weekly-sync/internal/store"
)

// Syncer wires together the Spotify app, the database and a logger.
type Syncer struct {
	app    *spotify.App
	store  *store.Store
	logger *slog.Logger

	loc                *time.Location
	discoverWeeklyName string
	discoverWeeklyID   string // when set, fetch Discover Weekly by ID instead of scanning /me/playlists
}

// New builds a Syncer.
func New(app *spotify.App, st *store.Store, logger *slog.Logger, loc *time.Location, dwName, dwID string) *Syncer {
	return &Syncer{
		app:                app,
		store:              st,
		logger:             logger,
		loc:                loc,
		discoverWeeklyName: dwName,
		discoverWeeklyID:   dwID,
	}
}

// Run performs one sync pass over all users. Per-user failures are logged and
// don't abort the pass; the loop should keep serving everyone else.
func (s *Syncer) Run(ctx context.Context) error {
	users, err := s.store.Users(ctx)
	if err != nil {
		return fmt.Errorf("list users: %w", err)
	}
	s.logger.Info("starting sync pass", "users", len(users))
	for _, u := range users {
		if err := s.SyncUser(ctx, u); err != nil {
			s.logger.Error("sync failed for user", "spotify_id", u.SpotifyID, "error", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

// SyncUser performs one idempotent pass for a single user: snapshot this
// week's Discover Weekly into the database if we don't have it yet. Safe to
// call any number of times per day.
func (s *Syncer) SyncUser(ctx context.Context, u store.User) error {
	now := time.Now().In(s.loc)
	weekLabel := mondayOf(now).Format("2006-01-02")

	log := s.logger.With("spotify_id", u.SpotifyID, "week", weekLabel)

	_, exists, err := s.store.HasWeek(ctx, u.ID, weekLabel)
	if err != nil {
		return fmt.Errorf("check week: %w", err)
	}
	if exists {
		log.Debug("week already archived, nothing to do")
		return nil
	}

	client := s.app.Client(u.RefreshToken)

	playlists, err := client.CurrentUserPlaylists(ctx)
	if err != nil {
		return fmt.Errorf("list playlists: %w", err)
	}

	// Prefer the configured playlist ID: it fetches Discover Weekly directly
	// (works even when /me/playlists omits it) and sidesteps the localized-name
	// problem entirely. Fall back to scanning the playlist list by name.
	dwID := s.discoverWeeklyID
	if dwID == "" {
		dw := findDiscoverWeekly(playlists, s.discoverWeeklyName)
		if dw == nil {
			// Spotify localizes the Discover Weekly name per account language, and
			// some accounts don't get it back from /me/playlists at all. Log every
			// playlist name so the user can spot theirs, and point them at the
			// robust fix: set DISCOVER_WEEKLY_ID to the playlist's ID.
			log.Warn("Discover Weekly playlist not found",
				"want", s.discoverWeeklyName,
				"playlist_count", len(playlists),
				"names", playlistNames(playlists))
			return fmt.Errorf("could not find a playlist named %q among %d playlists; "+
				"set DISCOVER_WEEKLY_ID to your Discover Weekly's playlist ID (Share → "+
				"Copy link in Spotify), or DISCOVER_WEEKLY_NAME to its exact name "+
				"(see server log for the full list)", s.discoverWeeklyName, len(playlists))
		}
		dwID = dw.ID
	}
	tracks, err := client.PlaylistTracks(ctx, dwID)
	if err != nil {
		// A 404 on a "Made for You" playlist means Spotify's Web API won't expose
		// its tracks to the user's token. The share page is still public, so fall
		// back to scraping track IDs off it and enriching via /v1/tracks.
		var ae *spotify.APIError
		if !errors.As(err, &ae) || ae.StatusCode != http.StatusNotFound {
			log.Warn("Discover Weekly tracks fetch failed",
				"playlist_id", dwID,
				"error", err.Error(),
				"in_me_playlists", playlistContainsID(playlists, dwID),
				"playlist_count", len(playlists),
				"names", playlistNames(playlists))
			return fmt.Errorf("read Discover Weekly tracks: %w", err)
		}
		log.Info("Web API 404 on Discover Weekly tracks; falling back to public-page scrape", "playlist_id", dwID)
		ids, scrapeErr := spotify.ScrapePlaylistTrackIDs(ctx, dwID)
		if scrapeErr != nil {
			return fmt.Errorf("read Discover Weekly tracks: %w (scrape fallback failed: %v)", err, scrapeErr)
		}
		if len(ids) == 0 {
			return fmt.Errorf("read Discover Weekly tracks: %w (scrape fallback found no tracks on the public page)", err)
		}
		tracks, err = client.Tracks(ctx, ids)
		if err != nil {
			return fmt.Errorf("enrich scraped Discover Weekly tracks: %w", err)
		}
		log.Info("scraped Discover Weekly tracks via public page", "track_count", len(tracks))
	}
	if len(tracks) == 0 {
		// Don't archive an empty list — likely a transient/empty state.
		return fmt.Errorf("Discover Weekly returned 0 tracks; skipping this pass")
	}
	if _, err := s.store.InsertWeek(ctx, u.ID, weekLabel, tracks); err != nil {
		return fmt.Errorf("store snapshot: %w", err)
	}
	log.Info("archived Discover Weekly snapshot", "track_count", len(tracks))
	return nil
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

// localizedDiscoverWeeklyNames are the non-English names Spotify uses for the
// Discover Weekly playlist. The configured name (DISCOVER_WEEKLY_NAME, default
// "Discover Weekly") is tried first; these are a fallback so the sync just
// works when the account isn't set to English. Curated, not exhaustive — if a
// name is missing the user can still set DISCOVER_WEEKLY_NAME explicitly.
var localizedDiscoverWeeklyNames = []string{
	"Découvertes de la semaine", // French
	"Descubrimiento semanal",    // Spanish
	"Scoperte della settimana",  // Italian
	"Descobertas da semana",     // Portuguese
	"Entdeckungen der Woche",    // German
	"Odkrycia tygodnia",         // Polish
	"Ontdekkingen van de week",  // Dutch
	"Veckans upptäckter",        // Swedish
	"Ugens opdagelser",          // Danish
	"Ukas oppdagelser",          // Norwegian
	"Viikon löydöt",             // Finnish
	"Открытия недели",           // Russian
	"今週の新発見",                 // Japanese
}

// findDiscoverWeekly locates the user's Discover Weekly playlist. It tries the
// configured name first, then a curated list of localized names Spotify uses
// in other account languages.
func findDiscoverWeekly(playlists []spotify.Playlist, configuredName string) *spotify.Playlist {
	if dw := findByName(playlists, configuredName); dw != nil {
		return dw
	}
	for _, name := range localizedDiscoverWeeklyNames {
		if dw := findByName(playlists, name); dw != nil {
			return dw
		}
	}
	return nil
}

// playlistNames returns the names (with owner) of every playlist, for logging
// when Discover Weekly can't be found so the user can spot the right one.
func playlistNames(playlists []spotify.Playlist) []string {
	out := make([]string, 0, len(playlists))
	for i := range playlists {
		out = append(out, fmt.Sprintf("%q (owner: %s)", playlists[i].Name, playlists[i].Owner.ID))
	}
	return out
}

// playlistContainsID reports whether a playlist with the given ID appears in the
// /me/playlists result — used to tell a "token can't see it at all" miss from a
// "token sees it but Spotify won't serve its tracks" miss.
func playlistContainsID(playlists []spotify.Playlist, id string) bool {
	for i := range playlists {
		if playlists[i].ID == id {
			return true
		}
	}
	return false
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