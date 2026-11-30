package bot

import (
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/cesto93/go-asr-bot/config"
	"github.com/cesto93/go-asr-bot/internal/asr"
	"github.com/cesto93/go-asr-bot/internal/handlers"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type Bot struct {
	api      *tgbotapi.BotAPI
	handlers *handlers.Handler

	switchMu sync.Mutex

	mu               sync.RWMutex
	engine           asr.Engine
	authorizedUserID int64
	cfg              *config.Config
	modelName        string
	modelPath        string
	mmprojPath       string
	backend          string
}

func New(cfg *config.Config, modelPath, mmprojPath, modelName, backend string) (*Bot, error) {
	api, err := tgbotapi.NewBotAPI(cfg.TelegramToken)
	if err != nil {
		return nil, err
	}

	api.Debug = cfg.Debug()
	slog.Info("authorized on account", "bot", api.Self.UserName)

	b := &Bot{
		api:              api,
		cfg:              cfg,
		modelName:        modelName,
		modelPath:        modelPath,
		mmprojPath:       mmprojPath,
		backend:          backend,
		authorizedUserID: cfg.UserID,
	}

	if modelPath != "" {
		b.engine, err = asr.NewFromConfig(cfg, modelPath, mmprojPath, backend)
		if err != nil {
			return nil, err
		}
	}

	b.handlers = handlers.New(api, b.engine, b)

	if err := b.registerCommands(); err != nil {
		slog.Error("failed to register commands", "err", err)
	}

	return b, nil
}

func NewWithoutASR(cfg *config.Config) (*Bot, error) {
	api, err := tgbotapi.NewBotAPI(cfg.TelegramToken)
	if err != nil {
		return nil, err
	}

	api.Debug = cfg.Debug()
	slog.Info("authorized on account", "bot", api.Self.UserName)

	b := &Bot{
		api:              api,
		cfg:              cfg,
		authorizedUserID: cfg.UserID,
	}

	b.handlers = handlers.New(api, nil, b)

	if err := b.registerCommands(); err != nil {
		slog.Error("failed to register commands", "err", err)
	}

	return b, nil
}

func (b *Bot) Reload() {
	cfg := config.Load()
	slog.Info("reloading config", "path", config.ConfigPath())

	b.mu.Lock()
	b.cfg = cfg
	b.authorizedUserID = cfg.UserID
	engine := b.engine
	b.mu.Unlock()

	if cfg.Language != "" && engine != nil {
		engine.SetLanguage(cfg.Language)
		slog.Info("updated language", "lang", cfg.Language)
	}
}

func (b *Bot) CurrentModel() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.modelName
}

func (b *Bot) CurrentLanguage() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.cfg != nil {
		return b.cfg.Language
	}
	return ""
}

func (b *Bot) SetLanguage(lang string) error {
	b.mu.Lock()
	engine := b.engine
	cfg := b.cfg
	b.mu.Unlock()

	if engine != nil {
		engine.SetLanguage(lang)
	}
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}
	cfg.Language = lang
	return config.Save(cfg)
}

func (b *Bot) hasEngine() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.engine != nil
}

func (b *Bot) authorized(userID int64) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.authorizedUserID == 0 || userID == b.authorizedUserID
}

