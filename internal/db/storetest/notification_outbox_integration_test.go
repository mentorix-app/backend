//go:build integration

package storetest

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"mentorix-backend/internal/program"
	"mentorix-backend/internal/workoutcomment"
)

func TestOutbox_assignmentWritesItsEvent(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := context.Background()

	a := f.assign(t, f.client)

	row := oneOutboxRow(t, f.pool)
	if row.userID != f.client || row.eventType != "program_assigned" || row.status != "pending" || row.attempts != 0 {
		t.Fatalf("row = %+v", row)
	}
	want := map[string]string{
		"trainer_id":          f.trainerID.String(),
		"assignment_id":       a.ID.String(),
		"program_version_id":  a.ProgramVersionID.String(),
		"completion_cycle_id": a.CompletionCycleID.String(),
	}
	if !reflect.DeepEqual(row.payload, want) {
		t.Fatalf("payload = %v, want %v", row.payload, want)
	}
	if row.dedupeKey == nil || *row.dedupeKey != "program_assigned:"+a.CompletionCycleID.String() {
		t.Fatalf("dedupe key = %v", row.dedupeKey)
	}

	// Neither a repeated assign nor a clear is an event.
	programID := f.programID
	if _, err := program.NewStore(f.pool).SetClientProgramAssignment(ctx, f.trainerUser, f.trainerID, f.client, &programID); err == nil {
		t.Fatal("repeated assign succeeded")
	}
	if _, err := program.NewStore(f.pool).SetClientProgramAssignment(ctx, f.trainerUser, f.trainerID, f.client, nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	oneOutboxRow(t, f.pool)
}

func TestOutbox_assignmentRollsBackWithItsEvent(t *testing.T) {
	f := newNotifyFixture(t)
	refuseNotificationsFor(t, f.pool, f.client)
	programID := f.programID

	_, err := program.NewStore(f.pool).SetClientProgramAssignment(context.Background(), f.trainerUser, f.trainerID, f.client, &programID)

	if err == nil {
		t.Fatal("assign succeeded although its event could not be written")
	}
	if n := countRows(t, f.pool, `SELECT count(*) FROM mentorix.program_assignments`); n != 0 {
		t.Fatalf("assignments = %d, want 0", n)
	}
}

func TestOutbox_bulkFailureKeepsTheEventsOfAssignedClients(t *testing.T) {
	f := newNotifyFixture(t)
	second := f.addClient(t, "ntf-second", "555002")
	refuseNotificationsFor(t, f.pool, second)
	programID := f.programID

	_, err := program.NewService(f.pool).BulkSetClientProgramAssignment(context.Background(), f.trainerUser,
		program.BulkSetClientProgramAssignmentRequest{ProgramID: &programID, ClientUserIDs: []uuid.UUID{f.client, second}})

	if err == nil {
		t.Fatal("bulk assign succeeded although the second event could not be written")
	}
	if row := oneOutboxRow(t, f.pool); row.userID != f.client {
		t.Fatalf("event for %v, want the first client %v", row.userID, f.client)
	}
	if n := countRows(t, f.pool, `SELECT count(*) FROM mentorix.program_assignments WHERE client_user_id = $1`, f.client); n != 1 {
		t.Fatalf("first client assignments = %d, want 1", n)
	}
}

func TestOutbox_syncWritesOneEventPerUpdatedAssignment(t *testing.T) {
	f := newNotifyFixture(t)
	a := f.assign(t, f.client)
	versionID := f.publishNewVersion(t, "v2")
	execSQL(t, f.pool, "clear outbox", `DELETE FROM mentorix.notification_outbox`)

	result := f.sync(t)
	again := f.sync(t)

	if len(result.Synced) != 1 || len(again.Synced) != 0 {
		t.Fatalf("synced = %d then %d, want 1 then 0", len(result.Synced), len(again.Synced))
	}
	row := oneOutboxRow(t, f.pool)
	if row.userID != f.client || row.eventType != "program_synced" {
		t.Fatalf("row = %+v", row)
	}
	want := map[string]string{
		"trainer_id":         f.trainerID.String(),
		"assignment_id":      a.ID.String(),
		"program_version_id": versionID.String(),
	}
	if !reflect.DeepEqual(row.payload, want) {
		t.Fatalf("payload = %v, want %v", row.payload, want)
	}
	if row.dedupeKey == nil || *row.dedupeKey != "program_synced:"+a.ID.String()+":"+versionID.String() {
		t.Fatalf("dedupe key = %v", row.dedupeKey)
	}
}

func TestOutbox_syncRollsBackWithItsEvent(t *testing.T) {
	f := newNotifyFixture(t)
	a := f.assign(t, f.client)
	f.publishNewVersion(t, "v2")
	refuseNotificationsFor(t, f.pool, f.client)
	all := true

	_, err := program.NewStore(f.pool).SyncProgramAssignments(context.Background(), f.trainerUser, f.programID,
		program.AssignmentSyncRequest{AllActive: &all})

	if err == nil {
		t.Fatal("sync succeeded although its event could not be written")
	}
	if n := countRows(t, f.pool, `SELECT count(*) FROM mentorix.program_assignments WHERE id = $1 AND program_version_id = $2`,
		a.ID, a.ProgramVersionID); n != 1 {
		t.Fatal("the assignment moved to the new version without its event")
	}
}

// Both syncs read the assignment on the old version and then wait for its row, so the
// second one updates after the first has committed.
func TestOutbox_concurrentSyncsCountAndNotifyOnce(t *testing.T) {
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
	if _, err := holder.Exec(ctx, `SELECT 1 FROM mentorix.program_assignments WHERE id = $1 FOR UPDATE`, a.ID); err != nil {
		t.Fatalf("lock assignment: %v", err)
	}

	all := true
	var wg sync.WaitGroup
	results := make([]program.AssignmentSyncResult, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = program.NewStore(f.pool).SyncProgramAssignments(ctx, f.trainerUser, f.programID,
				program.AssignmentSyncRequest{AllActive: &all})
		}()
	}
	deadline := time.Now().Add(10 * time.Second)
	for countRows(t, f.pool, `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock'`) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("the two syncs did not both reach the locked row")
		}
		time.Sleep(10 * time.Millisecond) // polling the server, not a timing assumption
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	wg.Wait()

	for _, err := range errs {
		if err != nil {
			t.Fatalf("sync: %v", err)
		}
	}
	synced := len(results[0].Synced) + len(results[1].Synced)
	skipped := append(results[0].Skipped, results[1].Skipped...)
	if synced != 1 || len(skipped) != 1 || skipped[0].Reason != "already_on_latest" {
		t.Fatalf("synced = %d, skipped = %+v, want one of each", synced, skipped)
	}
	oneOutboxRow(t, f.pool)
}

