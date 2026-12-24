package apns

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	testTeam   = "TEAM123456"
	testKeyID  = "KEY9876543"
	testDevice = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
)

type seenRequest struct {
	host, proto, method, path, body string
	header                          http.Header
}

// fakeAPNs is a local HTTP/2 stand-in for one Apple host.
type fakeAPNs struct {
	mu       sync.Mutex
	requests []seenRequest
	answer   func(call int, w http.ResponseWriter)
	server   *httptest.Server
}

func newFake(t *testing.T, name string) *fakeAPNs {
	t.Helper()
	f := &fakeAPNs{}
	f.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, seenRequest{name, r.Proto, r.Method, r.URL.Path, string(body), r.Header.Clone()})
		call, answer := len(f.requests), f.answer
		f.mu.Unlock()
		if answer != nil {
			answer(call, w)
		}
	}))
	f.server.EnableHTTP2 = true
	f.server.StartTLS()
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeAPNs) seen() []seenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seenRequest(nil), f.requests...)
}

type testSetup struct {
	client              *Client
	production, sandbox *fakeAPNs
	key                 *ecdsa.PrivateKey
	now                 time.Time
}

func setup(t *testing.T) *testSetup {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	s := &testSetup{production: newFake(t, "production"), sandbox: newFake(t, "sandbox"), key: key,
		now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)}
	// Both test servers use the same certificate, so one transport trusts both.
	s.client = NewClient(testTeam, testKeyID, key,
		WithClock(func() time.Time { return s.now }),
		WithEndpoints(s.production.server.URL, s.sandbox.server.URL),
		WithTransport(s.production.server.Client().Transport))
	return s
}

func testNotification(environment string) Notification {
	return Notification{Environment: environment, DeviceToken: testDevice, ID: "7f9c24e8-3b12-4c56-9d0a-1f2e3d4c5b6a",
		Expiration: time.Unix(1_900_000_000, 0), Payload: []byte(`{"aps":{}}`)}
}

func (s *testSetup) push(t *testing.T) Response {
	t.Helper()
	res, err := s.client.Push(context.Background(), testNotification("production"))
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	return res
}

func (s *testSetup) claims(t *testing.T, authorization string) (map[string]any, jwt.MapClaims) {
	t.Helper()
	raw, ok := strings.CutPrefix(authorization, "bearer ")
	if !ok {
		t.Fatalf("authorization = %q", authorization)
	}
	claims := jwt.MapClaims{}
	token, err := jwt.NewParser(jwt.WithValidMethods([]string{"ES256"}), jwt.WithoutClaimsValidation()).
		ParseWithClaims(raw, claims, func(*jwt.Token) (any, error) { return &s.key.PublicKey, nil })
	if err != nil {
		t.Fatalf("provider token: %v", err)
	}
	return token.Header, claims
}

func TestPush_requestHeadersHostAndProviderToken(t *testing.T) {
	s := setup(t)

	for _, environment := range []string{"production", "sandbox"} {
		res, err := s.client.Push(context.Background(), testNotification(environment))
		if err != nil || res.Status != 200 {
			t.Fatalf("Push(%s) = %+v, %v", environment, res, err)
		}
	}

	for name, fake := range map[string]*fakeAPNs{"production": s.production, "sandbox": s.sandbox} {
		seen := fake.seen()
		if len(seen) != 1 {
			t.Fatalf("%s requests = %d, want 1", name, len(seen))
		}
		r := seen[0]
		if r.proto != "HTTP/2.0" || r.method != http.MethodPost || r.path != "/3/device/"+testDevice || r.body != `{"aps":{}}` {
			t.Errorf("%s request = %s %s %s %s", name, r.proto, r.method, r.path, r.body)
		}
		for header, want := range map[string]string{
			"apns-topic": "com.mentorix.mobile", "apns-push-type": "alert", "apns-priority": "10",
			"apns-expiration": "1900000000", "apns-collapse-id": testNotification("").ID, "apns-id": testNotification("").ID,
		} {
			if got := r.header.Get(header); got != want {
				t.Errorf("%s %s = %q, want %q", name, header, got, want)
			}
		}
		header, claims := s.claims(t, r.header.Get("authorization"))
		if header["kid"] != testKeyID || claims["iss"] != testTeam || claims["iat"] != float64(s.now.Unix()) || len(claims) != 2 {
			t.Errorf("token header = %v, claims = %v", header, claims)
		}
	}
}

func TestPush_providerTokenIsCachedAndRenewedAfter45Minutes(t *testing.T) {
	s := setup(t)
	start := s.now
	for _, after := range []time.Duration{0, 20 * time.Minute, 45*time.Minute - time.Second, 45 * time.Minute, 46 * time.Minute} {
		s.now = start.Add(after)
		s.push(t)
	}

	seen := s.production.seen()
	auth := func(i int) string { return seen[i].header.Get("authorization") }
	if auth(0) != auth(1) || auth(1) != auth(2) || auth(2) == auth(3) || auth(3) != auth(4) {
		t.Fatal("want one token until 45 minutes, then one new token")
	}
}

