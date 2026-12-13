package config

import "testing"

// clearEnv neutralises any NEXUS_* variables inherited from the environment.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"NEXUS_ADDR", "NEXUS_DB", "NEXUS_SEED", "NEXUS_LOG_LEVEL", "NEXUS_STATIC_DIR",
	} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != DefaultAddr {
		t.Errorf("Addr = %q, want %q", cfg.Addr, DefaultAddr)
	}
	if cfg.DBPath != DefaultDBPath {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, DefaultDBPath)
	}
	if !cfg.Seed {
		t.Error("Seed = false, want true")
	}
	if cfg.LogLevel != DefaultLogLevel {
		t.Errorf("LogLevel = %q, want %q", cfg.LogLevel, DefaultLogLevel)
	}
	if cfg.StaticDir != "" {
		t.Errorf("StaticDir = %q, want empty", cfg.StaticDir)
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	clearEnv(t)
	t.Setenv("NEXUS_ADDR", "127.0.0.1:9999")
	t.Setenv("NEXUS_DB", "/tmp/custom.db")
	t.Setenv("NEXUS_SEED", "false")
	t.Setenv("NEXUS_LOG_LEVEL", "DEBUG")
	t.Setenv("NEXUS_STATIC_DIR", "/srv/static")

	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9999" {
		t.Errorf("Addr = %q", cfg.Addr)
	}
	if cfg.DBPath != "/tmp/custom.db" {
		t.Errorf("DBPath = %q", cfg.DBPath)
	}
	if cfg.Seed {
		t.Error("Seed = true, want false")
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("LogLevel = %q, want normalised lowercase", cfg.LogLevel)
	}
	if cfg.StaticDir != "/srv/static" {
		t.Errorf("StaticDir = %q", cfg.StaticDir)
	}
}

func TestLoadFlagBeatsEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv("NEXUS_ADDR", "127.0.0.1:9999")
	cfg, err := Load([]string{"-addr", ":1234"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != ":1234" {
		t.Errorf("Addr = %q, want flag value :1234", cfg.Addr)
	}
}

func TestLoadInvalidLogLevel(t *testing.T) {
	clearEnv(t)
	t.Setenv("NEXUS_LOG_LEVEL", "verbose")
	if _, err := Load(nil); err == nil {
		t.Fatal("expected error for invalid log level")
	}
}

func TestLoadInvalidSeed(t *testing.T) {
	clearEnv(t)
	t.Setenv("NEXUS_SEED", "perhaps")
	if _, err := Load(nil); err == nil {
		t.Fatal("expected error for non-boolean seed value")
	}
}

func TestLoadRejectsEmptyAddr(t *testing.T) {
	clearEnv(t)
	if _, err := Load([]string{"-addr", "  "}); err == nil {
		t.Fatal("expected error for empty addr")
	}
}

// TestLoadResetFlag covers the -reset switch and its NEXUS_RESET fallback.
func TestLoadResetFlag(t *testing.T) {
	t.Setenv("NEXUS_RESET", "")
	cfg, err := Load([]string{"-db", "data/x.db"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Reset {
		t.Errorf("Reset = true by default; want false")
	}

	cfg, err = Load([]string{"-reset=true", "-db", "data/x.db"})
	if err != nil {
		t.Fatalf("Load(-reset): %v", err)
	}
	if !cfg.Reset {
		t.Errorf("Reset = false with -reset=true; want true")
	}

	t.Setenv("NEXUS_RESET", "true")
	cfg, err = Load([]string{"-db", "data/x.db"})
	if err != nil {
		t.Fatalf("Load(env): %v", err)
	}
	if !cfg.Reset {
		t.Errorf("Reset = false with NEXUS_RESET=true; want true")
	}

	if _, err := Load([]string{"-reset=maybe", "-db", "data/x.db"}); err == nil {
		t.Errorf("invalid -reset value accepted")
	}
}
