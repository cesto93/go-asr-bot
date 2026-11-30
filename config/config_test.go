package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func unsetenv(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if value, ok := os.LookupEnv(key); ok {
			if err := os.Unsetenv(key); err != nil {
				t.Fatalf("unset %s: %v", key, err)
			}
			t.Cleanup(func() { os.Setenv(key, value) })
		}
	}
}

func TestConfigPath(t *testing.T) {
	t.Run("env override", func(t *testing.T) {
		t.Setenv("CONFIG_PATH", "/tmp/custom/config.yaml")
		if got := ConfigPath(); got != "/tmp/custom/config.yaml" {
			t.Fatalf("ConfigPath() = %q", got)
		}
	})

	t.Run("default", func(t *testing.T) {
		unsetenv(t, "CONFIG_PATH")
		if got, want := ConfigPath(), filepath.Join(DataDir, "config.yaml"); got != want {
			t.Fatalf("ConfigPath() = %q, want %q", got, want)
		}
	})
}

func TestModelsDir(t *testing.T) {
	t.Run("env override", func(t *testing.T) {
		t.Setenv("MODELS_DIR", "/tmp/custom/models")
		if got := ModelsDir(); got != "/tmp/custom/models" {
			t.Fatalf("ModelsDir() = %q", got)
		}
	})

	t.Run("default", func(t *testing.T) {
		unsetenv(t, "MODELS_DIR")
		if got, want := ModelsDir(), filepath.Join(DataDir, "models"); got != want {
			t.Fatalf("ModelsDir() = %q, want %q", got, want)
		}
	})
}

func TestLoadDefaults(t *testing.T) {
	unsetenv(t,
		"LOG_LEVEL", "USER_ID", "ASR_LANGUAGE", "ASR_DEFAULT_MODEL",
		"CRISPASR_THREADS", "TELEGRAM_BOT_TOKEN",
	)
	t.Setenv("CONFIG_PATH", filepath.Join(t.TempDir(), "missing.yaml"))
	t.Setenv("MODELS_DIR", "/tmp/test-models")

	cfg := Load()

	if cfg.TelegramToken != "" {
		t.Errorf("TelegramToken = %q, want empty", cfg.TelegramToken)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("LogLevel = %q, want info", cfg.LogLevel)
	}
	if cfg.UserID != 0 {
		t.Errorf("UserID = %d, want 0", cfg.UserID)
	}
	if cfg.Language != "" {
		t.Errorf("Language = %q, want empty", cfg.Language)
	}
	if cfg.DefaultModel != "parakeet-tdt-0.6b-v3-q4_k" {
		t.Errorf("DefaultModel = %q", cfg.DefaultModel)
	}
	if cfg.CrispasrThreads != 4 {
		t.Errorf("CrispasrThreads = %d, want 4", cfg.CrispasrThreads)
	}
	if cfg.ModelsDir != "/tmp/test-models" {
		t.Errorf("ModelsDir = %q, want /tmp/test-models", cfg.ModelsDir)
	}
	if cfg.Debug() {
		t.Error("Debug() = true, want false")
	}
}

func TestLoadPrecedence(t *testing.T) {
	unsetenv(t,
		"LOG_LEVEL", "USER_ID", "ASR_LANGUAGE", "ASR_DEFAULT_MODEL",
		"CRISPASR_THREADS", "TELEGRAM_BOT_TOKEN",
	)

	path := filepath.Join(t.TempDir(), "config.yaml")
	yaml := strings.Join([]string{
		"log_level: warn",
		"user_id: 5",
		"language: de",
		"default_model: cohere-transcribe-f16",
		"crispasr_threads: 8",
		"telegram_token: from-file",
	}, "\n")
	if err := os.WriteFile(path, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_PATH", path)

	t.Run("file overrides defaults", func(t *testing.T) {
		cfg := Load()
		if cfg.LogLevel != "warn" || cfg.UserID != 5 || cfg.Language != "de" {
			t.Fatalf("unexpected config: %+v", cfg)
		}
		if cfg.DefaultModel != "cohere-transcribe-f16" {
			t.Fatalf("DefaultModel = %q", cfg.DefaultModel)
		}
		if cfg.CrispasrThreads != 8 {
			t.Fatalf("CrispasrThreads = %d", cfg.CrispasrThreads)
		}
		if cfg.TelegramToken != "from-file" {
			t.Fatalf("TelegramToken = %q", cfg.TelegramToken)
		}
	})

	t.Run("env overrides file", func(t *testing.T) {
		t.Setenv("LOG_LEVEL", "debug")
		t.Setenv("ASR_LANGUAGE", "fr")
		t.Setenv("TELEGRAM_BOT_TOKEN", "from-env")
		t.Setenv("CRISPASR_THREADS", "2")

		cfg := Load()
		if cfg.LogLevel != "debug" || !cfg.Debug() {
			t.Fatalf("LogLevel = %q", cfg.LogLevel)
		}
		if cfg.Language != "fr" {
			t.Fatalf("Language = %q", cfg.Language)
		}
		if cfg.TelegramToken != "from-env" {
			t.Fatalf("TelegramToken = %q", cfg.TelegramToken)
		}
		if cfg.CrispasrThreads != 2 {
			t.Fatalf("CrispasrThreads = %d", cfg.CrispasrThreads)
		}
		if cfg.UserID != 5 {
			t.Fatalf("UserID = %d, want file value 5", cfg.UserID)
		}
	})
}

func TestSaveRoundTrip(t *testing.T) {
	unsetenv(t,
		"LOG_LEVEL", "USER_ID", "ASR_LANGUAGE", "ASR_DEFAULT_MODEL",
		"CRISPASR_THREADS", "TELEGRAM_BOT_TOKEN",
	)
	path := filepath.Join(t.TempDir(), "nested", "config.yaml")
	t.Setenv("CONFIG_PATH", path)

	want := &Config{
		TelegramToken:   "token",
		LogLevel:        "debug",
		UserID:          42,
		Language:        "it",
		DefaultModel:    "parakeet-tdt-0.6b-v3-q8_0",
		CrispasrThreads: 6,
	}
	if err := Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat saved config: %v", err)
	}
	if mode := fi.Mode().Perm(); mode != 0600 {
		t.Fatalf("saved config mode = %o, want 600", mode)
	}

	got := Load()
	if got.TelegramToken != want.TelegramToken ||
		got.LogLevel != want.LogLevel ||
		got.UserID != want.UserID ||
		got.Language != want.Language ||
		got.DefaultModel != want.DefaultModel ||
		got.CrispasrThreads != want.CrispasrThreads {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", got, want)
	}
}
