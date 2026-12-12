package handlers

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cesto93/go-asr-bot/config"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

var errBoom = errors.New("boom")

const (
	currentTestModel    = "test-current-model"
	targetTestModel     = "test-target-model"
	downloadedTestModel = "test-downloaded-model"
)

func registerTestModel(t *testing.T, name string) config.ModelVariant {
	t.Helper()

	v := config.ModelVariant{ModelFile: name + ".gguf", BaseURL: "https://example.com/models", Backend: "crispasr"}
	config.RegisterModelVariant(name, v)
	t.Cleanup(func() { config.UnregisterModelVariant(name) })
	return v
}

type recordedCall struct {
	method string
	params url.Values
}

type fakeTelegram struct {
	mu    sync.Mutex
	calls []recordedCall
	bot   *tgbotapi.BotAPI
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	t.Helper()

	f := &fakeTelegram{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		f.mu.Lock()
		f.calls = append(f.calls, recordedCall{method: method, params: r.PostForm})
		f.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if method == "getMe" {
			io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"test","username":"testbot"}}`)
			return
		}
		io.WriteString(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":42,"type":"private"},"date":0,"text":"ok"}}`)
	}))
	t.Cleanup(srv.Close)

	bot, err := tgbotapi.NewBotAPIWithAPIEndpoint("TOKEN", srv.URL+"/bot%s/%s")
	if err != nil {
		t.Fatalf("create fake bot: %v", err)
	}
	f.bot = bot
	return f
}

func (f *fakeTelegram) callsFor(method string) []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []recordedCall
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeTelegram) lastCall(t *testing.T, method string) recordedCall {
	t.Helper()
	calls := f.callsFor(method)
	if len(calls) == 0 {
		t.Fatalf("no %s request recorded", method)
	}
	return calls[len(calls)-1]
}

func (f *fakeTelegram) texts(method string) []string {
	var out []string
	for _, c := range f.callsFor(method) {
		out = append(out, c.params.Get("text"))
	}
	return out
}

type recordingServer struct {
	model       string
	lang        string
	status      string
	setModelErr error
	setLangErr  error

	mu    sync.Mutex
	set   []string
	langs []string
}

func (s *recordingServer) SetLanguage(lang string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setLangErr != nil {
		return s.setLangErr
	}
	s.langs = append(s.langs, lang)
	s.lang = lang
	return nil
}

func (s *recordingServer) SetModel(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setModelErr != nil {
		return s.setModelErr
	}
	s.set = append(s.set, name)
	s.model = name
	return nil
}

func (s *recordingServer) CurrentModel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model
}

func (s *recordingServer) CurrentLanguage() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lang
}

func (s *recordingServer) SwitchStatus() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *recordingServer) setModels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.set...)
}

func newTestHandler(t *testing.T, server Server) (*Handler, *fakeTelegram) {
	t.Helper()
	t.Setenv("MODELS_DIR", t.TempDir())
	ft := newFakeTelegram(t)
	return &Handler{bot: ft.bot, server: server}, ft
}

func commandMessage(text string) *tgbotapi.Message {
	command := strings.SplitN(text, " ", 2)[0]
	return &tgbotapi.Message{
		MessageID: 1,
		From:      &tgbotapi.User{ID: 7, UserName: "tester"},
		Chat:      &tgbotapi.Chat{ID: 42},
		Text:      text,
		Entities: []tgbotapi.MessageEntity{
			{Type: "bot_command", Offset: 0, Length: len(command)},
		},
	}
}

func callbackQuery(data string) *tgbotapi.CallbackQuery {
	return &tgbotapi.CallbackQuery{
		ID:      "callback-1",
		From:    &tgbotapi.User{ID: 7, UserName: "tester"},
		Data:    data,
		Message: &tgbotapi.Message{MessageID: 99, Chat: &tgbotapi.Chat{ID: 42}},
	}
}

