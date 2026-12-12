package bot

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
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
	// Generous deadlines so a hung download or C load cannot hold switchMu
	// forever and block every later model click behind "Already switching".
	switchDownloadTimeout = 20 * time.Minute
	switchLoadTimeout     = 90 * time.Second
	switchCloseTimeout    = 30 * time.Second
	// Must exceed the 60s long-poll timeout in Run.
	telegramClientTimeout = 90 * time.Second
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

	api.Client = &http.Client{Timeout: telegramClientTimeout}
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

	api.Client = &http.Client{Timeout: telegramClientTimeout}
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
	slog.Info("reloading config", "static_path", config.StaticConfigPath(), "dynamic_path", config.DynamicConfigPath())

	b.mu.Lock()
	b.cfg = cfg
	b.authorizedUserID = cfg.UserID
	engine := b.engine
	b.mu.Unlock()

	if engine != nil {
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
	return config.SaveDynamic(lang, cfg.DefaultModel)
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

	v, ok := config.ModelVariantFor(name)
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

	ctx, cancel := context.WithTimeout(context.Background(), switchDownloadTimeout)
	defer cancel()

	var preRepaired bool
	if !config.ModelFileExists(name) {
		slog.Info("model missing, downloading", "model", name, "path", modelPath)
		b.setStage(stageDownload)
		if dlerr := config.DownloadModelWithProgressCtx(ctx, name, b.setDownloadProgress); dlerr != nil {
			return fmt.Errorf("model not found and download failed: %w", dlerr)
		}
	} else {
		// Validate truncated files before loading: a corrupt GGUF can hang
		// crispasr_session_open instead of returning an error, which would
		// hold switchMu forever. RepairModel HEADs the host and re-downloads
		// on size mismatch; offline it keeps the local file and load proceeds.
		b.setStage(stagePreparing)
		if repaired, rerr := config.RepairModelCtx(ctx, name, b.setDownloadProgress); rerr != nil {
			slog.Warn("pre-load repair failed, continuing to load", "model", name, "err", rerr)
		} else if repaired {
			preRepaired = true
			slog.Info("pre-load repair re-downloaded model", "model", name)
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
		closeWithTimeout(prevEngine, prevName)
		slog.Info("closed current model", "model", prevName, "elapsed", time.Since(start).Round(time.Millisecond))
	}

	b.setStage(stageLoading)
	slog.Info("loading model", "model", name, "path", modelPath, "backend", v.Backend, "threads", cfg.CrispasrThreads)
	start := time.Now()
	engine, err := b.loadWithTimeout(ctx, cfg, modelPath, mmprojPath, v.Backend)
	if err != nil {
		slog.Error("failed to load model", "model", name, "err", err)
		engine, err = b.retryBrokenModel(ctx, cfg, name, modelPath, mmprojPath, v.Backend, err, preRepaired)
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
	if err := config.SaveDynamic(cfg.Language, name); err != nil {
		slog.Error("failed to persist model, active but not saved as default", "model", name, "err", err)
	}

	slog.Info("model switched", "model", name)
	return nil
}

// retryBrokenModel handles the case where a model file exists but cannot be
// loaded because it is truncated or was replaced on the host. When the local
// files do not match the published size they are downloaded again and the load
// is retried once. preRepaired records that the pre-load repair in SetModel
// already re-downloaded the file, so a second load is due even though this
// repair finds nothing left to do.
func (b *Bot) retryBrokenModel(ctx context.Context, cfg *config.Config, name, modelPath, mmprojPath, backend string, cause error, preRepaired bool) (asr.Engine, error) {
	b.setStage(stageDownload)

	repaired, rerr := config.RepairModelCtx(ctx, name, b.setDownloadProgress)
	if rerr != nil {
		slog.Error("failed to re-download model", "model", name, "err", rerr)
		return nil, cause
	}
	if !repaired && !preRepaired {
		return nil, cause
	}

	slog.Info("retrying model load after re-download", "model", name)
	b.setStage(stageLoading)

	engine, err := b.loadWithTimeout(ctx, cfg, modelPath, mmprojPath, backend)
	if err != nil {
		slog.Error("failed to load model after re-download", "model", name, "err", err)
		return nil, err
	}
	return engine, nil
}

type loadResult struct {
	eng asr.Engine
	err error
}

func (b *Bot) makeEngine(cfg *config.Config, modelPath, mmprojPath, backend string) (asr.Engine, error) {
	if b.newEngine != nil {
		return b.newEngine(cfg, modelPath, mmprojPath, backend)
	}
	return asr.NewFromConfig(cfg, modelPath, mmprojPath, backend)
}

// loadWithTimeout bounds a C load that cannot be cancelled: if the load does
// not return in time the switch fails and switchMu is freed so the user can
// pick another model. The abandoned goroutine is cleaned up best-effort and
// its late engine closed so a hung open does not leak a session.
func (b *Bot) loadWithTimeout(parent context.Context, cfg *config.Config, modelPath, mmprojPath, backend string) (asr.Engine, error) {
	ch := make(chan loadResult, 1)
	go func() {
		eng, err := b.makeEngine(cfg, modelPath, mmprojPath, backend)
		ch <- loadResult{eng, err}
	}()

	if switchLoadTimeout <= 0 {
		r := <-ch
		return r.eng, r.err
	}

	timer := time.NewTimer(switchLoadTimeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.eng, r.err
	case <-parent.Done():
		go abandonLoad(ch, modelPath)
		return nil, fmt.Errorf("model load cancelled: %w", parent.Err())
	case <-timer.C:
		slog.Error("model load timed out, abandoning hung load", "model", modelPath, "timeout", switchLoadTimeout.String())
		go abandonLoad(ch, modelPath)
		return nil, fmt.Errorf("model load timed out after %s (restart the container if it keeps happening)", switchLoadTimeout.String())
	}
}

func abandonLoad(ch <-chan loadResult, modelPath string) {
	select {
	case r := <-ch:
		if r.eng != nil {
			slog.Warn("late engine returned after timeout, closing it", "model", modelPath)
			r.eng.Close()
		}
	case <-time.After(switchLoadTimeout):
		slog.Error("abandoned model load never returned, restart recommended", "model", modelPath)
	}
}

func closeWithTimeout(e asr.Engine, name string) {
	if switchCloseTimeout <= 0 {
		e.Close()
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Close()
	}()
	select {
	case <-done:
	case <-time.After(switchCloseTimeout):
		slog.Warn("closing previous model timed out, continuing with switch", "model", name, "timeout", switchCloseTimeout.String())
	}
}

func (b *Bot) restoreModel(cfg *config.Config, name, modelPath, mmprojPath, backend string) {
	if name == "" || modelPath == "" {
		return
	}

	slog.Info("restoring previous model", "model", name)
	engine, err := b.loadWithTimeout(context.Background(), cfg, modelPath, mmprojPath, backend)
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
	defer func() {
		if r := recover(); r != nil {
			data := ""
			id := ""
			if cq != nil {
				data = cq.Data
				id = cq.ID
			}
			slog.Error("panic handling callback", "data", data, "panic", r)
			if b.api != nil && id != "" {
				b.api.Request(tgbotapi.NewCallback(id, "Error: internal error, please retry"))
			}
		}
	}()
	if cq == nil || cq.From == nil {
		slog.Error("callback with missing sender")
		return
	}
	if !b.authorized(cq.From.ID) {
		b.api.Request(tgbotapi.NewCallback(cq.ID, "Not authorized"))
		return
	}

	// Telegram-visible receipt: without container logs this is the only
	// proof the callback handler ran. Remove once delivery is confirmed.
	if cq.Message != nil && b.api != nil {
		b.api.Send(tgbotapi.NewMessage(cq.Message.Chat.ID, "got callback: "+cq.Data))
	}

	slog.Info("callback received", "user", cq.From.UserName, "data", cq.Data)

	if err := b.handlers.HandleCallback(cq); err != nil {
		slog.Error("error handling callback", "data", cq.Data, "err", err)
		b.api.Request(tgbotapi.NewCallback(cq.ID, "Error: "+err.Error()))
	}
}

func (b *Bot) handleMessage(msg *tgbotapi.Message) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("panic handling message", "chat", msg.Chat.ID, "panic", r)
			b.api.Send(tgbotapi.NewMessage(msg.Chat.ID, "Error: internal error, please retry"))
		}
	}()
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
	u.AllowedUpdates = []string{"message", "edited_message", "callback_query"}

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
