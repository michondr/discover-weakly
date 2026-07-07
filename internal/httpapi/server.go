// Package httpapi serves the whole web surface of the app: the Spotify OAuth
// flow, the JSON API the PWA talks to, and the static PWA files themselves.
package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/michondr/spotify-discover-weekly-sync/internal/spotify"
	"github.com/michondr/spotify-discover-weekly-sync/internal/store"
	syncpkg "github.com/michondr/spotify-discover-weekly-sync/internal/sync"
)

const stateCookie = "weakly_oauth_state"

func init() {
	// Go's built-in MIME table doesn't know .webmanifest and the container has
	// no /etc/mime.types, so without this http.FileServerFS would sniff the PWA
	// manifest to text/plain and break installability.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

// Server holds the dependencies of all HTTP handlers.
type Server struct {
	app    *spotify.App
	store  *store.Store
	syncer *syncpkg.Syncer
	logger *slog.Logger

	// redirectURL overrides the OAuth callback URL; when empty it is derived
	// from the incoming request (scheme://host/auth/callback).
	redirectURL string
	secret      []byte
	static      fs.FS
}

// New builds the server. static is the embedded web/ directory.
func New(app *spotify.App, st *store.Store, syncer *syncpkg.Syncer, logger *slog.Logger,
	redirectURL string, secret []byte, static fs.FS) *Server {
	return &Server{
		app:         app,
		store:       st,
		syncer:      syncer,
		logger:      logger,
		redirectURL: redirectURL,
		secret:      secret,
		static:      static,
	}
}

// Register adds all routes to mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/login", s.handleLogin)
	mux.HandleFunc("GET /auth/callback", s.handleCallback)
	mux.HandleFunc("POST /auth/logout", s.handleLogout)

	mux.HandleFunc("GET /api/me", s.withUser(s.handleMe))
	mux.HandleFunc("GET /api/weeks", s.withUser(s.handleWeeks))
	mux.HandleFunc("POST /api/sync", s.withUser(s.handleSync))

	mux.HandleFunc("GET /api/player", s.withUser(s.handlePlayerState))
	mux.HandleFunc("GET /api/player/devices", s.withUser(s.handleDevices))
	mux.HandleFunc("PUT /api/player/play", s.withUser(s.handlePlay))
	mux.HandleFunc("PUT /api/player/pause", s.withUser(s.handlePause))
	mux.HandleFunc("GET /api/player/queue", s.withUser(s.handleQueue))
	mux.HandleFunc("POST /api/player/next", s.withUser(s.handleNext))
	mux.HandleFunc("POST /api/player/previous", s.withUser(s.handlePrevious))
	mux.HandleFunc("PUT /api/player/repeat", s.withUser(s.handleRepeat))

	mux.HandleFunc("GET /api/liked", s.withUser(s.handleLiked))
	mux.HandleFunc("PUT /api/liked", s.withUser(s.handleLike))
	mux.HandleFunc("DELETE /api/liked", s.withUser(s.handleUnlike))

	mux.Handle("GET /", http.FileServerFS(s.static))
}

// --- auth ---

