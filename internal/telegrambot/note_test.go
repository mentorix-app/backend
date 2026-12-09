package telegrambot

import (
	"context"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"

	"mentorix-backend/internal/program"
	"mentorix-backend/internal/trainerclient"
	"mentorix-backend/internal/workoutcompletion"
)

func noteBlock(text string) program.DayBlock {
	return program.DayBlock{BlockType: program.BlockTypeNote, Instruction: text, Exercises: []program.DayExercise{}}
}

func trainingBlock() program.DayBlock {
	sets, reps := "3", "10"
	return program.DayBlock{
		BlockType: program.BlockTypeSingle,
		Exercises: []program.DayExercise{{ExerciseNameRu: "Присед", Sets: &sets, Reps: &reps}},
	}
}

func TestFormatBlocks_noteRendering(t *testing.T) {
	tests := []struct {
		name string
		in   program.DayBlock
		want string
	}{
		{"plain", noteBlock("Пейте воду"), "📝 Пейте воду"},
		{"trimmed", noteBlock("  \n Пейте воду \n "), "📝 Пейте воду"},
		{"line breaks kept", noteBlock("Первая строка\nВторая строка"), "📝 Первая строка\nВторая строка"},
		{
			"markdown specials escaped on every line",
			noteBlock("a_b *c\n`d` [e] f\\g"),
			"📝 a\\_b \\*c\n\\`d\\` \\[e] f\\\\g",
		},
		{"empty", noteBlock(" \n "), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatBlock(tt.in); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatBlock_noteIsNeverGroup(t *testing.T) {
	if blockIsGroup(program.BlockTypeNote) {
		t.Fatal("note must not use the group layout")
	}
	got := formatBlock(noteBlock("Заметка"))
	if strings.Contains(got, "Блок") || strings.Contains(got, "_") {
		t.Fatalf("note rendered with group layout or italics: %q", got)
	}
}

func TestFormatProgramDay_mixedDayKeepsOrder(t *testing.T) {
	day := program.Day{Blocks: []program.DayBlock{
		noteBlock("Разминка 10 минут"),
		trainingBlock(),
		noteBlock("После — растяжка\nи вода"),
	}}
	want := "📆 Неделя 1 / День 2\n\n" +
		"📝 Разминка 10 минут\n\n" +
		"🏋 Присед - 3х10\n\n" +
		"📝 После — растяжка\nи вода"
	if got := formatProgramDay(1, 2, day); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFormatProgramDay_restDay(t *testing.T) {
	day := program.Day{Blocks: []program.DayBlock{noteBlock("Прогулка 30 минут"), noteBlock("Сон 8 часов")}}
	want := "📆 Неделя 1 / День 2\n\nОтдых\n\n📝 Прогулка 30 минут\n\n📝 Сон 8 часов"
	if got := formatProgramDay(1, 2, day); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDayVisibleAndTraining(t *testing.T) {
	tests := []struct {
		name         string
		day          program.Day
		wantVisible  bool
		wantTraining bool
	}{
		{"no blocks", program.Day{}, false, false},
		{"empty block", program.Day{Blocks: []program.DayBlock{{}}}, false, false},
		{"blank note", program.Day{Blocks: []program.DayBlock{noteBlock("  ")}}, false, false},
		{"note only", program.Day{Blocks: []program.DayBlock{noteBlock("x")}}, true, false},
		{"exercise only", program.Day{Blocks: []program.DayBlock{trainingBlock()}}, true, true},
		{"mixed", program.Day{Blocks: []program.DayBlock{noteBlock("x"), trainingBlock()}}, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dayIsVisible(tt.day); got != tt.wantVisible {
				t.Fatalf("dayIsVisible = %v, want %v", got, tt.wantVisible)
			}
			if got := dayHasExercises(tt.day); got != tt.wantTraining {
				t.Fatalf("dayHasExercises = %v, want %v", got, tt.wantTraining)
			}
		})
	}
}

func TestCountersCountTrainingDaysOnly(t *testing.T) {
	d1, d3 := uuid.New(), uuid.New()
	weeks := []program.Week{
		{WeekNumber: 1, Days: []program.Day{
			{DayNumber: 1, DayKey: d1, Blocks: []program.DayBlock{trainingBlock()}},
			{DayNumber: 2, DayKey: uuid.New(), Blocks: []program.DayBlock{noteBlock("Отдых дома")}},
			{DayNumber: 3, DayKey: d3, Blocks: []program.DayBlock{noteBlock("x"), trainingBlock()}},
		}},
		{WeekNumber: 2, Days: []program.Day{
			{DayNumber: 1, Blocks: []program.DayBlock{noteBlock("only rest")}},
		}},
	}
	if got := countSelectableDays(weeks); got != 2 {
		t.Fatalf("countSelectableDays = %d, want 2", got)
	}
	if got := countSelectableWeeks(weeks); got != 1 {
		t.Fatalf("countSelectableWeeks = %d, want 1", got)
	}
	if weekHasSelectableDays(weeks[1]) {
		t.Fatal("rest-only week is not selectable")
	}
	if !weekFullyCompleted(weeks[0], map[uuid.UUID]struct{}{d1: {}, d3: {}}) {
		t.Fatal("rest day must not block a fully completed week")
	}
	if weekFullyCompleted(weeks[1], map[uuid.UUID]struct{}{d1: {}}) {
		t.Fatal("rest-only week is never completed")
	}
}

func TestFormatProgramSummary_countsTrainingDaysOnly(t *testing.T) {
	resp := trainerclient.TelegramProgramResponse{
		TrainerDisplayName: "Anna",
		HasProgram:         true,
		Program: &program.Detail{
			Program: program.Program{NameRu: "Сила"},
			Weeks: []program.Week{{WeekNumber: 1, Days: []program.Day{
				{DayNumber: 1, Blocks: []program.DayBlock{trainingBlock()}},
				{DayNumber: 2, Blocks: []program.DayBlock{noteBlock("Отдых")}},
			}}},
		},
	}
	got := formatProgramSummary(resp)
	if !strings.Contains(got, "Тренировочных дней: 1") || !strings.Contains(got, "Недель: 1") {
		t.Fatalf("summary = %q", got)
	}
}

func TestProgramDaysKeyboard_restDayButton(t *testing.T) {
	kb := programDaysKeyboard(1, []program.Day{
		{DayNumber: 1, Blocks: []program.DayBlock{trainingBlock()}},
		{DayNumber: 2, Blocks: []program.DayBlock{noteBlock("Отдых")}},
		{DayNumber: 3},
		{DayNumber: 4, Blocks: []program.DayBlock{noteBlock("  ")}},
	}, nil)
	if len(kb.InlineKeyboard) != 2 {
		t.Fatalf("rows = %d, want 2 (training + rest, empty hidden)", len(kb.InlineKeyboard))
	}
	if got := kb.InlineKeyboard[1][0].Text; got != "День 2 · отдых" {
		t.Fatalf("rest button = %q", got)
	}
	if got := *kb.InlineKeyboard[1][0].CallbackData; got != programDayCallbackData(1, 2) {
		t.Fatalf("rest callback = %q", got)
	}
}

func TestProgramDayNavKeyboard_acrossRestDay(t *testing.T) {
	weeks := []program.Week{
		{WeekNumber: 1, Days: []program.Day{
			{DayNumber: 1, Blocks: []program.DayBlock{trainingBlock()}},
			{DayNumber: 2, Blocks: []program.DayBlock{noteBlock("Отдых")}},
			{DayNumber: 3},
			{DayNumber: 4, Blocks: []program.DayBlock{trainingBlock()}},
		}},
		{WeekNumber: 2, Days: []program.Day{
			{DayNumber: 1, Blocks: []program.DayBlock{noteBlock("rest only")}},
		}},
		{WeekNumber: 3, Days: []program.Day{{DayNumber: 1, Blocks: []program.DayBlock{trainingBlock()}}}},
	}
	cb := func(kb tgbotapi.InlineKeyboardMarkup) string {
		if len(kb.InlineKeyboard) != 1 {
			t.Fatalf("nav rows = %+v", kb.InlineKeyboard)
		}
		return *kb.InlineKeyboard[0][0].CallbackData
	}
	if got := cb(programDayNavKeyboard(weeks, 1, 1)); got != programDayCallbackData(1, 2) {
		t.Fatalf("day 1 next = %q, want the rest day", got)
	}
	if got := cb(programDayNavKeyboard(weeks, 1, 2)); got != programDayCallbackData(1, 4) {
		t.Fatalf("rest day next = %q, want day 4 (empty day skipped)", got)
	}
	if got := cb(programDayNavKeyboard(weeks, 1, 4)); got != programWeekCallbackData(3) {
		t.Fatalf("last day next = %q, want week 3 (rest-only week skipped)", got)
	}
}

func TestProgramDayKeyboard_restDayHasNoCompletionButton(t *testing.T) {
	weeks := []program.Week{{WeekNumber: 1, Days: []program.Day{
		{DayNumber: 1, Blocks: []program.DayBlock{noteBlock("Отдых")}},
		{DayNumber: 2, Blocks: []program.DayBlock{trainingBlock()}},
	}}}
	kb := programDayKeyboard(weeks, 1, 1, weeks[0].Days[0], false)
	if len(kb.InlineKeyboard) != 1 || kb.InlineKeyboard[0][0].Text != "Следующий день" {
		t.Fatalf("rest day keyboard = %+v", kb.InlineKeyboard)
	}
	for _, row := range kb.InlineKeyboard {
		for _, btn := range row {
			if btn.Text == btnCompleteWorkout || btn.Text == btnCompleteWorkoutDone {
				t.Fatalf("rest day has completion button: %+v", btn)
			}
		}
	}
	kb = programDayKeyboard(weeks, 1, 2, weeks[0].Days[1], false)
	if len(kb.InlineKeyboard) != 1 || kb.InlineKeyboard[0][0].Text != btnCompleteWorkout {
		t.Fatalf("mixed training day keyboard = %+v", kb.InlineKeyboard)
	}
}

func programWithRestDay() trainerclient.TelegramProgramResponse {
	resp := programWithAssignment(uuid.New())
	resp.Program.Weeks = []program.Week{{WeekNumber: 1, Days: []program.Day{
		{DayNumber: 1, DayKey: uuid.New(), Blocks: []program.DayBlock{trainingBlock()}},
		{DayNumber: 2, DayKey: uuid.New(), Blocks: []program.DayBlock{noteBlock("Прогулка 30 минут")}},
		{DayNumber: 3, DayKey: uuid.New(), Blocks: []program.DayBlock{trainingBlock(), noteBlock("Вода")}},
		{DayNumber: 4, DayKey: uuid.New()},
	}}}
	return resp
}

func TestBot_restDayOpensWithoutCompletionButton(t *testing.T) {
	api := &fakeTelegramAPI{}
	bot := New(api, &fakeTrainerClient{program: programWithRestDay()},
		WithWorkoutCompletions(workoutcompletion.New(&fakeWorkoutStore{}), workoutcompletion.NewMemoryPendingStore()))
	bot.handleCallbackQuery(context.Background(), &tgbotapi.CallbackQuery{
		ID: "rest", Data: programDayCallbackData(1, 2),
		From: &tgbotapi.User{ID: 42}, Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 1}},
	})
	if len(api.sent) != 1 {
		t.Fatalf("sent = %d", len(api.sent))
	}
	want := "📆 Неделя 1 / День 2\n\nОтдых\n\n📝 Прогулка 30 минут"
	if api.sent[0].Text != want || api.sent[0].ParseMode != tgbotapi.ModeMarkdown {
		t.Fatalf("sent %q (%s), want %q", api.sent[0].Text, api.sent[0].ParseMode, want)
	}
	kb, ok := api.sent[0].ReplyMarkup.(tgbotapi.InlineKeyboardMarkup)
	if !ok || len(kb.InlineKeyboard) != 1 || kb.InlineKeyboard[0][0].Text != "Следующий день" {
		t.Fatalf("markup = %+v", api.sent[0].ReplyMarkup)
	}
}

func TestBot_weekPickerShowsRestDayButNotEmptyDay(t *testing.T) {
	api := &fakeTelegramAPI{}
	bot := New(api, &fakeTrainerClient{program: programWithRestDay()})
	bot.handleCallbackQuery(context.Background(), &tgbotapi.CallbackQuery{
		ID: "week", Data: programWeekCallbackData(1),
		From: &tgbotapi.User{ID: 42}, Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 1}},
	})
	if len(api.sent) != 1 {
		t.Fatalf("sent = %d", len(api.sent))
	}
	kb, ok := api.sent[0].ReplyMarkup.(tgbotapi.InlineKeyboardMarkup)
	if !ok || len(kb.InlineKeyboard) != 3 {
		t.Fatalf("markup = %+v", api.sent[0].ReplyMarkup)
	}
	if kb.InlineKeyboard[1][0].Text != "День 2 · отдых" {
		t.Fatalf("rest button = %q", kb.InlineKeyboard[1][0].Text)
	}
}

