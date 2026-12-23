package telegram

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// localBot is a Bot API client aimed at a local server.
func localBot(t *testing.T, token string, handler http.HandlerFunc) (*tgbotapi.BotAPI, string) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	api := NewBotAPI(token)
	api.SetAPIEndpoint(srv.URL + "/bot%s/%s")
	return api, srv.URL
}

// hang answers nothing within any timeout these tests set.
func hang(http.ResponseWriter, *http.Request) { time.Sleep(200 * time.Millisecond) }

func drop(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

func shortTimeout(t *testing.T) {
	t.Helper()
	previous := HTTPClient.Timeout
	HTTPClient.Timeout = 50 * time.Millisecond
	t.Cleanup(func() { HTTPClient.Timeout = previous })
}

func assertNoURL(t *testing.T, err error, serverURL string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	if text := err.Error(); strings.Contains(text, "SECRET") || strings.Contains(text, serverURL) {
		t.Fatalf("error leaks the request URL: %s", text)
	}
}

func TestNewBotAPI_errorsCarryNoURL(t *testing.T) {
	calls := map[string]func(*tgbotapi.BotAPI) error{
		"request": func(api *tgbotapi.BotAPI) error {
			_, err := api.Request(tgbotapi.NewMessage(1, "text"))
			return err
		},
		"send": func(api *tgbotapi.BotAPI) error {
			_, err := api.Send(tgbotapi.NewMessage(1, "text"))
			return err
		},
		"upload": func(api *tgbotapi.BotAPI) error {
			_, err := api.Send(tgbotapi.NewPhoto(1, tgbotapi.FileBytes{Name: "a.jpg", Bytes: []byte("x")}))
			return err
		},
		"get file": func(api *tgbotapi.BotAPI) error {
			_, err := api.GetFile(tgbotapi.FileConfig{FileID: "id"})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name+" timeout", func(t *testing.T) {
			shortTimeout(t)
			api, serverURL := localBot(t, testBotToken, hang)

			err := call(api)

			assertNoURL(t, err, serverURL)
			var netErr net.Error
			if !errors.As(err, &netErr) || !netErr.Timeout() {
				t.Fatalf("error is not a net.Error timeout: %v", err)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("errors.Is lost context.DeadlineExceeded: %v", err)
			}
		})
		t.Run(name+" dropped connection", func(t *testing.T) {
			api, serverURL := localBot(t, testBotToken, drop)

			assertNoURL(t, call(api), serverURL)
		})
	}
}

// A token the URL parser rejects fails before the HTTP client is reached.
func TestNewBotAPI_malformedTokenIsNotQuoted(t *testing.T) {
	for name, token := range map[string]string{
		"control character": "123456:SECRET\ntoken",
		"bad escape":        "123456:SECRET%zz",
	} {
		t.Run(name, func(t *testing.T) {
			api, serverURL := localBot(t, token, drop)

			_, err := api.Request(tgbotapi.NewMessage(1, "text"))

			assertNoURL(t, err, serverURL)
		})
	}
}

func TestNewBotAPI_keepsTelegramRefusal(t *testing.T) {
	api, _ := localBot(t, testBotToken, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":7}}`))
	})

	_, err := api.Request(tgbotapi.NewMessage(1, "text"))

	var apiErr *tgbotapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusTooManyRequests || apiErr.RetryAfter != 7 {
		t.Fatalf("error = %#v, want a Telegram 429 with retry_after 7", err)
	}
}

// File downloads do not go through NewBotAPI: StreamBotFile strips the URL itself.
func TestStreamBotFile_errorCarriesNoURL(t *testing.T) {
	cause := errors.New("connection refused")
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, cause
	})}

	err := StreamBotFile(httptest.NewRecorder(), client, testBotToken, "photos/a.jpg")

	assertNoURL(t, err, "api.telegram.org")
	if !errors.Is(err, cause) {
		t.Fatalf("errors.Is lost the cause: %v", err)
	}
}
