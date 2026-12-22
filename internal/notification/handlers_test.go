package notification

import (
	"context"
	"encoding/json"
	"errors"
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

const handlerTestSecret = "test-secret-test-secret-test-secret"

type fakeSettings struct {
	stored Settings
	getErr error
	putErr error
	user   uuid.UUID
	puts   []Settings
	calls  int
}

func (f *fakeSettings) Get(_ context.Context, userID uuid.UUID) (Settings, error) {
	f.calls++
	f.user = userID
	return f.stored, f.getErr
}

func (f *fakeSettings) Put(_ context.Context, userID uuid.UUID, s Settings) error {
	f.calls++
	f.user = userID
	f.puts = append(f.puts, s)
	return f.putErr
}

func settingsRequest(t *testing.T, store *fakeSettings, method string, userID uuid.UUID, body string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	NewHandlers(store, handlerTestSecret).Mount(e)
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, "/client/notification-settings", nil)
	} else {
		req = httptest.NewRequest(method, "/client/notification-settings", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	}
	if userID != uuid.Nil {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
			Issuer:    auth.Issuer,
			Subject:   userID.String(),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		}).SignedString([]byte(handlerTestSecret))
		if err != nil {
			t.Fatalf("sign token: %v", err)
		}
		req.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body httpx.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body.Code
}

const allSettings = `{"trainer_replies":false,"program_updates":true,"leaderboard_new":false,"leaderboard_overtaken":true,"leaderboard_reactions":false}`

func TestSettingsRoutes_requireAToken(t *testing.T) {
	store := &fakeSettings{}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if rec := settingsRequest(t, store, method, uuid.Nil, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", method, rec.Code)
		}
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times without a token", store.calls)
	}
}

func TestSettingsGet_returnsTheFiveCategoriesOfTheTokenUser(t *testing.T) {
	user := uuid.New()
	store := &fakeSettings{stored: Settings{ProgramUpdates: true, LeaderboardOvertaken: true}}

	rec := settingsRequest(t, store, http.MethodGet, user, "")

	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != allSettings || store.user != user {
		t.Fatalf("status = %d, body = %s, user = %s", rec.Code, rec.Body.String(), store.user)
	}
}

func TestSettingsPut_replacesAndReturnsTheSettings(t *testing.T) {
	user := uuid.New()
	store := &fakeSettings{}

	rec := settingsRequest(t, store, http.MethodPut, user, allSettings)

	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != allSettings || store.user != user {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if want := (Settings{ProgramUpdates: true, LeaderboardOvertaken: true}); len(store.puts) != 1 || store.puts[0] != want {
		t.Fatalf("puts = %+v", store.puts)
	}
}

func TestSettingsPut_refusesAnIncompleteOrInvalidBody(t *testing.T) {
	fields := []string{"trainer_replies", "program_updates", "leaderboard_new", "leaderboard_overtaken", "leaderboard_reactions"}
	bodies := map[string]string{
		"no body": "", "empty object": `{}`, "null": `null`, "not json": `{`, "array": `[]`,
		"string value": strings.Replace(allSettings, `"trainer_replies":false`, `"trainer_replies":"no"`, 1),
	}
	for _, field := range fields {
		var all map[string]any
		if err := json.Unmarshal([]byte(allSettings), &all); err != nil {
			t.Fatalf("decode: %v", err)
		}
		for name, value := range map[string]any{"null": nil, "missing": "drop"} {
			body := map[string]any{}
			for k, v := range all {
				body[k] = v
			}
			if value == "drop" {
				delete(body, field)
			} else {
				body[field] = value
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			bodies[field+" "+name] = string(encoded)
		}
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			store := &fakeSettings{}
			rec := settingsRequest(t, store, http.MethodPut, uuid.New(), body)
			if rec.Code != http.StatusBadRequest || errorCode(t, rec) != "bad_request" || store.calls != 0 {
				t.Fatalf("status = %d, body = %s, store calls = %d", rec.Code, rec.Body.String(), store.calls)
			}
		})
	}
}

func TestSettingsPut_bodyOverTheLimit(t *testing.T) {
	store := &fakeSettings{}
	rec := settingsRequest(t, store, http.MethodPut, uuid.New(), `{"x":"`+strings.Repeat("a", 17000)+`"}`)
	if rec.Code != http.StatusRequestEntityTooLarge || store.calls != 0 {
		t.Fatalf("status = %d, store calls = %d", rec.Code, store.calls)
	}
}

func TestSettings_errors(t *testing.T) {
	boom := errors.New("boom secret")
	tests := []struct {
		name, method, body, code string
		store                    *fakeSettings
		status                   int
	}{
		{"put for a deleted account", http.MethodPut, allSettings, "user_not_found", &fakeSettings{putErr: ErrUserNotFound}, 404},
		{"put fails", http.MethodPut, allSettings, "internal_error", &fakeSettings{putErr: boom}, 500},
		{"get fails", http.MethodGet, "", "internal_error", &fakeSettings{getErr: boom}, 500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := settingsRequest(t, tt.store, tt.method, uuid.New(), tt.body)
			if rec.Code != tt.status || errorCode(t, rec) != tt.code || strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
		})
	}
}
