package main

import (
	"context"
	"flag"
	"fmt"
	"io"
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
	"github.com/michondr/spotify-discover-weekly-sync/internal/mailer"
	"github.com/michondr/spotify-discover-weekly-sync/internal/spotify"
	syncpkg "github.com/michondr/spotify-discover-weekly-sync/internal/sync"
)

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
		"playlist_prefix", cfg.PlaylistPrefix,
		"health_addr", cfg.HealthAddr,
		"email_enabled", cfg.EmailEnabled(),
	)

	client := spotify.New(cfg.ClientID, cfg.ClientSecret, cfg.RefreshToken, logger)

	var m *mailer.Mailer
	if cfg.EmailEnabled() {
		m = mailer.New(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPassword, cfg.MailFrom, cfg.MailTo)
	} else {
		logger.Warn("SMTP not fully configured; email notifications are disabled")
	}

	syncer := syncpkg.New(client, m, logger, cfg.Location, cfg.DiscoverWeeklyName, cfg.PlaylistPrefix)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// HTTP health server.
	mux := http.NewServeMux()
	mux.Handle("/health", health.New(client, logger, 30*time.Second))
	srv := &http.Server{Addr: cfg.HealthAddr, Handler: mux}
	go func() {
		logger.Info("health server listening", "addr", cfg.HealthAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("health server error", "error", err)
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
		passCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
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

// runHealthProbe is the entrypoint for `--healthcheck`: it GETs the local
// /health endpoint and maps the result to an exit code for Docker.
func runHealthProbe() int {
	addr := strings.TrimSpace(os.Getenv("HEALTH_ADDR"))
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid HEALTH_ADDR:", err)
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
