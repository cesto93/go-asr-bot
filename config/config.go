package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/fsnotify/fsnotify"
	"github.com/joho/godotenv"
	"github.com/spf13/viper"
)

const DataDir = "/opt/go-asr-bot"

func ConfigPath() string {
	if p := os.Getenv("CONFIG_PATH"); p != "" {
		return p
	}
	return DataDir + "/config.yaml"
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
	// with the "models" section of the config file. Save writes it back so the
	// mapping stays editable from config.yaml.
	Models map[string]ModelVariant

	CrispasrThreads int
	ModelsDir       string
}

func Load() *Config {
	godotenv.Load()

	v := viper.New()
	v.SetConfigFile(ConfigPath())
	v.SetConfigType("yaml")

	v.SetDefault("log_level", "info")
	v.SetDefault("user_id", 0)
	v.SetDefault("language", "")
	v.SetDefault("default_model", "parakeet-tdt-0.6b-v3-q4_k")
	v.SetDefault("crispasr_threads", 4)

	v.BindEnv("log_level", "LOG_LEVEL")
	v.BindEnv("user_id", "USER_ID")
	v.BindEnv("language", "ASR_LANGUAGE")
	v.BindEnv("default_model", "ASR_DEFAULT_MODEL")
	v.BindEnv("crispasr_threads", "CRISPASR_THREADS")
	v.BindEnv("telegram_token", "TELEGRAM_BOT_TOKEN")

	v.ReadInConfig()

	LoadModels()

	return &Config{
		TelegramToken:   v.GetString("telegram_token"),
		LogLevel:        v.GetString("log_level"),
		UserID:          v.GetInt64("user_id"),
		Language:        v.GetString("language"),
		DefaultModel:    v.GetString("default_model"),
		Models:          ModelVariantsSnapshot(),
		CrispasrThreads: v.GetInt("crispasr_threads"),
		ModelsDir:       ModelsDir(),
	}
}

func (c *Config) Debug() bool {
	return c.LogLevel == "debug"
}

func Save(cfg *Config) error {
	v := viper.New()
	v.SetConfigFile(ConfigPath())
	v.SetConfigType("yaml")

	v.Set("log_level", cfg.LogLevel)
	v.Set("user_id", cfg.UserID)
	v.Set("language", cfg.Language)
	v.Set("default_model", cfg.DefaultModel)
	v.Set("crispasr_threads", cfg.CrispasrThreads)
	v.Set("telegram_token", cfg.TelegramToken)

	models := cfg.Models
	if models == nil {
		models = ModelVariantsSnapshot()
	}
	v.Set("models", models)

	if err := os.MkdirAll(filepath.Dir(ConfigPath()), 0775); err != nil {
		return err
	}

	if err := v.WriteConfig(); err != nil {
		return err
	}
	return os.Chmod(ConfigPath(), 0600)
}

func Watch(callback func(*Config)) {
	v := viper.New()
	v.SetConfigFile(ConfigPath())
	v.SetConfigType("yaml")
	v.WatchConfig()
	v.OnConfigChange(func(_ fsnotify.Event) {
		callback(Load())
	})
}
