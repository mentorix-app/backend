package clienthealth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
)

const (
	handlerTestSecret = "test-secret-test-secret-test-secret"
	dailyPath         = "/client/health/daily"
)

// anyTrainer stands in for the role check, which needs a database.
func anyTrainer(next echo.HandlerFunc) echo.HandlerFunc { return next }

func healthEcho(t *testing.T, store *fakeStore) *echo.Echo {
	t.Helper()
	return healthEchoAs(t, store, anyTrainer)
}

func healthEchoAs(t *testing.T, store *fakeStore, trainer echo.MiddlewareFunc) *echo.Echo {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	NewHandlers(newTestService(store), trainer, handlerTestSecret).Mount(e)
	return e
}

func bearer(t *testing.T, userID uuid.UUID) string {
	t.Helper()
	claims := jwt.RegisteredClaims{
		Issuer:    auth.Issuer,
		Subject:   userID.String(),
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(handlerTestSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return "Bearer " + token
}

func do(e *echo.Echo, method, target, authz, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	}
	if authz != "" {
		req.Header.Set(echo.HeaderAuthorization, authz)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func assertError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) httpx.ErrorBody {
	t.Helper()
	var body httpx.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Errorf("decode error body %q: %v", rec.Body.String(), err)
		return body
	}
	if rec.Code != status || body.Code != code || body.Message == "" {
		t.Errorf("status = %d body = %s, want %d %s", rec.Code, rec.Body.String(), status, code)
	}
	return body
}

const oneDayBody = `{"source":"ios_healthkit","items":[{"date":"2026-12-09","steps":10}]}`

func TestRoutes_requireAToken(t *testing.T) {
	store := &fakeStore{}
	e := healthEcho(t, store)
	for _, rt := range []struct{ method, target, body string }{
		{http.MethodGet, dailyPath + "?from=2026-12-01&to=2026-12-02", ""},
		{http.MethodPut, dailyPath, oneDayBody},
		{http.MethodPut, dailyPath, strings.Repeat(" ", 20000)},
		{http.MethodDelete, dailyPath, ""},
	} {
		rec := do(e, rt.method, rt.target, "", rt.body)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", rt.method, rt.target, rec.Code)
		}
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times without a token", store.calls)
	}
}

func TestPut_storesTheDaysOfTheTokenUser(t *testing.T) {
	user := uuid.New()
	store := &fakeStore{}
	body := `{"source":"android_health_connect","user_id":"` + uuid.NewString() + `","items":[` +
		`{"date":"2026-12-09","steps":10000.0,"body_weight_kg":78.4,"avg_heart_rate":null}]}`
	rec := do(healthEcho(t, store), http.MethodPut, dailyPath, bearer(t, user), body)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if store.syncUser != user || store.syncSource != "android_health_connect" || len(store.synced) != 1 {
		t.Fatalf("store got %s %q %+v", store.syncUser, store.syncSource, store.synced)
	}
	got := store.synced[0]
	if got.Steps == nil || *got.Steps != 10000 || got.BodyWeightKg == nil || *got.BodyWeightKg != 78.4 || got.AvgHeartRate != nil {
		t.Fatalf("day = %+v", got)
	}
}

func TestPut_badBodies(t *testing.T) {
	item := func(fields string) string {
		return `{"source":"ios_healthkit","items":[{"date":"2026-12-09",` + fields + `}]}`
	}
	for name, body := range map[string]string{
		"no body":          "",
		"not JSON":         `{"source":`,
		"a list":           `[]`,
		"items not a list": `{"source":"ios_healthkit","items":{}}`,
		"string metric":    item(`"steps":"987654"`),
		"NaN":              item(`"steps":NaN`),
		"Infinity":         item(`"body_weight_kg":Infinity`),
		"huge number":      item(`"steps":987654e999`),
		"boolean metric":   item(`"sleep_minutes":true`),
		"date as a number": `{"source":"ios_healthkit","items":[{"date":987654}]}`,
		"fraction":         item(`"steps":987654.5`),
		"out of range":     item(`"steps":987654`),
		"empty items":      `{"source":"ios_healthkit","items":[]}`,
		"missing items":    `{"source":"ios_healthkit"}`,
		"unknown source":   `{"source":"987654","items":[{"date":"2026-12-09"}]}`,
		"duplicate dates":  `{"source":"ios_healthkit","items":[{"date":"2026-12-09"},{"date":"2026-12-09"}]}`,
	} {
		store := &fakeStore{}
		rec := do(healthEcho(t, store), http.MethodPut, dailyPath, bearer(t, uuid.New()), body)
		got := assertError(t, rec, http.StatusBadRequest, "bad_request")
		if strings.Contains(got.Message, "987654") {
			t.Errorf("%s: message %q echoes the value", name, got.Message)
		}
		if store.calls != 0 {
			t.Errorf("%s: store called", name)
		}
	}
}

