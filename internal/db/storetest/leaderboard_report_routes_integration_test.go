//go:build integration

package storetest

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"

	"mentorix-backend/internal/app"
	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/config"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
)

func TestLeaderboardReports_routes(t *testing.T) {
	pool := NewPool(t)
	f := newHideField(t, pool, "lbr-http")
	execSQL(t, pool, "name", `UPDATE mentorix.users SET display_name = 'Reporter Name' WHERE id = $1`, f.y)
	execSQL(t, pool, "name", `UPDATE mentorix.users SET display_name = 'Athlete Name' WHERE id = $1`, f.x)
	result := f.resultID(t, f.x, f.board).String()
	admin := addAdmin(t, pool, "http")
	client := newClientWithIdentity(t, auth.NewStore(pool), auth.ProviderGoogle, "g-lbr-http", "")

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	const secret = "report-routes-jwt-secret-min-32-characters"
	var logs logBuffer
	e := echo.New()
	app.Mount(e, app.Deps{
		Config: config.Config{JWTSecret: secret, AccessTTLMinutes: 15, RefreshTTLDays: 30},
		Pool:   pool, Redis: rdb,
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	m := mountedEnv{e: e, pool: pool, secret: secret}
	call := func(user uuid.UUID, method, path, body string) (int, string) {
		t.Helper()
		token := ""
		if user != uuid.Nil {
			token = m.accessToken(t, user)
		}
		rec := m.do(method, path, token, body)
		return rec.Code, rec.Body.String()
	}
	expect := func(user uuid.UUID, method, path, body string, status int, code string) string {
		t.Helper()
		got, raw := call(user, method, path, body)
		if got != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, got, status, raw)
		}
		if code != "" {
			var e httpx.ErrorBody
			if err := json.Unmarshal([]byte(raw), &e); err != nil || e.Code != code {
				t.Errorf("%s %s code = %q, want %q: %s", method, path, e.Code, code, raw)
			}
		}
		return raw
	}

	reports := "/client/leaderboard-results/" + result + "/reports"
	expect(uuid.Nil, http.MethodPost, reports, `{"reason":"other"}`, 401, "")
	expect(f.y, http.MethodPost, reports, `{"reason":"spam"}`, 400, "bad_request")
	expect(f.y, http.MethodPost, reports, `{`, 400, "bad_request")
	expect(f.y, http.MethodPost, "/client/leaderboard-results/nope/reports", `{"reason":"other"}`, 400, "bad_request")
	expect(f.y, http.MethodPost, reports, `{"reason":"other","comment":"`+strings.Repeat("a", 20<<10)+`"}`, 413, "")
	expect(f.x, http.MethodPost, reports, `{"reason":"other"}`, 422, "cannot_report_own_result")
	expect(f.w, http.MethodPost, reports, `{"reason":"other"}`, 403, "leaderboard_locked")
	expect(client, http.MethodPost, reports, `{"reason":"other"}`, 404, "leaderboard_not_found")
	made := expect(f.y, http.MethodPost, reports, `{"reason":"other","comment":"secret comment"}`, 201, "")
	if again := expect(f.y, http.MethodPost, reports, `{"reason":"other"}`, 200, ""); again != made {
		t.Errorf("repeat = %s, want %s", again, made)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(made), &report); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(report))
	for k := range report {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"comment", "created_at", "reason", "report_id", "result_id"}) {
		t.Errorf("report keys = %v", keys)
	}
	reportID, _ := report["report_id"].(string)

	// The admin queue and its actions are the admin's alone.
	queue, resolve := "/admin/leaderboard-reports", "/admin/leaderboard-reports/"+reportID+"/resolve"
	for _, user := range []uuid.UUID{f.trainer, client, f.x} {
		expect(user, http.MethodGet, queue, "", 403, "forbidden")
		expect(user, http.MethodPost, resolve, `{"action":"dismiss"}`, 403, "forbidden")
	}
	expect(uuid.Nil, http.MethodGet, queue, "", 401, "")
	expect(uuid.Nil, http.MethodPost, resolve, `{"action":"dismiss"}`, 401, "")
	for _, query := range []string{"?status=closed", "?page=0", "?limit=101", "?page=x"} {
		expect(admin, http.MethodGet, queue+query, "", 400, "bad_request")
	}
	for _, query := range []string{"", "?status=open&page=1&limit=100"} {
		var list leaderboard.AdminReportList
		if err := json.Unmarshal([]byte(expect(admin, http.MethodGet, queue+query, "", 200, "")), &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != 1 || list.Items[0].ReportID.String() != reportID || list.Pagination.Limit == 0 {
			t.Errorf("queue%s = %+v", query, list)
		}
	}
	expect(admin, http.MethodPost, resolve, `{"action":"ban"}`, 400, "bad_request")
	expect(admin, http.MethodPost, resolve, `{}`, 400, "bad_request")
	expect(admin, http.MethodPost, resolve, `{"action":"hide_result","reason":"`+strings.Repeat("a", 20<<10)+`"}`, 413, "")
	expect(admin, http.MethodPost, "/admin/leaderboard-reports/nope/resolve", `{"action":"dismiss"}`, 400, "bad_request")
	expect(admin, http.MethodPost, "/admin/leaderboard-reports/"+uuid.NewString()+"/resolve",
		`{"action":"dismiss"}`, 404, "leaderboard_not_found")

	trainerResolve := "/trainer/leaderboard-reports/" + reportID + "/resolve"
	expect(uuid.Nil, http.MethodPost, trainerResolve, "", 401, "")
	expect(client, http.MethodPost, trainerResolve, "", 403, "")
	expect(f.trainer, http.MethodPost, "/trainer/leaderboard-reports/"+uuid.NewString()+"/resolve", "",
		404, "leaderboard_not_found")
	expect(admin, http.MethodPost, resolve, `{"action":"hide_result","reason":"private reason"}`, 204, "")
	expect(f.trainer, http.MethodPost, trainerResolve, "", 204, "")

	// The reported athlete's own answers name no reporter. The reporter leaves the ranking
	// first, so that only the report could name them.
	execSQL(t, pool, "drop the reporter's result", `DELETE FROM mentorix.program_block_leaderboard_results
		WHERE client_user_id = $1`, f.y)
	execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, f.y)
	for _, path := range []string{"/client/leaderboards", "/client/leaderboards/" + f.board.String()} {
		raw := expect(f.x, http.MethodGet, path, "", 200, "")
		for _, forbidden := range []string{f.y.String(), "Reporter Name", reportID, "secret comment"} {
			if strings.Contains(raw, forbidden) {
				t.Errorf("%s contains %s", path, forbidden)
			}
		}
	}

	// The admin's hide closed the report.
	for _, action := range []string{"hide_result", "remove_avatar"} {
		expect(admin, http.MethodPost, resolve, `{"action":"`+action+`"}`, 409, "report_already_resolved")
	}
	expect(admin, http.MethodPost, resolve, `{"action":"dismiss"}`, 204, "")
	expect(f.trainer, http.MethodPost, trainerResolve, `{"x":"`+strings.Repeat("a", 20<<10)+`"}`, 413, "")
	hide := "/trainer/leaderboard-results/" + result + "/"
	expect(f.trainer, http.MethodPost, hide+"hide", `{"reason":"trainer reason"}`, 204, "")
	expect(f.trainer, http.MethodPost, hide+"unhide", "", 204, "")
	expect(f.trainer, http.MethodPost, hide+"unhide", "", 204, "")
	// Only the resolve that closes an open report is logged, not the one above nor the repeat.
	execSQL(t, pool, "reopen", `UPDATE mentorix.program_block_leaderboard_result_reports
		SET resolved_at = NULL, resolved_by = NULL WHERE id = $1`, reportID)
	expect(f.trainer, http.MethodPost, trainerResolve, "", 204, "")
	expect(f.trainer, http.MethodPost, trainerResolve, "", 204, "")

	got := logs.String()
	ids := []string{"trainer_user_id=" + f.trainer.String(), "result_id=" + result,
		"target_user_id=" + f.x.String(), "leaderboard_id=" + f.board.String()}
	for message, want := range map[string][]string{
		"trainer hid a leaderboard result":      ids,
		"trainer unhid a leaderboard result":    ids,
		"trainer resolved a leaderboard report": append([]string{"report_id=" + reportID}, ids...),
	} {
		var lines []string
		for _, line := range strings.Split(got, "\n") {
			if strings.Contains(line, `msg="`+message+`"`) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 {
			t.Errorf("%q logged %d times: %s", message, len(lines), got)
			continue
		}
		for _, w := range append(want, "level=INFO") {
			if !strings.Contains(lines[0], w) {
				t.Errorf("%q lacks %q: %s", message, w, lines[0])
			}
		}
	}
	for _, want := range []string{"admin resolved a leaderboard report", reportID, admin.String(), "action=hide_result"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lacks %q: %s", want, got)
		}
	}
	for _, forbidden := range []string{f.y.String(), "Reporter Name", "Athlete Name", "secret comment", "private reason",
		"trainer reason", "Board"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("the log contains %q: %s", forbidden, got)
		}
	}
}

// logBuffer collects log output written from several goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