func TestHandleMessageCommands(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{"start", "/start", "Hello!"},
		{"help", "/help", "Available commands:"},
		{"status", "/status", "Model: " + currentTestModel},
		{"models", "/models", "Select an ASR model"},
		{"unknown", "/nope", "Unknown command."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})

			if err := h.HandleMessage(commandMessage(tt.text)); err != nil {
				t.Fatalf("HandleMessage: %v", err)
			}
			text := ft.lastCall(t, "sendMessage").params.Get("text")
			if !strings.Contains(text, tt.want) {
				t.Fatalf("reply = %q, want substring %q", text, tt.want)
			}
		})
	}
}

func TestHandleStatusMentionsUnavailableASR(t *testing.T) {
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})

	if err := h.HandleMessage(commandMessage("/status")); err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}

	text := ft.lastCall(t, "sendMessage").params.Get("text")
	if !strings.Contains(text, "Version: ") {
		t.Fatalf("status does not report the version: %q", text)
	}
	if !strings.Contains(text, "ASR: unavailable") {
		t.Fatalf("status does not report unavailable ASR: %q", text)
	}
	if !strings.Contains(text, "Language: (not set)") {
		t.Fatalf("status does not report missing language: %q", text)
	}
}

func TestHandleStatusListsDownloadedModels(t *testing.T) {
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})

	const downloaded = downloadedTestModel
	v := registerTestModel(t, downloaded)
	dir := config.ModelsDir()
	if err := os.MkdirAll(filepath.Join(dir, v.ModelFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, v.ModelFile, v.ModelFile), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := h.HandleMessage(commandMessage("/status")); err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}

	text := ft.lastCall(t, "sendMessage").params.Get("text")
	if !strings.Contains(text, "Downloaded models:") || !strings.Contains(text, downloaded) {
		t.Fatalf("status does not list downloaded model: %q", text)
	}
}

func TestHandleStatusShowsSwitchProgress(t *testing.T) {
	const status = targetTestModel + " (downloading, 3s, 12% of 900 MiB)"
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel, status: status})

	if err := h.HandleMessage(commandMessage("/status")); err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}

	text := ft.lastCall(t, "sendMessage").params.Get("text")
	if !strings.Contains(text, "Switching: "+status) {
		t.Fatalf("status does not report the running switch: %q", text)
	}
}

func TestHandleSetLang(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		srv := &recordingServer{model: currentTestModel}
		h, ft := newTestHandler(t, srv)

		if err := h.HandleMessage(commandMessage("/setlang it")); err != nil {
			t.Fatalf("HandleMessage: %v", err)
		}
		if srv.CurrentLanguage() != "it" {
			t.Fatalf("language = %q, want it", srv.CurrentLanguage())
		}
		text := ft.lastCall(t, "sendMessage").params.Get("text")
		if !strings.Contains(text, "Language set to it") {
			t.Fatalf("reply = %q", text)
		}
	})

	t.Run("clear", func(t *testing.T) {
		srv := &recordingServer{model: currentTestModel, lang: "it"}
		h, ft := newTestHandler(t, srv)

		if err := h.HandleMessage(commandMessage("/setlang")); err != nil {
			t.Fatalf("HandleMessage: %v", err)
		}
		if srv.CurrentLanguage() != "" {
			t.Fatalf("language = %q, want empty", srv.CurrentLanguage())
		}
		text := ft.lastCall(t, "sendMessage").params.Get("text")
		if !strings.Contains(text, "Language cleared.") {
			t.Fatalf("reply = %q", text)
		}
	})

	t.Run("server error", func(t *testing.T) {
		srv := &recordingServer{model: currentTestModel, setLangErr: errBoom}
		h, ft := newTestHandler(t, srv)

		if err := h.HandleMessage(commandMessage("/setlang it")); err != nil {
			t.Fatalf("HandleMessage: %v", err)
		}
		text := ft.lastCall(t, "sendMessage").params.Get("text")
		if !strings.Contains(text, "Failed to set language: boom") {
			t.Fatalf("reply = %q", text)
		}
	})
}

func TestHandleMessageTextEcho(t *testing.T) {
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})
	msg := &tgbotapi.Message{
		From: &tgbotapi.User{ID: 7},
		Chat: &tgbotapi.Chat{ID: 42},
		Text: "hello",
	}

	if err := h.HandleMessage(msg); err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}
	if got := ft.lastCall(t, "sendMessage").params.Get("text"); got != "Echo: hello" {
		t.Fatalf("reply = %q", got)
	}
}

