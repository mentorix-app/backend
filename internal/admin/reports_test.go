package admin

import (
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
	"mentorix-backend/internal/leaderboard"
)

type fakeModerator struct {
	err             error
	calls           int
	params          leaderboard.AdminListParams
	request         leaderboard.AdminResolveRequest
	admin, reportID uuid.UUID
	resolved        leaderboard.ResolvedReport
}

func (f *fakeModerator) ListReports(_ context.Context, p leaderboard.AdminListParams) (leaderboard.AdminReportList, error) {
	f.calls++
	f.params = p
	return leaderboard.AdminReportList{Items: []leaderboard.AdminReport{}}, f.err
}

func (f *fakeModerator) AdminResolveReport(
	_ context.Context, admin, report uuid.UUID, req leaderboard.AdminResolveRequest,
) (leaderboard.ResolvedReport, error) {
	f.calls++
	f.admin, f.reportID, f.request = admin, report, req
	return f.resolved, f.err
}

func serveReports(f *fakeModerator, logs *strings.Builder, admin uuid.UUID, method, target, body string) *httptest.ResponseRecorder {
	h := NewHandlers(&Service{}, f, nil, testJWTSecret).WithLogger(slog.New(slog.NewTextHandler(logs, nil)))
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	signIn := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set(auth.ContextUserIDKey, admin)
			return next(c)
		}
	}
	e.GET("/admin/leaderboard-reports", h.ListReports, signIn)
	e.POST("/admin/leaderboard-reports/:report_id/resolve", h.ResolveReport, signIn)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestListReports(t *testing.T) {
	for query, want := range map[string]leaderboard.AdminListParams{
		"":                             {Page: 1, Limit: 20},
		"?status=open":                 {Page: 1, Limit: 20},
		"?status=open&page=3&limit=50": {Page: 3, Limit: 50},
		"?limit=100":                   {Page: 1, Limit: 100},
	} {
		f := &fakeModerator{}
		rec := serveReports(f, &strings.Builder{}, uuid.New(), http.MethodGet, "/admin/leaderboard-reports"+query, "")
		if rec.Code != 200 || f.params != want {
			t.Errorf("%q: %d %+v", query, rec.Code, f.params)
		}
	}
	for _, query := range []string{"?status=closed", "?status=all", "?page=0", "?page=100001", "?limit=0", "?limit=101", "?page=a"} {
		f := &fakeModerator{}
		rec := serveReports(f, &strings.Builder{}, uuid.New(), http.MethodGet, "/admin/leaderboard-reports"+query, "")
		if rec.Code != 400 || f.calls != 0 {
			t.Errorf("%q: %d after %d calls", query, rec.Code, f.calls)
		}
	}
	rec := serveReports(&fakeModerator{err: errors.New("secret cause")}, &strings.Builder{}, uuid.New(),
		http.MethodGet, "/admin/leaderboard-reports", "")
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("error: %d %s", rec.Code, rec.Body)
	}
}

func TestResolveReport(t *testing.T) {
	admin, report := uuid.New(), uuid.New()
	target := "/admin/leaderboard-reports/" + report.String() + "/resolve"
	resolved := leaderboard.ResolvedReport{ResultID: uuid.New(), AthleteUserID: uuid.New()}

	f, logs := &fakeModerator{resolved: resolved}, &strings.Builder{}
	rec := serveReports(f, logs, admin, http.MethodPost, target, `{"action":"hide_result","reason":"private reason"}`)
	if rec.Code != 204 || f.admin != admin || f.reportID != report ||
		f.request != (leaderboard.AdminResolveRequest{Action: leaderboard.ActionHideResult, Reason: "private reason"}) {
		t.Fatalf("%d %+v", rec.Code, f)
	}
	for _, want := range []string{admin.String(), report.String(), resolved.ResultID.String(),
		resolved.AthleteUserID.String(), "action=hide_result"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q: %s", want, logs)
		}
	}
	if strings.Contains(logs.String(), "private") {
		t.Errorf("the log holds the reason: %s", logs)
	}

	for name, tc := range map[string]struct {
		err          error
		target, body string
		status       int
	}{
		"bad id":    {nil, "/admin/leaderboard-reports/x/resolve", `{"action":"dismiss"}`, 400},
		"bad JSON":  {nil, target, `{`, 400},
		"invalid":   {leaderboard.ErrInvalidInput, target, `{"action":"ban"}`, 400},
		"not found": {leaderboard.ErrNotFound, target, `{"action":"dismiss"}`, 404},
		"closed":    {leaderboard.ErrReportResolved, target, `{"action":"remove_avatar"}`, 409},
		"failure":   {errors.New("secret cause"), target, `{"action":"dismiss"}`, 500},
	} {
		logs := &strings.Builder{}
		rec := serveReports(&fakeModerator{err: tc.err}, logs, admin, http.MethodPost, tc.target, tc.body)
		if rec.Code != tc.status || logs.Len() != 0 || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s: %d %s, log %s", name, rec.Code, rec.Body, logs)
		}
	}
}
