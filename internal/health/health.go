// Package health exposes an HTTP endpoint reporting whether the database is
// reachable. Results are cached briefly so frequent Docker healthchecks don't
// hammer it.
package health

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/michondr/spotify-discover-weekly-sync/internal/store"
)

// Pinger is the subset of the store used here.
type Pinger interface {
	Ping(ctx context.Context) error
}

var _ Pinger = (*store.Store)(nil)

// Handler serves /health with a short-lived cache.
type Handler struct {
	pinger Pinger
	logger *slog.Logger
	ttl    time.Duration

	mu        sync.Mutex
	checkedAt time.Time
	lastErr   error
}

// New builds a health handler. ttl is how long a check result is reused.
func New(p Pinger, logger *slog.Logger, ttl time.Duration) *Handler {
	return &Handler{pinger: p, logger: logger, ttl: ttl}
}

func (h *Handler) check(ctx context.Context) error {
	h.mu.Lock()
	if time.Since(h.checkedAt) < h.ttl {
		err := h.lastErr
		h.mu.Unlock()
		return err
	}
	h.mu.Unlock()

	err := h.pinger.Ping(ctx)

	h.mu.Lock()
	h.checkedAt = time.Now()
	h.lastErr = err
	h.mu.Unlock()
	return err
}

// ServeHTTP implements the /health endpoint.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	err := h.check(ctx)
	w.Header().Set("Content-Type", "application/json")

	resp := map[string]any{"database_reachable": err == nil}
	status := http.StatusOK
	if err != nil {
		resp["status"] = "unhealthy"
		resp["error"] = err.Error()
		status = http.StatusServiceUnavailable
		h.logger.Warn("health check failed", "error", err)
	} else {
		resp["status"] = "ok"
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}
