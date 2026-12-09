package clientcompletion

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

const listTarget = "/client/completions?from=2026-12-01T00:00:00Z&to=2026-12-31T00:00:00Z"

func completionEcho(store *fakeStore) *echo.Echo {
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	NewHandlers(NewServiceWithStore(store), handlerTestSecret).Mount(e)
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

func do(e *echo.Echo, target, authz string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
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
	e := completionEcho(store)
	for _, target := range []string{listTarget, "/client/completions/" + uuid.NewString()} {
		for name, authz := range map[string]string{"missing": "", "malformed": "Bearer nope"} {
			rec := do(e, target, authz)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s: status = %d, want 401", name, target, rec.Code)
			}
			if body := errorBody(t, rec); body.Code == "" || body.Message == "" {
				t.Errorf("%s %s: body = %s", name, target, rec.Body.String())
			}
		}
	}
	if store.calls != 0 {
		t.Fatalf("store called %d times without a token", store.calls)
	}
}

func sampleItem(id, trainer, program uuid.UUID) Item {
	programID := program
	return Item{
		CompletionID:       id,
		CompletedAt:        time.Date(2026, 11, 25, 14, 40, 0, 0, time.UTC),
		TrainerID:          trainer,
		TrainerDisplayName: "Alex",
		ProgramID:          &programID,
		ProgramName:        "Strength",
		ProgramNameRu:      "Сила",
		WeekNumber:         2,
		DayNumber:          2,
		DayKey:             uuid.MustParse("00000000-0000-0000-0000-0000000000d1"),
		ResultText:         "Good",
		TrainerComment:     &TrainerComment{Text: "Nice", CreatedAt: time.Date(2026, 11, 25, 18, 2, 0, 0, time.UTC)},
		IsCurrentCycle:     true,
		LeaderboardResults: []LeaderboardResult{},
	}
}

func TestList_returnsItemsForTheTokenUser(t *testing.T) {
	user, id, trainer, prog := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	store := &fakeStore{listed: []Item{sampleItem(id, trainer, prog)}}

	rec := do(completionEcho(store), listTarget+"&user_id="+uuid.NewString(), bearer(t, user))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if store.listUser != user {
		t.Fatalf("store user = %s, want the token user %s", store.listUser, user)
	}
	want := `{"items":[{"completion_id":"` + id.String() + `","completed_at":"2026-11-25T14:40:00Z","trainer_id":"` + trainer.String() +
		`","trainer_display_name":"Alex","program_id":"` + prog.String() + `","program_name":"Strength","program_name_ru":"Сила",` +
		`"week_number":2,"day_number":2,"day_key":"00000000-0000-0000-0000-0000000000d1","result_text":"Good",` +
		`"trainer_comment":{"text":"Nice","created_at":"2026-11-25T18:02:00Z"},"is_current_cycle":true,"leaderboard_results":[]}]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body = %s\nwant   %s", got, want)
	}
}

func TestList_nullableFieldsAreKeysWithNull(t *testing.T) {
	item := sampleItem(uuid.New(), uuid.New(), uuid.New())
	item.ProgramID = nil
	item.TrainerComment = nil
	item.LeaderboardResults = nil // a nil slice must still be written as []
	rec := do(completionEcho(&fakeStore{listed: []Item{item}}), listTarget, bearer(t, uuid.New()))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, frag := range []string{`"program_id":null`, `"trainer_comment":null`, `"leaderboard_results":[]`} {
		if !strings.Contains(body, frag) {
			t.Errorf("body lacks %s: %s", frag, body)
		}
	}
}

func TestList_emptyIsAnArray(t *testing.T) {
	rec := do(completionEcho(&fakeStore{}), listTarget, bearer(t, uuid.New()))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"items":[]}` {
		t.Fatalf("body = %s", got)
	}
}

func TestList_badQuery(t *testing.T) {
	for _, target := range []string{
		"/client/completions",
		"/client/completions?from=2026-12-01T00:00:00Z",
		"/client/completions?to=2026-12-02T00:00:00Z",
		"/client/completions?from=2026-12-01&to=2026-12-02",
		"/client/completions?from=2026-12-02T00:00:00Z&to=2026-12-01T00:00:00Z",
		"/client/completions?from=2026-12-01T00:00:00Z&to=2026-12-01T00:00:00Z",
		"/client/completions?from=2026-01-01T00:00:00Z&to=2026-12-31T00:00:00Z",
	} {
		store := &fakeStore{}
		rec := do(completionEcho(store), target, bearer(t, uuid.New()))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", target, rec.Code)
			continue
		}
		if body := errorBody(t, rec); body.Code != "bad_request" || body.Message == "" {
			t.Errorf("%s: body = %s", target, rec.Body.String())
		}
		if store.calls != 0 {
			t.Errorf("%s: store called", target)
		}
	}
}

func TestGet_returnsTheItem(t *testing.T) {
	user, id := uuid.New(), uuid.New()
	store := &fakeStore{got: sampleItem(id, uuid.New(), uuid.New())}

	rec := do(completionEcho(store), "/client/completions/"+id.String(), bearer(t, user))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if store.getUser != user || store.getID != id {
		t.Fatalf("store called with %s / %s", store.getUser, store.getID)
	}
	var got Item
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.CompletionID != id {
		t.Fatalf("body = %s, err %v", rec.Body.String(), err)
	}
}

func TestGet_badIDIs400(t *testing.T) {
	rec := do(completionEcho(&fakeStore{}), "/client/completions/not-a-uuid", bearer(t, uuid.New()))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
	if body := errorBody(t, rec); body.Code != "bad_request" {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestGet_notFoundIs404(t *testing.T) {
	rec := do(completionEcho(&fakeStore{getErr: ErrNotFound}), "/client/completions/"+uuid.NewString(), bearer(t, uuid.New()))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	if body := errorBody(t, rec); body.Code != "not_found" || body.Message == "" {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestStoreFailureHidesTheCause(t *testing.T) {
	secret := "pq: connection to 10.0.0.5 refused"
	boom := errors.New(secret)
	for _, target := range []string{listTarget, "/client/completions/" + uuid.NewString()} {
		rec := do(completionEcho(&fakeStore{listErr: boom, getErr: boom}), target, bearer(t, uuid.New()))
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status = %d", target, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "10.0.0.5") {
			t.Errorf("%s: body leaks the cause: %s", target, rec.Body.String())
		}
		if body := errorBody(t, rec); body.Code != "internal_error" || body.Message == "" {
			t.Errorf("%s: body = %s", target, rec.Body.String())
		}
	}
}
