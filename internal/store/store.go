// Package store persists users and their weekly Discover Weekly snapshots in
// Postgres. The schema is created/updated on startup (idempotent migrations).
package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "github.com/lib/pq"

	"github.com/michondr/spotify-discover-weekly-sync/internal/spotify"
)

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            BIGSERIAL PRIMARY KEY,
	spotify_id    TEXT NOT NULL UNIQUE,
	display_name  TEXT NOT NULL DEFAULT '',
	refresh_token TEXT NOT NULL,
	created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS weeks (
	id          BIGSERIAL PRIMARY KEY,
	user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	week_start  DATE NOT NULL,
	created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
	UNIQUE (user_id, week_start)
);

CREATE TABLE IF NOT EXISTS tracks (
	week_id     BIGINT NOT NULL REFERENCES weeks(id) ON DELETE CASCADE,
	position    INT NOT NULL,
	uri         TEXT NOT NULL,
	name        TEXT NOT NULL,
	artists     TEXT NOT NULL DEFAULT '',
	album       TEXT NOT NULL DEFAULT '',
	cover_url   TEXT NOT NULL DEFAULT '',
	duration_ms INT NOT NULL DEFAULT 0,
	PRIMARY KEY (week_id, position)
);
`

// Store wraps the Postgres connection pool.
type Store struct {
	db *sql.DB
}

// Open connects, verifies the connection and applies the schema.
func Open(ctx context.Context, dsn string) (*Store, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	db.SetMaxOpenConns(10)
	db.SetConnMaxIdleTime(5 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close releases the pool.
func (s *Store) Close() error { return s.db.Close() }

// Ping reports database reachability (used by /health).
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// User is an app account: one Spotify user with a stored refresh token.
type User struct {
	ID           int64  `json:"-"`
	SpotifyID    string `json:"spotify_id"`
	DisplayName  string `json:"display_name"`
	RefreshToken string `json:"-"`
}

// UpsertUser creates the user on first login and refreshes the display name
// and refresh token on subsequent logins.
func (s *Store) UpsertUser(ctx context.Context, spotifyID, displayName, refreshToken string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO users (spotify_id, display_name, refresh_token)
		VALUES ($1, $2, $3)
		ON CONFLICT (spotify_id) DO UPDATE
			SET display_name = EXCLUDED.display_name,
			    refresh_token = EXCLUDED.refresh_token
		RETURNING id, spotify_id, display_name, refresh_token`,
		spotifyID, displayName, refreshToken).
		Scan(&u.ID, &u.SpotifyID, &u.DisplayName, &u.RefreshToken)
	if err != nil {
		return User{}, fmt.Errorf("upsert user %s: %w", spotifyID, err)
	}
	return u, nil
}

// UserByID fetches one user. Returns sql.ErrNoRows when missing.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, `
		SELECT id, spotify_id, display_name, refresh_token
		FROM users WHERE id = $1`, id).
		Scan(&u.ID, &u.SpotifyID, &u.DisplayName, &u.RefreshToken)
	return u, err
}

// Users returns all accounts, for the sync loop.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, spotify_id, display_name, refresh_token
		FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.SpotifyID, &u.DisplayName, &u.RefreshToken); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// RotateRefreshToken replaces a stored refresh token after Spotify rotates it,
// so the new token survives restarts.
func (s *Store) RotateRefreshToken(ctx context.Context, oldToken, newToken string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET refresh_token = $2 WHERE refresh_token = $1`, oldToken, newToken)
	return err
}

// Week is one archived Discover Weekly.
type Week struct {
	ID        int64           `json:"-"`
	WeekStart string          `json:"week_start"` // "2006-01-02" (a Monday)
	Tracks    []spotify.Track `json:"tracks,omitempty"`
}

// HasWeek reports whether a snapshot for the given Monday already exists.
func (s *Store) HasWeek(ctx context.Context, userID int64, weekStart string) (Week, bool, error) {
	var w Week
	err := s.db.QueryRowContext(ctx, `
		SELECT id, week_start::text
		FROM weeks WHERE user_id = $1 AND week_start = $2`, userID, weekStart).
		Scan(&w.ID, &w.WeekStart)
	if err == sql.ErrNoRows {
		return Week{}, false, nil
	}
	if err != nil {
		return Week{}, false, err
	}
	return w, true, nil
}

// InsertWeek stores a snapshot and its tracks atomically, returning the week id.
func (s *Store) InsertWeek(ctx context.Context, userID int64, weekStart string, tracks []spotify.Track) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var weekID int64
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO weeks (user_id, week_start) VALUES ($1, $2) RETURNING id`,
		userID, weekStart).Scan(&weekID); err != nil {
		return 0, fmt.Errorf("insert week: %w", err)
	}
	for i, t := range tracks {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tracks (week_id, position, uri, name, artists, album, cover_url, duration_ms)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			weekID, i, t.URI, t.Name, t.Artists, t.Album, t.CoverURL, t.DurationMs); err != nil {
			return 0, fmt.Errorf("insert track %d: %w", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return weekID, nil
}

// WeeksWithTracks returns all archived weeks for a user, oldest first, each
// with its tracks in playlist order. This is the whole grid the app renders.
func (s *Store) WeeksWithTracks(ctx context.Context, userID int64) ([]Week, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, week_start::text
		FROM weeks WHERE user_id = $1 ORDER BY week_start`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var weeks []Week
	byID := map[int64]int{}
	for rows.Next() {
		var w Week
		if err := rows.Scan(&w.ID, &w.WeekStart); err != nil {
			return nil, err
		}
		byID[w.ID] = len(weeks)
		weeks = append(weeks, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(weeks) == 0 {
		return weeks, nil
	}

	trows, err := s.db.QueryContext(ctx, `
		SELECT t.week_id, t.uri, t.name, t.artists, t.album, t.cover_url, t.duration_ms
		FROM tracks t
		JOIN weeks w ON w.id = t.week_id
		WHERE w.user_id = $1
		ORDER BY t.week_id, t.position`, userID)
	if err != nil {
		return nil, err
	}
	defer trows.Close()
	for trows.Next() {
		var weekID int64
		var t spotify.Track
		if err := trows.Scan(&weekID, &t.URI, &t.Name, &t.Artists, &t.Album, &t.CoverURL, &t.DurationMs); err != nil {
			return nil, err
		}
		if idx, ok := byID[weekID]; ok {
			weeks[idx].Tracks = append(weeks[idx].Tracks, t)
		}
	}
	if err := trows.Err(); err != nil {
		return nil, err
	}
	return weeks, nil
}
