// Package config loads and validates NEXUS runtime configuration from
// command-line flags and environment variables.
package config

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the typed, fully resolved runtime configuration.
type Config struct {
	// Addr is the TCP address the HTTP server listens on (e.g. ":8080").
	Addr string
	// DBPath is the path to the SQLite database file.
	DBPath string
	// Seed enables loading of demonstration data at startup.
	Seed bool
	// LogLevel is one of debug, info, warn, error.
	LogLevel string
	// StaticDir optionally overrides the embedded static assets directory
	// (development convenience). Empty means "use embedded assets".
	StaticDir string
	// SessionTTL is how long an administrator session stays valid.
	SessionTTL time.Duration
	// CookieSecure marks session cookies Secure; enable behind TLS.
	CookieSecure bool
	// Reset deletes the database file (and its WAL sidecars) before opening,
	// so the server always starts from a clean, freshly seeded store.
	Reset bool
}

// Default values used when neither a flag nor an environment variable is set.
const (
	DefaultAddr     = ":8080"
	DefaultDBPath   = "data/nexus.db"
	DefaultSeed     = "true"
	DefaultLogLevel = "info"
	// DefaultSessionTTL is the default administrator session lifetime.
	DefaultSessionTTL = 12 * time.Hour
)

// validLogLevels is the set of accepted NEXUS_LOG_LEVEL values.
var validLogLevels = map[string]bool{
	"debug": true,
	"info":  true,
	"warn":  true,
	"error": true,
}

// Load builds a Config by parsing args (e.g. os.Args[1:]) with flags that
// fall back to environment variables and finally to defaults. Flags win over
// environment variables, which win over defaults.
func Load(args []string) (Config, error) {
	envOr := func(env, fallback string) string {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
		return fallback
	}

	fs := flag.NewFlagSet("nexus", flag.ContinueOnError)
	addr := fs.String("addr", envOr("NEXUS_ADDR", DefaultAddr), "listen address (env NEXUS_ADDR)")
	dbPath := fs.String("db", envOr("NEXUS_DB", DefaultDBPath), "sqlite database path (env NEXUS_DB)")
	seed := fs.String("seed", envOr("NEXUS_SEED", DefaultSeed), "load demo seed data (env NEXUS_SEED)")
	logLevel := fs.String("log-level", envOr("NEXUS_LOG_LEVEL", DefaultLogLevel), "log level: debug|info|warn|error (env NEXUS_LOG_LEVEL)")
	staticDir := fs.String("static-dir", envOr("NEXUS_STATIC_DIR", ""), "override embedded static assets dir (env NEXUS_STATIC_DIR)")
	sessionTTL := fs.String("session-ttl", envOr("NEXUS_SESSION_TTL", DefaultSessionTTL.String()), "administrator session lifetime, e.g. 12h (env NEXUS_SESSION_TTL)")
	cookieSecure := fs.String("cookie-secure", envOr("NEXUS_COOKIE_SECURE", "false"), "mark session cookies Secure (env NEXUS_COOKIE_SECURE)")
	reset := fs.String("reset", envOr("NEXUS_RESET", "false"), "delete the database before start-up (env NEXUS_RESET)")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}

	seedBool, err := strconv.ParseBool(*seed)
	if err != nil {
		return Config{}, fmt.Errorf("invalid seed value %q: expected a boolean", *seed)
	}

	lvl := strings.ToLower(strings.TrimSpace(*logLevel))
	if !validLogLevels[lvl] {
		return Config{}, fmt.Errorf("invalid log level %q: expected one of debug, info, warn, error", *logLevel)
	}

	addrVal := strings.TrimSpace(*addr)
	if addrVal == "" {
		return Config{}, errors.New("listen address must not be empty")
	}
	dbVal := strings.TrimSpace(*dbPath)
	if dbVal == "" {
		return Config{}, errors.New("database path must not be empty")
	}

	ttl, err := parseDuration(*sessionTTL)
	if err != nil {
		return Config{}, fmt.Errorf("invalid session ttl %q: %w", *sessionTTL, err)
	}
	if ttl < time.Minute || ttl > 30*24*time.Hour {
		return Config{}, fmt.Errorf("session ttl must be between 1m and 720h, got %s", ttl)
	}
	secure, err := parseBool(*cookieSecure)
	if err != nil {
		return Config{}, fmt.Errorf("invalid cookie-secure value %q: %w", *cookieSecure, err)
	}
	resetFlag, err := parseBool(*reset)
	if err != nil {
		return Config{}, fmt.Errorf("invalid reset value %q: %w", *reset, err)
	}

	return Config{
		Addr:         addrVal,
		DBPath:       dbVal,
		Seed:         seedBool,
		LogLevel:     lvl,
		StaticDir:    strings.TrimSpace(*staticDir),
		SessionTTL:   ttl,
		CookieSecure: secure,
		Reset:        resetFlag,
	}, nil
}

// parseDuration accepts Go duration syntax ("12h") or a bare number of hours.
func parseDuration(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, errors.New("empty value")
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d, nil
	}
	if hours, err := strconv.ParseFloat(v, 64); err == nil {
		return time.Duration(hours * float64(time.Hour)), nil
	}
	return 0, errors.New("expected a duration such as 12h")
}

// parseBool is strconv.ParseBool with a helpful error for the common typos.
func parseBool(v string) (bool, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "1", "t", "true", "yes", "on":
		return true, nil
	case "0", "f", "false", "no", "off":
		return false, nil
	}
	return false, errors.New("expected a boolean such as true or false")
}
