package notification

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"mentorix-backend/internal/telegramnotify"
)

// refusingButtons answers like Telegram that does not take the address of a button: every
// message that has one is refused with code, and then every message with then.
type refusingButtons struct {
	code     int
	then     error
	calls    [][]telegramnotify.LinkButton
	accepted []string
}

func (s *refusingButtons) SendMessage(_ context.Context, _ int64, text string, buttons ...telegramnotify.LinkButton) error {
	s.calls = append(s.calls, buttons)
	if len(buttons) > 0 {
		return &tgbotapi.Error{Code: s.code, Message: "Bad Request: BUTTON_URL_INVALID"}
	}
	if s.then != nil {
		return s.then
	}
	s.accepted = append(s.accepted, text)
	return nil
}

func TestWorker_aRefusedButtonIsLeftOut(t *testing.T) {
	refused := &tgbotapi.Error{Code: http.StatusBadRequest, Message: "Bad Request: chat not found"}
	for name, tc := range map[string]struct {
		sender          *refusingButtons
		calls, accepted int
		sent            int
		finished        string
	}{
		"a 400 is sent again without the button": {&refusingButtons{code: 400}, 2, 1, 1, ""},
		"refused without it too":                 {&refusingButtons{code: 400, then: refused}, 2, 0, 0, statusFailed},
		"a 403 is not":                           {&refusingButtons{code: 403}, 1, 0, 0, statusFailed},
		"a 429 is not":                           {&refusingButtons{code: 429}, 1, 0, 0, ""},
		"a 500 is not":                           {&refusingButtons{code: 500}, 1, 0, 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := boardSetup(t, eventLeaderboardNew, WithAppLinkBase(testAppBase))
			h.worker.sender = tc.sender
			h.runOnce(t)
			if len(tc.sender.calls) != tc.calls || len(tc.sender.accepted) != tc.accepted || len(h.store.sent) != tc.sent {
				t.Fatalf("calls %d, accepted %d, sent rows %d", len(tc.sender.calls), len(tc.sender.accepted), len(h.store.sent))
			}
			if tc.calls == 2 && tc.sender.calls[1] != nil {
				t.Errorf("second call has buttons: %+v", tc.sender.calls[1])
			}
			if tc.finished != "" && (len(h.store.finished) != 1 || h.store.finished[0].Status != tc.finished) {
				t.Errorf("finished = %+v", h.store.finished)
			}
			if logs := h.logs.String(); tc.calls == 2 && !strings.Contains(logs, "button refused") {
				t.Errorf("not logged: %s", logs)
			}
		})
	}
}

func TestWorker_aNetworkErrorWithAButtonIsNotSentAgainAtOnce(t *testing.T) {
	h, _ := boardSetup(t, eventLeaderboardNew, WithAppLinkBase(testAppBase))
	h.sender.send = func(context.Context, int) error { return errors.New("connection reset") }
	h.runOnce(t)
	if h.sender.calls != 1 || len(h.store.retried) != 1 {
		t.Errorf("calls = %d, retried %+v", h.sender.calls, h.store.retried)
	}
}
