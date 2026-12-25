package app_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/apicheck"
	"mentorix-backend/internal/app"
	"mentorix-backend/internal/config"
)

func routeSet(e *echo.Echo) []string {
	out := make([]string, 0, len(e.Routes()))
	for _, r := range e.Routes() {
		out = append(out, fmt.Sprintf("%s %s", r.Method, r.Path))
	}
	sort.Strings(out)
	return out
}

func diffSets(a, b []string) (onlyA, onlyB []string) {
	inA := map[string]bool{}
	inB := map[string]bool{}
	for _, s := range a {
		inA[s] = true
	}
	for _, s := range b {
		inB[s] = true
	}
	for _, s := range a {
		if !inB[s] {
			onlyA = append(onlyA, s)
		}
	}
	for _, s := range b {
		if !inA[s] {
			onlyB = append(onlyB, s)
		}
	}
	return onlyA, onlyB
}

// lazyPool returns a pool that never connects: pgxpool dials on first use.
func lazyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/none?sslmode=disable")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func productionLikeConfig() config.Config {
	return config.Config{
		JWTSecret:            "route-set-test-jwt-secret-min-32-chars",
		AccessTTLMinutes:     15,
		RefreshTTLDays:       30,
		TrainerInviteTTLDays: 7,
		BotToken:             "123:token",
		TelegramBotUsername:  "mentorix_bot",
		AuthLoginRateMax:     20,
	}
}

// The server (cmd/api) and the OpenAPI contract test must serve the same
// routes. Everything cmd/api mounts besides the Telegram webhook comes from
// app.Mount, so this fails when Mount starts to depend on config or on a real
// pool in a way the contract mount does not reproduce.
func TestMount_serverRouteSetEqualsContractRouteSet(t *testing.T) {
	server := echo.New()
	app.Mount(server, app.Deps{Config: productionLikeConfig(), Pool: lazyPool(t), Logger: slog.Default()})

	contract := echo.New()
	apicheck.MountRoutes(contract, nil)

	onlyServer, onlyContract := diffSets(routeSet(server), routeSet(contract))
	if len(onlyServer) > 0 || len(onlyContract) > 0 {
		t.Fatalf("route sets differ\nonly in server: %v\nonly in contract mount: %v", onlyServer, onlyContract)
	}
	if n := len(routeSet(server)); n < 70 {
		t.Fatalf("only %d routes mounted; the comparison is vacuous", n)
	}
}

func TestMount_withoutPoolServesOnlyHealthAndWarns(t *testing.T) {
	var logs bytes.Buffer
	e := echo.New()
	res := app.Mount(e, app.Deps{
		Config: productionLikeConfig(),
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	})

	got := strings.Join(routeSet(e), ",")
	if want := "GET /app/config,GET /health,GET /health/ready"; got != want {
		t.Fatalf("routes = %s, want %s", got, want)
	}
	if res.Worker != nil || res.TrainerClient != nil {
		t.Fatalf("result = %+v, want zero value without a pool", res)
	}
	if !strings.Contains(logs.String(), "DATABASE_URL not set; auth, exercise, and program routes are disabled") {
		t.Fatalf("missing warning in logs: %s", logs.String())
	}
}

// The worker exists with and without a bot token, so queued rows expire either way; it
// sends only with one. Mount does not start it.
func TestMount_workerSendsOnlyWithBotToken(t *testing.T) {
	pool := lazyPool(t)

	withToken := app.Mount(echo.New(), app.Deps{Config: productionLikeConfig(), Pool: pool, Logger: slog.Default()})
	if withToken.Worker == nil || !withToken.Worker.Sends() || withToken.TrainerClient == nil {
		t.Fatalf("result with token = %+v, want a sending worker and trainer client", withToken)
	}

	cfg := productionLikeConfig()
	cfg.BotToken = ""
	noToken := app.Mount(echo.New(), app.Deps{Config: cfg, Pool: pool, Logger: slog.Default()})
	if noToken.Worker == nil || noToken.Worker.Sends() {
		t.Fatalf("result without token = %+v, want a worker that does not send", noToken)
	}
	if noToken.TrainerClient == nil {
		t.Fatal("trainer client missing without a bot token")
	}
}

