package telegrambot

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mentorix-backend/internal/telegram"
)

func TestSendText_failureLogCarriesNoToken(t *testing.T) {
	const token = "123456:SECRET-token"

	tests := map[string]struct {
		handler http.HandlerFunc
		cause   string
	}{
		"timeout": {
			handler: func(http.ResponseWriter, *http.Request) { time.Sleep(200 * time.Millisecond) },
			cause:   "Client.Timeout",
		},
		"dropped connection": {
			handler: func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
			cause:   "EOF",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			timeout := telegram.HTTPClient.Timeout
			telegram.HTTPClient.Timeout = 50 * time.Millisecond
			t.Cleanup(func() { telegram.HTTPClient.Timeout = timeout })

			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			server := httptest.NewServer(tt.handler)
			t.Cleanup(server.Close)
			api := telegram.NewBotAPI(token)
			api.SetAPIEndpoint(server.URL + "/bot%s/%s")
			bot := New(api, &fakeTrainerClient{})

			bot.sendText(1, "text", bot.menu)

			line := logs.String()
			if !strings.Contains(line, "send telegram message") || !strings.Contains(line, tt.cause) {
				t.Fatalf("the failure and its cause must be logged: %s", line)
			}
			if strings.Contains(line, "SECRET") || strings.Contains(line, server.URL) {
				t.Fatalf("log leaks the request URL: %s", line)
			}
		})
	}
}
