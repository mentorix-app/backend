// Package notification stores notification events next to the change that caused them
// and sends them from a background worker.
package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

const (
	eventProgramAssigned = "program_assigned"
	eventProgramSynced   = "program_synced"
	eventTrainerReply    = "trainer_reply"

	eventLeaderboardNew       = "leaderboard_new"
	eventLeaderboardOvertaken = "leaderboard_overtaken"
	eventLeaderboardReactions = "leaderboard_reactions"
	eventLeaderboardReported  = "leaderboard_reported"
)

// The payloads hold ids only: the text is rendered from current data when it is sent.

// ProgramAssigned is a program assigned to a client.
type ProgramAssigned struct {
	TrainerID         uuid.UUID `json:"trainer_id"`
	AssignmentID      uuid.UUID `json:"assignment_id"`
	ProgramVersionID  uuid.UUID `json:"program_version_id"`
	CompletionCycleID uuid.UUID `json:"completion_cycle_id"`
}

// ProgramSynced is an assignment moved to another program version.
type ProgramSynced struct {
	TrainerID        uuid.UUID `json:"trainer_id"`
	AssignmentID     uuid.UUID `json:"assignment_id"`
	ProgramVersionID uuid.UUID `json:"program_version_id"`
}

// TrainerReply is a trainer comment on a client's completion.
type TrainerReply struct {
	TrainerID    uuid.UUID `json:"trainer_id"`
	CommentID    uuid.UUID `json:"comment_id"`
	CompletionID uuid.UUID `json:"completion_id"`
}

// LeaderboardNew is a leaderboard a trainer put on a block of the athlete's program.
type LeaderboardNew struct {
	LeaderboardID uuid.UUID `json:"leaderboard_id"`
}

// LeaderboardOvertaken is a result of ByUserID that moved the athlete to a worse place.
// EnqueueLeaderboardOvertaken gives every event its own EventID, so a row that takes a
// newer event never keeps the same payload, even from the same athlete.
type LeaderboardOvertaken struct {
	LeaderboardID uuid.UUID `json:"leaderboard_id"`
	ByUserID      uuid.UUID `json:"by_user_id"`
	EventID       uuid.UUID `json:"event_id"`
}

// LeaderboardReactions is the reactions on one result of the athlete. The message is about
// those created from Since (zero for the first message) up to, not including, Until, which
// is also when it is due. The next message starts at Until, so every reaction belongs to
// one message.
//
// Whoever counts them must first lock the result row FOR SHARE, in a statement of its own:
// a reaction that saw a time before Until may not have committed yet.
type LeaderboardReactions struct {
	LeaderboardID uuid.UUID `json:"leaderboard_id"`
	ResultID      uuid.UUID `json:"result_id"`
	Since         time.Time `json:"since"`
	Until         time.Time `json:"until"`
}

// LeaderboardReported is the first open report on a result, told to the trainer.
type LeaderboardReported struct {
	LeaderboardID uuid.UUID `json:"leaderboard_id"`
	AthleteUserID uuid.UUID `json:"athlete_user_id"`
	ResultID      uuid.UUID `json:"result_id"`
	ReportID      uuid.UUID `json:"report_id"`
}

// The Enqueue functions take the queries of the caller's transaction, so the event is
// committed or rolled back with the change that caused it.

// EnqueueProgramAssigned records an assignment for the client.
func EnqueueProgramAssigned(ctx context.Context, q *sqlc.Queries, clientUserID uuid.UUID, ev ProgramAssigned) error {
	return enqueue(ctx, q, clientUserID, eventProgramAssigned, ev.CompletionCycleID.String(), ev, time.Time{})
}

// EnqueueProgramSynced records a version update of the client's assignment.
func EnqueueProgramSynced(ctx context.Context, q *sqlc.Queries, clientUserID uuid.UUID, ev ProgramSynced) error {
	return enqueue(ctx, q, clientUserID, eventProgramSynced,
		ev.AssignmentID.String()+":"+ev.ProgramVersionID.String(), ev, time.Time{})
}

// EnqueueTrainerReply records a trainer comment for the client.
func EnqueueTrainerReply(ctx context.Context, q *sqlc.Queries, clientUserID uuid.UUID, ev TrainerReply) error {
	return enqueue(ctx, q, clientUserID, eventTrainerReply, ev.CommentID.String(), ev, time.Time{})
}

