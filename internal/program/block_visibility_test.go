package program

import (
	"testing"

	"github.com/google/uuid"
)

func TestBlockVisibleToClient(t *testing.T) {
	petya := uuid.New()
	masha := uuid.New()
	vasya := uuid.New()

	tests := []struct {
		name   string
		block  DayBlock
		client uuid.UUID
		want   bool
	}{
		{
			name:   "shared block is visible to anyone",
			block:  DayBlock{ClientUserIDs: nil},
			client: vasya,
			want:   true,
		},
		{
			name:   "restricted block is visible to a listed client",
			block:  DayBlock{ClientUserIDs: []uuid.UUID{petya, masha}},
			client: petya,
			want:   true,
		},
		{
			name:   "restricted block is hidden from an unlisted client",
			block:  DayBlock{ClientUserIDs: []uuid.UUID{petya, masha}},
			client: vasya,
			want:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := BlockVisibleToClient(tc.block, tc.client); got != tc.want {
				t.Fatalf("BlockVisibleToClient() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFilterDetailForClient_dropsHiddenBlocks(t *testing.T) {
	petya := uuid.New()
	vasya := uuid.New()
	shared := DayBlock{ID: uuid.New(), BlockKey: uuid.New()}
	personal := DayBlock{ID: uuid.New(), BlockKey: uuid.New(), ClientUserIDs: []uuid.UUID{petya}}

	d := Detail{Weeks: []Week{{
		WeekNumber: 1,
		Days:       []Day{{DayNumber: 1, Blocks: []DayBlock{shared, personal}}},
	}}}

	forPetya := FilterDetailForClient(d, petya)
	if got := len(forPetya.Weeks[0].Days[0].Blocks); got != 2 {
		t.Fatalf("blocks for listed client = %d, want 2", got)
	}

	forVasya := FilterDetailForClient(d, vasya)
	if got := len(forVasya.Weeks[0].Days[0].Blocks); got != 1 {
		t.Fatalf("blocks for unlisted client = %d, want 1", got)
	}
	if forVasya.Weeks[0].Days[0].Blocks[0].ID != shared.ID {
		t.Fatal("unlisted client kept the wrong block")
	}

	// The source detail must not be mutated.
	if got := len(d.Weeks[0].Days[0].Blocks); got != 2 {
		t.Fatalf("source detail mutated: blocks = %d, want 2", got)
	}
}

func TestDaySharedAfterRestrict(t *testing.T) {
	petya := uuid.New()
	keyA := uuid.New()
	keyB := uuid.New()
	keyC := uuid.New()
	ex := []DayExercise{{}}
	note := func(key uuid.UUID, clients ...uuid.UUID) DayBlock {
		return DayBlock{BlockKey: key, BlockType: BlockTypeNote, ClientUserIDs: clients}
	}
	work := func(key uuid.UUID, clients ...uuid.UUID) DayBlock {
		return DayBlock{BlockKey: key, Exercises: ex, ClientUserIDs: clients}
	}

	tests := []struct {
		name     string
		day      Day
		restrict uuid.UUID
		want     bool
	}{
		{
			name:     "another shared exercise block remains",
			day:      Day{Blocks: []DayBlock{work(keyA), work(keyB, petya), work(keyC)}},
			restrict: keyA,
			want:     true,
		},
		{
			name:     "restricting the last shared exercise block leaves none",
			day:      Day{Blocks: []DayBlock{work(keyA), work(keyB, petya)}},
			restrict: keyA,
			want:     false,
		},
		{
			name:     "a shared note does not count as the shared block",
			day:      Day{Blocks: []DayBlock{note(keyA), work(keyB)}},
			restrict: keyB,
			want:     false,
		},
		{
			name:     "a shared note next to a restricted exercise block does not count",
			day:      Day{Blocks: []DayBlock{note(keyA), work(keyB, petya), work(keyC)}},
			restrict: keyC,
			want:     false,
		},
		{
			name:     "restricting a note in a mixed day is allowed",
			day:      Day{Blocks: []DayBlock{note(keyA), work(keyB)}},
			restrict: keyA,
			want:     true,
		},
		{
			name:     "restricting a note in a notes-only day is allowed",
			day:      Day{Blocks: []DayBlock{note(keyA), note(keyB)}},
			restrict: keyA,
			want:     true,
		},
		{
			name:     "a day without exercises is unaffected",
			day:      Day{Blocks: []DayBlock{{BlockKey: keyA}, {BlockKey: keyB, ClientUserIDs: []uuid.UUID{petya}}}},
			restrict: keyA,
			want:     true,
		},
		{
			name:     "day without the key is unaffected",
			day:      Day{Blocks: []DayBlock{work(keyA)}},
			restrict: keyC,
			want:     true,
		},
		{
			name:     "day of only restricted blocks is unaffected by a key it does not hold",
			day:      Day{Blocks: []DayBlock{work(keyA, petya)}},
			restrict: keyC,
			want:     true,
		},
		{
			name:     "empty day is unaffected",
			day:      Day{},
			restrict: keyA,
			want:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := daySharedAfterRestrict(tc.day, tc.restrict); got != tc.want {
				t.Fatalf("daySharedAfterRestrict() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDayHasSharedBlock(t *testing.T) {
	petya := uuid.New()
	ex := []DayExercise{{}}

	tests := []struct {
		name string
		day  Day
		want bool
	}{
		{
			name: "day keeps one shared exercise block",
			day:  Day{Blocks: []DayBlock{{Exercises: ex, ClientUserIDs: []uuid.UUID{petya}}, {Exercises: ex}}},
			want: true,
		},
		{
			name: "every exercise block in the day is restricted",
			day:  Day{Blocks: []DayBlock{{Exercises: ex, ClientUserIDs: []uuid.UUID{petya}}}},
			want: false,
		},
		{
			name: "only a shared note sits next to a restricted exercise block",
			day: Day{Blocks: []DayBlock{
				{BlockType: BlockTypeNote},
				{Exercises: ex, ClientUserIDs: []uuid.UUID{petya}},
			}},
			want: false,
		},
		{
			name: "notes-only day needs no shared block",
			day:  Day{Blocks: []DayBlock{{BlockType: BlockTypeNote, ClientUserIDs: []uuid.UUID{petya}}}},
			want: true,
		},
		{
			name: "day with no blocks at all is a rest day",
			day:  Day{},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := dayHasSharedBlock(tc.day); got != tc.want {
				t.Fatalf("dayHasSharedBlock() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFilterDetailForClient_notes(t *testing.T) {
	petya := uuid.New()
	vasya := uuid.New()
	shared := DayBlock{ID: uuid.New(), BlockKey: uuid.New(), BlockType: BlockTypeNote, Instruction: "all"}
	personal := DayBlock{ID: uuid.New(), BlockKey: uuid.New(), BlockType: BlockTypeNote, Instruction: "petya", ClientUserIDs: []uuid.UUID{petya}}
	d := Detail{Weeks: []Week{{Days: []Day{{Blocks: []DayBlock{shared, personal}}}}}}

	got := FilterDetailForClient(d, vasya).Weeks[0].Days[0].Blocks
	if len(got) != 1 || got[0].ID != shared.ID {
		t.Fatalf("other client sees %d blocks, want only the shared note", len(got))
	}
	if got := FilterDetailForClient(d, petya).Weeks[0].Days[0].Blocks; len(got) != 2 {
		t.Fatalf("listed client sees %d blocks, want 2", len(got))
	}
}
