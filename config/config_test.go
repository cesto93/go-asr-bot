package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

var splitEnvKeys = []string{
	"LOG_LEVEL", "USER_ID", "ASR_LANGUAGE", "ASR_DEFAULT_MODEL",
	"CRISPASR_THREADS", "TELEGRAM_BOT_TOKEN", "DEBUG",
	"CONFIG_PATH", "DYNAMIC_CONFIG_PATH",
}

func unsetSplitEnv(t *testing.T) {
	t.Helper()
	unsetenv(t, splitEnvKeys...)
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestStaticConfigPath(t *testing.T) {
	t.Run("env override", func(t *testing.T) {
		t.Setenv("CONFIG_PATH", "/tmp/custom/config.yaml")
		if got := StaticConfigPath(); got != "/tmp/custom/config.yaml" {
			t.Fatalf("StaticConfigPath() = %q", got)
		}
		if got := ConfigPath(); got != "/tmp/custom/config.yaml" {
			t.Fatalf("ConfigPath() = %q", got)
		}
	})

	t.Run("default", func(t *testing.T) {
		unsetenv(t, "CONFIG_PATH")
		if got, want := StaticConfigPath(), filepath.Join(DataDir, "config.yaml"); got != want {
			t.Fatalf("StaticConfigPath() = %q, want %q", got, want)
		}
	})
}

func TestDynamicConfigPath(t *testing.T) {
	t.Run("env override", func(t *testing.T) {
		t.Setenv("DYNAMIC_CONFIG_PATH", "/tmp/custom/state.yaml")
		if got := DynamicConfigPath(); got != "/tmp/custom/state.yaml" {
			t.Fatalf("DynamicConfigPath() = %q", got)
		}
	})

	t.Run("sibling of CONFIG_PATH", func(t *testing.T) {
		unsetenv(t, "DYNAMIC_CONFIG_PATH")
		t.Setenv("CONFIG_PATH", "/tmp/custom/config.yaml")
		if got, want := DynamicConfigPath(), "/tmp/custom/state.yaml"; got != want {
			t.Fatalf("DynamicConfigPath() = %q, want %q", got, want)
		}
	})

	t.Run("default", func(t *testing.T) {
		unsetenv(t, "DYNAMIC_CONFIG_PATH", "CONFIG_PATH")
		if got, want := DynamicConfigPath(), filepath.Join(DataDir, "state.yaml"); got != want {
			t.Fatalf("DynamicConfigPath() = %q, want %q", got, want)
		}
	})
}

func TestLoadDefaults(t *testing.T) {
	unsetSplitEnv(t)
	dir := t.TempDir()
	t.Setenv("CONFIG_PATH", filepath.Join(dir, "config.yaml"))
	t.Setenv("DYNAMIC_CONFIG_PATH", filepath.Join(dir, "state.yaml"))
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
	unsetSplitEnv(t)
	dir := t.TempDir()
	staticPath := filepath.Join(dir, "config.yaml")
	dynamicPath := filepath.Join(dir, "state.yaml")
	t.Setenv("CONFIG_PATH", staticPath)
	t.Setenv("DYNAMIC_CONFIG_PATH", dynamicPath)

	writeTestFile(t, staticPath, strings.Join([]string{
		"log_level: warn",
		"user_id: 5",
		"language: de",
		"default_model: cohere-transcribe-f16",
		"crispasr_threads: 8",
		"telegram_token: from-file",
	}, "\n"))
	writeTestFile(t, dynamicPath, strings.Join([]string{
		"language: fr",
		"default_model: parakeet-tdt-0.6b-v3-q8_0",
		"log_level: debug",
		"user_id: 99",
		"crispasr_threads: 1",
	}, "\n"))

	t.Run("static and dynamic files", func(t *testing.T) {
		cfg := Load()
		if cfg.LogLevel != "warn" || cfg.UserID != 5 || cfg.CrispasrThreads != 8 {
			t.Fatalf("static values not loaded: %+v", cfg)
		}
		if cfg.Language != "fr" || cfg.DefaultModel != "parakeet-tdt-0.6b-v3-q8_0" {
			t.Fatalf("dynamic values did not win: %+v", cfg)
		}
		if cfg.TelegramToken != "" {
			t.Fatalf("TelegramToken = %q, want empty (file token must be ignored)", cfg.TelegramToken)
		}
	})

	t.Run("env overrides only the token", func(t *testing.T) {
		t.Setenv("LOG_LEVEL", "debug")
		t.Setenv("USER_ID", "7")
		t.Setenv("ASR_LANGUAGE", "it")
		t.Setenv("ASR_DEFAULT_MODEL", "cohere-transcribe-q4_k")
		t.Setenv("CRISPASR_THREADS", "2")
		t.Setenv("TELEGRAM_BOT_TOKEN", "from-env")

		cfg := Load()
		if cfg.LogLevel != "warn" || cfg.UserID != 5 || cfg.CrispasrThreads != 8 {
			t.Fatalf("env must not override static file: %+v", cfg)
		}
		if cfg.Language != "fr" || cfg.DefaultModel != "parakeet-tdt-0.6b-v3-q8_0" {
			t.Fatalf("env must not override dynamic file: %+v", cfg)
		}
		if cfg.TelegramToken != "from-env" {
			t.Fatalf("TelegramToken = %q, want from-env", cfg.TelegramToken)
		}
	})

	t.Run("legacy fallback when dynamic file is missing", func(t *testing.T) {
		if err := os.Remove(dynamicPath); err != nil {
			t.Fatal(err)
		}
		cfg := Load()
		if cfg.Language != "de" || cfg.DefaultModel != "cohere-transcribe-f16" {
			t.Fatalf("legacy values not used: %+v", cfg)
		}
	})

	t.Run("explicit empty language in dynamic file wins over legacy", func(t *testing.T) {
		writeTestFile(t, dynamicPath, "language: \"\"\n")
		cfg := Load()
		if cfg.Language != "" {
			t.Fatalf("Language = %q, want empty", cfg.Language)
		}
		if cfg.DefaultModel != "cohere-transcribe-f16" {
			t.Fatalf("DefaultModel = %q, want legacy fallback", cfg.DefaultModel)
		}
	})
}

func TestSaveDynamicRoundTrip(t *testing.T) {
	unsetSplitEnv(t)
	dir := t.TempDir()
	staticPath := filepath.Join(dir, "config.yaml")
	dynamicPath := filepath.Join(dir, "nested", "state.yaml")
	t.Setenv("CONFIG_PATH", staticPath)
	t.Setenv("DYNAMIC_CONFIG_PATH", dynamicPath)

	staticContent := "log_level: warn\nuser_id: 5\ncrispasr_threads: 3\n"
	writeTestFile(t, staticPath, staticContent)

	if err := SaveDynamic("it", "parakeet-tdt-0.6b-v3-q8_0"); err != nil {
		t.Fatalf("SaveDynamic: %v", err)
	}

	fi, err := os.Stat(dynamicPath)
	if err != nil {
		t.Fatalf("stat saved state file: %v", err)
	}
	if mode := fi.Mode().Perm(); mode != 0600 {
		t.Fatalf("saved state file mode = %o, want 600", mode)
	}

	data, err := os.ReadFile(dynamicPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"language: it", "default_model: parakeet-tdt-0.6b-v3-q8_0"} {
		if !strings.Contains(text, want) {
			t.Fatalf("state file does not contain %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"log_level", "user_id", "crispasr_threads", "telegram_token", "models"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("state file must not contain %q:\n%s", unwanted, text)
		}
	}

	after, err := os.ReadFile(staticPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != staticContent {
		t.Fatalf("static file was modified:\n got %q\nwant %q", after, staticContent)
	}

	cfg := Load()
	if cfg.Language != "it" || cfg.DefaultModel != "parakeet-tdt-0.6b-v3-q8_0" {
		t.Fatalf("round trip mismatch: %+v", cfg)
	}
	if cfg.LogLevel != "warn" || cfg.UserID != 5 || cfg.CrispasrThreads != 3 {
		t.Fatalf("static values changed after SaveDynamic: %+v", cfg)
	}

	if err := SaveDynamic("", "parakeet-tdt-0.6b-v3-q8_0"); err != nil {
		t.Fatalf("SaveDynamic clear: %v", err)
	}
	if got := Load().Language; got != "" {
		t.Fatalf("Language after clear = %q, want empty", got)
	}
}

func TestSaveDynamicEmptyModelUsesDefault(t *testing.T) {
	unsetSplitEnv(t)
	dir := t.TempDir()
	t.Setenv("CONFIG_PATH", filepath.Join(dir, "config.yaml"))
	t.Setenv("DYNAMIC_CONFIG_PATH", filepath.Join(dir, "state.yaml"))

	if err := SaveDynamic("en", ""); err != nil {
		t.Fatalf("SaveDynamic: %v", err)
	}
	if got := Load().DefaultModel; got != defaultModelVariant {
		t.Fatalf("DefaultModel = %q, want %q", got, defaultModelVariant)
	}
}

func TestWatchReloadsOnDynamicChange(t *testing.T) {
	unsetSplitEnv(t)
	dir := t.TempDir()
	staticPath := filepath.Join(dir, "config.yaml")
	dynamicPath := filepath.Join(dir, "state.yaml")
	t.Setenv("CONFIG_PATH", staticPath)
	t.Setenv("DYNAMIC_CONFIG_PATH", dynamicPath)
	writeTestFile(t, staticPath, "user_id: 1\n")
	writeTestFile(t, dynamicPath, "language: en\n")

	changed := make(chan *Config, 4)
	Watch(func(cfg *Config) { changed <- cfg })

	deadline := time.Now().Add(3 * time.Second)
	for {
		writeTestFile(t, dynamicPath, "language: de\n")
		select {
		case cfg := <-changed:
			if cfg.Language == "de" {
				return
			}
		case <-time.After(deadline.Sub(time.Now())):
			t.Fatal("watcher did not deliver reloaded config")
		}
		if time.Now().After(deadline) {
			t.Fatal("watcher did not deliver reloaded config")
		}
	}
}
