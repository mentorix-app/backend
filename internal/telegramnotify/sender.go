// Package telegramnotify holds the Telegram side of notifications: the message texts and
// the call that sends them. internal/notification decides what is sent and when.
package telegramnotify

import (
	"context"
	"fmt"
	"net/http"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"mentorix-backend/internal/telegram"
)

// Sender sends one Telegram message. A refusal by Telegram is returned as a wrapped
// *tgbotapi.Error, with its code and retry_after. The text is plain; each button gets its
// own row.
type Sender interface {
	SendMessage(ctx context.Context, chatID int64, text string, buttons ...LinkButton) error
}

type botAPISender struct {
	api *tgbotapi.BotAPI
}

// contextClient gives the requests of a BotAPI call a context: the library takes none.
type contextClient struct {
	ctx    context.Context
	client tgbotapi.HTTPClient
}

func (c contextClient) Do(req *http.Request) (*http.Response, error) {
	return c.client.Do(req.WithContext(c.ctx))
}

func (s *botAPISender) SendMessage(ctx context.Context, chatID int64, text string, buttons ...LinkButton) error {
	api := *s.api
	api.Client = contextClient{ctx: ctx, client: s.api.Client}
	// Request, not Send: Send also decodes the returned message, and a decoding failure
	// after Telegram accepted it would send the message again.
	msg := tgbotapi.NewMessage(chatID, text)
	// A display name can hold a link: no preview card for it.
	msg.DisableWebPagePreview = true
	if len(buttons) > 0 {
		rows := make([][]tgbotapi.InlineKeyboardButton, 0, len(buttons))
		for _, b := range buttons {
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonURL(b.Text, b.URL)))
		}
		msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(rows...)
	}
	if _, err := api.Request(msg); err != nil {
		return fmt.Errorf("telegram sendMessage: %w", telegram.StripURL(err))
	}
	return nil
}

// NewSender builds the Bot API sender. Without a token there is no sender: do not call it.
func NewSender(botToken string) Sender {
	return newSender(telegram.NewBotAPI(botToken))
}

func newSender(api *tgbotapi.BotAPI) Sender {
	return &botAPISender{api: api}
}
