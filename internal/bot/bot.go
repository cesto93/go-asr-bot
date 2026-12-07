package bot

import (
	"fmt"
	"log/slog"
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

	stateMu   sync.RWMutex
	switching *switchPhase
	switchEnd chan struct{}

	newEngine engineFactory

	mu               sync.RWMutex
	engine           asr.Engine
	authorizedUserID int64
	cfg              *config.Config
	modelName        string
	modelPath        string
	mmprojPath       string
	backend          string
}

type engineFactory func(cfg *config.Config, modelPath, mmprojPath, backend string) (asr.Engine, error)

type switchPhase struct {
	model   string
	stage   string
	started time.Time
	written int64
	total   int64
}

var (
	switchHeartbeatInterval = 20 * time.Second
	switchLongWarnAfter     = 10 * time.Minute
)

const (
	stagePreparing = "preparing"
	stageDownload  = "downloading"
	stageClosing   = "closing previous model"
	stageLoading   = "loading"
	stageRestoring = "restoring previous model"
	stageSaving    = "saving config"
)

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
		return b.switchBusyError()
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

	b.beginSwitch(name, stagePreparing)
	defer b.endSwitch()

	if !config.ModelFileExists(name) {
		slog.Info("model missing, downloading", "model", name, "path", modelPath)
		b.setStage(stageDownload)
		if dlerr := config.DownloadModelWithProgress(name, b.setDownloadProgress); dlerr != nil {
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
		b.setStage(stageClosing)
		start := time.Now()
		prevEngine.Close()
		slog.Info("closed current model", "model", prevName, "elapsed", time.Since(start).Round(time.Millisecond))
	}

	b.setStage(stageLoading)
	slog.Info("loading model", "model", name, "path", modelPath, "backend", v.Backend, "threads", cfg.CrispasrThreads)
	start := time.Now()
	engine, err := b.makeEngine(cfg, modelPath, mmprojPath, v.Backend)
	if err != nil {
		slog.Error("failed to load model", "model", name, "err", err)
		engine, err = b.retryBrokenModel(cfg, name, modelPath, mmprojPath, v.Backend, err)
	}
	if err != nil {
		b.setStage(stageRestoring)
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

	b.setStage(stageSaving)
	cfg.DefaultModel = name
	if err := config.Save(cfg); err != nil {
		slog.Error("failed to persist model, active but not saved as default", "model", name, "err", err)
	}

	slog.Info("model switched", "model", name)
	return nil
}

// retryBrokenModel handles the case where a model file exists but cannot be
// loaded because it is truncated or was replaced on the host. When the local
// files do not match the published size they are downloaded again and the load
// is retried once.
func (b *Bot) retryBrokenModel(cfg *config.Config, name, modelPath, mmprojPath, backend string, cause error) (asr.Engine, error) {
	b.setStage(stageDownload)

	repaired, rerr := config.RepairModel(name, b.setDownloadProgress)
	if rerr != nil {
		slog.Error("failed to re-download model", "model", name, "err", rerr)
		return nil, cause
	}
	if !repaired {
		return nil, cause
	}

	slog.Info("retrying model load after re-download", "model", name)
	b.setStage(stageLoading)

	engine, err := b.makeEngine(cfg, modelPath, mmprojPath, backend)
	if err != nil {
		slog.Error("failed to load model after re-download", "model", name, "err", err)
		return nil, err
	}
	return engine, nil
}

func (b *Bot) makeEngine(cfg *config.Config, modelPath, mmprojPath, backend string) (asr.Engine, error) {
	if b.newEngine != nil {
		return b.newEngine(cfg, modelPath, mmprojPath, backend)
	}
	return asr.NewFromConfig(cfg, modelPath, mmprojPath, backend)
}

func (b *Bot) restoreModel(cfg *config.Config, name, modelPath, mmprojPath, backend string) {
	if name == "" || modelPath == "" {
		return
	}

	slog.Info("restoring previous model", "model", name)
	engine, err := b.makeEngine(cfg, modelPath, mmprojPath, backend)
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

func (b *Bot) beginSwitch(model, stage string) {
	b.stateMu.Lock()
	b.switching = &switchPhase{model: model, stage: stage, started: time.Now()}
	b.switchEnd = make(chan struct{})
	end := b.switchEnd
	b.stateMu.Unlock()

	go b.watchSwitch(model, end)
}

func (b *Bot) endSwitch() {
	b.stateMu.Lock()
	if b.switchEnd != nil {
		close(b.switchEnd)
		b.switchEnd = nil
	}
	b.switching = nil
	b.stateMu.Unlock()
}

func (b *Bot) setStage(stage string) {
	b.stateMu.Lock()
	if b.switching != nil {
		b.switching.stage = stage
		b.switching.written = 0
		b.switching.total = 0
	}
	b.stateMu.Unlock()
}

func (b *Bot) setDownloadProgress(written, total int64) {
	b.stateMu.Lock()
	if b.switching != nil {
		b.switching.written = written
		b.switching.total = total
	}
	b.stateMu.Unlock()
}

func (b *Bot) watchSwitch(model string, end <-chan struct{}) {
	ticker := time.NewTicker(switchHeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-end:
			return
		case <-ticker.C:
			status, elapsed := b.switchSnapshot()
			if status == "" {
				return
			}
			if elapsed >= switchLongWarnAfter {
				slog.Warn("model switch is taking much longer than expected", "model", model, "status", status, "elapsed", elapsed)
				continue
			}
			slog.Info("model switch still running", "model", model, "status", status, "elapsed", elapsed)
		}
	}
}

func (b *Bot) switchSnapshot() (string, time.Duration) {
	b.stateMu.RLock()
	defer b.stateMu.RUnlock()

	if b.switching == nil {
		return "", 0
	}

	return formatSwitch(b.switching), time.Since(b.switching.started).Round(time.Second)
}

// SwitchStatus returns a human readable description of a running model switch,
// or an empty string when no switch is in progress.
func (b *Bot) SwitchStatus() string {
	status, _ := b.switchSnapshot()
	return status
}

func (b *Bot) switchBusyError() error {
	b.stateMu.RLock()
	defer b.stateMu.RUnlock()

	if b.switching == nil {
		return fmt.Errorf("a model switch is already in progress")
	}

	return fmt.Errorf("a model switch is already in progress: %s", formatSwitch(b.switching))
}

func formatSwitch(p *switchPhase) string {
	status := fmt.Sprintf("%s (%s, %s)", p.model, p.stage, time.Since(p.started).Round(time.Second))

	switch {
	case p.stage != stageDownload || p.written == 0:
		return status
	case p.total > 0:
		return fmt.Sprintf("%s, %d%% of %d MiB", status, p.written*100/p.total, p.total/(1<<20))
	default:
		return fmt.Sprintf("%s, %d MiB", status, p.written/(1<<20))
	}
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
