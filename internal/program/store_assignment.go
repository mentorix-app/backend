package program

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/notification"
	"mentorix-backend/internal/subscription"
)

func (s *Store) TrainerIDForUser(ctx context.Context, userID uuid.UUID) (uuid.UUID, error) {
	id, err := s.q.GetTrainerIDByUserID(ctx, pgconv.ToPGUUID(userID))
	if err != nil {
		return uuid.Nil, err
	}
	return pgconv.FromPGUUID(id), nil
}

func (s *Store) GetClientProgramAssignment(ctx context.Context, trainerID, clientUserID uuid.UUID) (*Assignment, error) {
	if err := s.ensureTrainerClientActive(ctx, trainerID, clientUserID); err != nil {
		return nil, err
	}

	row, err := s.q.GetProgramAssignmentByTrainerClient(ctx, sqlc.GetProgramAssignmentByTrainerClientParams{
		TrainerID:    pgconv.ToPGUUID(trainerID),
		ClientUserID: pgconv.ToPGUUID(clientUserID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get assignment: %w", err)
	}
	return s.assignmentFromDB(ctx, row)
}

func (s *Store) SetClientProgramAssignment(ctx context.Context, trainerUserID, trainerID, clientUserID uuid.UUID, programID *uuid.UUID) (*Assignment, error) {
	if err := s.ensureTrainerClientActive(ctx, trainerID, clientUserID); err != nil {
		return nil, err
	}
	if _, err := s.q.GetUserByID(ctx, pgconv.ToPGUUID(clientUserID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrClientNotFound
		}
		return nil, fmt.Errorf("get client user: %w", err)
	}

	now := time.Now().UTC()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	trainerPG := pgconv.ToPGUUID(trainerID)
	clientPG := pgconv.ToPGUUID(clientUserID)
	trainerUserPG := pgconv.ToPGUUID(trainerUserID)

	// The client's user row comes before every other lock, as in account deletion.
	if _, err := qtx.LockUserForKeyShare(ctx, clientPG); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrClientNotFound
		}
		return nil, fmt.Errorf("lock client user: %w", err)
	}

	// Serialize assignment changes of one trainer, so two first assigns of the
	// same client cannot both see "no assignment" and collide on the unique
	// row. A concurrent repeat now reads the committed row and gets
	// ErrAlreadyAssigned, as a sequential repeat does. Lock order across the
	// package: client user, trainer, program, then assignment rows.
	if err := subscription.LockTrainer(ctx, qtx, trainerID); err != nil {
		return nil, err
	}

	existing, err := qtx.GetProgramAssignmentByTrainerClient(ctx, sqlc.GetProgramAssignmentByTrainerClientParams{
		TrainerID:    trainerPG,
		ClientUserID: clientPG,
	})
	var previousProgramID *uuid.UUID
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("get assignment: %w", err)
		}
	} else {
		pid := pgconv.FromPGUUID(existing.ProgramID)
		previousProgramID = &pid
	}

	if programID == nil {
		if previousProgramID != nil {
			if _, err := qtx.DeleteProgramAssignmentByTrainerClient(ctx, sqlc.DeleteProgramAssignmentByTrainerClientParams{
				TrainerID:    trainerPG,
				ClientUserID: clientPG,
			}); err != nil {
				return nil, fmt.Errorf("delete assignment: %w", err)
			}
			if err := qtx.DeleteProgramBlockClientsForClient(ctx, sqlc.DeleteProgramBlockClientsForClientParams{
				ProgramID:    pgconv.ToPGUUID(*previousProgramID),
				ClientUserID: clientPG,
			}); err != nil {
				return nil, fmt.Errorf("delete block clients for client: %w", err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit: %w", err)
		}
		if previousProgramID != nil {
			s.cleanupUnusedVersionsBestEffort(ctx, *previousProgramID)
		}
		return nil, nil
	}

	if previousProgramID != nil && *previousProgramID == *programID {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			return nil, fmt.Errorf("rollback: %w", err)
		}
		return nil, ErrAlreadyAssigned
	}

	// Lock the program before reading it: a concurrent DeleteWithAssignments
	// holds this lock, and assigning to a program deleted in the meantime must
	// fail rather than insert a row that deletion already swept past. Read
	// through qtx: the pool would need a second connection while this
	// transaction holds one.
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(*programID)); err != nil {
		return nil, fmt.Errorf("lock program: %w", err)
	}
	p, err := s.getProgramRow(ctx, qtx, *programID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if p.DeletedAt != nil {
		return nil, ErrNotFound
	}
	if p.CreatedBy != trainerUserID {
		return nil, ErrForbidden
	}
	if p.Status != StatusPublished {
		return nil, ErrProgramNotPublished
	}

	latest, err := qtx.GetLatestProgramVersionByProgramID(ctx, pgconv.ToPGUUID(*programID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrProgramNotPublished
		}
		return nil, fmt.Errorf("latest program version: %w", err)
	}

	var row sqlc.MentorixProgramAssignment
	cycleID := pgconv.ToPGUUID(uuid.New())
	if previousProgramID == nil {
		row, err = qtx.InsertProgramAssignment(ctx, sqlc.InsertProgramAssignmentParams{
			ProgramID:         pgconv.ToPGUUID(*programID),
			ProgramVersionID:  latest.ID,
			TrainerID:         trainerPG,
			ClientUserID:      clientPG,
			Status:            string(AssignmentStatusActive),
			AssignedAt:        now,
			CreatedBy:         trainerUserPG,
			ModifiedAt:        now,
			ModifiedBy:        trainerUserPG,
			CompletionCycleID: cycleID,
		})
		if err != nil {
			return nil, fmt.Errorf("insert program assignment: %w", err)
		}
	} else {
		row, err = qtx.UpdateProgramAssignment(ctx, sqlc.UpdateProgramAssignmentParams{
			TrainerID:         trainerPG,
			ClientUserID:      clientPG,
			ProgramID:         pgconv.ToPGUUID(*programID),
			ProgramVersionID:  latest.ID,
			AssignedAt:        now,
			ModifiedAt:        now,
			ModifiedBy:        trainerUserPG,
			CompletionCycleID: cycleID,
		})
		if err != nil {
			return nil, fmt.Errorf("update program assignment: %w", err)
		}
		// previousProgramID is guaranteed != *programID here: the equal case
		// already returned ErrAlreadyAssigned above. Use it, not *programID —
		// the client's rules belong to the program they are leaving.
		if err := qtx.DeleteProgramBlockClientsForClient(ctx, sqlc.DeleteProgramBlockClientsForClientParams{
			ProgramID:    pgconv.ToPGUUID(*previousProgramID),
			ClientUserID: clientPG,
		}); err != nil {
			return nil, fmt.Errorf("delete block clients for client: %w", err)
		}
	}

	if err := notification.EnqueueProgramAssigned(ctx, qtx, clientUserID, notification.ProgramAssigned{
		TrainerID:         trainerID,
		AssignmentID:      pgconv.FromPGUUID(row.ID),
		ProgramVersionID:  pgconv.FromPGUUID(row.ProgramVersionID),
		CompletionCycleID: pgconv.FromPGUUID(row.CompletionCycleID),
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	if previousProgramID != nil && *previousProgramID != *programID {
		s.cleanupUnusedVersionsBestEffort(ctx, *previousProgramID)
	}

	return s.assignmentFromDBWithVersion(ctx, row, latest)
}

func (s *Store) validateProgramForAssignment(ctx context.Context, trainerUserID, programID uuid.UUID) error {
	p, err := s.GetProgramRow(ctx, programID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if p.DeletedAt != nil {
		return ErrNotFound
	}
	if p.CreatedBy != trainerUserID {
		return ErrForbidden
	}
	if p.Status != StatusPublished {
		return ErrProgramNotPublished
	}
	if _, err := s.q.GetLatestProgramVersionByProgramID(ctx, pgconv.ToPGUUID(programID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrProgramNotPublished
		}
		return fmt.Errorf("latest program version: %w", err)
	}
	return nil
}

func (s *Store) ensureTrainerClientActive(ctx context.Context, trainerID, clientUserID uuid.UUID) error {
	status, err := s.q.TrainerClientLinkActive(ctx, sqlc.TrainerClientLinkActiveParams{
		TrainerID:    pgconv.ToPGUUID(trainerID),
		ClientUserID: pgconv.ToPGUUID(clientUserID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrClientNotLinked
		}
		return fmt.Errorf("trainer client link: %w", err)
	}
	if status == "blocked" {
		return ErrClientBlocked
	}
	return nil
}

func (s *Store) assignmentFromDB(ctx context.Context, row sqlc.MentorixProgramAssignment) (*Assignment, error) {
	version, err := s.q.GetProgramVersionByID(ctx, row.ProgramVersionID)
	if err != nil {
		return nil, fmt.Errorf("get program version: %w", err)
	}
	return s.assignmentFromDBWithVersion(ctx, row, version)
}

func (s *Store) assignmentFromDBWithVersion(ctx context.Context, row sqlc.MentorixProgramAssignment, version sqlc.MentorixProgramVersion) (*Assignment, error) {
	programID := pgconv.FromPGUUID(row.ProgramID)
	latest, err := s.q.GetLatestProgramVersionByProgramID(ctx, row.ProgramID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("latest program version: %w", err)
	}

	a := Assignment{
		ID:                pgconv.FromPGUUID(row.ID),
		ProgramID:         programID,
		ProgramVersionID:  pgconv.FromPGUUID(row.ProgramVersionID),
		TrainerID:         pgconv.FromPGUUID(row.TrainerID),
		ClientUserID:      pgconv.FromPGUUID(row.ClientUserID),
		Status:            AssignmentStatus(row.Status),
		AssignedAt:        row.AssignedAt.UTC(),
		CreatedAt:         row.CreatedAt.UTC(),
		CompletionCycleID: pgconv.FromPGUUID(row.CompletionCycleID),
	}
	publishedAt := version.PublishedAt.UTC()
	a.ClientPlanAt = &publishedAt

	if err == nil {
		behind := pgconv.FromPGUUID(latest.ID) != a.ProgramVersionID
		a.IsBehindLatest = &behind
	}
	return &a, nil
}

func (s *Store) ListProgramAssignments(ctx context.Context, programID uuid.UUID) (AssignmentListResult, error) {
	rows, err := s.q.ListActiveProgramAssignmentsWithVersion(ctx, pgconv.ToPGUUID(programID))
	if err != nil {
		return AssignmentListResult{}, fmt.Errorf("list active assignments: %w", err)
	}

	var latestID *uuid.UUID
	latest, err := s.q.GetLatestProgramVersionByProgramID(ctx, pgconv.ToPGUUID(programID))
	if err == nil {
		id := pgconv.FromPGUUID(latest.ID)
		latestID = &id
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return AssignmentListResult{}, fmt.Errorf("latest program version: %w", err)
	}

	items := make([]Assignment, 0, len(rows))
	for _, row := range rows {
		a := Assignment{
			ID:                pgconv.FromPGUUID(row.ID),
			ProgramID:         pgconv.FromPGUUID(row.ProgramID),
			ProgramVersionID:  pgconv.FromPGUUID(row.ProgramVersionID),
			TrainerID:         pgconv.FromPGUUID(row.TrainerID),
			ClientUserID:      pgconv.FromPGUUID(row.ClientUserID),
			Status:            AssignmentStatus(row.Status),
			AssignedAt:        row.AssignedAt.UTC(),
			CreatedAt:         row.CreatedAt.UTC(),
			CompletionCycleID: pgconv.FromPGUUID(row.CompletionCycleID),
		}
		publishedAt := row.VersionPublishedAt.UTC()
		a.ClientPlanAt = &publishedAt
		if latestID != nil {
			behind := *latestID != a.ProgramVersionID
			a.IsBehindLatest = &behind
		}
		items = append(items, a)
	}
	return AssignmentListResult{Items: items, LatestProgramVersionID: latestID}, nil
}

func (s *Store) SyncProgramAssignments(ctx context.Context, userID, programID uuid.UUID, req AssignmentSyncRequest) (AssignmentSyncResult, error) {
	latest, err := s.q.GetLatestProgramVersionByProgramID(ctx, pgconv.ToPGUUID(programID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AssignmentSyncResult{}, ErrProgramNotPublished
		}
		return AssignmentSyncResult{}, fmt.Errorf("latest program version: %w", err)
	}

	now := time.Now().UTC()
	result := AssignmentSyncResult{
		Synced:  make([]Assignment, 0),
		Skipped: make([]AssignmentSyncSkipped, 0),
	}

	syncOne := func(row sqlc.MentorixProgramAssignment) error {
		assignmentID := pgconv.FromPGUUID(row.ID)
		skip := func(reason string) error {
			result.Skipped = append(result.Skipped, AssignmentSyncSkipped{
				AssignmentID: assignmentID,
				Reason:       reason,
			})
			return nil
		}
		// Each pass decides on the row as read and updates only if it is still like that.
		for range syncReadAttempts {
			reason, err := s.syncSkipReason(ctx, row, programID, latest)
			if err != nil {
				return err
			}
			if reason != "" {
				return skip(reason)
			}
			updated, err := s.syncAssignmentVersion(ctx, userID, row, latest.ID, now)
			if err != nil {
				return err
			}
			if updated {
				updatedRow, err := s.q.GetProgramAssignmentByID(ctx, row.ID)
				if err != nil {
					return fmt.Errorf("get updated assignment: %w", err)
				}
				a, err := s.assignmentFromDBWithVersion(ctx, updatedRow, latest)
				if err != nil {
					return err
				}
				result.Synced = append(result.Synced, *a)
				return nil
			}
			row, err = s.q.GetProgramAssignmentByID(ctx, row.ID)
			if errors.Is(err, pgx.ErrNoRows) {
				return skip("not_found")
			}
			if err != nil {
				return fmt.Errorf("get assignment: %w", err)
			}
		}
		return fmt.Errorf("assignment %s kept changing during the sync", assignmentID)
	}

	if req.AllActive != nil && *req.AllActive {
		rows, err := s.q.ListActiveProgramAssignmentsByProgramID(ctx, pgconv.ToPGUUID(programID))
		if err != nil {
			return AssignmentSyncResult{}, fmt.Errorf("list active assignments: %w", err)
		}
		for _, row := range rows {
			if err := syncOne(row); err != nil {
				return AssignmentSyncResult{}, err
			}
		}
	} else {
		for _, id := range req.AssignmentIDs {
			row, err := s.q.GetProgramAssignmentByID(ctx, pgconv.ToPGUUID(id))
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					result.Skipped = append(result.Skipped, AssignmentSyncSkipped{
						AssignmentID: id,
						Reason:       "not_found",
					})
					continue
				}
				return AssignmentSyncResult{}, fmt.Errorf("get assignment: %w", err)
			}
			if err := syncOne(row); err != nil {
				return AssignmentSyncResult{}, err
			}
		}
	}

	if len(result.Synced) > 0 {
		s.cleanupUnusedVersionsBestEffort(ctx, programID)
	}
	return result, nil
}

// syncReadAttempts bounds how often a sync reads an assignment that keeps changing.
const syncReadAttempts = 3

// syncSkipReason tells why the assignment as read must not move to latest, or "" when it
// should.
func (s *Store) syncSkipReason(ctx context.Context, row sqlc.MentorixProgramAssignment, programID uuid.UUID, latest sqlc.MentorixProgramVersion) (string, error) {
	switch {
	case pgconv.FromPGUUID(row.ProgramID) != programID:
		return "wrong_program", nil
	case row.Status != string(AssignmentStatusActive):
		return "not_active", nil
	case row.ProgramVersionID == latest.ID:
		return "already_on_latest", nil
	}
	current, err := s.q.GetProgramVersionByID(ctx, row.ProgramVersionID)
	switch {
	// The version is gone, so the row has left it: the update matches nothing.
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("get program version: %w", err)
	// latest was read before another publish: the client is already past it.
	case current.VersionNumber > latest.VersionNumber:
		return "already_on_latest", nil
	default:
		return "", nil
	}
}

// syncAssignmentVersion moves one assignment to versionID and records the notification in
// the same transaction. It reports false when the assignment or its client changed since
// row was read.
func (s *Store) syncAssignmentVersion(ctx context.Context, userID uuid.UUID, row sqlc.MentorixProgramAssignment, versionID pgtype.UUID, now time.Time) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	qtx := s.q.WithTx(tx)

	// The client's user row comes before the assignment row, as in account deletion.
	if _, err := qtx.LockUserForKeyShare(ctx, row.ClientUserID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("lock client user: %w", err)
	}
	updated, err := qtx.UpdateProgramAssignmentVersion(ctx, sqlc.UpdateProgramAssignmentVersionParams{
		ID:                   row.ID,
		ReadProgramID:        row.ProgramID,
		ReadProgramVersionID: row.ProgramVersionID,
		ProgramVersionID:     versionID,
		ModifiedAt:           now,
		ModifiedBy:           pgconv.ToPGUUID(userID),
	})
	if err != nil {
		return false, fmt.Errorf("update assignment version: %w", err)
	}
	if updated == 0 {
		return false, nil
	}
	if err := notification.EnqueueProgramSynced(ctx, qtx, pgconv.FromPGUUID(row.ClientUserID), notification.ProgramSynced{
		TrainerID:        pgconv.FromPGUUID(row.TrainerID),
		AssignmentID:     pgconv.FromPGUUID(row.ID),
		ProgramVersionID: pgconv.FromPGUUID(versionID),
	}); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}
