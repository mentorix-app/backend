package program

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v4"

	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/subscription"
)

type leaderboardStore struct {
	fakeProgramStore
	setErr     error
	disableErr error
	got        []LeaderboardInput
	disabled   int
}

func (s *leaderboardStore) SetBlockLeaderboard(_ context.Context, _, _, _, _ uuid.UUID, in LeaderboardInput) (Detail, error) {
	s.got = append(s.got, in)
	return s.detail, s.setErr
}

func (s *leaderboardStore) DisableBlockLeaderboard(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) error {
	s.disabled++
	return s.disableErr
}

func newLeaderboardStore(owner uuid.UUID, status Status) *leaderboardStore {
	programID := uuid.New()
	return &leaderboardStore{fakeProgramStore: fakeProgramStore{
		program: Program{ID: programID, CreatedBy: owner, Status: status},
		detail:  Detail{Program: Program{ID: programID}, Weeks: []Week{}},
	}}
}

// serveLeaderboard runs one request through the program routes' handlers with the
// API's error handler, so the answer carries the code a client sees.
func serveLeaderboard(t *testing.T, store *leaderboardStore, userID uuid.UUID, method, blockID, body string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	h := programHandler(store)
	c, rec := programContext(e, method, "/leaderboard", body, userID, map[string]string{
		"id": store.program.ID.String(), "week_id": uuid.NewString(), "block_id": blockID,
	})
	handle := h.SetBlockLeaderboard
	if method == http.MethodDelete {
		handle = h.DisableBlockLeaderboard
	}
	if err := handle(c); err != nil {
		e.HTTPErrorHandler(err, c)
	}
	return rec
}

func errorCodeOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body httpx.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body.Code
}

func TestHandlers_SetBlockLeaderboard(t *testing.T) {
	owner := uuid.New()
	store := newLeaderboardStore(owner, StatusPublished)
	rec := serveLeaderboard(t, store, owner, http.MethodPut, uuid.NewString(), `{"title":"  Fran ","score_type":"time"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"weeks"`) {
		t.Fatalf("answer = %d %s, want the program detail", rec.Code, rec.Body.String())
	}
	want := LeaderboardInput{Title: "Fran", ScoreType: leaderboard.ScoreTypeTime}
	if len(store.got) != 1 || store.got[0] != want {
		t.Fatalf("store got %+v, want %+v", store.got, want)
	}
}

func TestHandlers_SetBlockLeaderboard_refusals(t *testing.T) {
	owner := uuid.New()
	const good = `{"title":"Fran","score_type":"time"}`
	block := uuid.NewString()
	for name, tc := range map[string]struct {
		user    uuid.UUID
		status  Status
		block   string
		body    string
		setErr  error
		code    int
		errCode string
		calls   int
	}{
		"invalid json":   {owner, StatusDraft, block, `{`, nil, 400, "bad_request", 0},
		"invalid id":     {owner, StatusDraft, "x", good, nil, 400, "bad_request", 0},
		"empty body":     {owner, StatusDraft, block, `{}`, nil, 400, "bad_request", 0},
		"no title":       {owner, StatusDraft, block, `{"score_type":"time"}`, nil, 400, "bad_request", 0},
		"long title":     {owner, StatusDraft, block, `{"title":"` + strings.Repeat("a", 61) + `","score_type":"time"}`, nil, 400, "bad_request", 0},
		"no score type":  {owner, StatusDraft, block, `{"title":"Fran"}`, nil, 400, "bad_request", 0},
		"bad score type": {owner, StatusDraft, block, `{"title":"Fran","score_type":"kg"}`, nil, 400, "bad_request", 0},
		"not the owner":  {uuid.New(), StatusDraft, block, good, nil, 403, "forbidden", 0},
		"archived":       {owner, StatusArchived, block, good, nil, 403, "forbidden", 0},
		"note block":     {owner, StatusDraft, block, good, ErrValidation, 400, "bad_request", 1},
		"no such block":  {owner, StatusDraft, block, good, pgx.ErrNoRows, 404, "not_found", 1},
		"type locked":    {owner, StatusDraft, block, good, ErrLeaderboardHasResults, 409, "leaderboard_has_results", 1},
		"store failure":  {owner, StatusDraft, block, good, errors.New("boom"), 500, "internal_error", 1},
	} {
		t.Run(name, func(t *testing.T) {
			store := newLeaderboardStore(owner, tc.status)
			store.setErr = tc.setErr
			rec := serveLeaderboard(t, store, tc.user, http.MethodPut, tc.block, tc.body)
			if rec.Code != tc.code || errorCodeOf(t, rec) != tc.errCode {
				t.Errorf("answer = %d %s, want %d %s", rec.Code, rec.Body.String(), tc.code, tc.errCode)
			}
			if len(store.got) != tc.calls {
				t.Errorf("store calls = %d, want %d", len(store.got), tc.calls)
			}
		})
	}
}

