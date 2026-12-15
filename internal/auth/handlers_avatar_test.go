package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

func meAvatarURL(t *testing.T, profile UserProfile, patch bool) (uuid.UUID, string) {
	t.Helper()
	h := testAuthHandlers(&fakeAuthService{profile: profile})
	uid := uuid.New()
	e := echo.New()
	method, route, handler := http.MethodGet, "/auth/me", h.Me
	body := ""
	if patch {
		method, handler, body = http.MethodPatch, h.UpdateMe, `{"name":"X"}`
	}
	e.Add(method, route, handler, func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set(ContextUserIDKey, uid)
			return next(c)
		}
	})
	req := httptest.NewRequest(method, route, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assertHTTPStatus(t, rec, http.StatusOK)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	field, ok := raw["avatar_url"]
	if !ok {
		t.Fatalf("no avatar_url in %s", rec.Body)
	}
	var got string
	if err := json.Unmarshal(field, &got); err != nil {
		t.Fatalf("avatar_url is not a string: %s", field)
	}
	return uid, got
}

func TestMe_avatarURL(t *testing.T) {
	for _, patch := range []bool{false, true} {
		if _, got := meAvatarURL(t, UserProfile{}, patch); got != "" {
			t.Errorf("patch=%v: no photo: avatar_url = %q, want an empty string", patch, got)
		}
		uid, got := meAvatarURL(t, UserProfile{AvatarFilePath: "photos/tg.jpg"}, patch)
		if !strings.HasPrefix(got, "/users/"+uid.String()+"/avatar?exp=") || strings.Contains(got, "&v=") {
			t.Errorf("patch=%v: Telegram photo: avatar_url = %q", patch, got)
		}
		uid, got = meAvatarURL(t, UserProfile{AvatarEtag: "0123456789abcdef0123456789abcdef"}, patch)
		if !strings.HasPrefix(got, "/users/"+uid.String()+"/avatar?exp=") || !strings.HasSuffix(got, "&v=0123456789abcdef") {
			t.Errorf("patch=%v: uploaded photo: avatar_url = %q", patch, got)
		}
	}
}
