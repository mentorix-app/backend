package trainerclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/program"
)

type fakeSharing struct {
	err       error
	called    int
	userID    uuid.UUID
	trainerID uuid.UUID
	shares    bool
}

func (f *fakeSharing) SetSharesHealth(_ context.Context, clientUserID, trainerID uuid.UUID, shares bool) error {
	f.called++
	f.userID, f.trainerID, f.shares = clientUserID, trainerID, shares
	return f.err
}

func sharingEcho(f *fakeSharing) *echo.Echo {
	h := NewHandlers(nil, nil, clientInviteTestSecret)
	h.sharing = f
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	h.Mount(e)
	return e
}

func patchSharing(e *echo.Echo, trainerID, authz, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPatch, "/client/trainers/"+trainerID+"/sharing", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	if authz != "" {
		req.Header.Set(echo.HeaderAuthorization, authz)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestClientSetSharing_writesTheValueAndAnswersWithIt(t *testing.T) {
	for _, shares := range []bool{true, false} {
		userID, trainerID := uuid.New(), uuid.New()
		f := &fakeSharing{}

		rec := patchSharing(sharingEcho(f), trainerID.String(), bearerFor(t, userID), fmt.Sprintf(`{"shares_health":%v}`, shares))

		if rec.Code != http.StatusOK {
			t.Fatalf("shares=%v: status = %d, body %s", shares, rec.Code, rec.Body)
		}
		if f.called != 1 || f.userID != userID || f.trainerID != trainerID || f.shares != shares {
			t.Fatalf("shares=%v: service got %d calls, %v, %v, %v", shares, f.called, f.userID, f.trainerID, f.shares)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"trainer_id": trainerID.String(), "shares_health": shares}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("body = %v, want exactly %v", got, want)
		}
	}
}

func TestClientSetSharing_rejectsBadRequestsBeforeTheService(t *testing.T) {
	trainerID := uuid.NewString()
	for name, tc := range map[string]struct {
		trainerID, authz, body string
		want                   int
	}{
		"no token":          {trainerID, "", `{"shares_health":true}`, http.StatusUnauthorized},
		"bad trainer id":    {"not-a-uuid", "ok", `{"shares_health":true}`, http.StatusBadRequest},
		"missing field":     {trainerID, "ok", `{}`, http.StatusBadRequest},
		"null":              {trainerID, "ok", `{"shares_health":null}`, http.StatusBadRequest},
		"not a bool":        {trainerID, "ok", `{"shares_health":"yes"}`, http.StatusBadRequest},
		"number":            {trainerID, "ok", `{"shares_health":1}`, http.StatusBadRequest},
		"not json":          {trainerID, "ok", `nope`, http.StatusBadRequest},
		"empty body":        {trainerID, "ok", ``, http.StatusBadRequest},
		"over the 16K cap":  {trainerID, "ok", `{"shares_health":true,"pad":"` + strings.Repeat("x", 17<<10) + `"}`, http.StatusRequestEntityTooLarge},
		"unknown field too": {trainerID, "ok", `{"shares_health":true,"other":1}`, http.StatusOK},
	} {
		f := &fakeSharing{}
		authz := tc.authz
		if authz == "ok" {
			authz = bearerFor(t, uuid.New())
		}
		rec := patchSharing(sharingEcho(f), tc.trainerID, authz, tc.body)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (%s)", name, rec.Code, tc.want, rec.Body)
		}
		if tc.want != http.StatusOK && f.called != 0 {
			t.Errorf("%s: the service was called", name)
		}
	}
}

func TestClientSetSharing_mapsServiceErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		err        error
		wantStatus int
		wantCode   string
	}{
		"not linked":         {program.ErrClientNotLinked, http.StatusForbidden, httpx.CodeClientNotLinked},
		"wrapped not linked": {fmt.Errorf("set: %w", program.ErrClientNotLinked), http.StatusForbidden, httpx.CodeClientNotLinked},
		"blocked":            {program.ErrClientBlocked, http.StatusUnprocessableEntity, httpx.CodeClientBlocked},
		"other":              {errors.New("db down"), http.StatusInternalServerError, "internal_error"},
	} {
		rec := patchSharing(sharingEcho(&fakeSharing{err: tc.err}), uuid.NewString(), bearerFor(t, uuid.New()), `{"shares_health":true}`)
		if rec.Code != tc.wantStatus {
			t.Errorf("%s: status = %d, want %d", name, rec.Code, tc.wantStatus)
			continue
		}
		var body httpx.ErrorBody
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if tc.wantCode != "internal_error" && body.Code != tc.wantCode {
			t.Errorf("%s: code = %q, want %q", name, body.Code, tc.wantCode)
		}
		if strings.Contains(rec.Body.String(), "db down") {
			t.Errorf("%s: the cause leaked into the body", name)
		}
	}
}
