package program

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/subscription"
)

type Store struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: sqlc.New(pool)}
}

func (s *Store) CreateDraft(ctx context.Context, userID uuid.UUID) (Detail, error) {
	trainerID, err := s.TrainerIDForUser(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, ErrForbidden
		}
		return Detail{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)

	// Serialize with other quota-increasing operations of the same trainer.
	if err := subscription.LockTrainer(ctx, qtx, trainerID); err != nil {
		return Detail{}, err
	}
	if err := subscription.CheckQuota(ctx, qtx, trainerID, subscription.ResourcePrograms, subscription.OpCreate); err != nil {
		return Detail{}, err
	}

	now := time.Now().UTC()
	userPG := pgconv.ToPGUUID(userID)

	programID, err := qtx.InsertProgramDraft(ctx, sqlc.InsertProgramDraftParams{
		CreatedBy:  userPG,
		Status:     string(StatusDraft),
		ModifiedAt: now,
	})
	if err != nil {
		return Detail{}, fmt.Errorf("insert program: %w", err)
	}

	weekID, err := qtx.InsertProgramWeek(ctx, sqlc.InsertProgramWeekParams{
		ProgramID:  programID,
		WeekNumber: 1,
		SortOrder:  1,
		ModifiedAt: now,
		ModifiedBy: userPG,
	})
	if err != nil {
		return Detail{}, fmt.Errorf("insert program week: %w", err)
	}

	if err := insertDaysForWeek(ctx, qtx, programID, weekID, 1, DefaultWeekDays); err != nil {
		return Detail{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, pgconv.FromPGUUID(programID))
}

func insertDaysForWeek(ctx context.Context, q *sqlc.Queries, programPG, weekID pgtype.UUID, startDayNumber, count int) error {
	for i := 0; i < count; i++ {
		dayNum := int32(startDayNumber + i)
		if _, err := q.InsertProgramDay(ctx, sqlc.InsertProgramDayParams{
			ProgramID: programPG,
			WeekID:    weekID,
			DayNumber: dayNum,
			SortOrder: dayNum,
		}); err != nil {
			return fmt.Errorf("insert program day: %w", err)
		}
	}
	return nil
}

func (s *Store) List(ctx context.Context, params ListParams) (ListResult, error) {
	filter := listFilterParams(params)

	total, err := s.q.CountPrograms(ctx, filter)
	if err != nil {
		return ListResult{}, fmt.Errorf("count programs: %w", err)
	}

	rows, err := s.q.ListPrograms(ctx, sqlc.ListProgramsParams{
		FilterCreatedBy:  filter.FilterCreatedBy,
		QPattern:         filter.QPattern,
		FilterStatuses:   filter.FilterStatuses,
		FilterCategory:   filter.FilterCategory,
		FilterDifficulty: filter.FilterDifficulty,
		SortBy:           params.SortBy,
		SortOrder:        params.SortOrder,
		Offset:           int32(params.Offset()),
		Limit:            int32(params.Limit),
	})
	if err != nil {
		return ListResult{}, fmt.Errorf("list programs: %w", err)
	}

	items := make([]Program, 0, len(rows))
	for _, row := range rows {
		items = append(items, programFromListRow(row))
	}
	items, err = s.enrichProgramPage(ctx, s.q, items)
	if err != nil {
		return ListResult{}, err
	}

	return ListResult{
		Items:      items,
		Pagination: paginationMeta(params.Page, params.Limit, int(total)),
	}, nil
}

func (s *Store) GetProgramRow(ctx context.Context, id uuid.UUID) (Program, error) {
	return s.getProgramRow(ctx, s.q, id)
}

// getProgramRow takes the queries object explicitly for the same reason as
// listProgramBlockClients: a caller inside a locked transaction passes qtx to
// read a serialized view instead of reaching back into the pool.
func (s *Store) getProgramRow(ctx context.Context, q *sqlc.Queries, id uuid.UUID) (Program, error) {
	row, err := q.GetProgramByID(ctx, pgconv.ToPGUUID(id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Program{}, pgx.ErrNoRows
		}
		return Program{}, fmt.Errorf("get program: %w", err)
	}
	return programFromGetRow(row), nil
}

func (s *Store) GetDetail(ctx context.Context, id uuid.UUID) (Detail, error) {
	return s.getDetail(ctx, s.q, id)
}

// getDetail takes the queries object explicitly so a caller already holding
// the program lock (LockProgramForUpdate, via qtx) can run the whole read
// in-transaction on its own connection instead of reaching back into the pool
// for a second one (see SetBlockClients).
func (s *Store) getDetail(ctx context.Context, q *sqlc.Queries, id uuid.UUID) (Detail, error) {
	d, err := s.loadDetail(ctx, q, id)
	if err != nil {
		return Detail{}, err
	}
	p, err := s.enrichProgram(ctx, q, d.Program, &d)
	if err != nil {
		return Detail{}, err
	}
	d.Program = p
	return d, nil
}

func (s *Store) loadDetail(ctx context.Context, q *sqlc.Queries, id uuid.UUID) (Detail, error) {
	p, err := s.getProgramRow(ctx, q, id)
	if err != nil {
		return Detail{}, err
	}
	weeks, err := s.listWeeksWithDaysAndExercises(ctx, q, id)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Program: p, Weeks: weeks}
	sortProgramDetail(&d)

	rules, err := s.listProgramBlockClients(ctx, q, id)
	if err != nil {
		return Detail{}, err
	}
	applyBlockClients(&d, rules)

	if err := applyBlockLeaderboards(ctx, q, &d); err != nil {
		return Detail{}, err
	}

	return d, nil
}