// DELETE /auth/me must be mounted and sit behind the token: without it the
// endpoint is either missing from the server or open to anyone.
func TestMount_servesDeleteMeBehindTheToken(t *testing.T) {
	e := echo.New()
	app.Mount(e, app.Deps{Config: productionLikeConfig(), Pool: lazyPool(t), Logger: slog.Default()})

	if !slices.Contains(routeSet(e), "DELETE /auth/me") {
		t.Fatalf("DELETE /auth/me is not mounted; routes: %v", routeSet(e))
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/auth/me", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body = %s", rec.Code, rec.Body.String())
	}
	if got, want := strings.TrimSpace(rec.Body.String()), `{"code":"missing_authorization","message":"missing authorization"}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

// A deploy that drops the setting on its way to the handler answers 503 on the
// Apple return address, which only a real Android sign-in would notice.
func TestMount_passesAppleAndroidPackageToCallback(t *testing.T) {
	cfg := productionLikeConfig()
	cfg.AppleAndroidPackage = "com.mentorix.mobile"
	e := echo.New()
	app.Mount(e, app.Deps{Config: cfg, Pool: lazyPool(t), Logger: slog.Default()})

	form := url.Values{"state": {"s"}, "code": {"c"}}
	req := httptest.NewRequest(http.MethodPost, "/auth/apple/callback", strings.NewReader(form.Encode()))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationForm)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusTemporaryRedirect, rec.Body.String())
	}
	if loc := rec.Header().Get(echo.HeaderLocation); !strings.Contains(loc, "package=com.mentorix.mobile") {
		t.Fatalf("Location = %q, want package=com.mentorix.mobile", loc)
	}
}

// The handler is installed by Mount itself, before the early return for a missing
// pool, so cmd/api, the contract mount and the HTTP tests all answer errors the
// same way.
func TestMount_installsTheErrorHandler(t *testing.T) {
	tests := []struct {
		name string
		deps func(t *testing.T) app.Deps
	}{
		{"without a pool", func(*testing.T) app.Deps {
			return app.Deps{Config: productionLikeConfig(), Logger: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))}
		}},
		{"with a pool", func(t *testing.T) app.Deps {
			return app.Deps{Config: productionLikeConfig(), Pool: lazyPool(t), Logger: slog.Default()}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := echo.New()
			app.Mount(e, tt.deps(t))

			unknown := httptest.NewRecorder()
			e.ServeHTTP(unknown, httptest.NewRequest(http.MethodGet, "/does-not-exist", nil))
			wrongMethod := httptest.NewRecorder()
			e.ServeHTTP(wrongMethod, httptest.NewRequest(http.MethodPost, "/health", nil))

			if unknown.Code != http.StatusNotFound {
				t.Errorf("unknown path status = %d, want 404", unknown.Code)
			}
			if got, want := strings.TrimSpace(unknown.Body.String()), `{"code":"not_found","message":"Not Found"}`; got != want {
				t.Errorf("unknown path body = %s, want %s", got, want)
			}
			if wrongMethod.Code != http.StatusMethodNotAllowed {
				t.Errorf("wrong method status = %d, want 405", wrongMethod.Code)
			}
			if got, want := strings.TrimSpace(wrongMethod.Body.String()), `{"code":"method_not_allowed","message":"Method Not Allowed"}`; got != want {
				t.Errorf("wrong method body = %s, want %s", got, want)
			}
		})
	}
}

// The three app endpoints for a client's program, workout marks and stats must be
// served and sit behind the token, one trainer per path.
func TestMount_servesTheClientAppRoutesBehindTheToken(t *testing.T) {
	e := echo.New()
	app.Mount(e, app.Deps{Config: productionLikeConfig(), Pool: lazyPool(t), Logger: slog.Default()})
	trainerID := "11111111-1111-1111-1111-111111111111"

	for _, rt := range []struct{ method, path, route string }{
		{http.MethodGet, "/client/trainers/" + trainerID + "/program", "GET /client/trainers/:trainer_id/program"},
		{http.MethodPost, "/client/trainers/" + trainerID + "/completions", "POST /client/trainers/:trainer_id/completions"},
		{http.MethodGet, "/client/trainers/" + trainerID + "/analytics", "GET /client/trainers/:trainer_id/analytics"},
		{http.MethodGet, "/client/stickers?from=2026-12-01&to=2026-12-31", "GET /client/stickers"},
		{http.MethodGet, "/client/completions?from=2026-12-01T00:00:00Z&to=2026-12-31T00:00:00Z", "GET /client/completions"},
		{http.MethodGet, "/client/completions/" + trainerID, "GET /client/completions/:completion_id"},
		{http.MethodPut, "/client/avatar", "PUT /client/avatar"},
		{http.MethodDelete, "/client/avatar", "DELETE /client/avatar"},
		{http.MethodPatch, "/client/trainers/" + trainerID + "/sharing", "PATCH /client/trainers/:trainer_id/sharing"},
		{http.MethodDelete, "/admin/users/" + trainerID + "/avatar", "DELETE /admin/users/:user_id/avatar"},
		{http.MethodPost, "/client/leaderboard-results/" + trainerID + "/reports", "POST /client/leaderboard-results/:result_id/reports"},
		{http.MethodPost, "/trainer/leaderboard-reports/" + trainerID + "/resolve", "POST /trainer/leaderboard-reports/:report_id/resolve"},
		{http.MethodGet, "/admin/leaderboard-reports", "GET /admin/leaderboard-reports"},
		{http.MethodPost, "/admin/leaderboard-reports/" + trainerID + "/resolve", "POST /admin/leaderboard-reports/:report_id/resolve"},
		{http.MethodPut, "/client/stickers/2026-12-09", "PUT /client/stickers/:date"},
		{http.MethodDelete, "/client/stickers/2026-12-09", "DELETE /client/stickers/:date"},
		{http.MethodGet, "/client/health/daily?from=2026-12-01&to=2026-12-31", "GET /client/health/daily"},
		{http.MethodPut, "/client/health/daily", "PUT /client/health/daily"},
		{http.MethodDelete, "/client/health/daily", "DELETE /client/health/daily"},
		{http.MethodGet, "/trainer/clients/" + trainerID + "/health?from=2026-12-01&to=2026-12-31", "GET /trainer/clients/:client_user_id/health"},
		{http.MethodGet, "/client/notification-settings", "GET /client/notification-settings"},
		{http.MethodPut, "/client/notification-settings", "PUT /client/notification-settings"},
		{http.MethodPut, "/client/push-devices/6f1f2a3b-4c5d-6e7f-8a9b-0c1d2e3f4a5b", "PUT /client/push-devices/:installation_id"},
		{http.MethodDelete, "/client/push-devices/6f1f2a3b-4c5d-6e7f-8a9b-0c1d2e3f4a5b", "DELETE /client/push-devices/:installation_id"},
	} {
		if !slices.Contains(routeSet(e), rt.route) {
			t.Errorf("%s is not mounted; routes: %v", rt.route, routeSet(e))
			continue
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(rt.method, rt.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a token: status = %d, want 401; body = %s", rt.route, rec.Code, rec.Body.String())
		}
	}

	// The signed-link page keeps its own route and needs no token.
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/client/analytics", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("GET /client/analytics: status = %d, want 400 from the missing link parameters; body = %s", rec.Code, rec.Body.String())
	}
}

// The two photo links are public: the signature in the query is the credential, so a missing
// or wrong one is 401 from the handler (not from a token check) and a bad id is 400.
func TestMount_servesThePhotoLinksWithoutAToken(t *testing.T) {
	e := echo.New()
	app.Mount(e, app.Deps{Config: productionLikeConfig(), Pool: lazyPool(t), Logger: slog.Default()})
	id := "11111111-1111-1111-1111-111111111111"

	for _, rt := range []struct{ path, route string }{
		{"/users/" + id + "/avatar", "GET /users/:user_id/avatar"},
		{"/trainer/clients/" + id + "/avatar", "GET /trainer/clients/:client_user_id/avatar"},
	} {
		if !slices.Contains(routeSet(e), rt.route) {
			t.Errorf("%s is not mounted; routes: %v", rt.route, routeSet(e))
			continue
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, rt.path+"?exp=1&sig=bad", nil))
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"code":"unauthorized"`) {
			t.Errorf("%s with a bad signature: status = %d, body = %s, want 401 unauthorized", rt.route, rec.Code, rec.Body.String())
		}
		bad := httptest.NewRecorder()
		e.ServeHTTP(bad, httptest.NewRequest(http.MethodGet, strings.Replace(rt.path, id, "not-a-uuid", 1)+"?exp=1&sig=bad", nil))
		if bad.Code != http.StatusBadRequest {
			t.Errorf("%s with a bad id: status = %d, want 400", rt.route, bad.Code)
		}
	}
}

// Email and password sign-in is retired: the routes must not exist at all, so a
// stale client gets the plain unknown-route answer instead of a validation error.
func TestMount_doesNotServeEmailPasswordSignIn(t *testing.T) {
	e := echo.New()
	app.Mount(e, app.Deps{Config: productionLikeConfig(), Pool: lazyPool(t), Logger: slog.Default()})

	for _, path := range []string{"/auth/register", "/auth/login"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"email":"a@b.co","password":"correct-horse-battery"}`))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			if rec.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404; body = %s", rec.Code, rec.Body.String())
			}
			if got, want := strings.TrimSpace(rec.Body.String()), `{"code":"not_found","message":"Not Found"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
			if slices.Contains(routeSet(e), "POST "+path) {
				t.Errorf("POST %s is mounted", path)
			}
		})
	}
}
