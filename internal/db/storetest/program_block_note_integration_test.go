//go:build integration

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"mentorix-backend/internal/exercise"
	"mentorix-backend/internal/program"
)

// addNote appends a note to the fixture day and returns it.
func (f *settingsFixture) addNote(t *testing.T, text string) program.DayBlock {
	t.Helper()
	d, err := createNoteBlockStore(context.Background(), f.store, f.trainer, f.programID, f.weekID, f.dayID, text, 0)
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	day, _ := findDay(d.Weeks[0], f.dayID)
	return day.Blocks[len(day.Blocks)-1]
}

func TestCreateDayBlock_noteStoresTrimmedTextAndNoExercises(t *testing.T) {
	f := newSettingsFixture(t, "note-create")
	single := f.addSingle(t, "3", "10")

	note := f.addNote(t, "  Walk 30 minutes\nStretch  \n")
	if note.BlockType != program.BlockTypeNote || note.Instruction != "Walk 30 minutes\nStretch" {
		t.Fatalf("note = %s %q, want note with trimmed text", note.BlockType, note.Instruction)
	}
	if note.Exercises == nil || len(note.Exercises) != 0 {
		t.Fatalf("note exercises = %#v, want an empty non-nil slice", note.Exercises)
	}
	assertSettings(t, note, nil, nil, nil, nil, nil)
	if note.SortOrder != 2 {
		t.Fatalf("appended note sort_order = %d, want 2", note.SortOrder)
	}

	raw, err := json.Marshal(f.block(t, note.ID))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"exercises":[]`, `"rounds":null`, `"duration_sec":null`, `"time_cap_sec":null`, `"work_sec":null`, `"rest_sec":null`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("note JSON = %s, want it to contain %s", raw, want)
		}
	}

	// A position puts the note first; the single moves down and the order stays 1..N.
	d, err := createNoteBlockStore(context.Background(), f.store, f.trainer, f.programID, f.weekID, f.dayID, "First", 1)
	if err != nil {
		t.Fatalf("create note at 1: %v", err)
	}
	day, _ := findDay(d.Weeks[0], f.dayID)
	requireBlockSortOrders(t, day.Blocks)
	if len(day.Blocks) != 3 || day.Blocks[0].Instruction != "First" || day.Blocks[1].ID != single.ID {
		t.Fatalf("blocks = %+v, want the new note first and the single second", day.Blocks)
	}
}

func TestCreateDayBlock_noteRefusals(t *testing.T) {
	f := newSettingsFixture(t, "note-create-bad")
	ctx := context.Background()
	empty, blank, long := "", " \n\t", strings.Repeat("я", 1001)
	ex := &program.DayExerciseInput{ExerciseID: f.exercise}
	text := "text"
	cases := map[string]program.CreateDayBlockInput{
		"missing text": {BlockType: program.BlockTypeNote},
		"empty text":   {BlockType: program.BlockTypeNote, Instruction: &empty},
		"blank text":   {BlockType: program.BlockTypeNote, Instruction: &blank},
		"too long":     {BlockType: program.BlockTypeNote, Instruction: &long},
		"exercise":     {BlockType: program.BlockTypeNote, Instruction: &text, Exercise: ex},
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := f.store.CreateDayBlock(ctx, f.trainer, f.programID, f.weekID, f.dayID, in)
			if !errors.Is(err, program.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
	if got := len(f.detail(t).Weeks[0].Days[0].Blocks); got != 0 {
		t.Fatalf("blocks = %d, want none written", got)
	}

	// The limit is counted in characters, not bytes.
	atLimit := strings.Repeat("я", 1000)
	if _, err := createNoteBlockStore(ctx, f.store, f.trainer, f.programID, f.weekID, f.dayID, atLimit, 0); err != nil {
		t.Fatalf("note of 1000 characters: %v", err)
	}
}

func TestPatchDayBlock_note(t *testing.T) {
	f := newSettingsFixture(t, "note-patch")
	note := f.addNote(t, "Old text")
	group := f.addGroup(t)
	single := f.addSingle(t, "3", "10")

	text := "  New text \n"
	if _, err := f.patch(note.ID, program.BlockPatchInput{Instruction: &text}); err != nil {
		t.Fatalf("patch text: %v", err)
	}
	if got := f.block(t, note.ID); got.Instruction != "New text" || got.BlockType != program.BlockTypeNote {
		t.Fatalf("note = %s %q, want note with trimmed new text", got.BlockType, got.Instruction)
	}

	empty, blank, long := "", "  ", strings.Repeat("a", 1001)
	nul, zeroWidth := "a\x00b", "\u200b"
	for name, in := range map[string]program.BlockPatchInput{
		"empty text":       {Instruction: &empty},
		"NUL in text":      {Instruction: &nul},
		"only zero-width":  {Instruction: &zeroWidth},
		"blank text":       {Instruction: &blank},
		"too long":         {Instruction: &long},
		"type emom":        {BlockType: blockType(program.BlockTypeEMOM)},
		"type skill_work":  {BlockType: blockType(program.BlockTypeSkillWork)},
		"type single":      {BlockType: blockType(program.BlockTypeSingle)},
		"type note":        {BlockType: blockType(program.BlockTypeNote)},
		"rounds":           {Rounds: setInt(3)},
		"duration":         {DurationSec: setInt(60)},
		"settings cleared": {Rounds: nullInt(), Instruction: &text},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.patch(note.ID, in)
			if name == "settings cleared" {
				if err != nil {
					t.Fatalf("clearing a setting of a note with text: %v", err)
				}
				return
			}
			if !errors.Is(err, program.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
	if got := f.block(t, note.ID).Instruction; got != "New text" {
		t.Fatalf("note text = %q, want the refused patches to leave it", got)
	}

	// A group may become a note's type neither way, and keeps allowing an empty instruction.
	if _, err := f.patch(group.ID, program.BlockPatchInput{BlockType: blockType(program.BlockTypeNote)}); !errors.Is(err, program.ErrValidation) {
		t.Fatalf("group to note err = %v, want ErrValidation", err)
	}
	if _, err := f.patch(group.ID, program.BlockPatchInput{Instruction: &empty}); err != nil {
		t.Fatalf("empty instruction on a group: %v", err)
	}
	if _, err := f.patch(single.ID, program.BlockPatchInput{Instruction: &text}); !errors.Is(err, program.ErrValidation) {
		t.Fatalf("patch of a single err = %v, want ErrValidation", err)
	}
}

func TestNote_refusesExercisesMergeAndUngroup(t *testing.T) {
	f := newSettingsFixture(t, "note-refusals")
	ctx := context.Background()
	single := f.addSingle(t, "3", "10")
	other := f.addSingle(t, "3", "10")
	note := f.addNote(t, "Rest")

	in := program.DayExerciseInput{ExerciseID: f.exercise}
	if _, err := f.store.AddBlockExercise(ctx, f.trainer, f.programID, f.weekID, note.ID, in); !errors.Is(err, program.ErrValidation) {
		t.Fatalf("AddBlockExercise err = %v, want ErrValidation", err)
	}
	if _, err := f.store.MoveExerciseToBlock(ctx, f.trainer, f.programID, f.weekID, single.ID, single.Exercises[0].ID, note.ID); !errors.Is(err, program.ErrValidation) {
		t.Fatalf("MoveExerciseToBlock err = %v, want ErrValidation", err)
	}
	if _, err := f.store.MergeDayBlocks(ctx, f.trainer, f.programID, f.weekID, f.dayID, []uuid.UUID{single.ID, note.ID}); !errors.Is(err, program.ErrValidation) {
		t.Fatalf("MergeDayBlocks with a note err = %v, want ErrValidation", err)
	}
	if _, err := f.store.MergeDayBlocks(ctx, f.trainer, f.programID, f.weekID, f.dayID, []uuid.UUID{single.ID, other.ID, note.ID}); !errors.Is(err, program.ErrValidation) {
		t.Fatalf("MergeDayBlocks of three with a note err = %v, want ErrValidation", err)
	}
	if _, err := f.store.UngroupDayBlock(ctx, f.trainer, f.programID, f.weekID, note.ID); !errors.Is(err, program.ErrValidation) {
		t.Fatalf("UngroupDayBlock err = %v, want ErrValidation", err)
	}

	// A note has no exercise rows, so the item operations find nothing.
	item := single.Exercises[0].ID
	if _, err := f.store.DuplicateBlockExercise(ctx, f.trainer, f.programID, f.weekID, note.ID, item); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("DuplicateBlockExercise err = %v, want pgx.ErrNoRows", err)
	}
	if _, err := f.store.UpdateBlockExercise(ctx, f.trainer, f.programID, f.weekID, note.ID, item, in); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("UpdateBlockExercise err = %v, want pgx.ErrNoRows", err)
	}
	if _, err := f.store.DeleteBlockExercise(ctx, f.trainer, f.programID, f.weekID, note.ID, item); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("DeleteBlockExercise err = %v, want pgx.ErrNoRows", err)
	}

	day, _ := findDay(f.detail(t).Weeks[0], f.dayID)
	if len(day.Blocks) != 3 {
		t.Fatalf("blocks = %d, want the three untouched", len(day.Blocks))
	}
	if got := f.block(t, note.ID); len(got.Exercises) != 0 || got.Instruction != "Rest" {
		t.Fatalf("note = %+v, want it untouched", got)
	}
	if got := f.block(t, single.ID); len(got.Exercises) != 1 {
		t.Fatalf("single exercises = %d, want 1", len(got.Exercises))
	}
}

func TestAddBlockExercise_queuedBehindAConversionToNoteIsRefused(t *testing.T) {
	// The raw UPDATE to a note forces a state the API cannot produce; it proves the re-read under the lock.
	f := newSettingsFixture(t, "note-race-add")
	group := f.addGroup(t)
	ctx := context.Background()

	// The add passes its unlocked checks while the block is a group, queues on the program
	// lock, and gets it after the block became a note.
	holder := lockProgramInTx(t, f.pool, f.programID)
	addErr := make(chan error, 1)
	go func() {
		_, err := f.store.AddBlockExercise(ctx, f.trainer, f.programID, f.weekID, group.ID,
			program.DayExerciseInput{ExerciseID: f.exercise})
		addErr <- err
	}()
	waitForProgramLockWaiter(t, f.pool, holder)

	if _, err := holder.Exec(ctx, `DELETE FROM mentorix.program_week_day_block_exercises WHERE program_week_day_block_id = $1`, group.ID); err != nil {
		t.Fatalf("delete exercises: %v", err)
	}
	if _, err := holder.Exec(ctx,
		`UPDATE mentorix.program_week_day_blocks SET block_type = 'note', instruction = 'text' WHERE id = $1`, group.ID); err != nil {
		t.Fatalf("change type: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err := <-addErr; !errors.Is(err, program.ErrValidation) {
		t.Fatalf("AddBlockExercise err = %v, want ErrValidation", err)
	}
	if b := f.block(t, group.ID); b.BlockType != program.BlockTypeNote || len(b.Exercises) != 0 {
		t.Fatalf("block = %s with %d exercises, want an untouched note", b.BlockType, len(b.Exercises))
	}
}

func TestMoveExerciseToBlock_queuedBehindAConversionToNoteIsRefused(t *testing.T) {
	// The raw UPDATE to a note forces a state the API cannot produce; it proves the re-read under the lock.
	f := newSettingsFixture(t, "note-race-move")
	source := f.addSingle(t, "3", "10")
	target := f.addGroup(t)
	ctx := context.Background()

	holder := lockProgramInTx(t, f.pool, f.programID)
	moveErr := make(chan error, 1)
	go func() {
		_, err := f.store.MoveExerciseToBlock(ctx, f.trainer, f.programID, f.weekID, source.ID, source.Exercises[0].ID, target.ID)
		moveErr <- err
	}()
	waitForProgramLockWaiter(t, f.pool, holder)

	if _, err := holder.Exec(ctx, `DELETE FROM mentorix.program_week_day_block_exercises WHERE program_week_day_block_id = $1`, target.ID); err != nil {
		t.Fatalf("delete exercises: %v", err)
	}
	if _, err := holder.Exec(ctx,
		`UPDATE mentorix.program_week_day_blocks SET block_type = 'note', instruction = 'text' WHERE id = $1`, target.ID); err != nil {
		t.Fatalf("change type: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err := <-moveErr; !errors.Is(err, program.ErrValidation) {
		t.Fatalf("MoveExerciseToBlock err = %v, want ErrValidation", err)
	}
	if got := f.block(t, source.ID).Exercises; len(got) != 1 {
		t.Fatalf("source exercises = %d, want the exercise untouched", len(got))
	}
}

func TestMergeDayBlocks_queuedBehindAConversionToNoteIsRefused(t *testing.T) {
	// The raw UPDATE to a note forces a state the API cannot produce; it proves the re-read under the lock.
	f := newSettingsFixture(t, "note-race-merge")
	a := f.addSingle(t, "3", "10")
	b := f.addSingle(t, "3", "10")
	ctx := context.Background()

	holder := lockProgramInTx(t, f.pool, f.programID)
	mergeErr := make(chan error, 1)
	go func() {
		_, err := f.store.MergeDayBlocks(ctx, f.trainer, f.programID, f.weekID, f.dayID, []uuid.UUID{a.ID, b.ID})
		mergeErr <- err
	}()
	waitForProgramLockWaiter(t, f.pool, holder)

	if _, err := holder.Exec(ctx, `DELETE FROM mentorix.program_week_day_block_exercises WHERE program_week_day_block_id = $1`, b.ID); err != nil {
		t.Fatalf("delete exercises: %v", err)
	}
	if _, err := holder.Exec(ctx,
		`UPDATE mentorix.program_week_day_blocks SET block_type = 'note', instruction = 'text' WHERE id = $1`, b.ID); err != nil {
		t.Fatalf("change type: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err := <-mergeErr; !errors.Is(err, program.ErrValidation) {
		t.Fatalf("MergeDayBlocks err = %v, want ErrValidation", err)
	}
	day, _ := findDay(f.detail(t).Weeks[0], f.dayID)
	if len(day.Blocks) != 2 {
		t.Fatalf("blocks = %d, want both kept", len(day.Blocks))
	}
}

func TestNote_copyMoveReorderDelete(t *testing.T) {
	f := newPublishedGroupFixture(t, "note-copy")
	ctx := context.Background()
	d, err := createNoteBlockStore(ctx, f.store, f.trainer, f.programID, f.weekID, f.dayID, "Warm up well", 0)
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	day := mustDay(t, d, f.dayID)
	note := day.Blocks[len(day.Blocks)-1]
	if _, err := f.store.SetBlockClients(ctx, f.trainer, f.programID, f.weekID, note.ID, []uuid.UUID{f.client}); err != nil {
		t.Fatalf("SetBlockClients on a note: %v", err)
	}
	week2 := f.addWeek(t)
	target := week2.Days[0]

	// Copy keeps the type, the text and the client rules, under a new id and key.
	d, err = f.store.CopyDayBlock(ctx, f.trainer, f.programID, f.weekID, note.ID, target.ID)
	if err != nil {
		t.Fatalf("CopyDayBlock: %v", err)
	}
	cp := mustDay(t, d, target.ID).Blocks[0]
	if cp.ID == note.ID || cp.BlockKey == note.BlockKey {
		t.Fatalf("copy reuses id or key: %+v", cp)
	}
	if cp.BlockType != program.BlockTypeNote || cp.Instruction != "Warm up well" || cp.Exercises == nil || len(cp.Exercises) != 0 {
		t.Fatalf("copy = %s %q %#v, want a note with the same text and no exercises", cp.BlockType, cp.Instruction, cp.Exercises)
	}
	requireClients(t, cp, f.client)

	// A move stays inside the week: to the second day, first position.
	otherDay := secondDayID(t, f.pool, f.weekID)
	d, err = f.store.MoveDayBlock(ctx, f.trainer, f.programID, f.weekID, note.ID, otherDay, 1)
	if err != nil {
		t.Fatalf("MoveDayBlock: %v", err)
	}
	moved := mustDay(t, d, otherDay)
	if len(moved.Blocks) != 1 || moved.Blocks[0].ID != note.ID {
		t.Fatalf("second day blocks = %+v, want only the moved note", moved.Blocks)
	}
	requireClients(t, moved.Blocks[0], f.client)
	requireBlockSortOrders(t, mustDay(t, d, f.dayID).Blocks)

	// Copy inside the week, reorder the two notes, delete one.
	d, err = f.store.CopyDayBlock(ctx, f.trainer, f.programID, f.weekID, note.ID, otherDay)
	if err != nil {
		t.Fatalf("CopyDayBlock in the week: %v", err)
	}
	second := mustDay(t, d, otherDay).Blocks[1]
	d, err = f.store.ReorderDayBlocks(ctx, f.trainer, f.programID, f.weekID, otherDay, []uuid.UUID{second.ID, note.ID})
	if err != nil {
		t.Fatalf("ReorderDayBlocks: %v", err)
	}
	if got := mustDay(t, d, otherDay).Blocks; got[0].ID != second.ID || got[1].ID != note.ID {
		t.Fatalf("order = %v %v, want the copy first", got[0].ID, got[1].ID)
	}
	d, err = f.store.DeleteDayBlock(ctx, f.trainer, f.programID, f.weekID, note.ID)
	if err != nil {
		t.Fatalf("DeleteDayBlock: %v", err)
	}
	left := mustDay(t, d, otherDay).Blocks
	if len(left) != 1 || left[0].ID != second.ID {
		t.Fatalf("second day blocks = %+v, want only the copy", left)
	}
	requireBlockSortOrders(t, left)
}

// fillMetadata sets what a publish requires besides the blocks.
func (f *settingsFixture) fillMetadata(t *testing.T) {
	t.Helper()
	name := "Note program"
	category := program.CategoryMuscleGain
	difficulty := exercise.DifficultyBeginner
	if _, err := f.store.Update(context.Background(), f.programID, f.trainer, program.UpdateInput{
		Name: &name, Category: &category, Difficulty: &difficulty,
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
}

func TestNote_survivesPublishAndDiscard(t *testing.T) {
	f := newSettingsFixture(t, "note-publish")
	ctx := context.Background()
	f.addSingle(t, "3", "10")
	note := f.addNote(t, "Drink water")
	// A second day holds only a note: it is no training day, the first day still is.
	restDay := f.detail(t).Weeks[0].Days[1]
	if _, err := createNoteBlockStore(ctx, f.store, f.trainer, f.programID, f.weekID, restDay.ID, "Rest day", 0); err != nil {
		t.Fatalf("note on the second day: %v", err)
	}

	f.fillMetadata(t)
	svc := program.NewService(f.pool, program.WithQuotaChecker(nil))
	if _, err := svc.Publish(ctx, f.trainer, f.programID); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	var versionID uuid.UUID
	if err := f.pool.QueryRow(ctx, `SELECT id FROM mentorix.program_versions WHERE program_id = $1`, f.programID).Scan(&versionID); err != nil {
		t.Fatalf("select version: %v", err)
	}
	var frozen int
	if err := f.pool.QueryRow(ctx, `
		SELECT count(*) FROM mentorix.program_version_week_day_blocks vb
		JOIN mentorix.program_version_week_days vd ON vd.id = vb.program_version_week_day_id
		JOIN mentorix.program_version_weeks vw ON vw.id = vd.program_version_week_id
		WHERE vw.program_version_id = $1 AND vb.block_type = 'note'`, versionID).Scan(&frozen); err != nil {
		t.Fatalf("count frozen notes: %v", err)
	}
	if frozen != 2 {
		t.Fatalf("frozen notes = %d, want 2", frozen)
	}

	// The client loader serializes a note with exercises [] and null settings.
	forClient, err := f.store.GetVersionDetailForClient(ctx, versionID, uuid.New())
	if err != nil {
		t.Fatalf("GetVersionDetailForClient: %v", err)
	}
	raw, err := json.Marshal(forClient.Weeks[0].Days[0].Blocks)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"block_type":"note"`) || strings.Contains(string(raw), `"exercises":null`) ||
		!strings.Contains(string(raw), `"exercises":[]`) || !strings.Contains(string(raw), `"rounds":null`) {
		t.Fatalf("client blocks JSON = %s, want a note with exercises [] and null settings", raw)
	}

	// Edit the working copy, then discard: the published text comes back.
	changed := "Changed"
	if _, err := f.patch(note.ID, program.BlockPatchInput{Instruction: &changed}); err != nil {
		t.Fatalf("patch note: %v", err)
	}
	restored, err := f.store.RestoreWorkingTreeFromLatestVersion(ctx, f.programID, f.trainer)
	if err != nil {
		t.Fatalf("RestoreWorkingTreeFromLatestVersion: %v", err)
	}
	var texts []string
	for _, day := range restored.Weeks[0].Days {
		for _, b := range day.Blocks {
			if b.BlockType == program.BlockTypeNote {
				texts = append(texts, b.Instruction)
				if b.Exercises == nil || len(b.Exercises) != 0 {
					t.Fatalf("restored note exercises = %#v, want an empty slice", b.Exercises)
				}
			}
		}
	}
	if len(texts) != 2 || texts[0] != "Drink water" || texts[1] != "Rest day" {
		t.Fatalf("restored note texts = %v, want [Drink water, Rest day]", texts)
	}
}

