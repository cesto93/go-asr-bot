package handlers

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/cesto93/go-asr-bot/config"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	callbackModelMenu   = "mdl:menu"
	callbackModelClose  = "mdl:close"
	callbackModelSelect = "mdl:set:"
)

// menuRefreshInterval is how often the menu is edited while a model switch is
// running. Long enough to stay clear of Telegram edit rate limits.
var menuRefreshInterval = 10 * time.Second

// menuStopTimeout bounds how long the select handler waits for the refresher
// to exit after SetModel returns. It sits above the Telegram client timeout
// (90s) so a healthy in-flight edit finishes before the final edit, while a
// truly stuck refresher cannot hold the callback goroutine forever.
var menuStopTimeout = 100 * time.Second

func (h *Handler) HandleCallback(cq *tgbotapi.CallbackQuery) error {
	switch {
	case cq.Data == callbackModelMenu:
		return h.handleModelMenuCallback(cq)
	case cq.Data == callbackModelClose:
		return h.handleModelCloseCallback(cq)
	case strings.HasPrefix(cq.Data, callbackModelSelect):
		return h.handleModelSelectCallback(cq)
	default:
		return h.answerCallback(cq.ID, "Unknown action")
	}
}

func (h *Handler) showModelMenu(chatID int64) error {
	msg := tgbotapi.NewMessage(chatID, h.modelMenuText())
	msg.ReplyMarkup = h.modelKeyboard()
	_, err := h.bot.Send(msg)
	return err
}

func (h *Handler) handleModelMenuCallback(cq *tgbotapi.CallbackQuery) error {
	if err := h.answerCallback(cq.ID, ""); err != nil {
		slog.Error("failed to answer callback", "err", err)
	}
	return h.editMenu(cq)
}

func (h *Handler) handleModelCloseCallback(cq *tgbotapi.CallbackQuery) error {
	if err := h.answerCallback(cq.ID, ""); err != nil {
		slog.Error("failed to answer callback", "err", err)
	}
	if cq.Message == nil {
		return nil
	}
	edit := tgbotapi.NewEditMessageText(cq.Message.Chat.ID, cq.Message.MessageID, "Model selection closed.")
	_, err := h.bot.Send(edit)
	return err
}

func (h *Handler) handleModelSelectCallback(cq *tgbotapi.CallbackQuery) error {
	name := strings.TrimPrefix(cq.Data, callbackModelSelect)
	if _, ok := config.ModelVariants[name]; !ok {
		return h.answerCallback(cq.ID, "Unknown model.")
	}

	current := h.server.CurrentModel()
	if name == current {
		return h.answerCallback(cq.ID, name+" is already active.")
	}

	if status := h.server.SwitchStatus(); status != "" {
		return h.answerCallback(cq.ID, "Already switching: "+status)
	}

	if err := h.answerCallback(cq.ID, "Switching to "+name+"..."); err != nil {
		slog.Error("failed to answer callback", "err", err)
	}

	if cq.Message != nil {
		if err := h.editMenuWithText(cq, "Switching to "+name+"...\nDownloading the model if needed, this can take a while."); err != nil {
			slog.Error("failed to edit menu", "err", err)
		}
	}

	stop := h.refreshMenu(cq)
	err := h.server.SetModel(name)
	stop()

	if err != nil {
		slog.Error("failed to change model", "model", name, "err", err)
		if status := h.server.SwitchStatus(); status != "" {
			if aerr := h.answerCallback(cq.ID, "Already switching: "+status); aerr != nil {
				slog.Error("failed to answer callback", "err", aerr)
			}
			return nil
		}
		if cq.Message != nil {
			text := fmt.Sprintf("Failed to switch to %s: %v\n\n%s", name, err, h.modelMenuText())
			return h.editMenuWithFallback(cq, text)
		}
		return nil
	}

	return h.editMenuWithFallback(cq, h.modelMenuText())
}