// listProgramBlockClients returns visibility rules of a program keyed by block_key.
// A block_key absent from the map has no rules and is visible to every client.
// Takes the queries object explicitly so a caller holding the program lock
// (LockProgramForUpdate, via qtx) can read a serialized view instead of an
// unlocked one through s.q.
func (s *Store) listProgramBlockClients(ctx context.Context, q *sqlc.Queries, programID uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	rows, err := q.ListProgramBlockClients(ctx, pgconv.ToPGUUID(programID))
	if err != nil {
		return nil, fmt.Errorf("list program block clients: %w", err)
	}
	out := make(map[uuid.UUID][]uuid.UUID, len(rows))
	for _, row := range rows {
		key := pgconv.FromPGUUID(row.BlockKey)
		out[key] = append(out[key], pgconv.FromPGUUID(row.ClientUserID))
	}
	return out, nil
}

// applyBlockClients fills DayBlock.ClientUserIDs from the rules map.
// A block with no rules gets an empty, non-nil slice: the field must serialize
// as [] and never as null, so a consumer has one shape to handle, not two.
func applyBlockClients(d *Detail, rules map[uuid.UUID][]uuid.UUID) {
	for wi := range d.Weeks {
		for di := range d.Weeks[wi].Days {
			for bi := range d.Weeks[wi].Days[di].Blocks {
				block := &d.Weeks[wi].Days[di].Blocks[bi]
				ids := rules[block.BlockKey]
				if ids == nil {
					ids = []uuid.UUID{}
				}
				block.ClientUserIDs = ids
			}
		}
	}
}

// listWeeksWithDaysAndExercises loads the whole working tree of a program in
// four queries (weeks, days, blocks, exercises) and assembles it in Go, so the
// round trips do not grow with the number of weeks, days and blocks. Every
// level is a non-nil slice even when empty: the JSON shape is [] and never null.
func (s *Store) listWeeksWithDaysAndExercises(ctx context.Context, q *sqlc.Queries, programID uuid.UUID) ([]Week, error) {
	programPG := pgconv.ToPGUUID(programID)
	weekRows, err := q.ListProgramWeeks(ctx, programPG)
	if err != nil {
		return nil, fmt.Errorf("list program weeks: %w", err)
	}
	dayRows, err := q.ListProgramDays(ctx, programPG)
	if err != nil {
		return nil, fmt.Errorf("list program days: %w", err)
	}
	blockRows, err := q.ListProgramBlocks(ctx, programPG)
	if err != nil {
		return nil, fmt.Errorf("list program blocks: %w", err)
	}
	exerciseRows, err := q.ListProgramBlockExercises(ctx, programPG)
	if err != nil {
		return nil, fmt.Errorf("list program block exercises: %w", err)
	}

	exercisesByBlock := make(map[uuid.UUID][]DayExercise, len(blockRows))
	for _, row := range exerciseRows {
		blockID := pgconv.FromPGUUID(row.ProgramWeekDayBlockID)
		exercisesByBlock[blockID] = append(exercisesByBlock[blockID], DayExercise{
			ID:             pgconv.FromPGUUID(row.ID),
			ExerciseID:     pgconv.FromPGUUID(row.ExerciseID),
			ExerciseName:   row.Name,
			ExerciseNameRu: row.NameRu,
			SortOrder:      int(row.SortOrder),
			Sets:           row.Sets,
			Reps:           row.Reps,
			Instruction:    row.Instruction,
			CreatedAt:      row.CreatedAt.UTC(),
		})
	}

	blocksByDay := make(map[uuid.UUID][]DayBlock, len(dayRows))
	for _, row := range blockRows {
		blockID := pgconv.FromPGUUID(row.ID)
		dayID := pgconv.FromPGUUID(row.ProgramWeekDayID)
		exercises := exercisesByBlock[blockID]
		if exercises == nil {
			exercises = []DayExercise{}
		}
		blocksByDay[dayID] = append(blocksByDay[dayID], DayBlock{
			ID:          blockID,
			BlockKey:    pgconv.FromPGUUID(row.BlockKey),
			BlockType:   BlockType(row.BlockType),
			Instruction: row.Instruction,
			SortOrder:   int(row.SortOrder),
			Exercises:   exercises,
			CreatedAt:   row.CreatedAt.UTC(),
			Rounds:      intFromInt32(row.Rounds),
			DurationSec: intFromInt32(row.DurationSec),
			TimeCapSec:  intFromInt32(row.TimeCapSec),
			WorkSec:     intFromInt32(row.WorkSec),
			RestSec:     intFromInt32(row.RestSec),
		})
	}

	daysByWeek := make(map[uuid.UUID][]Day, len(weekRows))
	for _, row := range dayRows {
		dayID := pgconv.FromPGUUID(row.ID)
		weekID := pgconv.FromPGUUID(row.WeekID)
		blocks := blocksByDay[dayID]
		if blocks == nil {
			blocks = []DayBlock{}
		}
		daysByWeek[weekID] = append(daysByWeek[weekID], Day{
			ID:        dayID,
			DayKey:    pgconv.FromPGUUID(row.DayKey),
			DayNumber: int(row.DayNumber),
			SortOrder: int(row.SortOrder),
			Blocks:    blocks,
			CreatedAt: row.CreatedAt.UTC(),
		})
	}

	weeks := make([]Week, 0, len(weekRows))
	for _, w := range weekRows {
		weekID := pgconv.FromPGUUID(w.ID)
		days := daysByWeek[weekID]
		if days == nil {
			days = []Day{}
		}
		weeks = append(weeks, Week{
			ID:         weekID,
			WeekNumber: int(w.WeekNumber),
			SortOrder:  int(w.SortOrder),
			Days:       days,
			CreatedAt:  w.CreatedAt.UTC(),
		})
	}
	return weeks, nil
}