func TestPublish_weekWithOnlyNotesIsRefused(t *testing.T) {
	f := newSettingsFixture(t, "note-publish-only")
	ctx := context.Background()
	f.addNote(t, "Rest all week")
	f.fillMetadata(t)
	svc := program.NewService(f.pool, program.WithQuotaChecker(nil))
	if _, err := svc.Publish(ctx, f.trainer, f.programID); !errors.Is(err, program.ErrValidation) {
		t.Fatalf("Publish() error = %v, want ErrValidation: a note does not make a training day", err)
	}
}

func TestNoteCheck_refusesBadTextInBothTrees(t *testing.T) {
	f := newSettingsFixture(t, "note-check")
	ctx := context.Background()
	f.addSingle(t, "3", "10")
	if _, err := f.store.PublishFromDraft(ctx, f.programID, f.trainer, f.detail(t)); err != nil {
		t.Fatalf("PublishFromDraft: %v", err)
	}
	for _, table := range []struct{ name, dayFK, dayTable string }{
		{"program_week_day_blocks", "program_week_day_id", "program_week_days"},
		{"program_version_week_day_blocks", "program_version_week_day_id", "program_version_week_days"},
	} {
		for label, text := range map[string]string{"empty": "", "blank": "   ", "newline and tab only": "\n\t \r\n", "long": strings.Repeat("a", 1001)} {
			t.Run(table.name+"/"+label, func(t *testing.T) {
				_, err := f.pool.Exec(ctx, `
					INSERT INTO mentorix.`+table.name+` (`+table.dayFK+`, block_type, instruction, sort_order)
					SELECT id, 'note', $1, 99 FROM mentorix.`+table.dayTable+` LIMIT 1`, text)
				if err == nil {
					t.Fatal("insert accepted a note with bad text")
				}
			})
		}
	}
}
