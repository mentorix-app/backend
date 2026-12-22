//go:build integration

package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/workoutcomment"
)

// waitForLockWaiters returns once n statements of this database wait for a lock.
func waitForLockWaiters(t *testing.T, pool *pgxpool.Pool, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for countRows(t, pool, `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock'`) < n {
		if time.Now().After(deadline) {
			t.Fatalf("fewer than %d statements reached their lock", n)
		}
		time.Sleep(10 * time.Millisecond) // polling the server, not a timing assumption
	}
}

type syncOutcome struct {
	result program.AssignmentSyncResult
	err    error
}

func (f notifyFixture) startSync() <-chan syncOutcome {
	out := make(chan syncOutcome, 1)
	go func() {
		all := true
		result, err := program.NewStore(f.pool).SyncProgramAssignments(context.Background(), f.trainerUser, f.programID,
			program.AssignmentSyncRequest{AllActive: &all})
		out <- syncOutcome{result, err}
	}()
	return out
}

// secondProgram publishes another program of the fixture's trainer.
func (f notifyFixture) secondProgram(t *testing.T) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	store := program.NewStore(f.pool)
	var exerciseID uuid.UUID
	if err := f.pool.QueryRow(ctx, `SELECT id FROM mentorix.exercises LIMIT 1`).Scan(&exerciseID); err != nil {
		t.Fatalf("exercise: %v", err)
	}
	detail, err := store.CreateDraft(ctx, f.trainerUser)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	detail, err = createSingleBlockStore(ctx, store, f.trainerUser, detail.ID, detail.Weeks[0].ID, detail.Weeks[0].Days[0].ID,
		program.DayExerciseInput{ExerciseID: exerciseID})
	if err != nil {
		t.Fatalf("createSingleBlockStore: %v", err)
	}
	published, err := store.PublishFromDraft(ctx, detail.ID, f.trainerUser, detail)
	if err != nil {
		t.Fatalf("PublishFromDraft: %v", err)
	}
	return published.ID
}

// The sync has read the client on program A when a reassignment to program B takes the
// row. The sync must leave B alone.
func TestSync_concurrentReassignmentKeepsTheNewProgram(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := context.Background()
	a := f.assign(t, f.client)
	other := f.secondProgram(t)
	f.publishNewVersion(t, "v2")
	execSQL(t, f.pool, "clear outbox", `DELETE FROM mentorix.notification_outbox`)

	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `SELECT 1 FROM mentorix.program_assignments WHERE id = $1 FOR UPDATE`, a.ID); err != nil {
		t.Fatalf("lock assignment: %v", err)
	}

	// The reassignment queues for the row first, then the sync.
	reassigned := make(chan error, 1)
	go func() {
		_, err := program.NewStore(f.pool).SetClientProgramAssignment(ctx, f.trainerUser, f.trainerID, f.client, &other)
		reassigned <- err
	}()
	waitForLockWaiters(t, f.pool, 1)
	synced := f.startSync()
	waitForLockWaiters(t, f.pool, 2)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := <-reassigned; err != nil {
		t.Fatalf("reassign: %v", err)
	}
	got := <-synced
	if got.err != nil {
		t.Fatalf("sync: %v", got.err)
	}

	if n := countRows(t, f.pool, `SELECT count(*) FROM mentorix.program_assignments pa
		JOIN mentorix.program_versions v ON v.id = pa.program_version_id
		WHERE pa.id = $1 AND pa.program_id = $2 AND v.program_id = $2`, a.ID, other); n != 1 {
		t.Error("the sync wrote a version of the old program over the new assignment")
	}
	if len(got.result.Synced) != 0 || len(got.result.Skipped) != 1 || got.result.Skipped[0].Reason != "wrong_program" {
		t.Errorf("sync = %+v, want one wrong_program skip", got.result)
	}
	if row := oneOutboxRow(t, f.pool); row.eventType != "program_assigned" {
		t.Errorf("row = %s, want only the reassignment", row.eventType)
	}
}

