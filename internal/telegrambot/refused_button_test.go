package telegrambot

import (
	"slices"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// refusingAPI is Telegram that refuses every message with a URL button. Without one it
// answers plain, when set.
type refusingAPI struct {
	fakeTelegramAPI
	code     int
	plain    error
	attempts []tgbotapi.MessageConfig
}

func (f *refusingAPI) Send(c tgbotapi.Chattable) (tgbotapi.Message, error) {
	msg, ok := c.(tgbotapi.MessageConfig)
	if !ok {
		return tgbotapi.Message{}, nil
	}
	f.attempts = append(f.attempts, msg)
	if markup, inline := msg.ReplyMarkup.(tgbotapi.InlineKeyboardMarkup); inline {
		for _, row := range markup.InlineKeyboard {
			if slices.ContainsFunc(row, func(b tgbotapi.InlineKeyboardButton) bool { return b.URL != nil }) {
				return tgbotapi.Message{}, &tgbotapi.Error{Code: f.code, Message: "Bad Request: BUTTON_URL_INVALID"}
			}
		}
	}
	if f.plain != nil && msg.ParseMode != "" {
		return tgbotapi.Message{}, f.plain
	}
	f.sent = append(f.sent, msg)
	return tgbotapi.Message{}, nil
}

func TestBot_aRefusedArenaButtonKeepsTheDayKeyboard(t *testing.T) {
	a := newArenaBot(t, []string{"Fran", "Grace"}, WithAppLinkBase(testAppBase))
	api := &refusingAPI{code: 400}
	a.bot.api = api
	a.press(programDayCallbackData(1, 1))

	if len(api.attempts) != 2 || len(api.sent) != 1 {
		t.Fatalf("attempts %d, accepted %d", len(api.attempts), len(api.sent))
	}
	msg := api.sent[0]
	rows := keyboardRows(t, msg)
	if len(rows) != 2 || rows[0][0].Text != btnCompleteWorkout || msg.ParseMode != tgbotapi.ModeMarkdown ||
		!strings.Contains(msg.Text, "🏆 Fran") {
		t.Errorf("message = %q %q %+v", msg.ParseMode, msg.Text, rows)
	}
}

func TestBot_aMessageRefusedWithoutTheArenaButtonsFallsBackToPlainText(t *testing.T) {
	a := newArenaBot(t, []string{"Fran"}, WithAppLinkBase(testAppBase))
	api := &refusingAPI{code: 400, plain: &tgbotapi.Error{Code: 400, Message: "Bad Request: can't parse entities"}}
	a.bot.api = api
	a.press(programDayCallbackData(1, 1))

	if len(api.attempts) != 3 || len(api.sent) != 1 || api.sent[0].ParseMode != "" {
		t.Fatalf("attempts %d, accepted %+v", len(api.attempts), api.sent)
	}
	if _, menu := api.sent[0].ReplyMarkup.(tgbotapi.ReplyKeyboardMarkup); !menu {
		t.Errorf("keyboard = %#v", api.sent[0].ReplyMarkup)
	}
}

func TestBot_onlyA400DropsTheArenaButtons(t *testing.T) {
	for name, api := range map[string]*refusingAPI{"403": {code: 403}, "429": {code: 429}} {
		a := newArenaBot(t, []string{"Fran"}, WithAppLinkBase(testAppBase))
		a.bot.api = api
		a.press(programDayCallbackData(1, 1))
		// The fallback every refused message has: plain text with the menu.
		if len(api.attempts) != 2 || len(api.sent) != 1 || api.sent[0].ParseMode != "" {
			t.Errorf("%s: attempts %d, accepted %+v", name, len(api.attempts), api.sent)
		}
	}
	// A failed request says nothing about the button.
	a := newArenaBot(t, []string{"Fran"}, WithAppLinkBase(testAppBase))
	api := &fakeTelegramAPI{failFirst: true}
	a.bot.api = api
	a.press(programDayCallbackData(1, 1))
	if len(api.sent) != 1 || api.sent[0].ParseMode != "" {
		t.Errorf("network error: %+v", api.sent)
	}
}
