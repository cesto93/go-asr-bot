package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/joho/godotenv"
	"go.yaml.in/yaml/v3"
)

const DataDir = "/opt/go-asr-bot"

const defaultModelVariant = "parakeet-tdt-0.6b-v3-q4_k"

func StaticConfigPath() string {
	if p := os.Getenv("CONFIG_PATH"); p != "" {
		return p
	}
	return DataDir + "/config.yaml"
}

// ConfigPath is the legacy name for the static config path.
func ConfigPath() string {
	return StaticConfigPath()
}

func DynamicConfigPath() string {
	if p := os.Getenv("DYNAMIC_CONFIG_PATH"); p != "" {
		return p
	}
	if p := os.Getenv("CONFIG_PATH"); p != "" {
		return filepath.Join(filepath.Dir(p), "state.yaml")
	}
	return DataDir + "/state.yaml"
}

func ModelsDir() string {
	if d := os.Getenv("MODELS_DIR"); d != "" {
		return d
	}
	return DataDir + "/models"
}

func EnsureModelsDir() error {
	dir := ModelsDir()
	if err := os.MkdirAll(dir, 0775); err != nil {
		return fmt.Errorf("create models directory %s: %w", dir, err)
	}
	return nil
}

type Config struct {
	TelegramToken string
	LogLevel      string
	UserID        int64

	// Language hint for transcription (ISO 639-1, e.g. "en", "fr", "de")
	Language string

	// DefaultModel is the model variant used when no --model flag is given
	DefaultModel string

	// Models is the effective model registry: the built-in variants merged
	// with the "models" section of the static config file.
	Models map[string]ModelVariant

	CrispasrThreads int
	ModelsDir       string
}

type staticConfigFile struct {
	LogLevel        *string `yaml:"log_level"`
	UserID          *int64  `yaml:"user_id"`
	CrispasrThreads *int    `yaml:"crispasr_threads"`
	// Language and DefaultModel are legacy keys: still honoured as a
	// fallback when absent from the dynamic file (see Load).
	Language      *string `yaml:"language"`
	DefaultModel  *string `yaml:"default_model"`
	TelegramToken *string `yaml:"telegram_token"`
}

type dynamicConfigFile struct {
	Language     *string `yaml:"language"`
	DefaultModel *string `yaml:"default_model"`
}

var (
	warnIgnoredEnvOnce   sync.Once
	warnTokenInFileOnce  sync.Once
	watchDebounce        = 100 * time.Millisecond
	ignoredConfigEnvKeys = []string{"LOG_LEVEL", "USER_ID", "CRISPASR_THREADS", "ASR_LANGUAGE", "ASR_DEFAULT_MODEL", "DEBUG"}
)

func warnIgnoredConfigEnv() {
	warnIgnoredEnvOnce.Do(func() {
		var present []string
		for _, key := range ignoredConfigEnvKeys {
			if _, ok := os.LookupEnv(key); ok {
				present = append(present, key)
			}
		}
		if len(present) > 0 {
			slog.Warn("environment variables are ignored for config file keys; set them in config.yaml/state.yaml instead", "vars", strings.Join(present, ","))
		}
	})
}

func decodeConfigFile(path string, v any) {
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("failed to read config file", "path", path, "err", err)
		}
		return
	}
	if err := yaml.Unmarshal(data, v); err != nil {
		slog.Warn("failed to parse config file", "path", path, "err", err)
	}
}

func Load() *Config {
	godotenv.Load()
	warnIgnoredConfigEnv()

	var static staticConfigFile
	decodeConfigFile(StaticConfigPath(), &static)

	if static.TelegramToken != nil && *static.TelegramToken != "" {
		warnTokenInFileOnce.Do(func() {
			slog.Warn("telegram_token in static config file is ignored; set TELEGRAM_BOT_TOKEN in the environment", "path", StaticConfigPath())
		})
	}

	var dynamic dynamicConfigFile
	decodeConfigFile(DynamicConfigPath(), &dynamic)

	cfg := &Config{
		TelegramToken:   os.Getenv("TELEGRAM_BOT_TOKEN"),
		LogLevel:        "info",
		Language:        "",
		DefaultModel:    defaultModelVariant,
		CrispasrThreads: 4,
		ModelsDir:       ModelsDir(),
	}

	if static.LogLevel != nil {
		cfg.LogLevel = *static.LogLevel
	}
	if static.UserID != nil {
		cfg.UserID = *static.UserID
	}
	if static.CrispasrThreads != nil {
		cfg.CrispasrThreads = *static.CrispasrThreads
	}

	// Dynamic file wins per key; legacy keys in the static file are the
	// fallback for keys absent from the dynamic file. Pointer presence is
	// what matters: an explicit language: "" in state.yaml is a cleared
	// language and must not fall back.
	if dynamic.Language != nil {
		cfg.Language = *dynamic.Language
	} else if static.Language != nil {
		cfg.Language = *static.Language
	}
	if dynamic.DefaultModel != nil {
		cfg.DefaultModel = *dynamic.DefaultModel
	} else if static.DefaultModel != nil {
		cfg.DefaultModel = *static.DefaultModel
	}

	LoadModels()
	cfg.Models = ModelVariantsSnapshot()

	return cfg
}

func (c *Config) Debug() bool {
	return c.LogLevel == "debug"
}

// SaveDynamic persists only the dynamic keys (language, default model) to
// the state file. The static file is never written by the bot.
func SaveDynamic(language, defaultModel string) error {
	if strings.TrimSpace(defaultModel) == "" {
		defaultModel = defaultModelVariant
	}
	data, err := yaml.Marshal(dynamicConfigFile{Language: &language, DefaultModel: &defaultModel})
	if err != nil {
		return err
	}

	path := DynamicConfigPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0775); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func Watch(callback func(*Config)) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		slog.Warn("failed to watch config files", "err", err)
		return
	}

	staticPath := StaticConfigPath()
	dynamicPath := DynamicConfigPath()
	dirs := map[string]bool{
		filepath.Dir(staticPath):  true,
		filepath.Dir(dynamicPath): true,
	}
	watched := 0
	for dir := range dirs {
		if err := watcher.Add(dir); err != nil {
			slog.Warn("failed to watch config directory", "dir", dir, "err", err)
			continue
		}
		watched++
	}
	if watched == 0 {
		watcher.Close()
		return
	}

	staticBase := filepath.Base(staticPath)
	dynamicBase := filepath.Base(dynamicPath)

	go func() {
		defer watcher.Close()
		var timer *time.Timer
		var timerCh <-chan time.Time
		for {
			select {
			case ev, ok := <-watcher.Events:
				if !ok {
					return
				}
				base := filepath.Base(ev.Name)
				if base != staticBase && base != dynamicBase {
					continue
				}
				if !(ev.Op&fsnotify.Write != 0 || ev.Op&fsnotify.Create != 0 || ev.Op&fsnotify.Rename != 0 || ev.Op&fsnotify.Remove != 0) {
					continue
				}
				if timer != nil {
					timer.Stop()
				}
				timer = time.NewTimer(watchDebounce)
				timerCh = timer.C
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				slog.Warn("config watcher error", "err", err)
			case <-timerCh:
				timerCh = nil
				callback(Load())
			}
		}
	}()
}
