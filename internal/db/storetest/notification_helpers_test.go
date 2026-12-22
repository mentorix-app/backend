//go:build integration

package storetest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/exercise"
	"mentorix-backend/internal/program"
)

// outboxRow is a row of mentorix.notification_outbox as the tests read it.
type outboxRow struct {
	id            uuid.UUID
	userID        uuid.UUID
	eventType     string
	payload       map[string]string
	dedupeKey     *string
	status        string
	channel       *string
	attempts      int
	nextAttemptAt time.Time
	lastError     string
	createdAt     time.Time
	sentAt        *time.Time
}

func outboxRows(t *testing.T, pool *pgxpool.Pool) []outboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT id, user_id, event_type, payload, dedupe_key, status, channel, attempts,
		       next_attempt_at, last_error, created_at, sent_at
		FROM mentorix.notification_outbox ORDER BY created_at, id`)
	if err != nil {
		t.Fatalf("list outbox: %v", err)
	}
	defer rows.Close()
	var out []outboxRow
	for rows.Next() {
		var r outboxRow
		var payload []byte
		if err := rows.Scan(&r.id, &r.userID, &r.eventType, &payload, &r.dedupeKey, &r.status, &r.channel,
			&r.attempts, &r.nextAttemptAt, &r.lastError, &r.createdAt, &r.sentAt); err != nil {
			t.Fatalf("scan outbox: %v", err)
		}
		if err := json.Unmarshal(payload, &r.payload); err != nil {
			t.Fatalf("outbox payload %s: %v", payload, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list outbox: %v", err)
	}
	return out
}

func oneOutboxRow(t *testing.T, pool *pgxpool.Pool) outboxRow {
	t.Helper()
	rows := outboxRows(t, pool)
	if len(rows) != 1 {
		t.Fatalf("outbox rows = %+v, want exactly one", rows)
	}
	return rows[0]
}

// refuseNotificationsFor makes every outbox insert for userID fail, so a test can see
// what else the failing transaction takes with it.
func refuseNotificationsFor(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) {
	t.Helper()
	execSQL(t, pool, "refusing function", `
CREATE FUNCTION mentorix.test_refuse_notification() RETURNS trigger LANGUAGE plpgsql
AS $$ BEGIN RAISE EXCEPTION 'notification refused'; END $$`)
	execSQL(t, pool, "refusing trigger", `
CREATE TRIGGER test_refuse_notification BEFORE INSERT ON mentorix.notification_outbox
FOR EACH ROW WHEN (NEW.user_id = '`+userID.String()+`') EXECUTE FUNCTION mentorix.test_refuse_notification()`)
}

// notifyFixture is a trainer with a published program and one linked client who signs in
// with Google and has Telegram.
type notifyFixture struct {
	deletionBase
	pool       *pgxpool.Pool
	client     uuid.UUID
	telegramID int64
}

func newNotifyFixture(t *testing.T) notifyFixture {
	t.Helper()
	pool := NewPool(t)
	f := notifyFixture{pool: pool, deletionBase: seedDeletionBase(t, pool, "ntf-trainer"), telegramID: 555001}
	execSQL(t, pool, "trainer name", `UPDATE mentorix.users SET display_name = 'Иван' WHERE id = $1`, f.trainerUser)
	execSQL(t, pool, "program name", `UPDATE mentorix.program_versions SET name_ru = 'Сила' WHERE program_id = $1`, f.programID)
	f.client = f.addClient(t, "ntf-client", "555001")
	return f
}

// addClient links a new client to the trainer. telegram is "" for a client without Telegram.
func (f notifyFixture) addClient(t *testing.T, tag, telegram string) uuid.UUID {
	t.Helper()
	id := newClientWithIdentity(t, auth.NewStore(f.pool), auth.ProviderGoogle, "g-"+tag, "")
	if telegram != "" {
		addIdentity(t, f.pool, id, auth.ProviderTelegram, telegram)
	}
	execSQL(t, f.pool, "trainer link",
		`INSERT INTO mentorix.trainer_clients (trainer_id, client_user_id) VALUES ($1, $2)`, f.trainerID, id)
	return id
}

func (f notifyFixture) assign(t *testing.T, client uuid.UUID) *program.Assignment {
	t.Helper()
	programID := f.programID
	a, err := program.NewStore(f.pool).SetClientProgramAssignment(context.Background(), f.trainerUser, f.trainerID, client, &programID)
	if err != nil {
		t.Fatalf("assign: %v", err)
	}
	return a
}

// publishNewVersion renames the program and publishes it again, so assignments fall behind.
func (f notifyFixture) publishNewVersion(t *testing.T, name string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	svc := program.NewService(f.pool)
	category, difficulty := program.CategoryMuscleGain, exercise.DifficultyBeginner
	if _, err := svc.Update(ctx, f.trainerUser, f.programID, program.UpdateInput{Name: &name, Category: &category, Difficulty: &difficulty}); err != nil {
		t.Fatalf("update program: %v", err)
	}
	published, err := svc.PublishUpdate(ctx, f.trainerUser, f.programID)
	if err != nil {
		t.Fatalf("publish update: %v", err)
	}
	return *published.LatestProgramVersionID
}

func (f notifyFixture) sync(t *testing.T) program.AssignmentSyncResult {
	t.Helper()
	all := true
	result, err := program.NewStore(f.pool).SyncProgramAssignments(context.Background(), f.trainerUser, f.programID,
		program.AssignmentSyncRequest{AllActive: &all})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return result
}

func (f notifyFixture) completion(t *testing.T, client uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO mentorix.client_workout_completions
		  (client_user_id, trainer_id, completed_at, completion_cycle_id, day_key,
		   week_number, day_number, program_name, program_name_ru, day_snapshot, result_text, source)
		VALUES ($1, $2, now(), $3, $4, 2, 3, 'Strength', 'Сила', '{}'::jsonb, 'присед 5х5 90 кг', 'app')
		RETURNING id`, client, f.trainerID, uuid.New(), uuid.New()).Scan(&id); err != nil {
		t.Fatalf("insert completion: %v", err)
	}
	return id
}
