package clientsticker

import (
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

func stickerEcho(t *testing.T, store *fakeStore) *echo.Echo {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	NewHandlers(newTestService(store), handlerTestSecret).Mount(e)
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

func errorBody(t *testing.T, rec *httptest.ResponseRecorder) httpx.ErrorBody {
	t.Helper()
	var body httpx.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestRoutes_requireAToken(t *testing.T) {
	store := &fakeStore{}
	e := stickerEcho(t, store)
	for _, rt := range []struct{ method, target, body string }{
		{http.MethodGet, "/client/stickers?from=2026-12-01&to=2026-12-02", ""},
		{http.MethodPut, "/client/stickers/2026-12-09", `{"icon":"run","color":"sky","text":"x"}`},
		{http.MethodDelete, "/client/stickers/2026-12-09", ""},
	} {
		rec := do(e, rt.method, rt.target, "", rt.body)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", rt.method, rt.target, rec.Code)
		}
		if body := errorBody(t, rec); body.Code == "" || body.Message == "" {
			t.Errorf("%s %s: body = %s", rt.method, rt.target, rec.Body.String())
		}
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times without a token", store.calls)
	}
}

func TestList_returnsItemsForTheTokenUser(t *testing.T) {
	user := uuid.New()
	created := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	store := &fakeStore{listed: []Sticker{
		{Date: "2026-12-02", Icon: "run", Color: "sky", Text: "5k", CreatedAt: created, ModifiedAt: created.Add(time.Hour)},
	}}
	rec := do(stickerEcho(t, store), http.MethodGet, "/client/stickers?from=2026-12-01&to=2026-12-31&user_id="+uuid.NewString(), bearer(t, user), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if store.listUser != user {
		t.Fatalf("store user = %s, want the token user %s", store.listUser, user)
	}
	want := `{"items":[{"date":"2026-12-02","icon":"run","color":"sky","text":"5k","created_at":"2026-12-01T08:00:00Z","modified_at":"2026-12-01T09:00:00Z"}]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body = %s\nwant   %s", got, want)
	}
}

func TestList_emptyIsAnArray(t *testing.T) {
	rec := do(stickerEcho(t, &fakeStore{}), http.MethodGet, "/client/stickers?from=2026-12-01&to=2026-12-31", bearer(t, uuid.New()), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"items":[]}` {
		t.Fatalf("body = %s", got)
	}
}

func TestList_badQuery(t *testing.T) {
	for _, target := range []string{
		"/client/stickers",
		"/client/stickers?from=2026-12-01",
		"/client/stickers?to=2026-12-01",
		"/client/stickers?from=2026-12-05&to=2026-12-01",
		"/client/stickers?from=2026-1-5&to=2026-12-01",
		"/client/stickers?from=2026-01-01&to=2026-12-31",
	} {
		rec := do(stickerEcho(t, &fakeStore{}), http.MethodGet, target, bearer(t, uuid.New()), "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", target, rec.Code)
			continue
		}
		if body := errorBody(t, rec); body.Code != "bad_request" || body.Message == "" {
			t.Errorf("%s: body = %s", target, rec.Body.String())
		}
	}
}

func TestPut_createsAndReturnsTheSticker(t *testing.T) {
	user := uuid.New()
	created := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	store := &fakeStore{upserted: Sticker{Date: "2026-12-09", Icon: "gym", Color: "lime", Text: "Legs", CreatedAt: created, ModifiedAt: created}}
	body := `{"icon":"gym","color":"lime","text":"  Legs  ","user_id":"` + uuid.NewString() + `"}`
	rec := do(stickerEcho(t, store), http.MethodPut, "/client/stickers/2026-12-09", bearer(t, user), body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if store.putUser != user || store.putText != "Legs" {
		t.Fatalf("store user = %s text = %q", store.putUser, store.putText)
	}
	want := `{"date":"2026-12-09","icon":"gym","color":"lime","text":"Legs","created_at":"2026-12-09T10:00:00Z","modified_at":"2026-12-09T10:00:00Z"}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body = %s\nwant   %s", got, want)
	}
}

func TestPut_badRequests(t *testing.T) {
	tests := []struct {
		name, target, body string
	}{
		{"invalid JSON", "/client/stickers/2026-12-09", `{"icon":`},
		{"empty body", "/client/stickers/2026-12-09", ``},
		{"unknown icon", "/client/stickers/2026-12-09", `{"icon":"rocket","color":"sky","text":"x"}`},
		{"unknown color", "/client/stickers/2026-12-09", `{"icon":"run","color":"red","text":"x"}`},
		{"blank text", "/client/stickers/2026-12-09", `{"icon":"run","color":"sky","text":"  "}`},
		{"malformed date", "/client/stickers/2026-1-5", `{"icon":"run","color":"sky","text":"x"}`},
		{"too far ahead", "/client/stickers/2030-01-01", `{"icon":"run","color":"sky","text":"x"}`},
		{"text is a number", "/client/stickers/2026-12-09", `{"icon":"run","color":"lime","text":123}`},
		{"wrong field types", "/client/stickers/2026-12-09", `{"icon":1,"color":"sky","text":"x"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{}
			rec := do(stickerEcho(t, store), http.MethodPut, tt.target, bearer(t, uuid.New()), tt.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if body := errorBody(t, rec); body.Code != "bad_request" || body.Message == "" {
				t.Fatalf("body = %s", rec.Body.String())
			}
			if store.calls != 0 {
				t.Fatalf("store called for a refused request")
			}
		})
	}
}

func TestPut_bodyOverTheLimitIs413(t *testing.T) {
	big := `{"icon":"run","color":"sky","text":"` + strings.Repeat("a", 20000) + `"}`
	rec := do(stickerEcho(t, &fakeStore{}), http.MethodPut, "/client/stickers/2026-12-09", bearer(t, uuid.New()), big)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if body := errorBody(t, rec); body.Code != "payload_too_large" {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestPut_badTokenIsAnsweredBeforeTheBodyLimit(t *testing.T) {
	big := `{"text":"` + strings.Repeat("a", 20000) + `"}`
	rec := do(stickerEcho(t, &fakeStore{}), http.MethodPut, "/client/stickers/2026-12-09", "Bearer nope", big)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestDelete(t *testing.T) {
	user := uuid.New()
	store := &fakeStore{}
	rec := do(stickerEcho(t, store), http.MethodDelete, "/client/stickers/2026-12-09", bearer(t, user), "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	if store.delUser != user || store.delDate.Format(time.DateOnly) != "2026-12-09" {
		t.Fatalf("store user = %s date = %s", store.delUser, store.delDate)
	}

	rec = do(stickerEcho(t, store), http.MethodDelete, "/client/stickers/2026-12-9", bearer(t, user), "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed date: status = %d", rec.Code)
	}
}

func TestStoreFailureHidesTheCause(t *testing.T) {
	secret := "pq: connection to 10.0.0.5 refused"
	boom := errors.New(secret)
	user := bearer(t, uuid.New())
	for _, rt := range []struct{ method, target, body string }{
		{http.MethodGet, "/client/stickers?from=2026-12-01&to=2026-12-02", ""},
		{http.MethodPut, "/client/stickers/2026-12-09", `{"icon":"run","color":"sky","text":"x"}`},
		{http.MethodDelete, "/client/stickers/2026-12-09", ""},
	} {
		store := &fakeStore{listErr: boom, putErr: boom, delErr: boom}
		rec := do(stickerEcho(t, store), rt.method, rt.target, user, rt.body)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status = %d", rt.method, rec.Code)
		}
		if strings.Contains(rec.Body.String(), secret) || strings.Contains(rec.Body.String(), "10.0.0.5") {
			t.Errorf("%s: body leaks the cause: %s", rt.method, rec.Body.String())
		}
		if body := errorBody(t, rec); body.Code != "internal_error" || body.Message == "" {
			t.Errorf("%s: body = %s", rt.method, rec.Body.String())
		}
	}
}

func TestPut_unknownUserIs404(t *testing.T) {
	store := &fakeStore{putErr: ErrUserNotFound}
	rec := do(stickerEcho(t, store), http.MethodPut, "/client/stickers/2026-12-09", bearer(t, uuid.New()), `{"icon":"run","color":"sky","text":"x"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if body := errorBody(t, rec); body.Code != "user_not_found" || body.Message == "" {
		t.Fatalf("body = %s", rec.Body.String())
	}
}
