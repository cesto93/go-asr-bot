package handlers

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/cesto93/go-asr-bot/config"
	"github.com/cesto93/go-asr-bot/internal/asr"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type Server interface {
	SetLanguage(lang string) error
	SetModel(name string) error
	CurrentModel() string
	CurrentLanguage() string
	SwitchStatus() string
}

type Handler struct {
	bot    *tgbotapi.BotAPI
	server Server

	mu  sync.RWMutex
	asr asr.Engine
}

var BotCommands = []tgbotapi.BotCommand{
	{Command: "start", Description: "Start the bot"},
	{Command: "help", Description: "Show available commands"},
	{Command: "status", Description: "Show current model, language, and downloaded models"},
	{Command: "models", Description: "Choose ASR model from a menu"},
	{Command: "setmodel", Description: "Set ASR model by name (downloads if needed)"},
	{Command: "setlang", Description: "Set language (ISO 639-1, empty to clear)"},
}

func HelpText() string {
	var b strings.Builder
	b.WriteString("Available commands:\n")
	for _, cmd := range BotCommands {
		desc := cmd.Description
		if cmd.Command == "setmodel" {
			desc = "<name> - " + desc
		} else if cmd.Command == "setlang" {
			desc = "<code> - " + desc
		}
		b.WriteString("/" + cmd.Command + " - " + desc + "\n")
	}
	b.WriteString("\nSend a voice message to transcribe it.")
	return b.String()
}

func New(bot *tgbotapi.BotAPI, asr asr.Engine, server Server) *Handler {
	return &Handler{bot: bot, asr: asr, server: server}
}

func (h *Handler) SetASR(asr asr.Engine) {
	h.mu.Lock()
	h.asr = asr
	h.mu.Unlock()
}

func (h *Handler) engine() asr.Engine {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.asr
}

func (h *Handler) HandleMessage(msg *tgbotapi.Message) error {
	if msg.IsCommand() {
		return h.handleCommand(msg)
	}

	if msg.Voice != nil {
		return h.handleVoice(msg)
	}

	if msg.Text != "" {
		return h.sendText(msg.Chat.ID, "Echo: "+msg.Text)
	}

	return nil
}

func (h *Handler) handleCommand(msg *tgbotapi.Message) error {
	switch msg.Command() {
	case "start":
		return h.sendText(msg.Chat.ID, "Hello! I'm a Telegram bot. Send me a voice message to transcribe.")
	case "help":
		return h.sendText(msg.Chat.ID, HelpText())
	case "status":
		return h.handleStatus(msg)
	case "models":
		return h.showModelMenu(msg.Chat.ID)
	case "setmodel":
		return h.handleSetModel(msg)
	case "setlang":
		return h.handleSetLang(msg)
	default:
		return h.sendText(msg.Chat.ID, "Unknown command.")
	}
}

func (h *Handler) handleStatus(msg *tgbotapi.Message) error {
	model := h.server.CurrentModel()
	lang := h.server.CurrentLanguage()

	text := fmt.Sprintf("Model: %s\nLanguage: %s", model, lang)
	if lang == "" {
		text = fmt.Sprintf("Model: %s\nLanguage: (not set)", model)
	}
	if h.engine() == nil {
		text += "\nASR: unavailable"
	}
	if status := h.server.SwitchStatus(); status != "" {
		text += "\nSwitching: " + status
	}

	models := downloadedModels()
	if len(models) > 0 {
		text += "\n\nDownloaded models:\n"
		for _, m := range models {
			text += "  • " + m + "\n"
		}
	}

	reply := tgbotapi.NewMessage(msg.Chat.ID, text)
	reply.ReplyMarkup = h.statusKeyboard()
	_, err := h.bot.Send(reply)
	return err
}

func downloadedModels() []string {
	dir := config.ModelsDir()

	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Error("failed to read models directory", "err", err)
		return nil
	}

	var models []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		ggufs := findGGUF(filepath.Join(dir, e.Name()))
		for _, p := range ggufs {
			name := modelVariantName(filepath.Base(p))
			if name != "" {
				models = append(models, name)
			}
		}
	}

	sort.Strings(models)
	return models
}

func (h *Handler) handleSetModel(msg *tgbotapi.Message) error {
	args := strings.Fields(msg.CommandArguments())
	if len(args) == 0 {
		return h.showModelMenu(msg.Chat.ID)
	}

	name := args[0]
	if _, ok := config.ModelVariants[name]; !ok {
		return h.sendText(msg.Chat.ID, "Unknown model. Use /models to pick one from the menu.")
	}

	if err := h.server.SetModel(name); err != nil {
		slog.Error("failed to change model", "err", err)
		return h.sendText(msg.Chat.ID, fmt.Sprintf("Failed to change model: %v", err))
	}

	return h.sendText(msg.Chat.ID, fmt.Sprintf("Model set to %s", name))
}

func (h *Handler) handleSetLang(msg *tgbotapi.Message) error {
	args := strings.Fields(msg.CommandArguments())

	var lang string
	if len(args) > 0 {
		lang = args[0]
	}

	if err := h.server.SetLanguage(lang); err != nil {
		slog.Error("failed to set language", "err", err)
		return h.sendText(msg.Chat.ID, fmt.Sprintf("Failed to set language: %v", err))
	}

	if lang == "" {
		return h.sendText(msg.Chat.ID, "Language cleared.")
	}
	return h.sendText(msg.Chat.ID, fmt.Sprintf("Language set to %s", lang))
}

func findGGUF(dir string) (models []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if e.IsDir() {
			models = append(models, findGGUF(path)...)
		} else if strings.HasSuffix(e.Name(), ".gguf") && !strings.HasPrefix(e.Name(), "mmproj-") {
			models = append(models, path)
		}
	}
	return models
}

func modelVariantName(filename string) string {
	for k, v := range config.ModelVariants {
		if v.ModelFile == filename {
			return k
		}
	}
	return ""
}

func (h *Handler) sendText(chatID int64, text string) error {
	msg := tgbotapi.NewMessage(chatID, text)
	_, err := h.bot.Send(msg)
	return err
}

func (h *Handler) sendTranscribing(chatID int64) error {
	msg := tgbotapi.NewMessage(chatID, "Transcribing...")
	_, err := h.bot.Send(msg)
	return err
}