func TestHandleVoiceWithoutEngine(t *testing.T) {
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})
	msg := &tgbotapi.Message{
		From:  &tgbotapi.User{ID: 7},
		Chat:  &tgbotapi.Chat{ID: 42},
		Voice: &tgbotapi.Voice{FileID: "file-id"},
	}

	if err := h.HandleMessage(msg); err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}
	text := ft.lastCall(t, "sendMessage").params.Get("text")
	if !strings.Contains(text, "ASR model not available") {
		t.Fatalf("reply = %q", text)
	}
}

func TestHandleCallbackSelect(t *testing.T) {
	const target = targetTestModel
	registerTestModel(t, target)
	srv := &recordingServer{model: currentTestModel}
	h, ft := newTestHandler(t, srv)

	if err := h.HandleCallback(callbackQuery(callbackModelSelect + target)); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}

	got := srv.setModels()
	if len(got) != 1 || got[0] != target {
		t.Fatalf("SetModel calls = %v", got)
	}
	answer := ft.lastCall(t, "answerCallbackQuery").params.Get("text")
	if !strings.Contains(answer, "Switching to "+target) {
		t.Fatalf("callback answer = %q", answer)
	}
	edits := ft.texts("editMessageText")
	if len(edits) < 2 {
		t.Fatalf("got %d edits, want at least 2", len(edits))
	}
	if !strings.Contains(edits[0], "Switching to "+target) {
		t.Fatalf("first edit = %q", edits[0])
	}
	if !strings.Contains(edits[len(edits)-1], "Select an ASR model") {
		t.Fatalf("last edit = %q", edits[len(edits)-1])
	}
}

func TestHandleCallbackSelectAlreadyActive(t *testing.T) {
	const current = currentTestModel
	registerTestModel(t, current)
	srv := &recordingServer{model: current}
	h, ft := newTestHandler(t, srv)

	if err := h.HandleCallback(callbackQuery(callbackModelSelect + current)); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	if got := srv.setModels(); len(got) != 0 {
		t.Fatalf("SetModel calls = %v, want none", got)
	}
	answer := ft.lastCall(t, "answerCallbackQuery").params.Get("text")
	if !strings.Contains(answer, "already active") {
		t.Fatalf("callback answer = %q", answer)
	}
}

func TestHandleCallbackSelectFailureRestoresMenu(t *testing.T) {
	const target = targetTestModel
	registerTestModel(t, target)
	srv := &recordingServer{model: currentTestModel, setModelErr: errBoom}
	h, ft := newTestHandler(t, srv)

	if err := h.HandleCallback(callbackQuery(callbackModelSelect + target)); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	edits := ft.texts("editMessageText")
	last := edits[len(edits)-1]
	if !strings.Contains(last, "Failed to switch to "+target) {
		t.Fatalf("last edit = %q", last)
	}
	if !strings.Contains(last, "Select an ASR model") {
		t.Fatalf("menu was not restored: %q", last)
	}
}

func TestHandleCallbackSelectKeepsKeyboard(t *testing.T) {
	const target = targetTestModel
	registerTestModel(t, target)
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})

	if err := h.HandleCallback(callbackQuery(callbackModelSelect + target)); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}

	edits := ft.callsFor("editMessageText")
	if len(edits) == 0 {
		t.Fatal("no edits recorded")
	}
	markup := edits[0].params.Get("reply_markup")
	if !strings.Contains(markup, callbackModelSelect+target) {
		t.Fatalf("switching edit dropped the model keyboard: %q", markup)
	}
}

func TestHandleCallbackSelectWhileSwitching(t *testing.T) {
	const target = targetTestModel
	registerTestModel(t, target)
	const status = targetTestModel + " (loading, 12s)"
	srv := &recordingServer{model: currentTestModel, status: status}
	h, ft := newTestHandler(t, srv)

	if err := h.HandleCallback(callbackQuery(callbackModelSelect + target)); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}

	if got := srv.setModels(); len(got) != 0 {
		t.Fatalf("SetModel calls = %v, want none", got)
	}
	answer := ft.lastCall(t, "answerCallbackQuery").params.Get("text")
	if !strings.Contains(answer, "Already switching") || !strings.Contains(answer, status) {
		t.Fatalf("callback answer = %q", answer)
	}
	if edits := ft.callsFor("editMessageText"); len(edits) != 0 {
		t.Fatalf("menu was rewritten during a running switch: %d edits", len(edits))
	}
}