func TestPush_expiredProviderTokenIsRenewedAndRetriedOnce(t *testing.T) {
	s := setup(t)
	s.production.answer = func(call int, w http.ResponseWriter) {
		if call == 2 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"reason":"ExpiredProviderToken"}`)
		}
	}
	s.push(t)
	s.now = s.now.Add(30 * time.Minute)

	res := s.push(t)

	seen := s.production.seen()
	if res.Status != 200 || len(seen) != 3 || seen[1].header.Get("authorization") == seen[2].header.Get("authorization") {
		t.Fatalf("status = %d, requests = %d, want a retry with a new token", res.Status, len(seen))
	}
}

// Apple refuses a token that changes more than once in 20 minutes, so only a token at
// least that old is replaced, however often Apple calls it expired.
func TestPush_aYoungTokenIsNotRenewed(t *testing.T) {
	s := setup(t)
	start := s.now
	s.production.answer = func(call int, w http.ResponseWriter) {
		if call > 1 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"reason":"ExpiredProviderToken"}`)
		}
	}
	s.push(t)

	for _, step := range []struct {
		after            time.Duration
		requests, tokens int
	}{
		{20*time.Minute - time.Second, 2, 1}, // too young: no retry
		{20 * time.Minute, 4, 2},             // renewed and sent again
		{21 * time.Minute, 5, 2},             // the new one is young
	} {
		s.now = start.Add(step.after)
		res := s.push(t)

		tokens := map[string]bool{}
		for _, r := range s.production.seen() {
			tokens[r.header.Get("authorization")] = true
		}
		if res.Reason != "ExpiredProviderToken" || len(s.production.seen()) != step.requests || len(tokens) != step.tokens {
			t.Fatalf("after %v: requests = %d, tokens = %d, want %d and %d", step.after, len(s.production.seen()), len(tokens), step.requests, step.tokens)
		}
	}
}

func TestPush_concurrentSendsShareOneToken(t *testing.T) {
	s := setup(t)
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.client.Push(context.Background(), testNotification("production")); err != nil {
				t.Errorf("Push: %v", err)
			}
		}()
	}
	wg.Wait()

	tokens := map[string]bool{}
	for _, r := range s.production.seen() {
		tokens[r.header.Get("authorization")] = true
	}
	if len(tokens) != 1 {
		t.Fatalf("tokens = %d, want 1", len(tokens))
	}
}

func TestPush_readsTheReasonAndTheTimestamp(t *testing.T) {
	tests := []struct {
		name, body, reason string
		status             int
		at                 time.Time
	}{
		{"unregistered", `{"reason":"Unregistered","timestamp":1766000000123}`, "Unregistered", 410, time.UnixMilli(1766000000123)},
		{"bad token", `{"reason":"BadDeviceToken"}`, "BadDeviceToken", 400, time.Time{}},
		{"not json", `<html>` + testDevice, "", 500, time.Time{}},
		{"a reason that is not a word", `{"reason":"` + testDevice + ` x"}`, "", 400, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setup(t)
			s.production.answer = func(_ int, w http.ResponseWriter) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}

			res := s.push(t)

			if res.Status != tt.status || res.Reason != tt.reason || !res.UnregisteredAt.Equal(tt.at) {
				t.Fatalf("response = %+v", res)
			}
		})
	}
}

func TestPush_transportErrorsNeverHoldTheDeviceOrProviderToken(t *testing.T) {
	s := setup(t)
	s.production.server.Close()

	_, err := s.client.Push(context.Background(), testNotification("production"))

	var transport *TransportError
	if !errors.As(err, &transport) || transport.Timeout {
		t.Fatalf("error = %v, want a transport error", err)
	}
	if strings.Contains(err.Error(), testDevice) || strings.Contains(err.Error(), "eyJ") {
		t.Fatalf("error %q holds a token", err)
	}
}

func TestPush_aSlowAnswerEndsWithTheContext(t *testing.T) {
	s := setup(t)
	release := make(chan struct{})
	s.sandbox.answer = func(int, http.ResponseWriter) { <-release }
	// Runs before the server's Close, which waits for the handler.
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(200*time.Millisecond))
	defer cancel()

	_, err := s.client.Push(ctx, testNotification("sandbox"))

	var transport *TransportError
	if !errors.As(err, &transport) || !transport.Timeout || strings.Contains(err.Error(), testDevice) {
		t.Fatalf("error = %v, want a timeout without the token", err)
	}
}

func TestPush_unknownEnvironmentSendsNothing(t *testing.T) {
	s := setup(t)

	_, err := s.client.Push(context.Background(), testNotification("staging"))

	if err == nil || len(s.production.seen())+len(s.sandbox.seen()) != 0 {
		t.Fatalf("error = %v, want no request", err)
	}
}

func TestNewClient_usesApplesHosts(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	c := NewClient(testTeam, testKeyID, key)
	if c.hosts["production"] != "https://api.push.apple.com" || c.hosts["sandbox"] != "https://api.sandbox.push.apple.com" {
		t.Fatalf("hosts = %v", c.hosts)
	}
}

// APNs speaks HTTP/2 only. This goes through the transport NewClient builds, with the test
// server's certificate trusted.
func TestNewClient_speaksHTTP2(t *testing.T) {
	s := setup(t)
	client := NewClient(testTeam, testKeyID, s.key, WithEndpoints(s.production.server.URL, s.sandbox.server.URL))
	transport := client.http.Transport.(*http.Transport)
	transport.TLSClientConfig = s.production.server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()

	if _, err := client.Push(context.Background(), testNotification("production")); err != nil {
		t.Fatalf("Push: %v", err)
	}

	if seen := s.production.seen(); len(seen) != 1 || seen[0].proto != "HTTP/2.0" {
		t.Fatalf("requests = %+v, want one over HTTP/2", seen)
	}
}