func (s *Server) callbackURL(r *http.Request) string {
	if s.redirectURL != "" {
		return s.redirectURL
	}
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/auth/callback"
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	state := randomState()
	http.SetCookie(w, &http.Cookie{
		Name:     stateCookie,
		Value:    state,
		Path:     "/auth",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
	http.Redirect(w, r, s.app.AuthorizeURL(s.callbackURL(r), state), http.StatusFound)
}

func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if errParam := q.Get("error"); errParam != "" {
		http.Error(w, "spotify authorization failed: "+errParam, http.StatusBadRequest)
		return
	}
	stateC, err := r.Cookie(stateCookie)
	if err != nil || stateC.Value == "" || stateC.Value != q.Get("state") {
		http.Error(w, "oauth state mismatch; please try logging in again", http.StatusBadRequest)
		return
	}
	// The state is single-use; drop the cookie now that it matched.
	http.SetCookie(w, &http.Cookie{
		Name:     stateCookie,
		Value:    "",
		Path:     "/auth",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	code := q.Get("code")
	if code == "" {
		http.Error(w, "missing authorization code", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	refreshToken, client, err := s.app.ExchangeCode(ctx, code, s.callbackURL(r))
	if err != nil {
		s.logger.Error("oauth code exchange failed", "error", err)
		http.Error(w, "could not complete Spotify login", http.StatusBadGateway)
		return
	}
	me, err := client.Me(ctx)
	if err != nil {
		s.logger.Error("fetching profile failed", "error", err)
		http.Error(w, "could not load your Spotify profile", http.StatusBadGateway)
		return
	}
	u, err := s.store.UpsertUser(ctx, me.ID, me.DisplayName, refreshToken)
	if err != nil {
		s.logger.Error("storing user failed", "error", err)
		http.Error(w, "could not store your account", http.StatusInternalServerError)
		return
	}
	s.setSessionCookie(w, r, u.ID)
	s.logger.Info("user logged in", "spotify_id", u.SpotifyID)

	// First sync in the background so the grid has this week right away.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := s.syncer.SyncUser(ctx, u); err != nil {
			s.logger.Error("post-login sync failed", "spotify_id", u.SpotifyID, "error", err)
		}
	}()

	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- middleware / helpers ---

// withUser resolves the session into a store.User and passes it along, or
// answers 401 so the frontend can show the login screen.
func (s *Server) withUser(next func(http.ResponseWriter, *http.Request, store.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := s.sessionUserID(r)
		if id == 0 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not logged in"})
			return
		}
		u, err := s.store.UserByID(r.Context(), id)
		if errors.Is(err, sql.ErrNoRows) {
			clearSessionCookie(w)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "account no longer exists"})
			return
		}
		if err != nil {
			s.logger.Error("loading session user failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "database error"})
			return
		}
		next(w, r, u)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func readJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(into); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return false
	}
	return true
}

// spotifyError maps upstream failures to a 502 with a readable message. When
// Spotify returned a structured error, the frontend gets Spotify's own message
// (e.g. "Player command failed: No active device found") plus the reason code,
// instead of the wrapped "action failed: METHOD path failed: status: body" form.
func (s *Server) spotifyError(w http.ResponseWriter, action string, err error) {
	s.logger.Error("spotify request failed", "action", action, "error", err)
	var ae *spotify.APIError
	if errors.As(err, &ae) && ae.Message != "" {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": ae.Message, "reason": ae.Reason})
		return
	}
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": action + " failed: " + err.Error()})
}

// --- API handlers ---

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, u store.User) {
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleWeeks(w http.ResponseWriter, r *http.Request, u store.User) {
	weeks, err := s.store.WeeksWithTracks(r.Context(), u.ID)
	if err != nil {
		s.logger.Error("loading weeks failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load weeks"})
		return
	}
	if weeks == nil {
		weeks = []store.Week{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"weeks": weeks})
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request, u store.User) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if err := s.syncer.SyncUser(ctx, u); err != nil {
		s.spotifyError(w, "sync", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePlayerState(w http.ResponseWriter, r *http.Request, u store.User) {
	st, err := s.app.Client(u.RefreshToken).PlaybackState(r.Context())
	if err != nil {
		s.spotifyError(w, "read playback state", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": st})
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request, u store.User) {
	devices, err := s.app.Client(u.RefreshToken).Devices(r.Context())
	if err != nil {
		s.spotifyError(w, "list devices", err)
		return
	}
	if devices == nil {
		devices = []spotify.Device{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devices})
}

func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request, u store.User) {
	var pr spotify.PlayRequest
	if !readJSON(w, r, &pr) {
		return
	}
	if len(pr.URIs) > 120 {
		pr.URIs = pr.URIs[:120]
	}
	if err := s.app.Client(u.RefreshToken).Play(r.Context(), pr); err != nil {
		s.spotifyError(w, "play", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePause(w http.ResponseWriter, r *http.Request, u store.User) {
	var body struct {
		DeviceID string `json:"device_id"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if err := s.app.Client(u.RefreshToken).Pause(r.Context(), body.DeviceID); err != nil {
		s.spotifyError(w, "pause", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request, u store.User) {
	q, err := s.app.Client(u.RefreshToken).Queue(r.Context())
	if err != nil {
		s.spotifyError(w, "queue", err)
		return
	}
	writeJSON(w, http.StatusOK, q)
}

func (s *Server) handleNext(w http.ResponseWriter, r *http.Request, u store.User) {
	var body struct {
		DeviceID string `json:"device_id"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if err := s.app.Client(u.RefreshToken).Next(r.Context(), body.DeviceID); err != nil {
		s.spotifyError(w, "next", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePrevious(w http.ResponseWriter, r *http.Request, u store.User) {
	var body struct {
		DeviceID string `json:"device_id"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if err := s.app.Client(u.RefreshToken).Previous(r.Context(), body.DeviceID); err != nil {
		s.spotifyError(w, "previous", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRepeat(w http.ResponseWriter, r *http.Request, u store.User) {
	var body struct {
		State    string `json:"state"`
		DeviceID string `json:"device_id"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	switch body.State {
	case "track", "context", "off":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "state must be track, context or off"})
		return
	}
	if err := s.app.Client(u.RefreshToken).SetRepeat(r.Context(), body.State, body.DeviceID); err != nil {
		s.spotifyError(w, "set repeat", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleLiked reports which of the given track URIs are in the user's library.
// URIs are passed as a comma-separated ?ids= list (track URIs or ids); the
// response is {"liked": {"spotify:track:…": true|false, …}} keyed by the URIs
// as supplied, so the frontend can look them up directly.
func (s *Server) handleLiked(w http.ResponseWriter, r *http.Request, u store.User) {
	out := map[string]bool{}
	raw := strings.TrimSpace(r.URL.Query().Get("ids"))
	if raw == "" {
		writeJSON(w, http.StatusOK, map[string]any{"liked": out})
		return
	}
	uris := strings.Split(raw, ",")
	clean := make([]string, 0, len(uris))
	ids := make([]string, 0, len(uris))
	for _, uri := range uris {
		uri = strings.TrimSpace(uri)
		if uri == "" {
			continue
		}
		clean = append(clean, uri)
		ids = append(ids, spotify.TrackID(uri))
	}
	if len(ids) > 0 {
		liked, err := s.app.Client(u.RefreshToken).ContainsTracks(r.Context(), ids)
		if err != nil {
			s.spotifyError(w, "check liked songs", err)
			return
		}
		for i, lk := range liked {
			if i < len(clean) {
				out[clean[i]] = lk
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"liked": out})
}

// handleLike adds a single track to the user's library.
func (s *Server) handleLike(w http.ResponseWriter, r *http.Request, u store.User) {
	var body struct {
		URI string `json:"uri"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.URI == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "uri is required"})
		return
	}
	if err := s.app.Client(u.RefreshToken).SaveTracks(r.Context(), []string{spotify.TrackID(body.URI)}); err != nil {
		s.spotifyError(w, "like song", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleUnlike removes a single track from the user's library.
func (s *Server) handleUnlike(w http.ResponseWriter, r *http.Request, u store.User) {
	var body struct {
		URI string `json:"uri"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.URI == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "uri is required"})
		return
	}
	if err := s.app.Client(u.RefreshToken).RemoveTracks(r.Context(), []string{spotify.TrackID(body.URI)}); err != nil {
		s.spotifyError(w, "unlike song", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
