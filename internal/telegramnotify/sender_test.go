package telegramnotify

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"

	"mentorix-backend/internal/telegram"
)

const testToken = "123456:SECRET-token"

// fakeTelegram is a local stand-in for the Bot API.
func fakeTelegram(t *testing.T, handler http.HandlerFunc) Sender {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	api := telegram.NewBotAPI(testToken)
	api.SetAPIEndpoint(server.URL + "/bot%s/%s")
	return newSender(api)
}

func TestSender_postsTheMessage(t *testing.T) {
	var path string
	var form url.Values
	sender := fakeTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(body))
		// A result the client cannot decode must not turn a delivered message into an error.
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	})

	if err := sender.SendMessage(context.Background(), 42, "привет"); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if path != "/bot"+testToken+"/sendMessage" || form.Get("chat_id") != "42" || form.Get("text") != "привет" {
		t.Fatalf("request = %s %v", path, form)
	}
}

func TestSender_keepsTheTelegramErrorCode(t *testing.T) {
	sender := fakeTelegram(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":7}}`)
	})

	err := sender.SendMessage(context.Background(), 42, "text")

	var apiErr *tgbotapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 429 || apiErr.RetryAfter != 7 {
		t.Fatalf("error = %#v, want a Telegram 429 with retry_after 7", err)
	}
}

func TestSender_stopsWithTheContext(t *testing.T) {
	release := make(chan struct{})
	sender := fakeTelegram(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- sender.SendMessage(ctx, 42, "text") }()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want context.DeadlineExceeded", err)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("error leaks the token: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SendMessage ignored the context")
	}
}

func TestSender_postsURLButtons(t *testing.T) {
	var form url.Values
	sender := fakeTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(body))
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	})
	button := LinkButton{Text: OpenInAppLabel, URL: ArenaURL("https://app.example.com", uuid.Nil)}

	if err := sender.SendMessage(context.Background(), 42, "a *b* _c", button); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	want := `{"inline_keyboard":[[{"text":"Открыть в приложении","url":"https://app.example.com/open/arena/00000000-0000-0000-0000-000000000000"}]]}`
	if form.Get("reply_markup") != want || form.Get("parse_mode") != "" || form.Get("text") != "a *b* _c" {
		t.Fatalf("form = %v", form)
	}

	if err := sender.SendMessage(context.Background(), 42, "text"); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if form.Has("reply_markup") {
		t.Errorf("a keyboard without a button: %v", form)
	}
}

// A display name can hold a link: it must not bring a preview card.
func TestSender_turnsTheWebPagePreviewOff(t *testing.T) {
	var form url.Values
	sender := fakeTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(body))
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	})

	if err := sender.SendMessage(context.Background(), 42, "example.com теперь выше тебя"); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if form.Get("disable_web_page_preview") != "true" {
		t.Errorf("form = %v", form)
	}
}