// refreshMenu keeps the model menu up to date while a switch runs, so the
// keyboard never disappears and the user can see which stage the switch is in.
// The returned function stops the refresher and waits for it to exit.
func (h *Handler) refreshMenu(cq *tgbotapi.CallbackQuery) func() {
	if cq.Message == nil {
		return func() {}
	}

	done := make(chan struct{})
	stopped := make(chan struct{})

	go func() {
		defer close(stopped)

		ticker := time.NewTicker(menuRefreshInterval)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if err := h.editMenu(cq); err != nil {
					slog.Error("failed to refresh model menu", "err", err)
				}
			}
		}
	}()

	return func() {
		close(done)
		select {
		case <-stopped:
		case <-time.After(menuStopTimeout):
			slog.Warn("model menu refresher did not exit promptly, continuing")
		}
	}
}

func (h *Handler) editMenu(cq *tgbotapi.CallbackQuery) error {
	if cq.Message == nil {
		return nil
	}
	return h.editMenuWithText(cq, h.modelMenuText())
}

func (h *Handler) editMenuWithText(cq *tgbotapi.CallbackQuery, text string) error {
	edit := tgbotapi.NewEditMessageText(cq.Message.Chat.ID, cq.Message.MessageID, text)
	kb := h.modelKeyboard()
	edit.ReplyMarkup = &kb
	_, err := h.bot.Send(edit)
	if isNotModified(err) {
		return nil
	}
	return err
}

// editMenuWithFallback retries once and, if the original message can no
// longer be edited (deleted, expired, or rate-limited), sends a fresh menu
// message so the user always ends up with a working keyboard instead of an
// orphaned "Switching..." message.
func (h *Handler) editMenuWithFallback(cq *tgbotapi.CallbackQuery, text string) error {
	if cq.Message == nil {
		return nil
	}
	if err := h.editMenuWithText(cq, text); err == nil {
		return nil
	} else {
		slog.Error("failed to edit model menu, retrying once", "err", err)
		time.Sleep(time.Second)
		if err := h.editMenuWithText(cq, text); err == nil {
			return nil
		} else {
			slog.Error("failed to edit model menu, sending new menu message", "err", err)
			return h.sendMenuWithText(cq.Message.Chat.ID, text)
		}
	}
}

func isNotModified(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not modified")
}

func (h *Handler) sendMenuWithText(chatID int64, text string) error {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ReplyMarkup = h.modelKeyboard()
	_, err := h.bot.Send(msg)
	return err
}

func (h *Handler) answerCallback(id, text string) error {
	_, err := h.bot.Request(tgbotapi.NewCallback(id, text))
	return err
}

func (h *Handler) modelMenuText() string {
	current := h.server.CurrentModel()
	lang := h.server.CurrentLanguage()
	if lang == "" {
		lang = "not set"
	}

	var b strings.Builder
	b.WriteString("Select an ASR model\n\n")
	b.WriteString("Current: " + current + "\n")
	b.WriteString("Language: " + lang + "\n")
	if status := h.server.SwitchStatus(); status != "" {
		b.WriteString("Switching: " + status + "\n")
	}
	b.WriteString("\n(active) = in use, (download) = not stored yet and will be downloaded")

	return b.String()
}

func (h *Handler) modelKeyboard() tgbotapi.InlineKeyboardMarkup {
	current := h.server.CurrentModel()
	downloaded := map[string]bool{}
	for _, m := range downloadedModels() {
		downloaded[m] = true
	}

	names := make([]string, 0, len(config.ModelVariants))
	for name := range config.ModelVariants {
		names = append(names, name)
	}
	sort.Strings(names)

	var rows [][]tgbotapi.InlineKeyboardButton
	var row []tgbotapi.InlineKeyboardButton
	for _, name := range names {
		label := name
		switch {
		case name == current:
			label += " (active)"
		case !downloaded[name]:
			label += " (download)"
		}

		row = append(row, tgbotapi.NewInlineKeyboardButtonData(label, callbackModelSelect+name))
		if len(row) == 2 {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("Close", callbackModelClose),
	))

	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func (h *Handler) statusKeyboard() tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Change model", callbackModelMenu),
		),
	)
}
