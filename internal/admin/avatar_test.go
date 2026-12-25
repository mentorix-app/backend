package admin

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
)

type fakeAvatars struct {
	removed []uuid.UUID
	err     error
}

func (f *fakeAvatars) Delete(_ context.Context, userID uuid.UUID) error {
	f.removed = append(f.removed, userID)
	return f.err
}

func removeAvatarRequest(h *Handlers, id string) (*httptest.ResponseRecorder, error) {
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodDelete, "/admin/users/"+id+"/avatar", nil), rec)
	c.SetParamNames("user_id")
	c.SetParamValues(id)
	return rec, h.RemoveAvatar(c)
}

func TestRemoveAvatar_is204AndIdempotent(t *testing.T) {
	avatars := &fakeAvatars{}
	h := NewHandlers(&Service{avatars: avatars}, nil, nil, testJWTSecret)
	target := uuid.New()
	for i := 0; i < 2; i++ {
		rec, err := removeAvatarRequest(h, target.String())
		if err != nil || rec.Code != http.StatusNoContent {
			t.Fatalf("call %d: status %d, err %v, want 204", i, rec.Code, err)
		}
	}
	if len(avatars.removed) != 2 || avatars.removed[0] != target {
		t.Fatalf("removed = %v, want the target twice", avatars.removed)
	}
}

func TestRemoveAvatar_badID(t *testing.T) {
	avatars := &fakeAvatars{}
	h := NewHandlers(&Service{avatars: avatars}, nil, nil, testJWTSecret)
	_, err := removeAvatarRequest(h, "not-a-uuid")
	he, ok := err.(*echo.HTTPError)
	if !ok || he.Code != http.StatusBadRequest || he.Message != httpx.MsgInvalidUserID {
		t.Fatalf("error = %v, want 400 %q", err, httpx.MsgInvalidUserID)
	}
	if len(avatars.removed) != 0 {
		t.Fatal("the store was called for a bad id")
	}
}

func TestRemoveAvatar_storeFailureIs500WithoutTheCause(t *testing.T) {
	h := NewHandlers(&Service{avatars: &fakeAvatars{err: errors.New("db down")}}, nil, nil, testJWTSecret)
	_, err := removeAvatarRequest(h, uuid.NewString())
	he, ok := err.(*echo.HTTPError)
	if !ok || he.Code != http.StatusInternalServerError || he.Message != httpx.MsgInternal {
		t.Fatalf("error = %v, want 500 %q", err, httpx.MsgInternal)
	}
}

func TestRemoveAvatar_isMountedUnderTheAdminGroup(t *testing.T) {
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	NewHandlers(&Service{avatars: &fakeAvatars{}}, nil, nil, testJWTSecret).Mount(e)
	req := httptest.NewRequest(http.MethodDelete, "/admin/users/"+uuid.NewString()+"/avatar", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a token: status = %d, want 401 from the admin group", rec.Code)
	}
}

func TestNewService_hasAvatars(t *testing.T) {
	if svc := NewService(nil); svc.avatars == nil {
		t.Fatal("expected the avatar service")
	}
}

func TestRemoveAvatar_logsWhoRemovedWhoseWithoutImageData(t *testing.T) {
	var logs bytes.Buffer
	h := NewHandlers(&Service{avatars: &fakeAvatars{}}, nil, nil, testJWTSecret).WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	adminID, target := uuid.New(), uuid.New()
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodDelete, "/admin/users/"+target.String()+"/avatar", nil), rec)
	c.SetParamNames("user_id")
	c.SetParamValues(target.String())
	c.Set(auth.ContextUserIDKey, adminID)

	if err := h.RemoveAvatar(c); err != nil {
		t.Fatalf("RemoveAvatar: %v", err)
	}
	out := logs.String()
	for _, want := range []string{"level=INFO", adminID.String(), target.String(), "avatar"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q misses %q", out, want)
		}
	}
}

func TestRemoveAvatar_noLogLineWhenTheRemovalFails(t *testing.T) {
	var logs bytes.Buffer
	h := NewHandlers(&Service{avatars: &fakeAvatars{err: errors.New("db down")}}, nil, nil, testJWTSecret).WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	if _, err := removeAvatarRequest(h, uuid.NewString()); err == nil {
		t.Fatal("expected an error")
	}
	if logs.Len() != 0 {
		t.Fatalf("logged %q for a failed removal", logs.String())
	}
}