func TestHandlers_DisableBlockLeaderboard(t *testing.T) {
	owner := uuid.New()
	block := uuid.NewString()

	store := newLeaderboardStore(owner, StatusPublished)
	rec := serveLeaderboard(t, store, owner, http.MethodDelete, block, "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || store.disabled != 1 {
		t.Fatalf("answer = %d %q after %d calls, want 204 and one call", rec.Code, rec.Body.String(), store.disabled)
	}

	store = newLeaderboardStore(owner, StatusPublished)
	store.disableErr = pgx.ErrNoRows
	if rec := serveLeaderboard(t, store, owner, http.MethodDelete, block, ""); rec.Code != http.StatusNotFound {
		t.Errorf("no such block: %d, want 404", rec.Code)
	}
	for name, tc := range map[string]struct {
		user   uuid.UUID
		status Status
		block  string
		code   int
	}{
		"not the owner": {uuid.New(), StatusDraft, block, http.StatusForbidden},
		"invalid id":    {owner, StatusDraft, "x", http.StatusBadRequest},
	} {
		store := newLeaderboardStore(owner, tc.status)
		rec := serveLeaderboard(t, store, tc.user, http.MethodDelete, tc.block, "")
		if rec.Code != tc.code || store.disabled != 0 {
			t.Errorf("%s: %d after %d calls, want %d and none", name, rec.Code, store.disabled, tc.code)
		}
	}
}

func TestMapProgramError_blockHasLeaderboard(t *testing.T) {
	he := mapProgramError(ErrBlockHasLeaderboard)
	e := echo.New()
	rec := httptest.NewRecorder()
	httpx.ErrorHandler(he, e.NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec))
	if rec.Code != http.StatusConflict || errorCodeOf(t, rec) != "block_has_leaderboard" {
		t.Errorf("answer = %d %s, want 409 block_has_leaderboard", rec.Code, rec.Body.String())
	}
}

func leaderboardDetail(board *BlockLeaderboard) Detail {
	return Detail{Weeks: []Week{{WeekNumber: 1, Days: []Day{{DayNumber: 1, Blocks: []DayBlock{{
		BlockType: BlockTypeAMRAP, Leaderboard: board,
	}}}}}}}
}

type refusingQuota struct{}

func (refusingQuota) CheckQuota(context.Context, uuid.UUID, subscription.Resource, subscription.Op) error {
	return &subscription.QuotaError{Resource: subscription.ResourcePrograms, Plan: subscription.PlanFree, Limit: 3, Usage: 4}
}

// Athletes keep seeing each other's results on an archived program and over the plan
// limit, so the trainer can still switch the leaderboard off there, and only that.
func TestBlockLeaderboard_switchOffOnReadOnlyPrograms(t *testing.T) {
	owner := uuid.New()
	for name, tc := range map[string]struct {
		status Status
		quota  QuotaChecker
	}{
		"archived":            {StatusArchived, nil},
		"over the plan limit": {StatusPublished, refusingQuota{}},
	} {
		t.Run(name, func(t *testing.T) {
			store := newLeaderboardStore(owner, tc.status)
			svc := &Service{store: store, quota: tc.quota}
			id := store.program.ID
			if err := svc.DisableBlockLeaderboard(context.Background(), owner, id, uuid.New(), uuid.New()); err != nil || store.disabled != 1 {
				t.Errorf("switch off: %v after %d calls", err, store.disabled)
			}
			in := LeaderboardInput{Title: "Fran", ScoreType: leaderboard.ScoreTypeTime}
			if _, err := svc.SetBlockLeaderboard(context.Background(), owner, id, uuid.New(), uuid.New(), in); err == nil || len(store.got) != 0 {
				t.Errorf("switch on: %v after %d calls, want a refusal", err, len(store.got))
			}
			if err := svc.DisableBlockLeaderboard(context.Background(), uuid.New(), id, uuid.New(), uuid.New()); !errors.Is(err, ErrForbidden) {
				t.Errorf("another trainer: %v, want ErrForbidden", err)
			}
		})
	}

	store := newLeaderboardStore(owner, StatusArchived)
	deleted := time.Now()
	store.program.DeletedAt = &deleted
	svc := &Service{store: store}
	if err := svc.DisableBlockLeaderboard(context.Background(), owner, store.program.ID, uuid.New(), uuid.New()); !errors.Is(err, ErrNotFound) || store.disabled != 0 {
		t.Errorf("deleted program: %v after %d calls, want ErrNotFound", err, store.disabled)
	}
}

// A leaderboard works without publishing, so it must not read as an unpublished change.
func TestDetailFingerprint_ignoresLeaderboard(t *testing.T) {
	without, err := DetailFingerprint(leaderboardDetail(nil))
	if err != nil {
		t.Fatal(err)
	}
	with, err := DetailFingerprint(leaderboardDetail(&BlockLeaderboard{LeaderboardID: uuid.New(), Title: "Fran", ScoreType: leaderboard.ScoreTypeTime}))
	if err != nil {
		t.Fatal(err)
	}
	if with != without {
		t.Errorf("fingerprint changed with a leaderboard: %s != %s", with, without)
	}
}

func TestDayBlock_leaderboardIsNullWhenNotSet(t *testing.T) {
	raw, err := json.Marshal(DayBlock{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"leaderboard":null`) {
		t.Errorf("block = %s, want a null leaderboard", raw)
	}
}
