package apicheck

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
)

func TestMountRoutes_unknownPathsAnswer404(t *testing.T) {
	e := echo.New()
	MountRoutes(e, nil)

	tests := []struct {
		name   string
		method string
		path   string
		want   int
	}{
		{"unknown root path without token", http.MethodGet, "/does-not-exist", http.StatusNotFound},
		{"unknown nested path without token", http.MethodGet, "/auth/does-not-exist", http.StatusNotFound},
		{"protected path without token", http.MethodGet, "/auth/me", http.StatusUnauthorized},
		{"protected profile update without token", http.MethodPatch, "/auth/me", http.StatusUnauthorized},
		{"protected logout-all without token", http.MethodPost, "/auth/logout-all", http.StatusUnauthorized},
		{"protected sticker list without token", http.MethodGet, "/client/stickers?from=2026-12-01&to=2026-12-31", http.StatusUnauthorized},
		{"protected sticker put without token", http.MethodPut, "/client/stickers/2026-12-09", http.StatusUnauthorized},
		{"protected sticker delete without token", http.MethodDelete, "/client/stickers/2026-12-09", http.StatusUnauthorized},
		{"protected health read without token", http.MethodGet, "/client/health/daily?from=2026-12-01&to=2026-12-31", http.StatusUnauthorized},
		{"protected health sync without token", http.MethodPut, "/client/health/daily", http.StatusUnauthorized},
		{"protected health delete without token", http.MethodDelete, "/client/health/daily", http.StatusUnauthorized},
		{"protected client health read without token", http.MethodGet, "/trainer/clients/11111111-1111-1111-1111-111111111111/health?from=2026-12-01&to=2026-12-31", http.StatusUnauthorized},
		{"protected result hide without token", http.MethodPost, "/trainer/leaderboard-results/11111111-1111-1111-1111-111111111111/hide", http.StatusUnauthorized},
		{"protected result unhide without token", http.MethodPost, "/trainer/leaderboard-results/11111111-1111-1111-1111-111111111111/unhide", http.StatusUnauthorized},
		{"protected result report without token", http.MethodPost, "/client/leaderboard-results/11111111-1111-1111-1111-111111111111/reports", http.StatusUnauthorized},
		{"protected report resolve without token", http.MethodPost, "/trainer/leaderboard-reports/11111111-1111-1111-1111-111111111111/resolve", http.StatusUnauthorized},
		{"protected admin report queue without token", http.MethodGet, "/admin/leaderboard-reports", http.StatusUnauthorized},
		{"protected admin report resolve without token", http.MethodPost, "/admin/leaderboard-reports/11111111-1111-1111-1111-111111111111/resolve", http.StatusUnauthorized},
		{"protected push device put without token", http.MethodPut, "/client/push-devices/6f1f2a3b-4c5d-6e7f-8a9b-0c1d2e3f4a5b", http.StatusUnauthorized},
		{"protected push device delete without token", http.MethodDelete, "/client/push-devices/6f1f2a3b-4c5d-6e7f-8a9b-0c1d2e3f4a5b", http.StatusUnauthorized},
		{"protected notification settings without token", http.MethodGet, "/client/notification-settings", http.StatusUnauthorized},
		{"protected notification settings put without token", http.MethodPut, "/client/notification-settings", http.StatusUnauthorized},
		{"protected avatar put without token", http.MethodPut, "/client/avatar", http.StatusUnauthorized},
		{"protected avatar delete without token", http.MethodDelete, "/client/avatar", http.StatusUnauthorized},
		{"protected sharing without token", http.MethodPatch, "/client/trainers/11111111-1111-1111-1111-111111111111/sharing", http.StatusUnauthorized},
		{"protected admin avatar removal without token", http.MethodDelete, "/admin/users/11111111-1111-1111-1111-111111111111/avatar", http.StatusUnauthorized},
		{"signed photo link is public and checks its signature", http.MethodGet, "/users/11111111-1111-1111-1111-111111111111/avatar?exp=1&sig=x", http.StatusUnauthorized},
		{"signed photo link on the old path is public too", http.MethodGet, "/trainer/clients/11111111-1111-1111-1111-111111111111/avatar?exp=1&sig=x", http.StatusUnauthorized},
		{"protected completions list without token", http.MethodGet, "/client/completions?from=2026-12-01T00:00:00Z&to=2026-12-31T00:00:00Z", http.StatusUnauthorized},
		{"protected completion without token", http.MethodGet, "/client/completions/11111111-1111-1111-1111-111111111111", http.StatusUnauthorized},
		{"app config stays open", http.MethodGet, "/app/config", http.StatusOK},
		{"health stays open", http.MethodGet, "/health", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
			if rec.Code != tt.want {
				t.Fatalf("%s %s = %d, want %d; body = %s", tt.method, tt.path, rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

// The contract mount goes through app.Mount, so errors from the real routes and
// middleware carry the code that the OpenAPI ErrorResponse schema promises.
func TestMountRoutes_errorBodiesCarryCodes(t *testing.T) {
	e := echo.New()
	MountRoutes(e, nil)

	tests := []struct {
		name          string
		method        string
		path          string
		authorization string
		want          string
	}{
		{"unknown path", http.MethodGet, "/does-not-exist", "", `{"code":"not_found","message":"Not Found"}`},
		{"wrong method", http.MethodDelete, "/health", "", `{"code":"method_not_allowed","message":"Method Not Allowed"}`},
		{"no token", http.MethodGet, "/auth/me", "", `{"code":"missing_authorization","message":"missing authorization"}`},
		{"garbage token", http.MethodGet, "/auth/me", "Bearer nope", `{"code":"invalid_token","message":"invalid token"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.authorization != "" {
				req.Header.Set(echo.HeaderAuthorization, tt.authorization)
			}
			rec := httptest.NewRecorder()

			e.ServeHTTP(rec, req)

			if got := strings.TrimSpace(rec.Body.String()); got != tt.want {
				t.Fatalf("%s %s: body = %s, want %s", tt.method, tt.path, got, tt.want)
			}
		})
	}
}
