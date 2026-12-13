// Command nexus is the single NEXUS binary: it loads configuration, opens
// the SQLite database, seeds demo data when requested and serves the web
// application with graceful shutdown.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"nexus/internal/config"
	"nexus/internal/store"
	"nexus/internal/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "nexus:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		return err
	}
	setupLogging(cfg.LogLevel)
	slog.Info("starting nexus",
		"addr", cfg.Addr, "db", cfg.DBPath, "seed", cfg.Seed,
		"log_level", cfg.LogLevel)

	if cfg.Reset {
		if err := store.RemoveDatabase(cfg.DBPath); err != nil {
			return fmt.Errorf("reset database: %w", err)
		}
		slog.Info("database reset", "path", cfg.DBPath)
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	// Load demonstration data when requested and the database is empty.
	// Seeding is idempotent: an already populated database is untouched.
	if cfg.Seed {
		didSeed, err := st.SeedIfEmpty(context.Background())
		if err != nil {
			return fmt.Errorf("seed database: %w", err)
		}
		if didSeed {
			slog.Info("demo data seeded (categories, products, orders, admin)")
		} else {
			slog.Debug("database already populated; skipping seed")
		}
	}

	// Graceful shutdown on SIGINT/SIGTERM with a 10s drain. The same context
	// stops the background session janitor.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	app := web.NewServer(cfg, st)

	// Background janitor: deletes expired administrator/customer session rows
	// on a ticker and once more during shutdown.
	go app.Janitor().Start(ctx)

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case <-ctx.Done():
		slog.Info("shutdown signal received, draining")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown: %w", err)
		}
		// Drain the buffered product-view recorder before the database closes.
		if err := app.Close(); err != nil {
			slog.Warn("flushing analytics on shutdown", "err", err)
		}
		slog.Info("server stopped cleanly")
		return <-errCh // nil once ListenAndServe returns ErrServerClosed
	}
}

func setupLogging(level string) {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	h := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})
	slog.SetDefault(slog.New(h))
}
