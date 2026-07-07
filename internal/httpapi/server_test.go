package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/michondr/spotify-discover-weekly-sync/internal/spotify"
)

func TestServesEmbeddedShell(t *testing.T) {
	web := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("<!doctype html><title>discover weakly</title>")},
	}
	s := New(spotify.NewApp("cid", "secret", nil), nil, nil, nil, "", []byte("secret"), web)
	mux := http.NewServeMux()
	s.Register(mux)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rr.Code)
	}
	if body := rr.Body.String(); body == "" || !contains(body, "discover weakly") {
		t.Fatalf("index body missing expected content: %q", body)
	}
}

func TestServesManifestWithCorrectType(t *testing.T) {
	web := fstest.MapFS{
		"manifest.webmanifest": &fstest.MapFile{Data: []byte(`{"name":"discover weakly"}`)},
	}
	s := New(spotify.NewApp("cid", "secret", nil), nil, nil, nil, "", []byte("secret"), web)
	mux := http.NewServeMux()
	s.Register(mux)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /manifest.webmanifest = %d, want 200", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !contains(ct, "application/manifest+json") {
		t.Fatalf("manifest Content-Type = %q, want application/manifest+json", ct)
	}
}

func TestAPIRequiresSession(t *testing.T) {
	s := New(spotify.NewApp("cid", "secret", nil), nil, nil, nil, "", []byte("secret"), fstest.MapFS{})
	mux := http.NewServeMux()
	s.Register(mux)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/me without cookie = %d, want 401", rr.Code)
	}
}

func TestSessionRoundTrip(t *testing.T) {
	s := New(spotify.NewApp("cid", "secret", nil), nil, nil, nil, "", []byte("secret"), fstest.MapFS{})

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	s.setSessionCookie(rr, req, 42)

	// Feed the Set-Cookie back in and confirm we recover the user id.
	res := rr.Result()
	cookies := res.Cookies()
	if len(cookies) == 0 {
		t.Fatal("no session cookie set")
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	for _, c := range cookies {
		req2.AddCookie(c)
	}
	if got := s.sessionUserID(req2); got != 42 {
		t.Fatalf("sessionUserID = %d, want 42", got)
	}

	// A tampered signature must be rejected.
	bad := *cookies[0]
	bad.Value = bad.Value[:len(bad.Value)-2] + "xx"
	req3 := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req3.AddCookie(&bad)
	if got := s.sessionUserID(req3); got != 0 {
		t.Fatalf("tampered cookie accepted, got user %d", got)
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// TestSpotifyErrorSurfacesCleanMessage checks that a structured Spotify error
// is reported to the client as Spotify's own message + reason (what the flash
// banner shows) rather than the wrapped "action failed: METHOD path ...: body".
func TestSpotifyErrorSurfacesCleanMessage(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := New(spotify.NewApp("cid", "secret", nil), nil, nil, logger, "", []byte("secret"), fstest.MapFS{})

	rr := httptest.NewRecorder()
	s.spotifyError(rr, "set repeat", &spotify.APIError{
		Method:  "PUT",
		Path:    "/v1/me/player/repeat?state=off",
		Status:  "404 Not Found",
		Message: "Player command failed: No active device found",
		Reason:  "NO_ACTIVE_DEVICE",
		Body:    `{"error":{"status":404,"message":"Player command failed: No active device found","reason":"NO_ACTIVE_DEVICE"}}`,
	})
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rr.Code)
	}
	body := rr.Body.String()
	if !contains(body, "Player command failed: No active device found") {
		t.Fatalf("body missing clean message: %q", body)
	}
	if !contains(body, "NO_ACTIVE_DEVICE") {
		t.Fatalf("body missing reason: %q", body)
	}
	if contains(body, "set repeat failed") {
		t.Fatalf("body should not contain the wrapped action string: %q", body)
	}
}