func (s *Store) Update(ctx context.Context, id, userID uuid.UUID, in UpdateInput) (Detail, error) {
	if err := in.Validate(); err != nil {
		return Detail{}, err
	}

	var category, difficulty *string
	if in.Category != nil {
		v := string(*in.Category)
		category = &v
	}
	if in.Difficulty != nil {
		v := string(*in.Difficulty)
		difficulty = &v
	}

	rows, err := s.q.UpdateProgram(ctx, sqlc.UpdateProgramParams{
		ID:              pgconv.ToPGUUID(id),
		ModifiedBy:      pgconv.ToPGUUID(userID),
		ModifiedAt:      time.Now().UTC(),
		Name:            in.Name,
		NameRu:          in.NameRu,
		Description:     in.Description,
		DescriptionRu:   in.DescriptionRu,
		Category:        category,
		Difficulty:      difficulty,
		PreviewImageUrl: in.PreviewImageURL,
	})
	if err != nil {
		return Detail{}, fmt.Errorf("update program: %w", err)
	}
	if rows == 0 {
		return Detail{}, pgx.ErrNoRows
	}
	return s.GetDetail(ctx, id)
}

func (s *Store) SetStatus(ctx context.Context, id, userID uuid.UUID, status Status) (Detail, error) {
	rows, err := s.q.SetProgramStatus(ctx, sqlc.SetProgramStatusParams{
		ID:         pgconv.ToPGUUID(id),
		Status:     string(status),
		ModifiedBy: pgconv.ToPGUUID(userID),
		ModifiedAt: time.Now().UTC(),
	})
	if err != nil {
		return Detail{}, fmt.Errorf("set program status: %w", err)
	}
	if rows == 0 {
		return Detail{}, pgx.ErrNoRows
	}
	return s.GetDetail(ctx, id)
}

// Republish reactivates an archived program under the active-programs quota.
func (s *Store) Republish(ctx context.Context, id, userID uuid.UUID) (Detail, error) {
	trainerID, err := s.TrainerIDForUser(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, ErrForbidden
		}
		return Detail{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := subscription.LockTrainer(ctx, qtx, trainerID); err != nil {
		return Detail{}, err
	}
	if err := subscription.CheckQuota(ctx, qtx, trainerID, subscription.ResourcePrograms, subscription.OpCreate); err != nil {
		return Detail{}, err
	}

	rows, err := qtx.SetProgramStatus(ctx, sqlc.SetProgramStatusParams{
		ID:         pgconv.ToPGUUID(id),
		Status:     string(StatusPublished),
		ModifiedBy: pgconv.ToPGUUID(userID),
		ModifiedAt: time.Now().UTC(),
	})
	if err != nil {
		return Detail{}, fmt.Errorf("set program status: %w", err)
	}
	if rows == 0 {
		return Detail{}, pgx.ErrNoRows
	}
	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, id)
}