// The sync read "latest = v2", and before it reads the assignments v3 is published and the
// client moves to it. The sync must not take the client back to v2.
func TestSync_olderLatestDoesNotMoveAClientBack(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := context.Background()
	a := f.assign(t, f.client)
	f.publishNewVersion(t, "v2")
	execSQL(t, f.pool, "clear outbox", `DELETE FROM mentorix.notification_outbox`)

	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	// Reads of the assignments wait; the read of the latest version does not.
	if _, err := holder.Exec(ctx, `LOCK TABLE mentorix.program_assignments IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock table: %v", err)
	}
	synced := f.startSync()
	waitForLockWaiters(t, f.pool, 1)
	var v3 uuid.UUID
	if err := holder.QueryRow(ctx, `
		INSERT INTO mentorix.program_versions (program_id, version_number, published_by, name)
		SELECT program_id, version_number + 1, published_by, 'v3'
		FROM mentorix.program_versions WHERE program_id = $1
		ORDER BY version_number DESC LIMIT 1
		RETURNING id`, f.programID).Scan(&v3); err != nil {
		t.Fatalf("publish v3: %v", err)
	}
	if _, err := holder.Exec(ctx, `UPDATE mentorix.program_assignments SET program_version_id = $2 WHERE id = $1`, a.ID, v3); err != nil {
		t.Fatalf("move to v3: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	got := <-synced
	if got.err != nil {
		t.Fatalf("sync: %v", got.err)
	}

	if n := countRows(t, f.pool, `SELECT count(*) FROM mentorix.program_assignments WHERE id = $1 AND program_version_id = $2`, a.ID, v3); n != 1 {
		t.Error("the sync moved the client back a version")
	}
	if len(got.result.Synced) != 0 || len(got.result.Skipped) != 1 || got.result.Skipped[0].Reason != "already_on_latest" {
		t.Errorf("sync = %+v, want one already_on_latest skip", got.result)
	}
	if rows := outboxRows(t, f.pool); len(rows) != 0 {
		t.Errorf("rows = %+v, want none", rows)
	}
}

// Another sync moved the client to an older version than this one holds: this one still
// brings the client up to date.
func TestSync_afterAnOlderConcurrentSyncStillUpdates(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := context.Background()
	a := f.assign(t, f.client)
	v2 := f.publishNewVersion(t, "v2")
	execSQL(t, f.pool, "v3", `
		INSERT INTO mentorix.program_versions (program_id, version_number, published_by, name)
		SELECT program_id, version_number + 1, published_by, 'v3'
		FROM mentorix.program_versions WHERE id = $1`, v2)

	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `UPDATE mentorix.program_assignments SET program_version_id = $2 WHERE id = $1`, a.ID, v2); err != nil {
		t.Fatalf("older sync: %v", err)
	}
	synced := f.startSync()
	waitForLockWaiters(t, f.pool, 1)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	got := <-synced

	if got.err != nil || len(got.result.Synced) != 1 || got.result.Synced[0].ProgramVersionID == v2 {
		t.Fatalf("sync = %+v, %v, want the client on v3", got.result, got.err)
	}
}

// pauseNotificationInserts makes every outbox insert wait until the returned function is
// called, with the writer's earlier row locks held.
func pauseNotificationInserts(t *testing.T, pool *pgxpool.Pool) (resume func()) {
	t.Helper()
	execSQL(t, pool, "pausing function", `
CREATE FUNCTION mentorix.test_pause_notification() RETURNS trigger LANGUAGE plpgsql
AS $$ BEGIN PERFORM pg_advisory_xact_lock(4711); RETURN NEW; END $$`)
	execSQL(t, pool, "pausing trigger", `
CREATE TRIGGER test_pause_notification BEFORE INSERT ON mentorix.notification_outbox
FOR EACH ROW EXECUTE FUNCTION mentorix.test_pause_notification()`)
	ctx := context.Background()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock(4711)`); err != nil {
		t.Fatalf("advisory lock: %v", err)
	}
	return func() {
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("release: %v", err)
		}
	}
}