// fullPacket is 31 days with every metric at a long but ordinary width.
func fullPacket() string {
	items := make([]string, 0, MaxItems)
	for i := range MaxItems {
		items = append(items, fmt.Sprintf(`{
      "date": "%s",
      "steps": 123456.0,
      "active_energy_kcal": 12345.000000000000,
      "resting_heart_rate": 120.00000000000000,
      "avg_heart_rate": 145.00000000000000,
      "sleep_minutes": 1234.0000000000000,
      "body_weight_kg": 123.45600128173828
    }`, fixedNow.AddDate(0, 0, -i).Format(time.DateOnly)))
	}
	return `{
  "source": "android_health_connect",
  "items": [
    ` + strings.Join(items, ",\n    ") + `
  ]
}`
}

func TestPut_bodyLimit(t *testing.T) {
	store := &fakeStore{}
	body := fullPacket()
	rec := do(healthEcho(t, store), http.MethodPut, dailyPath, bearer(t, uuid.New()), body)
	if rec.Code != http.StatusNoContent || len(store.synced) != MaxItems {
		t.Fatalf("a full packet of %d bytes: status = %d, body = %s", len(body), rec.Code, rec.Body.String())
	}

	over := `{"source":"ios_healthkit","padding":"` + strings.Repeat("a", 17000) + `"}`
	rec = do(healthEcho(t, &fakeStore{}), http.MethodPut, dailyPath, bearer(t, uuid.New()), over)
	assertError(t, rec, http.StatusRequestEntityTooLarge, "payload_too_large")

	// Without a declared length the limit is hit while decoding.
	req := httptest.NewRequest(http.MethodPut, dailyPath, strings.NewReader(over))
	req.ContentLength = -1
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.Header.Set(echo.HeaderAuthorization, bearer(t, uuid.New()))
	chunked := httptest.NewRecorder()
	healthEcho(t, &fakeStore{}).ServeHTTP(chunked, req)
	assertError(t, chunked, http.StatusRequestEntityTooLarge, "payload_too_large")
}

func TestPut_storeErrors(t *testing.T) {
	rec := do(healthEcho(t, &fakeStore{syncErr: ErrUserNotFound}), http.MethodPut, dailyPath, bearer(t, uuid.New()), oneDayBody)
	assertError(t, rec, http.StatusNotFound, "user_not_found")

	rec = do(healthEcho(t, &fakeStore{syncErr: errors.New("pg: detail 987654")}), http.MethodPut, dailyPath, bearer(t, uuid.New()), oneDayBody)
	if body := assertError(t, rec, http.StatusInternalServerError, "internal_error"); strings.Contains(body.Message, "987654") {
		t.Errorf("the cause reached the body: %s", rec.Body.String())
	}
}

func TestList_returnsItemsForTheTokenUser(t *testing.T) {
	user := uuid.New()
	steps, weight := 0, 78.4
	store := &fakeStore{listed: []Day{{
		Date: "2026-12-02", Steps: &steps, BodyWeightKg: &weight, Source: "ios_healthkit",
		SyncedAt: time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
	}}}
	rec := do(healthEcho(t, store), http.MethodGet, dailyPath+"?from=2026-12-01&to=2026-12-31&user_id="+uuid.NewString(), bearer(t, user), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if store.listUser != user {
		t.Fatalf("store user = %s, want the token user %s", store.listUser, user)
	}
	want := `{"items":[{"date":"2026-12-02","steps":0,"active_energy_kcal":null,"resting_heart_rate":null,` +
		`"avg_heart_rate":null,"sleep_minutes":null,"body_weight_kg":78.4,"source":"ios_healthkit","synced_at":"2026-12-02T08:00:00Z"}]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body = %s\nwant   %s", got, want)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store", got)
	}
}

func TestList_emptyBadQueryAndFailure(t *testing.T) {
	rec := do(healthEcho(t, &fakeStore{}), http.MethodGet, dailyPath+"?from=2026-12-01&to=2026-12-31", bearer(t, uuid.New()), "")
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != `{"items":[]}` {
		t.Errorf("status = %d body = %s", rec.Code, got)
	}
	rec = do(healthEcho(t, &fakeStore{}), http.MethodGet, dailyPath, bearer(t, uuid.New()), "")
	assertError(t, rec, http.StatusBadRequest, "bad_request")
	rec = do(healthEcho(t, &fakeStore{listErr: errors.New("boom")}), http.MethodGet, dailyPath+"?from=2026-12-01&to=2026-12-31", bearer(t, uuid.New()), "")
	assertError(t, rec, http.StatusInternalServerError, "internal_error")
}

func TestDelete(t *testing.T) {
	user := uuid.New()
	store := &fakeStore{}
	rec := do(healthEcho(t, store), http.MethodDelete, dailyPath, bearer(t, user), "")
	if rec.Code != http.StatusNoContent || store.delUser != user {
		t.Errorf("status = %d, deleted for %s, want 204 for %s", rec.Code, store.delUser, user)
	}
	rec = do(healthEcho(t, &fakeStore{delErr: ErrUserNotFound}), http.MethodDelete, dailyPath, bearer(t, user), "")
	assertError(t, rec, http.StatusNotFound, "user_not_found")
	rec = do(healthEcho(t, &fakeStore{delErr: errors.New("boom")}), http.MethodDelete, dailyPath, bearer(t, user), "")
	assertError(t, rec, http.StatusInternalServerError, "internal_error")
}