// DeleteWithAssignments removes the program's assignments and soft-deletes the
// program in one transaction, so a failure never leaves a live program without
// its clients. Unused versions are cleaned up after the commit, best effort.
// An already deleted program is left alone and reported as success.
func (s *Store) DeleteWithAssignments(ctx context.Context, id, userID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	programPG := pgconv.ToPGUUID(id)
	if err := qtx.LockProgramForUpdate(ctx, programPG); err != nil {
		return fmt.Errorf("lock program: %w", err)
	}
	// A concurrent delete that won the lock has already done everything: the
	// repeat is a no-op, matching a sequential repeat of the request.
	current, err := s.getProgramRow(ctx, qtx, id)
	if err != nil {
		return err
	}
	if current.DeletedAt != nil {
		return nil
	}
	if _, err := qtx.DeleteProgramAssignmentsByProgramID(ctx, programPG); err != nil {
		return fmt.Errorf("delete program assignments: %w", err)
	}
	rows, err := qtx.SoftDeleteProgram(ctx, sqlc.SoftDeleteProgramParams{
		ID:         programPG,
		DeletedAt:  pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
		ModifiedBy: pgconv.ToPGUUID(userID),
	})
	if err != nil {
		return fmt.Errorf("soft delete program: %w", err)
	}
	if rows == 0 {
		return pgx.ErrNoRows
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	s.cleanupUnusedVersionsBestEffort(ctx, id)
	return nil
}

func (s *Store) AddWeek(ctx context.Context, userID, programID uuid.UUID) (Detail, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	programPG := pgconv.ToPGUUID(programID)
	if err := qtx.LockProgramForUpdate(ctx, programPG); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}
	nums, err := qtx.NextProgramWeekNumbers(ctx, programPG)
	if err != nil {
		return Detail{}, fmt.Errorf("next week number: %w", err)
	}

	now := time.Now().UTC()
	weekID, err := qtx.InsertProgramWeek(ctx, sqlc.InsertProgramWeekParams{
		ProgramID:  programPG,
		WeekNumber: nums.NextWeekNumber,
		SortOrder:  nums.NextSortOrder,
		ModifiedAt: now,
		ModifiedBy: pgconv.ToPGUUID(userID),
	})
	if err != nil {
		return Detail{}, fmt.Errorf("insert program week: %w", err)
	}

	if err := insertDaysForWeek(ctx, qtx, programPG, weekID, 1, DefaultWeekDays); err != nil {
		return Detail{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) DeleteWeek(ctx context.Context, programID, weekID uuid.UUID) (Detail, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	// The program lock makes count-then-delete atomic: two concurrent deletes
	// would otherwise both see two weeks and remove both.
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}

	count, err := qtx.CountProgramWeeks(ctx, pgconv.ToPGUUID(programID))
	if err != nil {
		return Detail{}, fmt.Errorf("count program weeks: %w", err)
	}
	if count <= 1 {
		return Detail{}, ErrLastWeek
	}

	rows, err := qtx.DeleteProgramWeek(ctx, sqlc.DeleteProgramWeekParams{
		ID:        pgconv.ToPGUUID(weekID),
		ProgramID: pgconv.ToPGUUID(programID),
	})
	if err != nil {
		return Detail{}, fmt.Errorf("delete program week: %w", err)
	}
	if rows == 0 {
		return Detail{}, pgx.ErrNoRows
	}
	if err := normalizeProgramWeekSort(ctx, qtx, programID); err != nil {
		return Detail{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) AddDay(ctx context.Context, programID, weekID uuid.UUID) (Detail, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	programPG := pgconv.ToPGUUID(programID)
	// The program lock makes count-then-insert atomic against the weekly maximum.
	if err := qtx.LockProgramForUpdate(ctx, programPG); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}

	weekPG := pgconv.ToPGUUID(weekID)
	ok, err := qtx.WeekBelongsToProgram(ctx, sqlc.WeekBelongsToProgramParams{ID: weekPG, ProgramID: programPG})
	if err != nil {
		return Detail{}, fmt.Errorf("check program week: %w", err)
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}

	count, err := qtx.CountProgramDaysForWeek(ctx, weekPG)
	if err != nil {
		return Detail{}, fmt.Errorf("count program days: %w", err)
	}
	if count >= DefaultWeekDays {
		return Detail{}, ErrMaxDaysPerWeek
	}

	nums, err := qtx.NextProgramDayNumbersForWeek(ctx, weekPG)
	if err != nil {
		return Detail{}, fmt.Errorf("next day number: %w", err)
	}

	if err := qtx.InsertProgramDayAuto(ctx, sqlc.InsertProgramDayAutoParams{
		ProgramID: programPG,
		WeekID:    weekPG,
		DayNumber: nums.NextDayNumber,
		SortOrder: nums.NextSortOrder,
	}); err != nil {
		return Detail{}, fmt.Errorf("insert program day: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) DeleteDay(ctx context.Context, programID, weekID, dayID uuid.UUID) (Detail, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}

	count, err := qtx.CountProgramDaysForWeek(ctx, pgconv.ToPGUUID(weekID))
	if err != nil {
		return Detail{}, fmt.Errorf("count program days: %w", err)
	}
	if count <= 1 {
		return Detail{}, ErrLastDay
	}

	rows, err := qtx.DeleteProgramDay(ctx, sqlc.DeleteProgramDayParams{
		ID:        pgconv.ToPGUUID(dayID),
		ProgramID: pgconv.ToPGUUID(programID),
		WeekID:    pgconv.ToPGUUID(weekID),
	})
	if err != nil {
		return Detail{}, fmt.Errorf("delete program day: %w", err)
	}
	if rows == 0 {
		return Detail{}, pgx.ErrNoRows
	}
	if err := normalizeProgramDaySort(ctx, qtx, weekID); err != nil {
		return Detail{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) WeekBelongsToProgram(ctx context.Context, programID, weekID uuid.UUID) (bool, error) {
	ok, err := s.q.WeekBelongsToProgram(ctx, sqlc.WeekBelongsToProgramParams{
		ID:        pgconv.ToPGUUID(weekID),
		ProgramID: pgconv.ToPGUUID(programID),
	})
	if err != nil {
		return false, fmt.Errorf("check program week: %w", err)
	}
	return ok, nil
}

func (s *Store) DayBelongsToWeek(ctx context.Context, programID, weekID, dayID uuid.UUID) (bool, error) {
	ok, err := s.q.DayBelongsToWeek(ctx, sqlc.DayBelongsToWeekParams{
		ID:        pgconv.ToPGUUID(dayID),
		WeekID:    pgconv.ToPGUUID(weekID),
		ProgramID: pgconv.ToPGUUID(programID),
	})
	if err != nil {
		return false, fmt.Errorf("check program day: %w", err)
	}
	return ok, nil
}

// ensureExerciseUsable validates a new exercise reference in a program:
// global exercises are always allowed; private ones must belong to the acting
// trainer, and referencing own exercises is blocked while the exercise quota
// is exceeded (read-only after downgrade). Existing references are grandfathered
// because this check only runs for newly added or replaced exercise ids.
func (s *Store) ensureExerciseUsable(ctx context.Context, userID, exerciseID uuid.UUID) error {
	row, err := s.q.GetExerciseOwnership(ctx, pgconv.ToPGUUID(exerciseID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: exercise not found", ErrValidation)
		}
		return fmt.Errorf("get exercise ownership: %w", err)
	}
	if !row.OwnerTrainerID.Valid {
		return nil
	}
	trainerID, err := s.TrainerIDForUser(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: exercise not accessible", ErrValidation)
		}
		return err
	}
	if pgconv.FromPGUUID(row.OwnerTrainerID) != trainerID {
		return fmt.Errorf("%w: exercise not accessible", ErrValidation)
	}
	return subscription.CheckQuota(ctx, s.q, trainerID, subscription.ResourceExercises, subscription.OpMutate)
}

func (s *Store) CreateDayBlock(ctx context.Context, userID, programID, weekID, dayID uuid.UUID, in CreateDayBlockInput) (Detail, error) {
	ok, err := s.DayBelongsToWeek(ctx, programID, weekID, dayID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}

	blockType := BlockTypeSingle
	instruction := ""
	if in.BlockType != "" && in.BlockType != BlockTypeSingle {
		// ValidateDraft owns the rules for note text and for the refusal of groups.
		if err := in.ValidateDraft(); err != nil {
			return Detail{}, err
		}
		if in.BlockType == BlockTypeNote {
			blockType = BlockTypeNote
			instruction = strings.TrimSpace(*in.Instruction)
		}
	}
	if in.Exercise != nil {
		if err := s.ensureExerciseUsable(ctx, userID, in.Exercise.ExerciseID); err != nil {
			return Detail{}, err
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}
	dayPG := pgconv.ToPGUUID(dayID)
	blockRow, err := qtx.InsertDayBlock(ctx, insertDayBlockParams(dayPG, string(blockType), instruction, 1, userID))
	if err != nil {
		return Detail{}, fmt.Errorf("insert day block: %w", err)
	}
	blockUUID := pgconv.FromPGUUID(blockRow.ID)

	if in.Exercise != nil {
		if err := qtx.InsertBlockExercise(ctx, blockExerciseInsertParams(blockRow.ID, 1, userID, *in.Exercise)); err != nil {
			return Detail{}, fmt.Errorf("insert block exercise: %w", err)
		}
	}

	if err := insertBlockIntoDayOrder(ctx, qtx, dayID, blockUUID, in.SortOrder, userID); err != nil {
		return Detail{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) UpdateBlockExercise(ctx context.Context, userID, programID, weekID, blockID, itemID uuid.UUID, in DayExerciseInput) (Detail, error) {
	ok, err := s.blockBelongsToWeek(ctx, programID, weekID, blockID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}

	meta, err := s.q.GetBlockExerciseMeta(ctx, pgconv.ToPGUUID(itemID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, pgx.ErrNoRows
		}
		return Detail{}, fmt.Errorf("get exercise meta: %w", err)
	}
	if pgconv.FromPGUUID(meta.ProgramWeekDayBlockID) != blockID {
		return Detail{}, pgx.ErrNoRows
	}

	// Only a replacement is validated: keeping the current exercise id stays
	// allowed even for grandfathered references (sets/reps tuning).
	if pgconv.FromPGUUID(meta.ExerciseID) != in.ExerciseID {
		if err := s.ensureExerciseUsable(ctx, userID, in.ExerciseID); err != nil {
			return Detail{}, err
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}
	// The type is read again under the lock: a concurrent patch may have changed it.
	locked, err := qtx.GetDayBlockByID(ctx, pgconv.ToPGUUID(blockID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, pgx.ErrNoRows
		}
		return Detail{}, fmt.Errorf("get day block: %w", err)
	}
	if err := ensureSetsAllowed(BlockType(locked.BlockType), in.Sets); err != nil {
		return Detail{}, err
	}

	now := time.Now().UTC()
	rows, err := qtx.UpdateBlockExercise(ctx, sqlc.UpdateBlockExerciseParams{
		ID:                    pgconv.ToPGUUID(itemID),
		ProgramWeekDayBlockID: pgconv.ToPGUUID(blockID),
		ExerciseID:            pgconv.ToPGUUID(in.ExerciseID),
		Sets:                  in.Sets,
		Reps:                  in.Reps,
		Instruction:           instructionString(in.Instruction),
		ModifiedAt:            now,
		ModifiedBy:            pgconv.ToPGUUID(userID),
	})
	if err != nil {
		return Detail{}, fmt.Errorf("update block exercise: %w", err)
	}
	if rows == 0 {
		return Detail{}, pgx.ErrNoRows
	}
	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) DeleteBlockExercise(ctx context.Context, userID, programID, weekID, blockID, itemID uuid.UUID) (Detail, error) {
	ok, err := s.blockBelongsToWeek(ctx, programID, weekID, blockID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}

	block, err := s.q.GetDayBlockByID(ctx, pgconv.ToPGUUID(blockID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, pgx.ErrNoRows
		}
		return Detail{}, fmt.Errorf("get day block: %w", err)
	}

	itemBlockID, err := s.exerciseBlockID(ctx, itemID)
	if err != nil {
		return Detail{}, err
	}
	if itemBlockID != blockID {
		return Detail{}, pgx.ErrNoRows
	}

	dayID := pgconv.FromPGUUID(block.ProgramWeekDayID)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}
	rows, err := qtx.DeleteBlockExercise(ctx, sqlc.DeleteBlockExerciseParams{
		ID:                    pgconv.ToPGUUID(itemID),
		ProgramWeekDayBlockID: pgconv.ToPGUUID(blockID),
	})
	if err != nil {
		return Detail{}, fmt.Errorf("delete block exercise: %w", err)
	}
	if rows == 0 {
		return Detail{}, pgx.ErrNoRows
	}

	if block.BlockType == string(BlockTypeSingle) {
		if _, err := qtx.DeleteDayBlock(ctx, sqlc.DeleteDayBlockParams{
			ID:               pgconv.ToPGUUID(blockID),
			ProgramWeekDayID: block.ProgramWeekDayID,
		}); err != nil {
			return Detail{}, fmt.Errorf("delete empty single block: %w", err)
		}
		if err := normalizeDayBlockSort(ctx, qtx, dayID, userID); err != nil {
			return Detail{}, err
		}
	} else if err := normalizeBlockExerciseSort(ctx, qtx, blockID, userID); err != nil {
		return Detail{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) ReorderWeeks(ctx context.Context, programID uuid.UUID, weekIDs []uuid.UUID) (Detail, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}
	// Validated after the lock: a delete that committed first changes the list.
	if err := validateWeekReorder(ctx, qtx, programID, weekIDs); err != nil {
		return Detail{}, err
	}
	programPG := pgconv.ToPGUUID(programID)
	for i, weekID := range weekIDs {
		temp := int32(10000 + i)
		if err := qtx.UpdateProgramWeekOrder(ctx, sqlc.UpdateProgramWeekOrderParams{
			ID:         pgconv.ToPGUUID(weekID),
			ProgramID:  programPG,
			SortOrder:  temp,
			WeekNumber: temp,
		}); err != nil {
			return Detail{}, fmt.Errorf("stage week order: %w", err)
		}
	}
	for i, weekID := range weekIDs {
		pos := int32(i + 1)
		if err := qtx.UpdateProgramWeekOrder(ctx, sqlc.UpdateProgramWeekOrderParams{
			ID:         pgconv.ToPGUUID(weekID),
			ProgramID:  programPG,
			SortOrder:  pos,
			WeekNumber: pos,
		}); err != nil {
			return Detail{}, fmt.Errorf("update week order: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) ReorderDays(ctx context.Context, programID, weekID uuid.UUID, dayIDs []uuid.UUID) (Detail, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}

	// Checked after the lock: a delete that committed first changes the week.
	weekPG := pgconv.ToPGUUID(weekID)
	ok, err := qtx.WeekBelongsToProgram(ctx, sqlc.WeekBelongsToProgramParams{ID: weekPG, ProgramID: pgconv.ToPGUUID(programID)})
	if err != nil {
		return Detail{}, fmt.Errorf("check program week: %w", err)
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}
	if err := validateDayReorder(ctx, qtx, weekID, dayIDs); err != nil {
		return Detail{}, err
	}
	for i, dayID := range dayIDs {
		temp := int32(10000 + i)
		if err := qtx.UpdateProgramDayOrder(ctx, sqlc.UpdateProgramDayOrderParams{
			ID:        pgconv.ToPGUUID(dayID),
			WeekID:    weekPG,
			SortOrder: temp,
			DayNumber: temp,
		}); err != nil {
			return Detail{}, fmt.Errorf("stage day order: %w", err)
		}
	}
	for i, dayID := range dayIDs {
		pos := int32(i + 1)
		if err := qtx.UpdateProgramDayOrder(ctx, sqlc.UpdateProgramDayOrderParams{
			ID:        pgconv.ToPGUUID(dayID),
			WeekID:    weekPG,
			SortOrder: pos,
			DayNumber: pos,
		}); err != nil {
			return Detail{}, fmt.Errorf("update day order: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) ReorderDayBlocks(ctx context.Context, userID, programID, weekID, dayID uuid.UUID, blockIDs []uuid.UUID) (Detail, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}

	// Checked after the lock: a delete that committed first changes the day.
	dayPG := pgconv.ToPGUUID(dayID)
	ok, err := qtx.DayBelongsToWeek(ctx, sqlc.DayBelongsToWeekParams{
		ID:        dayPG,
		WeekID:    pgconv.ToPGUUID(weekID),
		ProgramID: pgconv.ToPGUUID(programID),
	})
	if err != nil {
		return Detail{}, fmt.Errorf("check program day: %w", err)
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}
	if err := validateDayBlockReorder(ctx, qtx, dayID, blockIDs); err != nil {
		return Detail{}, err
	}
	modifiedAt, modifiedBy := dayBlockAudit(userID)
	for i, blockID := range blockIDs {
		pos := int32(i + 1)
		if err := qtx.UpdateDayBlockOrder(ctx, sqlc.UpdateDayBlockOrderParams{
			ID:               pgconv.ToPGUUID(blockID),
			ProgramWeekDayID: dayPG,
			SortOrder:        pos,
			ModifiedAt:       modifiedAt,
			ModifiedBy:       modifiedBy,
		}); err != nil {
			return Detail{}, fmt.Errorf("update block order: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) ReorderBlockExercises(ctx context.Context, userID, programID, weekID, blockID uuid.UUID, itemIDs []uuid.UUID) (Detail, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}

	// Checked after the lock: a delete that committed first changes the block.
	ok, err := blockBelongsToWeekQ(ctx, qtx, programID, weekID, blockID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}
	if err := validateBlockExerciseReorder(ctx, qtx, blockID, itemIDs); err != nil {
		return Detail{}, err
	}
	now := time.Now().UTC()
	userPG := pgconv.ToPGUUID(userID)
	blockPG := pgconv.ToPGUUID(blockID)
	for i, itemID := range itemIDs {
		if err := qtx.UpdateBlockExercisePlacement(ctx, sqlc.UpdateBlockExercisePlacementParams{
			ID:                    pgconv.ToPGUUID(itemID),
			ProgramWeekDayBlockID: blockPG,
			SortOrder:             int32(i + 1),
			ModifiedAt:            now,
			ModifiedBy:            userPG,
		}); err != nil {
			return Detail{}, fmt.Errorf("update exercise placement: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func validateWeekReorder(ctx context.Context, q *sqlc.Queries, programID uuid.UUID, weekIDs []uuid.UUID) error {
	existing, err := q.ListProgramWeekIDs(ctx, pgconv.ToPGUUID(programID))
	if err != nil {
		return fmt.Errorf("list program weeks: %w", err)
	}
	return validateReorderIDs(existing, weekIDs, "week")
}

func validateDayReorder(ctx context.Context, q *sqlc.Queries, weekID uuid.UUID, dayIDs []uuid.UUID) error {
	existing, err := q.ListProgramDayIDsForWeek(ctx, pgconv.ToPGUUID(weekID))
	if err != nil {
		return fmt.Errorf("list program days: %w", err)
	}
	return validateReorderIDs(existing, dayIDs, "day")
}

func validateDayBlockReorder(ctx context.Context, q *sqlc.Queries, dayID uuid.UUID, blockIDs []uuid.UUID) error {
	existing, err := q.ListDayBlockIDsForDay(ctx, pgconv.ToPGUUID(dayID))
	if err != nil {
		return fmt.Errorf("list day blocks: %w", err)
	}
	return validateReorderIDs(existing, blockIDs, "block")
}

func validateBlockExerciseReorder(ctx context.Context, q *sqlc.Queries, blockID uuid.UUID, itemIDs []uuid.UUID) error {
	rows, err := q.ListBlockExercises(ctx, pgconv.ToPGUUID(blockID))
	if err != nil {
		return fmt.Errorf("list block exercises: %w", err)
	}
	expected := make([]pgtype.UUID, 0, len(rows))
	for _, row := range rows {
		expected = append(expected, row.ID)
	}
	got := make([]uuid.UUID, len(itemIDs))
	copy(got, itemIDs)
	return validateReorderIDs(expected, got, "exercise item")
}

func (s *Store) blockBelongsToWeek(ctx context.Context, programID, weekID, blockID uuid.UUID) (bool, error) {
	return blockBelongsToWeekQ(ctx, s.q, programID, weekID, blockID)
}

func blockBelongsToWeekQ(ctx context.Context, q *sqlc.Queries, programID, weekID, blockID uuid.UUID) (bool, error) {
	ok, err := q.BlockBelongsToProgram(ctx, sqlc.BlockBelongsToProgramParams{
		ID:        pgconv.ToPGUUID(blockID),
		ProgramID: pgconv.ToPGUUID(programID),
	})
	if err != nil {
		return false, fmt.Errorf("check block program: %w", err)
	}
	if !ok {
		return false, nil
	}
	blocks, err := q.ListBlocksByWeek(ctx, pgconv.ToPGUUID(weekID))
	if err != nil {
		return false, fmt.Errorf("list blocks by week: %w", err)
	}
	for _, b := range blocks {
		if pgconv.FromPGUUID(b.ID) == blockID {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) exerciseBlockID(ctx context.Context, itemID uuid.UUID) (uuid.UUID, error) {
	meta, err := s.q.GetBlockExerciseMeta(ctx, pgconv.ToPGUUID(itemID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, pgx.ErrNoRows
		}
		return uuid.Nil, fmt.Errorf("get exercise meta: %w", err)
	}
	return pgconv.FromPGUUID(meta.ProgramWeekDayBlockID), nil
}

func validateReorderIDs(existing []pgtype.UUID, got []uuid.UUID, label string) error {
	if len(got) != len(existing) {
		return fmt.Errorf("%w: %s count mismatch", ErrInvalidReorder, label)
	}

	expected := make(map[uuid.UUID]struct{}, len(existing))
	for _, id := range existing {
		expected[pgconv.FromPGUUID(id)] = struct{}{}
	}

	seen := make(map[uuid.UUID]struct{}, len(got))
	for _, id := range got {
		if _, ok := expected[id]; !ok {
			return fmt.Errorf("%w: unknown %s", ErrInvalidReorder, label)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("%w: duplicate %s", ErrInvalidReorder, label)
		}
		seen[id] = struct{}{}
	}
	return nil
}

func listFilterParams(params ListParams) sqlc.CountProgramsParams {
	var filterCreatedBy pgtype.UUID
	if params.CreatedBy != nil {
		filterCreatedBy = pgconv.ToPGUUID(*params.CreatedBy)
	}

	var qPattern *string
	if params.Query != "" {
		p := "%" + escapeLike(params.Query) + "%"
		qPattern = &p
	}

	var filterStatuses []string
	if len(params.Statuses) > 0 {
		filterStatuses = make([]string, len(params.Statuses))
		for i, st := range params.Statuses {
			filterStatuses[i] = string(st)
		}
	}

	var filterCategory *string
	if params.Category != nil {
		v := string(*params.Category)
		filterCategory = &v
	}

	var filterDifficulty *string
	if params.Difficulty != nil {
		v := string(*params.Difficulty)
		filterDifficulty = &v
	}

	return sqlc.CountProgramsParams{
		FilterCreatedBy:  filterCreatedBy,
		QPattern:         qPattern,
		FilterStatuses:   filterStatuses,
		FilterCategory:   filterCategory,
		FilterDifficulty: filterDifficulty,
	}
}

func programFromFields(
	id, createdBy, modifiedBy pgtype.UUID,
	createdByName, status, name, nameRu, description, descriptionRu, previewImageURL string,
	category, difficulty *string,
	createdAt, modifiedAt time.Time,
	deletedAt pgtype.Timestamptz,
) Program {
	var cat *Category
	if category != nil {
		c := Category(*category)
		cat = &c
	}
	var diff *Difficulty
	if difficulty != nil {
		d := Difficulty(*difficulty)
		diff = &d
	}
	var deleted *time.Time
	if deletedAt.Valid {
		t := deletedAt.Time.UTC()
		deleted = &t
	}
	return Program{
		ID:              pgconv.FromPGUUID(id),
		CreatedBy:       pgconv.FromPGUUID(createdBy),
		CreatedByName:   createdByName,
		ModifiedBy:      pgconv.FromPGUUID(modifiedBy),
		Status:          Status(status),
		Name:            name,
		NameRu:          nameRu,
		Description:     description,
		DescriptionRu:   descriptionRu,
		Category:        cat,
		Difficulty:      diff,
		PreviewImageURL: previewImageURL,
		CreatedAt:       createdAt.UTC(),
		ModifiedAt:      modifiedAt.UTC(),
		DeletedAt:       deleted,
	}
}

func programFromGetRow(row sqlc.GetProgramByIDRow) Program {
	return programFromFields(
		row.ID, row.CreatedBy, row.ModifiedBy,
		row.CreatedByName, row.Status, row.Name, row.NameRu, row.Description, row.DescriptionRu, row.PreviewImageUrl,
		row.Category, row.Difficulty,
		row.CreatedAt, row.ModifiedAt,
		row.DeletedAt,
	)
}

func programFromListRow(row sqlc.ListProgramsRow) Program {
	p := programFromFields(
		row.ID, row.CreatedBy, row.ModifiedBy,
		row.CreatedByName, row.Status, row.Name, row.NameRu, row.Description, row.DescriptionRu, row.PreviewImageUrl,
		row.Category, row.Difficulty,
		row.CreatedAt, row.ModifiedAt,
		row.DeletedAt,
	)
	p.TrainingDaysCount = int(row.TrainingDaysCount)
	return p
}

func blockExerciseInsertParams(blockPG pgtype.UUID, sort int32, userID uuid.UUID, in DayExerciseInput) sqlc.InsertBlockExerciseParams {
	now := time.Now().UTC()
	return sqlc.InsertBlockExerciseParams{
		ProgramWeekDayBlockID: blockPG,
		ExerciseID:            pgconv.ToPGUUID(in.ExerciseID),
		SortOrder:             sort,
		Sets:                  in.Sets,
		Reps:                  in.Reps,
		Instruction:           instructionString(in.Instruction),
		ModifiedAt:            now,
		ModifiedBy:            pgconv.ToPGUUID(userID),
	}
}

func instructionString(in *string) string {
	if in == nil {
		return ""
	}
	return *in
}