func TestBot_emptyDayStaysHidden(t *testing.T) {
	api := &fakeTelegramAPI{}
	bot := New(api, &fakeTrainerClient{program: programWithRestDay()})
	bot.handleCallbackQuery(context.Background(), &tgbotapi.CallbackQuery{
		ID: "empty", Data: programDayCallbackData(1, 4),
		From: &tgbotapi.User{ID: 42}, Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 1}},
	})
	if len(api.sent) != 1 || api.sent[0].Text != formatProgramNotFoundMessage() {
		t.Fatalf("sent = %+v", api.sent)
	}
}

func TestBot_staleCompletionCallbackForRestDayRefused(t *testing.T) {
	api := &fakeTelegramAPI{}
	pending := workoutcompletion.NewMemoryPendingStore()
	store := &fakeWorkoutStore{}
	bot := New(api, &fakeTrainerClient{program: programWithRestDay()},
		WithWorkoutCompletions(workoutcompletion.New(store), pending))
	bot.handleCallbackQuery(context.Background(), &tgbotapi.CallbackQuery{
		ID: "stale", Data: programDayDoneCallbackData(1, 2),
		From: &tgbotapi.User{ID: 42}, Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 1}},
	})
	if len(api.sent) != 1 || api.sent[0].Text != formatProgramNotFoundMessage() {
		t.Fatalf("sent = %+v", api.sent)
	}
	if store.insertions != 0 {
		t.Fatalf("insertions = %d", store.insertions)
	}
}
