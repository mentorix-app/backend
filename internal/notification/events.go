// Package notification stores notification events next to the change that caused them
// and sends them from a background worker.
package notification

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

const (
	eventProgramAssigned = "program_assigned"
	eventProgramSynced   = "program_synced"
	eventTrainerReply    = "trainer_reply"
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

// The Enqueue functions take the queries of the caller's transaction, so the event is
// committed or rolled back with the change that caused it.

// EnqueueProgramAssigned records an assignment for the client.
func EnqueueProgramAssigned(ctx context.Context, q *sqlc.Queries, clientUserID uuid.UUID, ev ProgramAssigned) error {
	return enqueue(ctx, q, clientUserID, eventProgramAssigned, ev.CompletionCycleID.String(), ev)
}

// EnqueueProgramSynced records a version update of the client's assignment.
func EnqueueProgramSynced(ctx context.Context, q *sqlc.Queries, clientUserID uuid.UUID, ev ProgramSynced) error {
	return enqueue(ctx, q, clientUserID, eventProgramSynced,
		ev.AssignmentID.String()+":"+ev.ProgramVersionID.String(), ev)
}

// EnqueueTrainerReply records a trainer comment for the client.
func EnqueueTrainerReply(ctx context.Context, q *sqlc.Queries, clientUserID uuid.UUID, ev TrainerReply) error {
	return enqueue(ctx, q, clientUserID, eventTrainerReply, ev.CommentID.String(), ev)
}

func enqueue(ctx context.Context, q *sqlc.Queries, userID uuid.UUID, eventType, key string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s notification: %w", eventType, err)
	}
	dedupeKey := eventType + ":" + key
	if err := q.InsertNotification(ctx, sqlc.InsertNotificationParams{
		UserID:    pgconv.ToPGUUID(userID),
		EventType: eventType,
		Payload:   body,
		DedupeKey: &dedupeKey,
	}); err != nil {
		return fmt.Errorf("insert %s notification: %w", eventType, err)
	}
	return nil
}
