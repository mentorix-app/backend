// Package apns sends one iOS notification straight to the Apple Push Notification
// service over HTTP/2.
//
// Nothing this package returns holds the signing key, the provider token or a device
// token: the address of a request ends with the device token, so no error of the HTTP
// client is passed on as it is.
package apns

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Topic is the bundle id of the iOS app.
const Topic = "com.mentorix.mobile"

// The values of the apns_environment of a device. They pick the host.
const (
	EnvironmentProduction = "production"
	EnvironmentSandbox    = "sandbox"
)

// ReasonExpiredProviderToken is Apple's reason for a provider token that is too old.
const ReasonExpiredProviderToken = "ExpiredProviderToken"

const (
	// Apple's limits for the provider token: not older than an hour, not renewed more
	// often than every 20 minutes.
	tokenRenewAfter = 45 * time.Minute
	tokenMinAge     = 20 * time.Minute

	responseMaxBytes = 4096
)

// Notification is one alert for one device.
type Notification struct {
	Environment string // EnvironmentProduction or EnvironmentSandbox
	DeviceToken string // hex
	// ID is a UUID. It is the apns-id and the collapse id: a repeat of the same
	// notification replaces the first one on the screen.
	ID         string
	Expiration time.Time // Apple stops trying to deliver at this time
	Payload    []byte
}

// Response is what Apple answered.
type Response struct {
	Status int
	Reason string // Apple's reason word, "" on success or when there is none
	// UnregisteredAt is set on a 410: the last time Apple knew the token was not valid.
	UnregisteredAt time.Time
}

// TransportError means there is no answer: the notification may or may not have been
// accepted.
type TransportError struct {
	Timeout bool
	detail  string
}

func (e *TransportError) Error() string { return "apns: " + e.detail }

// Client sends notifications. It keeps one HTTP/2 connection per host and one provider
// token. It is safe for concurrent use.
type Client struct {
	teamID, keyID string
	key           *ecdsa.PrivateKey
	hosts         map[string]string
	http          *http.Client
	now           func() time.Time

	mu       sync.Mutex // guards the fields below
	token    string
	issuedAt time.Time
}

// Option configures a Client.
type Option func(*Client)

// WithClock replaces time.Now, for tests.
func WithClock(now func() time.Time) Option {
	return func(c *Client) { c.now = now }
}

// WithEndpoints replaces Apple's two hosts, for tests.
func WithEndpoints(production, sandbox string) Option {
	return func(c *Client) {
		c.hosts = map[string]string{EnvironmentProduction: production, EnvironmentSandbox: sandbox}
	}
}

// WithTransport replaces the HTTP transport, for tests.
func WithTransport(rt http.RoundTripper) Option {
	return func(c *Client) { c.http.Transport = rt }
}

// NewClient builds the client with the team's .p8 key.
func NewClient(teamID, keyID string, key *ecdsa.PrivateKey, opts ...Option) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ForceAttemptHTTP2 = true
	// A connection that died without a word is found by a ping, not by a send timing out.
	transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 5 * time.Second}
	c := &Client{
		teamID: teamID,
		keyID:  keyID,
		key:    key,
		hosts: map[string]string{
			EnvironmentProduction: "https://api.push.apple.com",
			EnvironmentSandbox:    "https://api.sandbox.push.apple.com",
		},
		http: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Push sends one notification and returns Apple's answer, whatever it is. The error is
// a *TransportError when there was no answer. The context bounds the whole call. An
// expired provider token that is old enough to be replaced is renewed and the notification
// sent once more.
func (c *Client) Push(ctx context.Context, n Notification) (Response, error) {
	host, ok := c.hosts[n.Environment]
	if !ok {
		return Response{}, errors.New("apns: unknown environment")
	}
	token, err := c.providerToken()
	if err != nil {
		return Response{}, err
	}
	res, err := c.post(ctx, host, token, n)
	if err != nil || res.Reason != ReasonExpiredProviderToken {
		return res, err
	}
	fresh, err := c.renewToken(token)
	if err != nil || fresh == token {
		return res, err
	}
	return c.post(ctx, host, fresh, n)
}

func (c *Client) providerToken() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.token != "" && c.age(now) < tokenRenewAfter {
		return c.token, nil
	}
	return c.signLocked(now)
}

// renewToken replaces the token Apple called expired, unless it is younger than
// tokenMinAge: then it is returned as it is. When another send already replaced it, that
// one is returned.
func (c *Client) renewToken(rejected string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.token != rejected || c.age(now) < tokenMinAge {
		return c.token, nil
	}
	return c.signLocked(now)
}

// age is the age of the token by the wall clock, which is what Apple compares; the
// monotonic clock stands still while a machine is suspended.
func (c *Client) age(now time.Time) time.Duration {
	return time.Duration(now.Unix()-c.issuedAt.Unix()) * time.Second
}

func (c *Client) signLocked(now time.Time) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"iss": c.teamID, "iat": now.Unix()})
	token.Header["kid"] = c.keyID
	signed, err := token.SignedString(c.key)
	if err != nil {
		return "", errors.New("apns: cannot sign the provider token")
	}
	c.token, c.issuedAt = signed, now
	return signed, nil
}

var reasonPattern = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

func (c *Client) post(ctx context.Context, host, token string, n Notification) (Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/3/device/"+url.PathEscape(n.DeviceToken),
		bytes.NewReader(n.Payload))
	if err != nil {
		// The error would quote the address.
		return Response{}, errors.New("apns: cannot build the request")
	}
	req.Header.Set("Authorization", "bearer "+token)
	req.Header.Set("apns-topic", Topic)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("apns-expiration", strconv.FormatInt(n.Expiration.Unix(), 10))
	req.Header.Set("apns-collapse-id", n.ID)
	req.Header.Set("apns-id", n.ID)

	resp, err := c.http.Do(req)
	if err != nil {
		return Response{}, transportError(err, n.DeviceToken, token)
	}
	defer func() { _ = resp.Body.Close() }()
	res := Response{Status: resp.StatusCode}
	// The body is read to the end so the stream closes cleanly. An unreadable body leaves
	// the reason empty.
	body, err := io.ReadAll(io.LimitReader(resp.Body, responseMaxBytes))
	if err != nil || resp.StatusCode == http.StatusOK {
		return res, nil
	}
	var answer struct {
		Reason    string `json:"reason"`
		Timestamp int64  `json:"timestamp"` // milliseconds
	}
	if json.Unmarshal(body, &answer) != nil {
		return res, nil
	}
	if reasonPattern.MatchString(answer.Reason) {
		res.Reason = answer.Reason
	}
	if answer.Timestamp > 0 {
		res.UnregisteredAt = time.UnixMilli(answer.Timestamp)
	}
	return res, nil
}

// transportError keeps the cause and drops the address: *url.Error quotes it, with the
// device token.
func transportError(err error, secrets ...string) *TransportError {
	var netErr net.Error
	out := &TransportError{Timeout: errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout())}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	detail := fmt.Sprint(err)
	for _, secret := range secrets {
		detail = strings.ReplaceAll(detail, secret, "[redacted]")
	}
	out.detail = detail
	return out
}
