package program

import "testing"

func TestIsTrainingDay(t *testing.T) {
	if IsTrainingDay(Day{}) {
		t.Fatal("empty day should not count")
	}
	if !IsTrainingDay(Day{Blocks: []DayBlock{{Exercises: []DayExercise{{}}}}}) {
		t.Fatal("day with exercise should count")
	}
	if IsTrainingDay(Day{Blocks: []DayBlock{{BlockType: BlockTypeSkillWork}}}) {
		t.Fatal("day whose only block has no exercise is a rest day")
	}
	if IsTrainingDay(Day{Blocks: []DayBlock{{BlockType: BlockTypeNote, Instruction: "Rest and stretch"}}}) {
		t.Fatal("notes-only day is a rest day")
	}
	if !IsTrainingDay(Day{Blocks: []DayBlock{
		{BlockType: BlockTypeNote, Instruction: "Warm up first"},
		{Exercises: []DayExercise{{}}},
	}}) {
		t.Fatal("day with a note and an exercise block should count")
	}
}

func TestCountTrainingDays(t *testing.T) {
	weeks := []Week{{
		Days: []Day{
			{},
			{Blocks: []DayBlock{{Exercises: []DayExercise{{}}}}},
			{Blocks: []DayBlock{{}}},
			{Blocks: []DayBlock{{BlockType: BlockTypeNote, Instruction: "Rest"}}},
			{Blocks: []DayBlock{{BlockType: BlockTypeNote}, {Exercises: []DayExercise{{}}}}},
		},
	}}
	if got := CountTrainingDays(weeks); got != 2 {
		t.Fatalf("count = %d, want 2", got)
	}
}