type blockingServer struct {
	model        string
	switchStatus string
	started      chan struct{}
	release      chan struct{}

	mu     sync.Mutex
	status string
}

func (s *blockingServer) SetLanguage(string) error { return nil }
func (s *blockingServer) SetModel(string) error {
	s.mu.Lock()
	s.status = s.switchStatus
	s.mu.Unlock()

	close(s.started)
	<-s.release
	return nil
}
func (s *blockingServer) CurrentModel() string { return s.model }
func (s *blockingServer) CurrentLanguage() string {
	return ""
}
func (s *blockingServer) SwitchStatus() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func TestHandleCallbackRefreshesMenuDuringSwitch(t *testing.T) {
	old := menuRefreshInterval
	menuRefreshInterval = 5 * time.Millisecond
	defer func() { menuRefreshInterval = old }()

	const target = targetTestModel
	registerTestModel(t, target)
	const status = targetTestModel + " (loading, 2s)"

	srv := &blockingServer{
		model:        currentTestModel,
		switchStatus: status,
		started:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	h, ft := newTestHandler(t, srv)

	done := make(chan error, 1)
	go func() { done <- h.HandleCallback(callbackQuery(callbackModelSelect + target)) }()

	<-srv.started

	deadline := time.Now().Add(2 * time.Second)
	for len(ft.callsFor("editMessageText")) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("menu was not refreshed while the switch was running")
		}
		time.Sleep(time.Millisecond)
	}

	texts := ft.texts("editMessageText")
	if !strings.Contains(texts[len(texts)-1], "Switching: "+status) {
		t.Fatalf("refresh does not show the switch status: %q", texts[len(texts)-1])
	}

	close(srv.release)
	if err := <-done; err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
}

func TestHandleCallbackKeepsMenuOnConcurrentSwitch(t *testing.T) {
	const target = targetTestModel
	registerTestModel(t, target)
	const status = targetTestModel + " (loading, 4s)"

	srv := &blockingServer{
		model:        currentTestModel,
		switchStatus: status,
		started:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	h, ft := newTestHandler(t, srv)

	done := make(chan error, 1)
	go func() { done <- h.HandleCallback(callbackQuery(callbackModelSelect + target)) }()
	<-srv.started

	editsBefore := len(ft.callsFor("editMessageText"))
	if err := h.HandleCallback(callbackQuery(callbackModelSelect + target)); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	if got := len(ft.callsFor("editMessageText")); got != editsBefore {
		t.Fatalf("second click edited the menu %d times while a switch was running", got-editsBefore)
	}
	answer := ft.lastCall(t, "answerCallbackQuery").params.Get("text")
	if !strings.Contains(answer, "Already switching") {
		t.Fatalf("second click answer = %q", answer)
	}

	close(srv.release)
	if err := <-done; err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
}

func TestHandleCallbackSendsNewMenuWhenEditFails(t *testing.T) {
	t.Setenv("MODELS_DIR", t.TempDir())
	registerTestModel(t, targetTestModel)
	srv := &recordingServer{model: currentTestModel}

	f := &fakeTelegram{}
	telegramSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		f.mu.Lock()
		f.calls = append(f.calls, recordedCall{method: method, params: r.PostForm})
		f.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "getMe":
			io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"test","username":"testbot"}}`)
		case "editMessageText":
			io.WriteString(w, `{"ok":false,"description":"Bad Request: message to edit not found"}`)
		default:
			io.WriteString(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":42,"type":"private"},"date":0,"text":"ok"}}`)
		}
	}))
	defer telegramSrv.Close()

	bot, err := tgbotapi.NewBotAPIWithAPIEndpoint("TOKEN", telegramSrv.URL+"/bot%s/%s")
	if err != nil {
		t.Fatalf("create fake bot: %v", err)
	}
	f.bot = bot
	h := &Handler{bot: bot, server: srv}

	if err := h.HandleCallback(callbackQuery(callbackModelSelect + targetTestModel)); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	sends := f.texts("sendMessage")
	if len(sends) == 0 {
		t.Fatal("no fallback message was sent after edit failure")
	}
	if !strings.Contains(sends[len(sends)-1], "Select an ASR model") {
		t.Fatalf("fallback message = %q, want menu text", sends[len(sends)-1])
	}
}

