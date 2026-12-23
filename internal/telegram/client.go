package telegram

import (
	"net/http"
	"net/url"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// HTTPClient is the shared client for every call to Telegram, so a slow
// Telegram cannot hold a request or startup forever.
var HTTPClient = &http.Client{Timeout: 10 * time.Second}

// NewBotAPI builds a Bot API client without the getMe call that
// tgbotapi.NewBotAPI makes, so it cannot fail on the network. Self stays empty;
// the app only sends requests and receives updates by webhook.
//
// The errors of its calls carry no request URL, which contains the token, so
// they are safe to log.
func NewBotAPI(token string) *tgbotapi.BotAPI {
	// Escaping leaves a real token as it is. It keeps a malformed one from
	// failing inside tgbotapi, before the client below, with the URL in the text.
	api := &tgbotapi.BotAPI{Token: url.PathEscape(token), Client: urlFreeClient{HTTPClient}, Buffer: 100}
	api.SetAPIEndpoint(tgbotapi.APIEndpoint)
	return api
}

// urlFreeClient applies StripURL to the errors of the client it wraps.
type urlFreeClient struct {
	client tgbotapi.HTTPClient
}

func (c urlFreeClient) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.client.Do(req)
	return resp, StripURL(err)
}
