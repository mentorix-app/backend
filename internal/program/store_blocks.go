package program

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

func (s *Store) AddBlockExercise(ctx context.Context, userID, programID, weekID, blockID uuid.UUID, in DayExerciseInput) (Detail, error) {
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
	if err := ensureTakesExercises(BlockType(block.BlockType), "add exercise to"); err != nil {
		return Detail{}, err
	}

	if err := s.ensureExerciseUsable(ctx, userID, in.ExerciseID); err != nil {
		return Detail{}, err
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
	if err := ensureTakesExercises(BlockType(locked.BlockType), "add exercise to"); err != nil {
		return Detail{}, err
	}
	if err := ensureSetsAllowed(BlockType(locked.BlockType), in.Sets); err != nil {
		return Detail{}, err
	}
	blockPG := pgconv.ToPGUUID(blockID)
	nextSort, err := qtx.NextBlockExerciseSort(ctx, blockPG)
	if err != nil {
		return Detail{}, fmt.Errorf("next exercise sort: %w", err)
	}
	if err := qtx.InsertBlockExercise(ctx, blockExerciseInsertParams(blockPG, nextSort, userID, in)); err != nil {
		return Detail{}, fmt.Errorf("insert block exercise: %w", err)
	}
	if err := normalizeBlockExerciseSort(ctx, qtx, blockID, userID); err != nil {
		return Detail{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) PatchDayBlock(ctx context.Context, userID, programID, weekID, blockID uuid.UUID, in BlockPatchInput) (Detail, error) {
	ok, err := s.blockBelongsToWeek(ctx, programID, weekID, blockID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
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
	block, err := qtx.GetDayBlockByID(ctx, pgconv.ToPGUUID(blockID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, pgx.ErrNoRows
		}
		return Detail{}, fmt.Errorf("get day block: %w", err)
	}
	current := BlockType(block.BlockType)
	if current == BlockTypeSingle {
		return Detail{}, fmt.Errorf("%w: single blocks cannot be patched", ErrValidation)
	}
	instruction := in.Instruction
	if current == BlockTypeNote {
		if in.BlockType != nil {
			return Detail{}, fmt.Errorf("%w: block_type of a note cannot be changed", ErrValidation)
		}
		if in.Instruction != nil {
			text, err := noteInstruction(in.Instruction)
			if err != nil {
				return Detail{}, err
			}
			instruction = &text
		}
	} else if in.BlockType != nil && *in.BlockType == BlockTypeNote {
		return Detail{}, fmt.Errorf("%w: note block_type cannot be set via patch", ErrValidation)
	}
	resulting := current
	var blockType *string
	if in.BlockType != nil {
		resulting = *in.BlockType
		v := string(resulting)
		blockType = &v
	}
	settings, err := in.resolveSettings(resulting, blockSettings{
		Rounds:      intFromInt32(block.Rounds),
		DurationSec: intFromInt32(block.DurationSec),
		TimeCapSec:  intFromInt32(block.TimeCapSec),
		WorkSec:     intFromInt32(block.WorkSec),
		RestSec:     intFromInt32(block.RestSec),
	})
	if err != nil {
		return Detail{}, err
	}

	modifiedAt, modifiedBy := dayBlockAudit(userID)
	rows, err := qtx.UpdateDayBlock(ctx, sqlc.UpdateDayBlockParams{
		ID:               pgconv.ToPGUUID(blockID),
		ProgramWeekDayID: block.ProgramWeekDayID,
		BlockType:        blockType,
		Instruction:      instruction,
		Rounds:           int32FromInt(settings.Rounds),
		DurationSec:      int32FromInt(settings.DurationSec),
		TimeCapSec:       int32FromInt(settings.TimeCapSec),
		WorkSec:          int32FromInt(settings.WorkSec),
		RestSec:          int32FromInt(settings.RestSec),
		ModifiedAt:       modifiedAt,
		ModifiedBy:       modifiedBy,
	})
	if err != nil {
		return Detail{}, fmt.Errorf("update day block: %w", err)
	}
	if rows == 0 {
		return Detail{}, pgx.ErrNoRows
	}
	// Every patch of a block without sets clears its sets, not only a type change: old code can
	// write sets into such a block during a deploy. Rows without sets are not rewritten.
	if resulting != BlockTypeNote && !resulting.allowsSets() {
		if err := qtx.ClearBlockExerciseSets(ctx, sqlc.ClearBlockExerciseSetsParams{
			ProgramWeekDayBlockID: pgconv.ToPGUUID(blockID),
			ModifiedAt:            modifiedAt,
			ModifiedBy:            modifiedBy,
		}); err != nil {
			return Detail{}, fmt.Errorf("clear block exercise sets: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) MergeDayBlocks(ctx context.Context, userID, programID, weekID, dayID uuid.UUID, blockIDs []uuid.UUID) (Detail, error) {
	if len(blockIDs) < 2 {
		return Detail{}, fmt.Errorf("%w: at least two blocks required", ErrValidation)
	}
	ok, err := s.DayBelongsToWeek(ctx, programID, weekID, dayID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)

	// Lock the program row before reading the blocks and their client rules:
	// this serializes against SetBlockClients, which takes the same lock. A
	// concurrent restrict that lands between an unlocked read and our commit
	// could leave its rule pointing at a block_key no block still carries
	// (the exercise now sits inside the merged group), silently widening who
	// sees it. See SetBlockClients for why a plain read after the lock is
	// granted is already correctly serialized under READ COMMITTED.
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}

	blocks, err := s.loadMergeBlocks(ctx, qtx, dayID, blockIDs)
	if err != nil {
		return Detail{}, err
	}
	for _, b := range blocks {
		if b.BlockType == BlockTypeNote {
			return Detail{}, fmt.Errorf("%w: a note block cannot be merged", ErrValidation)
		}
	}
	if err := ensureNoLeaderboard(ctx, qtx, programID, blockIDs...); err != nil {
		return Detail{}, err
	}
	if err := s.ensureMergeableClientSets(ctx, qtx, programID, blocks); err != nil {
		return Detail{}, err
	}

	primary := blocks[0]
	mergedInstruction := mergeBlockInstructions(blocks)

	// The merged block starts with no format settings: UpdateDayBlock writes the
	// unset ones as NULL.
	blockType := string(BlockTypeSkillWork)
	modifiedAt, modifiedBy := dayBlockAudit(userID)
	if _, err := qtx.UpdateDayBlock(ctx, sqlc.UpdateDayBlockParams{
		ID:               pgconv.ToPGUUID(primary.ID),
		ProgramWeekDayID: pgconv.ToPGUUID(dayID),
		BlockType:        &blockType,
		Instruction:      &mergedInstruction,
		ModifiedAt:       modifiedAt,
		ModifiedBy:       modifiedBy,
	}); err != nil {
		return Detail{}, fmt.Errorf("update primary block: %w", err)
	}

	sortOrder := int32(1)
	for _, block := range blocks {
		exercises, err := qtx.ListBlockExercises(ctx, pgconv.ToPGUUID(block.ID))
		if err != nil {
			return Detail{}, fmt.Errorf("list block exercises: %w", err)
		}
		for _, ex := range exercises {
			if err := qtx.UpdateBlockExercisePlacement(ctx, sqlc.UpdateBlockExercisePlacementParams{
				ID:                    ex.ID,
				ProgramWeekDayBlockID: pgconv.ToPGUUID(primary.ID),
				SortOrder:             sortOrder,
				ModifiedAt:            time.Now().UTC(),
				ModifiedBy:            pgconv.ToPGUUID(userID),
			}); err != nil {
				return Detail{}, fmt.Errorf("move exercise to merged block: %w", err)
			}
			sortOrder++
		}
	}

	for _, block := range blocks[1:] {
		if _, err := qtx.DeleteDayBlock(ctx, sqlc.DeleteDayBlockParams{
			ID:               pgconv.ToPGUUID(block.ID),
			ProgramWeekDayID: pgconv.ToPGUUID(dayID),
		}); err != nil {
			return Detail{}, fmt.Errorf("delete merged block: %w", err)
		}
	}

	if err := normalizeDayBlockSort(ctx, qtx, dayID, userID); err != nil {
		return Detail{}, err
	}
	if err := normalizeBlockExerciseSort(ctx, qtx, primary.ID, userID); err != nil {
		return Detail{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) UngroupDayBlock(ctx context.Context, userID, programID, weekID, blockID uuid.UUID) (Detail, error) {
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
	dayID := pgconv.FromPGUUID(block.ProgramWeekDayID)
	if block.BlockType == string(BlockTypeSingle) {
		return Detail{}, fmt.Errorf("%w: block is already single", ErrValidation)
	}
	if block.BlockType == string(BlockTypeNote) {
		return Detail{}, fmt.Errorf("%w: a note block cannot be ungrouped", ErrValidation)
	}

	exercises, err := s.q.ListBlockExercises(ctx, pgconv.ToPGUUID(blockID))
	if err != nil {
		return Detail{}, fmt.Errorf("list block exercises: %w", err)
	}
	if len(exercises) == 0 {
		return Detail{}, fmt.Errorf("%w: cannot ungroup empty block", ErrValidation)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)

	// Lock the program row before copying the group's visibility rules onto
	// the new singles below: this serializes against SetBlockClients, which
	// takes the same lock. Without it, a concurrent restrict on this group
	// that commits after our copy but before our own commit would leave its
	// rule pointing at a block_key we are about to delete, while the new
	// singles come out shared — the trainer was told the restrict succeeded,
	// but nothing ends up restricted. See SetBlockClients for why a plain
	// read after the lock is granted is already correctly serialized under
	// READ COMMITTED.
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}
	if err := ensureNoLeaderboard(ctx, qtx, programID, blockID); err != nil {
		return Detail{}, err
	}

	dayPG := pgconv.ToPGUUID(dayID)

	ids, err := listDayBlockUUIDs(ctx, qtx, dayID)
	if err != nil {
		return Detail{}, err
	}
	groupIdx := -1
	for i, id := range ids {
		if id == blockID {
			groupIdx = i
			break
		}
	}
	if groupIdx < 0 {
		return Detail{}, pgx.ErrNoRows
	}

	newBlockIDs := make([]uuid.UUID, 0, len(exercises))
	for _, ex := range exercises {
		newBlockRow, err := qtx.InsertDayBlock(ctx, insertDayBlockParams(dayPG, string(BlockTypeSingle), "", 1, userID))
		if err != nil {
			return Detail{}, fmt.Errorf("insert single block: %w", err)
		}
		newBlockIDs = append(newBlockIDs, pgconv.FromPGUUID(newBlockRow.ID))
		if err := qtx.UpdateBlockExercisePlacement(ctx, sqlc.UpdateBlockExercisePlacementParams{
			ID:                    ex.ID,
			ProgramWeekDayBlockID: newBlockRow.ID,
			SortOrder:             1,
			ModifiedAt:            time.Now().UTC(),
			ModifiedBy:            pgconv.ToPGUUID(userID),
		}); err != nil {
			return Detail{}, fmt.Errorf("move exercise to single block: %w", err)
		}
		// Inherit the group's visibility rules: without this, ungrouping a
		// restricted group would silently make every resulting single block
		// visible to all clients.
		if err := qtx.CopyProgramBlockClients(ctx, sqlc.CopyProgramBlockClientsParams{
			ProgramID:      pgconv.ToPGUUID(programID),
			TargetBlockKey: newBlockRow.BlockKey,
			SourceBlockKey: block.BlockKey,
		}); err != nil {
			return Detail{}, fmt.Errorf("copy block clients: %w", err)
		}
	}

	ids = append(ids[:groupIdx], append(newBlockIDs, ids[groupIdx+1:]...)...)
	if err := applyDayBlockOrder(ctx, qtx, dayID, ids, userID); err != nil {
		return Detail{}, err
	}

	if _, err := qtx.DeleteDayBlock(ctx, sqlc.DeleteDayBlockParams{
		ID:               pgconv.ToPGUUID(blockID),
		ProgramWeekDayID: dayPG,
	}); err != nil {
		return Detail{}, fmt.Errorf("delete ungrouped block: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) MoveDayBlock(ctx context.Context, userID, programID, weekID, blockID, targetDayID uuid.UUID, insertSort int) (Detail, error) {
	ok, err := s.blockBelongsToWeek(ctx, programID, weekID, blockID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}
	ok, err = s.DayBelongsToWeek(ctx, programID, weekID, targetDayID)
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
	sourceDayID := pgconv.FromPGUUID(block.ProgramWeekDayID)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}
	if sourceDayID != targetDayID {
		sourceIDs, err := listDayBlockUUIDs(ctx, qtx, sourceDayID)
		if err != nil {
			return Detail{}, err
		}
		sourceIDs = removeUUID(sourceIDs, blockID)
		if err := applyDayBlockOrder(ctx, qtx, sourceDayID, sourceIDs, userID); err != nil {
			return Detail{}, err
		}
	}
	if err := insertBlockIntoDayOrder(ctx, qtx, targetDayID, blockID, insertSort, userID); err != nil {
		return Detail{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) ExtractBlockExercise(ctx context.Context, userID, programID, weekID, blockID, itemID uuid.UUID, insertSort int) (Detail, error) {
	ok, err := s.blockBelongsToWeek(ctx, programID, weekID, blockID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}

	itemBlockID, err := s.exerciseBlockID(ctx, itemID)
	if err != nil {
		return Detail{}, err
	}
	if itemBlockID != blockID {
		return Detail{}, pgx.ErrNoRows
	}

	meta, err := s.q.GetBlockExerciseMeta(ctx, pgconv.ToPGUUID(itemID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, pgx.ErrNoRows
		}
		return Detail{}, fmt.Errorf("get exercise meta: %w", err)
	}
	if meta.BlockType == string(BlockTypeSingle) {
		return Detail{}, fmt.Errorf("%w: exercise is already in a single block", ErrValidation)
	}
	dayID := pgconv.FromPGUUID(meta.ProgramWeekDayID)

	// blockID already equals meta.ProgramWeekDayBlockID (checked above), so
	// this is the source group's own row — needed for its block_key.
	sourceBlock, err := s.q.GetDayBlockByID(ctx, pgconv.ToPGUUID(blockID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, pgx.ErrNoRows
		}
		return Detail{}, fmt.Errorf("get day block: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Detail{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)

	// Lock the program row before copying the source group's visibility rules
	// onto the new single below: this serializes against SetBlockClients,
	// which takes the same lock. Without it, a concurrent restrict on the
	// source group that commits after our copy read but before our own
	// commit would leave the group correctly restricted while the extracted
	// exercise comes out in a single block with no rules — the trainer just
	// restricted the group, but the exercise they extracted from it is
	// visible to everyone. See SetBlockClients for why a plain read after
	// the lock is granted is already correctly serialized under READ
	// COMMITTED.
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return Detail{}, fmt.Errorf("lock program: %w", err)
	}

	dayPG := pgconv.ToPGUUID(dayID)
	newBlockRow, err := qtx.InsertDayBlock(ctx, insertDayBlockParams(dayPG, string(BlockTypeSingle), "", 1, userID))
	if err != nil {
		return Detail{}, fmt.Errorf("insert single block: %w", err)
	}
	// Inherit the group's visibility rules: without this, extracting an
	// exercise out of a restricted group would silently make the new single
	// block visible to all clients.
	if err := qtx.CopyProgramBlockClients(ctx, sqlc.CopyProgramBlockClientsParams{
		ProgramID:      pgconv.ToPGUUID(programID),
		TargetBlockKey: newBlockRow.BlockKey,
		SourceBlockKey: sourceBlock.BlockKey,
	}); err != nil {
		return Detail{}, fmt.Errorf("copy block clients: %w", err)
	}

	now := time.Now().UTC()
	if err := qtx.UpdateBlockExercisePlacement(ctx, sqlc.UpdateBlockExercisePlacementParams{
		ID:                    pgconv.ToPGUUID(itemID),
		ProgramWeekDayBlockID: newBlockRow.ID,
		SortOrder:             1,
		ModifiedAt:            now,
		ModifiedBy:            pgconv.ToPGUUID(userID),
	}); err != nil {
		return Detail{}, fmt.Errorf("extract exercise: %w", err)
	}

	if err := insertBlockIntoDayOrder(ctx, qtx, dayID, pgconv.FromPGUUID(newBlockRow.ID), insertSort, userID); err != nil {
		return Detail{}, err
	}
	if err := normalizeBlockExerciseSort(ctx, qtx, pgconv.FromPGUUID(meta.ProgramWeekDayBlockID), userID); err != nil {
		return Detail{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) MoveExerciseToBlock(ctx context.Context, userID, programID, weekID, blockID, itemID, targetBlockID uuid.UUID) (Detail, error) {
	ok, err := s.blockBelongsToWeek(ctx, programID, weekID, blockID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}

	itemBlockID, err := s.exerciseBlockID(ctx, itemID)
	if err != nil {
		return Detail{}, err
	}
	if itemBlockID != blockID {
		return Detail{}, pgx.ErrNoRows
	}

	ok, err = s.blockBelongsToWeek(ctx, programID, weekID, targetBlockID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, pgx.ErrNoRows
	}

	target, err := s.q.GetDayBlockByID(ctx, pgconv.ToPGUUID(targetBlockID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, pgx.ErrNoRows
		}
		return Detail{}, fmt.Errorf("get target block: %w", err)
	}
	if err := ensureTakesExercises(BlockType(target.BlockType), "move exercise into"); err != nil {
		return Detail{}, err
	}

	meta, err := s.q.GetBlockExerciseMeta(ctx, pgconv.ToPGUUID(itemID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, pgx.ErrNoRows
		}
		return Detail{}, fmt.Errorf("get exercise meta: %w", err)
	}
	if pgconv.FromPGUUID(meta.ProgramWeekDayBlockID) == targetBlockID {
		return s.GetDetail(ctx, programID)
	}

	nextSort, err := s.q.NextBlockExerciseSort(ctx, pgconv.ToPGUUID(targetBlockID))
	if err != nil {
		return Detail{}, fmt.Errorf("next exercise sort: %w", err)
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
	// The target is read again under the lock, before anything is written: a concurrent
	// request may have deleted it or changed its type.
	lockedTarget, err := qtx.GetDayBlockByID(ctx, pgconv.ToPGUUID(targetBlockID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, pgx.ErrNoRows
		}
		return Detail{}, fmt.Errorf("get target block: %w", err)
	}
	if err := ensureTakesExercises(BlockType(lockedTarget.BlockType), "move exercise into"); err != nil {
		return Detail{}, err
	}
	now := time.Now().UTC()
	if err := qtx.UpdateBlockExercisePlacement(ctx, sqlc.UpdateBlockExercisePlacementParams{
		ID:                    pgconv.ToPGUUID(itemID),
		ProgramWeekDayBlockID: pgconv.ToPGUUID(targetBlockID),
		SortOrder:             nextSort,
		ModifiedAt:            now,
		ModifiedBy:            pgconv.ToPGUUID(userID),
	}); err != nil {
		return Detail{}, fmt.Errorf("move exercise to block: %w", err)
	}
	if !BlockType(lockedTarget.BlockType).allowsSets() {
		if err := qtx.ClearBlockExerciseSetsByID(ctx, sqlc.ClearBlockExerciseSetsByIDParams{
			ID:                    pgconv.ToPGUUID(itemID),
			ModifiedAt:            now,
			ModifiedBy:            pgconv.ToPGUUID(userID),
			ProgramWeekDayBlockID: pgconv.ToPGUUID(targetBlockID),
		}); err != nil {
			return Detail{}, fmt.Errorf("clear moved exercise sets: %w", err)
		}
	}

	sourceBlockID := pgconv.FromPGUUID(meta.ProgramWeekDayBlockID)
	if meta.BlockType == string(BlockTypeSingle) {
		if _, err := qtx.DeleteDayBlock(ctx, sqlc.DeleteDayBlockParams{
			ID:               meta.ProgramWeekDayBlockID,
			ProgramWeekDayID: meta.ProgramWeekDayID,
		}); err != nil {
			return Detail{}, fmt.Errorf("delete empty single block: %w", err)
		}
	} else if err := normalizeBlockExerciseSort(ctx, qtx, sourceBlockID, userID); err != nil {
		return Detail{}, err
	}
	if err := normalizeBlockExerciseSort(ctx, qtx, targetBlockID, userID); err != nil {
		return Detail{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

func (s *Store) DeleteDayBlock(ctx context.Context, userID, programID, weekID, blockID uuid.UUID) (Detail, error) {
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
	dayID := pgconv.FromPGUUID(block.ProgramWeekDayID)
	if block.BlockType == string(BlockTypeSingle) {
		return Detail{}, fmt.Errorf("%w: use delete exercise for single blocks", ErrValidation)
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
	rows, err := qtx.DeleteDayBlock(ctx, sqlc.DeleteDayBlockParams{
		ID:               pgconv.ToPGUUID(blockID),
		ProgramWeekDayID: pgconv.ToPGUUID(dayID),
	})
	if err != nil {
		return Detail{}, fmt.Errorf("delete day block: %w", err)
	}
	if rows == 0 {
		return Detail{}, pgx.ErrNoRows
	}
	if err := normalizeDayBlockSort(ctx, qtx, dayID, userID); err != nil {
		return Detail{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Detail{}, fmt.Errorf("commit: %w", err)
	}
	return s.GetDetail(ctx, programID)
}

type mergeBlock struct {
	ID          uuid.UUID
	BlockKey    uuid.UUID
	BlockType   BlockType
	Instruction string
	SortOrder   int
}

// loadMergeBlocks takes the queries object explicitly: MergeDayBlocks calls it
// on qtx, after locking the program row, so this read is part of the same
// serialized view as the client-set check that follows it.
func (s *Store) loadMergeBlocks(ctx context.Context, q *sqlc.Queries, dayID uuid.UUID, blockIDs []uuid.UUID) ([]mergeBlock, error) {
	rows, err := q.ListDayBlocks(ctx, pgconv.ToPGUUID(dayID))
	if err != nil {
		return nil, fmt.Errorf("list day blocks: %w", err)
	}

	byID := make(map[uuid.UUID]mergeBlock, len(rows))
	for _, row := range rows {
		id := pgconv.FromPGUUID(row.ID)
		byID[id] = mergeBlock{
			ID:          id,
			BlockKey:    pgconv.FromPGUUID(row.BlockKey),
			BlockType:   BlockType(row.BlockType),
			Instruction: row.Instruction,
			SortOrder:   int(row.SortOrder),
		}
	}

	out := make([]mergeBlock, 0, len(blockIDs))
	for _, id := range blockIDs {
		b, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("%w: unknown block", ErrValidation)
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SortOrder == out[j].SortOrder {
			return out[i].ID.String() < out[j].ID.String()
		}
		return out[i].SortOrder < out[j].SortOrder
	})
	return out, nil
}

// ensureMergeableClientSets refuses a merge whose participating blocks do not
// all share the exact same client visibility rules ("same set" includes
// "all of them shared"). Merging blocks with different client sets has no
// single correct outcome for the resulting group, so it is rejected outright
// rather than guessed at. Takes the queries object explicitly for the same
// reason as loadMergeBlocks: it must read through qtx, after the program
// lock, not through the unlocked s.q.
func (s *Store) ensureMergeableClientSets(ctx context.Context, q *sqlc.Queries, programID uuid.UUID, blocks []mergeBlock) error {
	rules, err := s.listProgramBlockClients(ctx, q, programID)
	if err != nil {
		return err
	}

	var want map[uuid.UUID]struct{}
	for i, b := range blocks {
		got := clientIDSet(rules[b.BlockKey])
		if i == 0 {
			want = got
			continue
		}
		if !sameClientIDSet(want, got) {
			return fmt.Errorf("%w: blocks to merge must have the same client list", ErrValidation)
		}
	}
	return nil
}

func clientIDSet(ids []uuid.UUID) map[uuid.UUID]struct{} {
	set := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func sameClientIDSet(a, b map[uuid.UUID]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for id := range a {
		if _, ok := b[id]; !ok {
			return false
		}
	}
	return true
}

func mergeBlockInstructions(blocks []mergeBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if !b.BlockType.isGroup() {
			continue
		}
		text := strings.TrimSpace(b.Instruction)
		if text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// ensureTakesExercises refuses a single block and a note: neither accepts an exercise added
// or moved into it. action completes "cannot ... block".
func ensureTakesExercises(t BlockType, action string) error {
	switch t {
	case BlockTypeSingle:
		return fmt.Errorf("%w: cannot %s single block", ErrValidation, action)
	case BlockTypeNote:
		return fmt.Errorf("%w: cannot %s note block", ErrValidation, action)
	}
	return nil
}
