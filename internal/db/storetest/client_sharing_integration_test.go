//go:build integration

package storetest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/trainerclient"
)

func sharingState(t *testing.T, pool *pgxpool.Pool, trainerUserID, clientUserID uuid.UUID) (bool, *time.Time) {
	t.Helper()
	var shares bool
	var modified *time.Time
	if err := pool.QueryRow(context.Background(), `
SELECT tc.shares_health, tc.sharing_modified_at
FROM mentorix.trainer_clients tc
INNER JOIN mentorix.trainers t ON t.id = tc.trainer_id
WHERE t.user_id = $1 AND tc.client_user_id = $2`, trainerUserID, clientUserID).Scan(&shares, &modified); err != nil {
		t.Fatalf("read sharing: %v", err)
	}
	return shares, modified
}

func trainerRowID(t *testing.T, pool *pgxpool.Pool, trainerUserID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(context.Background(), `SELECT id FROM mentorix.trainers WHERE user_id = $1`, trainerUserID).Scan(&id); err != nil {
		t.Fatalf("trainer id: %v", err)
	}
	return id
}

func TestClientSharing_setOnAnActiveLinkMovesTheTimestampOnlyOnAChange(t *testing.T) {
	env := newAppInviteEnv(t)
	ctx := context.Background()
	trainerUser := env.trainer(t, "share-trainer@test.com", "Trainer")
	client := newTrainer(t, env.pool, "share-client@test.com", "Client")
	insertLinkAt(t, env.pool, trainerUser, client, "active", time.Now().UTC())
	trainerID := trainerRowID(t, env.pool, trainerUser)

	if shares, modified := sharingState(t, env.pool, trainerUser, client); shares || modified != nil {
		t.Fatalf("new link: shares = %v, modified = %v, want off and never changed", shares, modified)
	}

	// Off to off: nothing changes, so the timestamp stays empty.
	if err := env.svc.SetSharesHealth(ctx, client, trainerID, false); err != nil {
		t.Fatalf("set false: %v", err)
	}
	if shares, modified := sharingState(t, env.pool, trainerUser, client); shares || modified != nil {
		t.Fatalf("after false on false: shares = %v, modified = %v", shares, modified)
	}

	if err := env.svc.SetSharesHealth(ctx, client, trainerID, true); err != nil {
		t.Fatalf("set true: %v", err)
	}
	shares, first := sharingState(t, env.pool, trainerUser, client)
	if !shares || first == nil {
		t.Fatalf("after true: shares = %v, modified = %v, want on and a timestamp", shares, first)
	}

	if err := env.svc.SetSharesHealth(ctx, client, trainerID, true); err != nil {
		t.Fatalf("set true again: %v", err)
	}
	if shares, again := sharingState(t, env.pool, trainerUser, client); !shares || again == nil || !again.Equal(*first) {
		t.Fatalf("true on true: shares = %v, modified %v -> %v, want the timestamp kept", shares, first, again)
	}

	if err := env.svc.SetSharesHealth(ctx, client, trainerID, false); err != nil {
		t.Fatalf("set false: %v", err)
	}
	if shares, off := sharingState(t, env.pool, trainerUser, client); shares || off == nil || !off.After(*first) {
		t.Fatalf("false on true: shares = %v, modified %v -> %v, want off and a later timestamp", shares, first, off)
	}
}

func TestClientSharing_blockedAndNotLinkedAreRefused(t *testing.T) {
	env := newAppInviteEnv(t)
	ctx := context.Background()
	trainerUser := env.trainer(t, "share-refuse-trainer@test.com", "Trainer")
	otherTrainer := env.trainer(t, "share-refuse-other@test.com", "Other")
	blocked := newTrainer(t, env.pool, "share-refuse-blocked@test.com", "Blocked")
	stranger := newTrainer(t, env.pool, "share-refuse-stranger@test.com", "Stranger")
	insertLinkAt(t, env.pool, trainerUser, blocked, "blocked", time.Now().UTC())
	trainerID := trainerRowID(t, env.pool, trainerUser)

	if err := env.svc.SetSharesHealth(ctx, blocked, trainerID, true); !errors.Is(err, program.ErrClientBlocked) {
		t.Fatalf("blocked: %v, want ErrClientBlocked", err)
	}
	if shares, modified := sharingState(t, env.pool, trainerUser, blocked); shares || modified != nil {
		t.Fatalf("a blocked link was changed: shares = %v, modified = %v", shares, modified)
	}
	if err := env.svc.SetSharesHealth(ctx, stranger, trainerID, true); !errors.Is(err, program.ErrClientNotLinked) {
		t.Fatalf("no link: %v, want ErrClientNotLinked", err)
	}
	// A real client of another trainer is not linked to this one.
	if err := env.svc.SetSharesHealth(ctx, blocked, trainerRowID(t, env.pool, otherTrainer), true); !errors.Is(err, program.ErrClientNotLinked) {
		t.Fatalf("link to another trainer: %v, want ErrClientNotLinked", err)
	}
	if err := env.svc.SetSharesHealth(ctx, stranger, uuid.New(), true); !errors.Is(err, program.ErrClientNotLinked) {
		t.Fatalf("unknown trainer: %v, want ErrClientNotLinked", err)
	}
}

func TestClientSharing_ownedByTheTokenAndListedInTrainers(t *testing.T) {
	env := newAppInviteEnv(t)
	trainerUser := env.trainer(t, "share-list-trainer@test.com", "Trainer")
	client := newTrainer(t, env.pool, "share-list-client@test.com", "Client")
	other := newTrainer(t, env.pool, "share-list-other@test.com", "Other")
	insertLinkAt(t, env.pool, trainerUser, client, "active", time.Now().UTC())
	insertLinkAt(t, env.pool, trainerUser, other, "active", time.Now().UTC())
	trainerID := trainerRowID(t, env.pool, trainerUser)

	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	trainerclient.NewHandlers(env.svc, env.pool, clientTrainersSecret).Mount(e)
	req := httptest.NewRequest(http.MethodPatch, "/client/trainers/"+trainerID.String()+"/sharing", strings.NewReader(`{"shares_health":true}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.Header.Set(echo.HeaderAuthorization, avatarBearerWith(t, client, clientTrainersSecret))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH: status = %d, body %s", rec.Code, rec.Body)
	}

	// Only the caller's link changed.
	if shares, _ := sharingState(t, env.pool, trainerUser, client); !shares {
		t.Fatal("the caller's link did not change")
	}
	if shares, _ := sharingState(t, env.pool, trainerUser, other); shares {
		t.Fatal("another client's link changed")
	}

	items := trainersOf(t, env, client)
	if len(items) != 1 || !items[0].SharesHealth {
		t.Fatalf("GET /client/trainers = %+v, want shares_health true", items)
	}
	if others := trainersOf(t, env, other); len(others) != 1 || others[0].SharesHealth {
		t.Fatalf("another client's trainers = %+v, want shares_health false", others)
	}
}