func (b *Bot) SetModel(name string) error {
	if !b.switchMu.TryLock() {
		return fmt.Errorf("a model switch is already in progress")
	}
	defer b.switchMu.Unlock()

	v, ok := config.ModelVariants[name]
	if !ok {
		return fmt.Errorf("unknown model %q", name)
	}

	if name == b.CurrentModel() && b.hasEngine() {
		return nil
	}

	modelPath := config.ResolveModelPath(v, v.ModelFile)
	var mmprojPath string
	if v.MMProjFile != "" {
		mmprojPath = config.ResolveModelPath(v, v.MMProjFile)
	}

	if _, err := os.Stat(modelPath); os.IsNotExist(err) {
		slog.Info("model missing, downloading", "model", name, "path", modelPath)
		if dlerr := config.DownloadModel(name); dlerr != nil {
			return fmt.Errorf("model not found and download failed: %w", dlerr)
		}
	}

	cfg := config.Load()

	b.mu.Lock()
	prevEngine := b.engine
	prevName := b.modelName
	prevPath := b.modelPath
	prevMMProj := b.mmprojPath
	prevBackend := b.backend
	b.engine = nil
	b.mu.Unlock()

	if prevEngine != nil {
		slog.Info("closing current model", "model", prevName)
		start := time.Now()
		prevEngine.Close()
		slog.Info("closed current model", "model", prevName, "elapsed", time.Since(start).Round(time.Millisecond))
	}

	slog.Info("loading model", "model", name, "path", modelPath, "backend", v.Backend, "threads", cfg.CrispasrThreads)
	start := time.Now()
	engine, err := asr.NewFromConfig(cfg, modelPath, mmprojPath, v.Backend)
	if err != nil {
		slog.Error("failed to load model", "model", name, "err", err)
		b.restoreModel(cfg, prevName, prevPath, prevMMProj, prevBackend)
		return fmt.Errorf("create engine: %w", err)
	}
	slog.Info("model loaded", "model", name, "elapsed", time.Since(start).Round(time.Millisecond))

	b.mu.Lock()
	b.engine = engine
	b.modelName = name
	b.modelPath = modelPath
	b.mmprojPath = mmprojPath
	b.backend = v.Backend
	b.cfg = cfg
	b.handlers.SetASR(engine)
	b.mu.Unlock()

	cfg.DefaultModel = name
	if err := config.Save(cfg); err != nil {
		slog.Error("failed to persist model, active but not saved as default", "model", name, "err", err)
	}

	slog.Info("model switched", "model", name)
	return nil
}

func (b *Bot) restoreModel(cfg *config.Config, name, modelPath, mmprojPath, backend string) {
	if name == "" || modelPath == "" {
		return
	}

	slog.Info("restoring previous model", "model", name)
	engine, err := asr.NewFromConfig(cfg, modelPath, mmprojPath, backend)
	if err != nil {
		slog.Error("failed to restore previous model", "model", name, "err", err)
		return
	}

	b.mu.Lock()
	b.engine = engine
	b.handlers.SetASR(engine)
	b.mu.Unlock()

	slog.Info("previous model restored", "model", name)
}

func (b *Bot) registerCommands() error {
	_, err := b.api.Request(tgbotapi.NewSetMyCommands(handlers.BotCommands...))
	return err
}

func messageType(msg *tgbotapi.Message) string {
	switch {
	case msg.IsCommand():
		return "command:" + msg.Command()
	case msg.Voice != nil:
		return "voice"
	case msg.Text != "":
		return "text"
	default:
		return "unknown"
	}
}

func (b *Bot) handleCallback(cq *tgbotapi.CallbackQuery) {
	if !b.authorized(cq.From.ID) {
		b.api.Request(tgbotapi.NewCallback(cq.ID, "Not authorized"))
		return
	}

	slog.Info("callback received", "user", cq.From.UserName, "data", cq.Data)

	if err := b.handlers.HandleCallback(cq); err != nil {
		slog.Error("error handling callback", "data", cq.Data, "err", err)
		b.api.Request(tgbotapi.NewCallback(cq.ID, "Error: "+err.Error()))
	}
}

func (b *Bot) handleMessage(msg *tgbotapi.Message) {
	if !b.authorized(msg.From.ID) {
		return
	}

	slog.Info("message received",
		"user", msg.From.UserName,
		"chat", msg.Chat.ID,
		"type", messageType(msg))

	if err := b.handlers.HandleMessage(msg); err != nil {
		slog.Error("error handling message", "chat", msg.Chat.ID, "err", err)
		b.api.Send(tgbotapi.NewMessage(msg.Chat.ID, fmt.Sprintf("Error: %v", err)))
	}
}

func (b *Bot) Run() error {
	config.Watch(func(*config.Config) {
		b.Reload()
	})

	u := tgbotapi.NewUpdate(0)
	u.Timeout = 60

	updates := b.api.GetUpdatesChan(u)

	for update := range updates {
		switch {
		case update.CallbackQuery != nil:
			go b.handleCallback(update.CallbackQuery)
		case update.Message != nil:
			go b.handleMessage(update.Message)
		}
	}

	return nil
}