func TestHandleCallbackUnknownModel(t *testing.T) {
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})

	if err := h.HandleCallback(callbackQuery(callbackModelSelect + "nope")); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	answer := ft.lastCall(t, "answerCallbackQuery").params.Get("text")
	if !strings.Contains(answer, "Unknown model.") {
		t.Fatalf("callback answer = %q", answer)
	}
}

func TestHandleCallbackClose(t *testing.T) {
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})

	if err := h.HandleCallback(callbackQuery(callbackModelClose)); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	edits := ft.texts("editMessageText")
	if len(edits) != 1 || !strings.Contains(edits[0], "closed") {
		t.Fatalf("edits = %v", edits)
	}
}

func TestHandleCallbackMenu(t *testing.T) {
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})

	if err := h.HandleCallback(callbackQuery(callbackModelMenu)); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	edits := ft.texts("editMessageText")
	if len(edits) != 1 || !strings.Contains(edits[0], "Select an ASR model") {
		t.Fatalf("edits = %v", edits)
	}
}

func TestHandleCallbackUnknownAction(t *testing.T) {
	h, ft := newTestHandler(t, &recordingServer{model: currentTestModel})

	if err := h.HandleCallback(callbackQuery("nope")); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	answer := ft.lastCall(t, "answerCallbackQuery").params.Get("text")
	if !strings.Contains(answer, "Unknown action") {
		t.Fatalf("callback answer = %q", answer)
	}
}

func TestHelpText(t *testing.T) {
	text := HelpText()
	for _, cmd := range BotCommands {
		if !strings.Contains(text, "/"+cmd.Command) {
			t.Errorf("help text missing /%s:\n%s", cmd.Command, text)
		}
	}
	for _, want := range []string{"<code>", "Send a voice message"} {
		if !strings.Contains(text, want) {
			t.Errorf("help text missing %q:\n%s", want, text)
		}
	}
}

func TestFindGGUF(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a.gguf":                          "model",
		"mmproj-a.gguf":                   "projector",
		"notes.txt":                       "text",
		filepath.Join("nested", "b.gguf"): "model",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	got := findGGUF(dir)
	sort.Strings(got)
	want := []string{
		filepath.Join(dir, "a.gguf"),
		filepath.Join(dir, "nested", "b.gguf"),
	}
	if len(got) != len(want) {
		t.Fatalf("findGGUF = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("findGGUF = %v, want %v", got, want)
		}
	}
}

func TestModelVariantName(t *testing.T) {
	const variant = "parakeet-tdt-0.6b-v3-q4_k"
	v, _ := config.ModelVariantFor(variant)
	if got := modelVariantName(v.ModelFile); got != variant {
		t.Fatalf("modelVariantName() = %q, want %q", got, variant)
	}
	if got := modelVariantName("unknown.gguf"); got != "" {
		t.Fatalf("modelVariantName(unknown) = %q, want empty", got)
	}
}

func TestDownloadedModels(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MODELS_DIR", dir)

	const variant = downloadedTestModel
	v := registerTestModel(t, variant)
	if err := os.MkdirAll(filepath.Join(dir, v.ModelFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, v.ModelFile, v.ModelFile), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "unknown-model"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unknown-model", "unknown.gguf"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "loose.gguf"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	got := downloadedModels()
	if len(got) != 1 || got[0] != variant {
		t.Fatalf("downloadedModels() = %v, want [%s]", got, variant)
	}
}

func TestDownloadedModelsMissingDir(t *testing.T) {
	t.Setenv("MODELS_DIR", filepath.Join(t.TempDir(), "missing"))
	if got := downloadedModels(); got != nil {
		t.Fatalf("downloadedModels() = %v, want nil", got)
	}
}