// An account deletion that starts while a writer is between its own row and the outbox
// insert must wait for the writer, not deadlock with it.
func TestOutbox_accountDeletionDuringAWriteDoesNotDeadlock(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, f notifyFixture) (write func() error)
	}{
		{"trainer reply", func(t *testing.T, f notifyFixture) func() error {
			completion := f.completion(t, f.client)
			return func() error {
				_, err := workoutcomment.NewService(f.pool).CreateComment(context.Background(), f.trainerUser, f.client, completion, "text")
				return err
			}
		}},
		{"reassignment", func(t *testing.T, f notifyFixture) func() error {
			f.assign(t, f.client)
			other := f.secondProgram(t)
			return func() error {
				_, err := program.NewStore(f.pool).SetClientProgramAssignment(context.Background(), f.trainerUser, f.trainerID, f.client, &other)
				return err
			}
		}},
		{"sync", func(t *testing.T, f notifyFixture) func() error {
			f.assign(t, f.client)
			f.publishNewVersion(t, "v2")
			return func() error { return (<-f.startSync()).err }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newNotifyFixture(t)
			write := tt.setup(t, f)
			resume := pauseNotificationInserts(t, f.pool)

			written := make(chan error, 1)
			go func() { written <- write() }()
			waitForLockWaiters(t, f.pool, 1)
			deleted := make(chan error, 1)
			go func() {
				_, err := auth.NewStore(f.pool).DeleteClientAccount(context.Background(), f.client, "")
				deleted <- err
			}()
			waitForLockWaiters(t, f.pool, 2)
			resume()

			if err := <-written; err != nil {
				t.Errorf("write: %v", err)
			}
			if err := <-deleted; err != nil {
				t.Errorf("deletion: %v", err)
			}
			if userExists(t, f.pool, f.client) || len(outboxRows(t, f.pool)) != 0 {
				t.Error("the account or its notifications are still there")
			}
		})
	}
}

// A deletion that holds the user first: the writer waits and then answers "not found".
func TestOutbox_writeAfterAccountDeletionAnswersNotFound(t *testing.T) {
	deleteUnderLock := func(t *testing.T, f notifyFixture) (commit func()) {
		t.Helper()
		ctx := context.Background()
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		for _, query := range []string{
			`SELECT 1 FROM mentorix.users WHERE id = $1 FOR UPDATE`,
			`DELETE FROM mentorix.program_assignments WHERE client_user_id = $1`,
			`DELETE FROM mentorix.client_workout_completions WHERE client_user_id = $1`,
			`DELETE FROM mentorix.users WHERE id = $1`,
		} {
			if _, err := tx.Exec(ctx, query, f.client); err != nil {
				t.Fatalf("delete: %v", err)
			}
		}
		return func() {
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
		}
	}
	t.Run("trainer reply", func(t *testing.T) {
		f := newNotifyFixture(t)
		completion := f.completion(t, f.client)
		commit := deleteUnderLock(t, f)
		done := make(chan error, 1)
		go func() {
			_, err := workoutcomment.NewService(f.pool).CreateComment(context.Background(), f.trainerUser, f.client, completion, "text")
			done <- err
		}()
		waitForLockWaiters(t, f.pool, 1)
		commit()
		if err := <-done; !errors.Is(err, workoutcomment.ErrCompletionNotFound) {
			t.Fatalf("error = %v, want ErrCompletionNotFound", err)
		}
	})
	t.Run("assignment", func(t *testing.T) {
		f := newNotifyFixture(t)
		commit := deleteUnderLock(t, f)
		done := make(chan error, 1)
		go func() {
			programID := f.programID
			_, err := program.NewStore(f.pool).SetClientProgramAssignment(context.Background(), f.trainerUser, f.trainerID, f.client, &programID)
			done <- err
		}()
		waitForLockWaiters(t, f.pool, 1)
		commit()
		if err := <-done; !errors.Is(err, program.ErrClientNotFound) {
			t.Fatalf("error = %v, want ErrClientNotFound", err)
		}
	})
	t.Run("sync", func(t *testing.T) {
		f := newNotifyFixture(t)
		f.assign(t, f.client)
		f.publishNewVersion(t, "v2")
		commit := deleteUnderLock(t, f)
		done := f.startSync()
		waitForLockWaiters(t, f.pool, 1)
		commit()
		got := <-done
		if got.err != nil || len(got.result.Skipped) != 1 || got.result.Skipped[0].Reason != "not_found" {
			t.Fatalf("sync = %+v, %v, want one not_found skip", got.result, got.err)
		}
	})
}
