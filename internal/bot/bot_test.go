package bot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cesto93/go-asr-bot/config"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type stubEngine struct {
	lang string
}

func (e *stubEngine) Init() error                                      { return nil }
func (e *stubEngine) Close()                                           {}
func (e *stubEngine) Transcribe([]float32) (string, error)             { return "", nil }
func (e *stubEngine) TranscribeLang([]float32, string) (string, error) { return "", nil }
func (e *stubEngine) SampleRate() int                                  { return 16000 }
func (e *stubEngine) SetLanguage(lang string)                          { e.lang = lang }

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

func TestAuthorized(t *testing.T) {
	open := &Bot{authorizedUserID: 0}
	if !open.authorized(1) || !open.authorized(999) {
		t.Fatal("user ID 0 should allow every user")
	}

	restricted := &Bot{authorizedUserID: 42}
	if !restricted.authorized(42) {
		t.Fatal("configured user should be authorized")
	}
	if restricted.authorized(43) {
		t.Fatal("other users should not be authorized")
	}
}

func TestMessageType(t *testing.T) {
	tests := []struct {
		name string
		msg  *tgbotapi.Message
		want string
	}{
		{
			name: "command",
			msg: &tgbotapi.Message{
				Text:     "/status",
				Entities: []tgbotapi.MessageEntity{{Type: "bot_command", Offset: 0, Length: 7}},
			},
			want: "command:status",
		},
		{name: "voice", msg: &tgbotapi.Message{Voice: &tgbotapi.Voice{}}, want: "voice"},
		{name: "text", msg: &tgbotapi.Message{Text: "hello"}, want: "text"},
		{name: "unknown", msg: &tgbotapi.Message{}, want: "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := messageType(tt.msg); got != tt.want {
				t.Fatalf("messageType() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCurrentModelAndLanguage(t *testing.T) {
	b := &Bot{modelName: "parakeet-tdt-0.6b-v3-q4_k", cfg: &config.Config{Language: "it"}}
	if got := b.CurrentModel(); got != "parakeet-tdt-0.6b-v3-q4_k" {
		t.Fatalf("CurrentModel() = %q", got)
	}
	if got := b.CurrentLanguage(); got != "it" {
		t.Fatalf("CurrentLanguage() = %q", got)
	}

	empty := &Bot{}
	if got := empty.CurrentLanguage(); got != "" {
		t.Fatalf("CurrentLanguage() with nil cfg = %q", got)
	}
}

func TestSetModelRejectsUnknownModel(t *testing.T) {
	b := &Bot{}
	err := b.SetModel("does-not-exist")
	if err == nil || !strings.Contains(err.Error(), "unknown model") {
		t.Fatalf("SetModel() error = %v", err)
	}
}

func TestSetModelSingleFlight(t *testing.T) {
	b := &Bot{}
	b.switchMu.Lock()
	defer b.switchMu.Unlock()

	err := b.SetModel("cohere-transcribe-f16")
	if err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("SetModel() error = %v", err)
	}
}

func TestSetModelNoopWhenActive(t *testing.T) {
	const name = "cohere-transcribe-f16"
	b := &Bot{modelName: name, engine: &stubEngine{}}

	if err := b.SetModel(name); err != nil {
		t.Fatalf("SetModel(%q) = %v, want nil", name, err)
	}
}

func TestSetLanguageUpdatesEngineAndPersists(t *testing.T) {
	unsetenv(t, "ASR_LANGUAGE", "LOG_LEVEL", "USER_ID", "ASR_DEFAULT_MODEL", "CRISPASR_THREADS", "TELEGRAM_BOT_TOKEN")
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("CONFIG_PATH", path)

	engine := &stubEngine{}
	b := &Bot{cfg: &config.Config{LogLevel: "info"}, engine: engine}

	if err := b.SetLanguage("it"); err != nil {
		t.Fatalf("SetLanguage: %v", err)
	}
	if engine.lang != "it" {
		t.Fatalf("engine language = %q, want it", engine.lang)
	}
	if b.CurrentLanguage() != "it" {
		t.Fatalf("CurrentLanguage() = %q", b.CurrentLanguage())
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	if !strings.Contains(string(data), "language: it") {
		t.Fatalf("saved config does not contain language: %s", data)
	}
}

func TestSetLanguageWithoutConfig(t *testing.T) {
	b := &Bot{}
	err := b.SetLanguage("it")
	if err == nil || !strings.Contains(err.Error(), "config not loaded") {
		t.Fatalf("SetLanguage() error = %v", err)
	}
}

func TestReloadUpdatesConfigAndEngine(t *testing.T) {
	unsetenv(t, "ASR_LANGUAGE", "LOG_LEVEL", "USER_ID", "ASR_DEFAULT_MODEL", "CRISPASR_THREADS", "TELEGRAM_BOT_TOKEN")

	path := filepath.Join(t.TempDir(), "config.yaml")
	yaml := "user_id: 99\nlanguage: de\n"
	if err := os.WriteFile(path, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_PATH", path)

	engine := &stubEngine{}
	b := &Bot{cfg: &config.Config{}, engine: engine}

	b.Reload()

	if b.authorizedUserID != 99 {
		t.Fatalf("authorizedUserID = %d, want 99", b.authorizedUserID)
	}
	if got := b.CurrentLanguage(); got != "de" {
		t.Fatalf("CurrentLanguage() = %q, want de", got)
	}
	if engine.lang != "de" {
		t.Fatalf("engine language = %q, want de", engine.lang)
	}
}
