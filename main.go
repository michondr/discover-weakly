package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/michondr/spotify-discover-weekly-sync/internal/config"
	"github.com/michondr/spotify-discover-weekly-sync/internal/health"
	"github.com/michondr/spotify-discover-weekly-sync/internal/httpapi"
	"github.com/michondr/spotify-discover-weekly-sync/internal/spotify"
	"github.com/michondr/spotify-discover-weekly-sync/internal/store"
	syncpkg "github.com/michondr/spotify-discover-weekly-sync/internal/sync"
)

//go:embed all:web
var webFS embed.FS

func main() {
	healthcheck := flag.Bool("healthcheck", false, "probe the local /health endpoint and exit 0/1 (used by Docker HEALTHCHECK)")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel()}))
	slog.SetDefault(logger)

	if *healthcheck {
		os.Exit(runHealthProbe())
	}

	if err := run(logger); err != nil {
		logger.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger.Info("configuration loaded",
		"timezone", cfg.Timezone,
		"check_interval", cfg.CheckInterval.String(),
		"discover_weekly_name", cfg.DiscoverWeeklyName,
		"listen_addr", cfg.ListenAddr,
	)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := openStoreWithRetry(ctx, cfg.DatabaseURL, logger)
	if err != nil {
		return err
	}
	defer st.Close()

	app := spotify.NewApp(cfg.ClientID, cfg.ClientSecret, logger)
	// Persist rotated refresh tokens so users stay logged in across restarts.
	app.OnTokenRotated = func(oldToken, newToken string) {
		rotCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := st.RotateRefreshToken(rotCtx, oldToken, newToken); err != nil {
			logger.Error("persisting rotated refresh token failed", "error", err)
		}
	}

	syncer := syncpkg.New(app, st, logger, cfg.Location, cfg.DiscoverWeeklyName, cfg.DiscoverWeeklyID)

	secret := []byte(cfg.SessionSecret)
	if len(secret) == 0 {
		// Stable fallback so sessions survive restarts without extra config.
		sum := sha256.Sum256([]byte("weakly-session:" + cfg.ClientSecret))
		secret = sum[:]
	}

	web, err := fs.Sub(webFS, "web")
	if err != nil {
		return fmt.Errorf("embed web files: %w", err)
	}

	mux := http.NewServeMux()
	mux.Handle("GET /health", health.New(st, logger, 30*time.Second))
	httpapi.New(app, st, syncer, logger, cfg.RedirectURL, secret, web).Register(mux)

	srv := &http.Server{Addr: cfg.ListenAddr, Handler: mux}
	go func() {
		logger.Info("http server listening", "addr", cfg.ListenAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("http server error", "error", err)
		}
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	// Run once on startup, then on the configured interval. The sync is
	// idempotent, so running several times a day is harmless.
	runOnce := func() {
		passCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		if err := syncer.Run(passCtx); err != nil {
			logger.Error("sync pass failed", "error", err)
		}
	}

	runOnce()

	ticker := time.NewTicker(cfg.CheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			logger.Info("shutting down", "reason", ctx.Err())
			return nil
		case <-ticker.C:
			runOnce()
		}
	}
}

// openStoreWithRetry keeps trying for a while so the app comes up cleanly even
// when Postgres in the same compose stack is still starting.
func openStoreWithRetry(ctx context.Context, dsn string, logger *slog.Logger) (*store.Store, error) {
	deadline := time.Now().Add(60 * time.Second)
	for {
		st, err := store.Open(ctx, dsn)
		if err == nil {
			return st, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, fmt.Errorf("connect to postgres: %w", err)
		}
		logger.Warn("postgres not ready yet, retrying", "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// runHealthProbe is the entrypoint for `--healthcheck`: it GETs the local
// /health endpoint and maps the result to an exit code for Docker.
func runHealthProbe() int {
	addr := strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
	if addr == "" {
		addr = strings.TrimSpace(os.Getenv("HEALTH_ADDR"))
	}
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid LISTEN_ADDR:", err)
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}

	httpClient := &http.Client{Timeout: 10 * time.Second}
	resp, err := httpClient.Get(fmt.Sprintf("http://%s/health", net.JoinHostPort(host, port)))
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck request failed:", err)
		return 1
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "unhealthy: %s: %s\n", resp.Status, strings.TrimSpace(string(body)))
		return 1
	}
	return 0
}

func logLevel() slog.Level {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LOG_LEVEL"))) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
