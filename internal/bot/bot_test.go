package bot

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cesto93/go-asr-bot/config"
	"github.com/cesto93/go-asr-bot/internal/asr"
	"github.com/cesto93/go-asr-bot/internal/handlers"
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
	dir := t.TempDir()
	staticPath := filepath.Join(dir, "config.yaml")
	statePath := filepath.Join(dir, "state.yaml")
	t.Setenv("CONFIG_PATH", staticPath)
	t.Setenv("DYNAMIC_CONFIG_PATH", statePath)

	engine := &stubEngine{}
	b := &Bot{cfg: &config.Config{LogLevel: "info", DefaultModel: "parakeet-tdt-0.6b-v3-q4_k"}, engine: engine}

	if err := b.SetLanguage("it"); err != nil {
		t.Fatalf("SetLanguage: %v", err)
	}
	if engine.lang != "it" {
		t.Fatalf("engine language = %q, want it", engine.lang)
	}
	if b.CurrentLanguage() != "it" {
		t.Fatalf("CurrentLanguage() = %q", b.CurrentLanguage())
	}

	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read saved state file: %v", err)
	}
	if !strings.Contains(string(data), "language: it") {
		t.Fatalf("state file does not contain language: %s", data)
	}
	if _, err := os.Stat(staticPath); !os.IsNotExist(err) {
		t.Fatalf("static file must not be written by SetLanguage, stat err = %v", err)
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

	dir := t.TempDir()
	staticPath := filepath.Join(dir, "config.yaml")
	statePath := filepath.Join(dir, "state.yaml")
	if err := os.WriteFile(staticPath, []byte("user_id: 99\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte("language: de\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_PATH", staticPath)
	t.Setenv("DYNAMIC_CONFIG_PATH", statePath)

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

	if err := os.WriteFile(statePath, []byte("language: \"\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b.Reload()
	if got := b.CurrentLanguage(); got != "" {
		t.Fatalf("CurrentLanguage() after clear = %q, want empty", got)
	}
	if engine.lang != "" {
		t.Fatalf("engine language after clear = %q, want empty", engine.lang)
	}
}

var errLoadFailed = errors.New("load failed")

func registerVariant(t *testing.T, name, body string) config.ModelVariant {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method == http.MethodHead {
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	v := config.ModelVariant{ModelFile: name + ".gguf", BaseURL: srv.URL, Backend: "crispasr"}
	config.RegisterModelVariant(name, v)
	t.Cleanup(func() { config.UnregisterModelVariant(name) })

	return v
}

func writeModelFile(t *testing.T, v config.ModelVariant, body string) string {
	t.Helper()

	path := filepath.Join(config.ModelsDir(), v.ModelFile, v.ModelFile)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSetModelTracksSwitchState(t *testing.T) {
	unsetenv(t, "DYNAMIC_CONFIG_PATH")
	t.Setenv("MODELS_DIR", t.TempDir())
	t.Setenv("CONFIG_PATH", filepath.Join(t.TempDir(), "config.yaml"))

	const target = "test-switch-target"
	v := registerVariant(t, target, "model")
	writeModelFile(t, v, "model")

	loaded := make(chan struct{})
	release := make(chan struct{})
	b := &Bot{
		cfg: &config.Config{Language: "it"},
		newEngine: func(*config.Config, string, string, string) (asr.Engine, error) {
			close(loaded)
			<-release
			return &stubEngine{}, nil
		},
	}
	b.handlers = handlers.New(nil, nil, b)

	done := make(chan error, 1)
	go func() { done <- b.SetModel(target) }()

	<-loaded
	if status := b.SwitchStatus(); !strings.Contains(status, target) || !strings.Contains(status, "loading") {
		t.Fatalf("SwitchStatus() = %q, want target and stage", status)
	}

	err := b.SetModel(target)
	if err == nil || !strings.Contains(err.Error(), "already in progress") || !strings.Contains(err.Error(), target) {
		t.Fatalf("SetModel() while switching = %v, want a busy error naming %s", err, target)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	if status := b.SwitchStatus(); status != "" {
		t.Fatalf("SwitchStatus() after the switch = %q, want empty", status)
	}
	if got := b.CurrentModel(); got != target {
		t.Fatalf("CurrentModel() = %q, want %q", got, target)
	}
	if !b.hasEngine() {
		t.Fatal("engine was not installed")
	}
}

func TestSetModelRestoresPreviousOnLoadFailure(t *testing.T) {
	unsetenv(t, "DYNAMIC_CONFIG_PATH")
	t.Setenv("MODELS_DIR", t.TempDir())
	t.Setenv("CONFIG_PATH", filepath.Join(t.TempDir(), "config.yaml"))

	const prev, target = "test-restore-prev", "test-restore-target"
	prevVariant := registerVariant(t, prev, "prev")
	targetVariant := registerVariant(t, target, "target")
	prevPath := writeModelFile(t, prevVariant, "prev")
	targetPath := writeModelFile(t, targetVariant, "target")

	previous := &stubEngine{}
	b := &Bot{modelName: prev, modelPath: prevPath, cfg: &config.Config{}, engine: previous}
	b.handlers = handlers.New(nil, previous, b)
	b.newEngine = func(_ *config.Config, modelPath, _, _ string) (asr.Engine, error) {
		if modelPath == targetPath {
			return nil, errLoadFailed
		}
		return &stubEngine{lang: "restored"}, nil
	}

	err := b.SetModel(target)
	if !errors.Is(err, errLoadFailed) {
		t.Fatalf("SetModel() error = %v, want %v", err, errLoadFailed)
	}
	if got := b.CurrentModel(); got != prev {
		t.Fatalf("CurrentModel() = %q, want the previous model %q", got, prev)
	}
	if !b.hasEngine() {
		t.Fatal("previous engine was not restored")
	}
}

func TestLoadWithTimeoutFreesSwitch(t *testing.T) {
	old := switchLoadTimeout
	switchLoadTimeout = 50 * time.Millisecond
	defer func() { switchLoadTimeout = old }()

	unsetenv(t, "DYNAMIC_CONFIG_PATH")
	t.Setenv("MODELS_DIR", t.TempDir())
	t.Setenv("CONFIG_PATH", filepath.Join(t.TempDir(), "config.yaml"))

	const hung, ok = "test-timeout-hung", "test-timeout-ok"
	hungVariant := registerVariant(t, hung, "hung")
	okVariant := registerVariant(t, ok, "ok")
	hungPath := writeModelFile(t, hungVariant, "hung")
	writeModelFile(t, okVariant, "ok")

	release := make(chan struct{})
	late := &stubEngine{}
	b := &Bot{cfg: &config.Config{}}
	b.handlers = handlers.New(nil, nil, b)
	b.newEngine = func(_ *config.Config, modelPath, _, _ string) (asr.Engine, error) {
		if modelPath == hungPath {
			<-release
			return late, nil
		}
		return &stubEngine{}, nil
	}

	err := b.SetModel(hung)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("SetModel hung = %v, want a timeout error", err)
	}
	if status := b.SwitchStatus(); status != "" {
		t.Fatalf("SwitchStatus after timeout = %q, want empty", status)
	}

	close(release)

	// A hung load must not block later model choices.
	if err := b.SetModel(ok); err != nil {
		t.Fatalf("SetModel after timeout: %v", err)
	}
	if got := b.CurrentModel(); got != ok {
		t.Fatalf("CurrentModel() = %q, want %q", got, ok)
	}
}

func TestSetModelRedownloadsTruncatedModel(t *testing.T) {
	unsetenv(t, "DYNAMIC_CONFIG_PATH")
	t.Setenv("MODELS_DIR", t.TempDir())
	t.Setenv("CONFIG_PATH", filepath.Join(t.TempDir(), "config.yaml"))

	const target = "test-truncated"
	v := registerVariant(t, target, "full-model-bytes")
	path := writeModelFile(t, v, "trunc")

	var calls int
	b := &Bot{
		cfg: &config.Config{},
		newEngine: func(*config.Config, string, string, string) (asr.Engine, error) {
			calls++
			if calls == 1 {
				return nil, errLoadFailed
			}
			return &stubEngine{}, nil
		},
	}
	b.handlers = handlers.New(nil, nil, b)

	if err := b.SetModel(target); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	if calls != 2 {
		t.Fatalf("engine factory called %d times, want 2", calls)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read repaired model: %v", err)
	}
	if string(data) != "full-model-bytes" {
		t.Fatalf("model file was not re-downloaded: %q", data)
	}
	if got := b.CurrentModel(); got != target {
		t.Fatalf("CurrentModel() = %q, want %q", got, target)
	}
}