func TestOutbox_trainerReplyWritesItsEvent(t *testing.T) {
	f := newNotifyFixture(t)
	completion := f.completion(t, f.client)
	svc := workoutcomment.NewService(f.pool)

	comment, err := svc.CreateComment(context.Background(), f.trainerUser, f.client, completion, "Отличная работа!")
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if _, err := svc.CreateComment(context.Background(), f.trainerUser, f.client, completion, "again"); err == nil {
		t.Fatal("second comment succeeded")
	}

	row := oneOutboxRow(t, f.pool)
	if row.userID != f.client || row.eventType != "trainer_reply" {
		t.Fatalf("row = %+v", row)
	}
	want := map[string]string{
		"trainer_id":    f.trainerID.String(),
		"comment_id":    comment.ID.String(),
		"completion_id": completion.String(),
	}
	if !reflect.DeepEqual(row.payload, want) {
		t.Fatalf("payload = %v, want %v", row.payload, want)
	}
	if row.dedupeKey == nil || *row.dedupeKey != "trainer_reply:"+comment.ID.String() {
		t.Fatalf("dedupe key = %v", row.dedupeKey)
	}
}

func TestOutbox_trainerReplyRollsBackWithItsEvent(t *testing.T) {
	f := newNotifyFixture(t)
	completion := f.completion(t, f.client)
	refuseNotificationsFor(t, f.pool, f.client)

	_, err := workoutcomment.NewService(f.pool).CreateComment(context.Background(), f.trainerUser, f.client, completion, "text")

	if err == nil {
		t.Fatal("comment succeeded although its event could not be written")
	}
	if n := countRows(t, f.pool, `SELECT count(*) FROM mentorix.client_workout_completion_comments`); n != 0 {
		t.Fatalf("comments = %d, want 0", n)
	}
}