// EnqueueLeaderboardNew records a new leaderboard for everyone who takes part in it now,
// due at due.
func EnqueueLeaderboardNew(ctx context.Context, q *sqlc.Queries, ev LeaderboardNew, due time.Time) error {
	body, err := encode(eventLeaderboardNew, ev)
	if err != nil {
		return err
	}
	if err := q.InsertLeaderboardNewNotifications(ctx, sqlc.InsertLeaderboardNewNotificationsParams{
		LeaderboardID: pgconv.ToPGUUID(ev.LeaderboardID),
		Payload:       body,
		NextAttemptAt: due,
	}); err != nil {
		return fmt.Errorf("insert %s notifications: %w", eventLeaderboardNew, err)
	}
	return nil
}

// EnqueueLeaderboardOvertaken records, due at once, that the athletes were overtaken. An
// athlete has one such row per leaderboard in 24 hours: a waiting or skipped one takes this
// event, a recently sent or failed one means no more for now. Call it under the leaderboard lock.
func EnqueueLeaderboardOvertaken(ctx context.Context, q *sqlc.Queries, userIDs []uuid.UUID, ev LeaderboardOvertaken) error {
	ev.EventID = uuid.New()
	body, err := encode(eventLeaderboardOvertaken, ev)
	if err != nil {
		return err
	}
	ids := make([]pgtype.UUID, 0, len(userIDs))
	for _, id := range userIDs {
		ids = append(ids, pgconv.ToPGUUID(id))
	}
	if err := q.InsertLeaderboardOvertakenNotifications(ctx, sqlc.InsertLeaderboardOvertakenNotificationsParams{
		UserIds:       ids,
		LeaderboardID: pgconv.ToPGUUID(ev.LeaderboardID),
		Payload:       body,
	}); err != nil {
		return fmt.Errorf("insert %s notifications: %w", eventLeaderboardOvertaken, err)
	}
	return nil
}

// EnqueueLeaderboardReactions records reactions on a result of the athlete, due at ev.Until.
func EnqueueLeaderboardReactions(ctx context.Context, q *sqlc.Queries, ownerUserID uuid.UUID, ev LeaderboardReactions) error {
	return enqueue(ctx, q, ownerUserID, eventLeaderboardReactions, reactionsKey(ev.ResultID, ev.Until), ev, ev.Until)
}

// EnqueueLeaderboardReported records, due at once, a report for the trainer of the
// program. A trainer has one such row per leaderboard and reported athlete in 24 hours: a
// waiting or skipped one takes this event, a recently sent or failed one means no more for
// now. Call it under the lock of the reported result, the athlete's only one there.
func EnqueueLeaderboardReported(ctx context.Context, q *sqlc.Queries, trainerUserID uuid.UUID, ev LeaderboardReported) error {
	body, err := encode(eventLeaderboardReported, ev)
	if err != nil {
		return err
	}
	if err := q.InsertLeaderboardReportedNotification(ctx, sqlc.InsertLeaderboardReportedNotificationParams{
		UserID:        pgconv.ToPGUUID(trainerUserID),
		LeaderboardID: pgconv.ToPGUUID(ev.LeaderboardID),
		AthleteUserID: pgconv.ToPGUUID(ev.AthleteUserID),
		Payload:       body,
	}); err != nil {
		return fmt.Errorf("insert %s notification: %w", eventLeaderboardReported, err)
	}
	return nil
}

// reactionsKey is one message about one result. The times of a result only grow, so no
// earlier row holds the key of a new one.
func reactionsKey(resultID uuid.UUID, until time.Time) string {
	return resultID.String() + ":" + strconv.FormatInt(until.UnixMicro(), 10)
}

// LeaderboardReactionsSince is where the window of the message about the result that is due
// at until starts. It reports false when there is no such row.
func LeaderboardReactionsSince(
	ctx context.Context, q *sqlc.Queries, resultID uuid.UUID, until time.Time,
) (time.Time, bool, error) {
	since, err := q.GetLeaderboardReactionsSince(ctx, eventLeaderboardReactions+":"+reactionsKey(resultID, until))
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read %s window: %w", eventLeaderboardReactions, err)
	}
	return since, true, nil
}

func encode(eventType string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode %s notification: %w", eventType, err)
	}
	return body, nil
}

// enqueue writes one row, due at due, or at once when due is zero.
func enqueue(ctx context.Context, q *sqlc.Queries, userID uuid.UUID, eventType, key string, payload any, due time.Time) error {
	body, err := encode(eventType, payload)
	if err != nil {
		return err
	}
	dedupeKey := eventType + ":" + key
	if err := q.InsertNotification(ctx, sqlc.InsertNotificationParams{
		UserID:        pgconv.ToPGUUID(userID),
		EventType:     eventType,
		Payload:       body,
		DedupeKey:     &dedupeKey,
		NextAttemptAt: pgtype.Timestamptz{Time: due, Valid: !due.IsZero()},
	}); err != nil {
		return fmt.Errorf("insert %s notification: %w", eventType, err)
	}
	return nil
}
