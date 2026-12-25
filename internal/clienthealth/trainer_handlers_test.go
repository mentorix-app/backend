package clienthealth

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	httpx "mentorix-backend/internal/http"
)

func trainerPath(client, query string) string {
	return "/trainer/clients/" + client + "/health" + query
}

const decemberQuery = "?from=2026-12-01&to=2026-12-31"

func TestTrainerList_requiresATokenThenTheTrainerRole(t *testing.T) {
	store := &fakeStore{}
	roleChecks := 0
	refuse := func(echo.HandlerFunc) echo.HandlerFunc {
		return func(echo.Context) error {
			roleChecks++
			return echo.NewHTTPError(http.StatusForbidden, httpx.MsgTrainerRoleRequired)
		}
	}
	e := healthEchoAs(t, store, refuse)

	rec := do(e, http.MethodGet, trainerPath(uuid.NewString(), decemberQuery), "", "")
	assertError(t, rec, http.StatusUnauthorized, "missing_authorization")
	if roleChecks != 0 {
		t.Fatalf("role checked without a token")
	}
	// The role comes before the id and the range are looked at.
	rec = do(e, http.MethodGet, trainerPath("nope", ""), bearer(t, uuid.New()), "")
	assertError(t, rec, http.StatusForbidden, "forbidden")
	if roleChecks != 1 || store.calls != 0 {
		t.Fatalf("role checks = %d, store calls = %d", roleChecks, store.calls)
	}
	// The owner's routes are not behind the trainer role.
	rec = do(e, http.MethodGet, dailyPath+decemberQuery, bearer(t, uuid.New()), "")
	if rec.Code != http.StatusOK || roleChecks != 1 {
		t.Fatalf("owner read: status = %d, role checks = %d", rec.Code, roleChecks)
	}
}

func TestTrainerList_returnsTheClientsDays(t *testing.T) {
	trainer, client := uuid.New(), uuid.New()
	steps, weight := 0, 78.4
	store := &fakeStore{listed: []Day{{
		Date: "2026-12-02", Steps: &steps, BodyWeightKg: &weight, Source: "ios_healthkit",
		SyncedAt: time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
	}}}
	rec := do(healthEcho(t, store), http.MethodGet, trainerPath(client.String(), decemberQuery), bearer(t, trainer), "")
	want := `{"items":[{"date":"2026-12-02","steps":0,"active_energy_kcal":null,"resting_heart_rate":null,` +
		`"avg_heart_rate":null,"sleep_minutes":null,"body_weight_kg":78.4,"source":"ios_healthkit","synced_at":"2026-12-02T08:00:00Z"}]}`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
		t.Fatalf("status = %d body = %s\nwant %s", rec.Code, got, want)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store", got)
	}
	if store.trainerUser != trainer || store.clientUser != client {
		t.Fatalf("store got trainer %s client %s", store.trainerUser, store.clientUser)
	}
	if !store.listFrom.Equal(date(t, "2026-12-01")) || !store.listTo.Equal(date(t, "2026-12-31")) {
		t.Fatalf("range = %v..%v", store.listFrom, store.listTo)
	}

	rec = do(healthEcho(t, &fakeStore{}), http.MethodGet, trainerPath(client.String(), decemberQuery), bearer(t, trainer), "")
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != `{"items":[]}` {
		t.Errorf("no data: status = %d body = %s", rec.Code, got)
	}
}

func TestTrainerList_badIDOrRangeNeverReachesTheLink(t *testing.T) {
	// The store would answer about the link; a bad request must be refused before it.
	for name, target := range map[string]string{
		"client id":   trainerPath("42", decemberQuery),
		"no range":    trainerPath(uuid.NewString(), ""),
		"no to":       trainerPath(uuid.NewString(), "?from=2026-12-01"),
		"bad from":    trainerPath(uuid.NewString(), "?from=2026-12-1&to=2026-12-31"),
		"reversed":    trainerPath(uuid.NewString(), "?from=2026-12-31&to=2026-12-01"),
		"over a year": trainerPath(uuid.NewString(), "?from=2025-01-01&to=2026-12-31"),
	} {
		for _, linkErr := range []error{nil, ErrClientNotFound, ErrSharingDisabled} {
			store := &fakeStore{trainerErr: linkErr}
			rec := do(healthEcho(t, store), http.MethodGet, target, bearer(t, uuid.New()), "")
			assertError(t, rec, http.StatusBadRequest, "bad_request")
			if store.calls != 0 {
				t.Errorf("%s: store called", name)
			}
		}
	}
}

func TestTrainerList_refusalCodes(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{ErrClientNotFound, http.StatusNotFound, "client_not_found"},
		{ErrSharingDisabled, http.StatusForbidden, "sharing_disabled"},
		{errors.New("pg: detail 987654"), http.StatusInternalServerError, "internal_error"},
	} {
		// A store that hands rows back with an error must not get them into the answer.
		steps := 987654
		store := &fakeStore{trainerErr: tc.err, listed: []Day{{Date: "2026-12-02", Steps: &steps}}}
		rec := do(healthEcho(t, store), http.MethodGet, trainerPath(uuid.NewString(), decemberQuery), bearer(t, uuid.New()), "")
		assertError(t, rec, tc.status, tc.code)
		if strings.Contains(rec.Body.String(), "987654") || strings.Contains(rec.Body.String(), "items") {
			t.Errorf("%s: body = %s", tc.code, rec.Body.String())
		}
	}
}
