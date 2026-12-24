package telegrambot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"

	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/workoutcompletion"
)

const (
	testAppBase  = "https://app.example.com"
	arenaLabel   = "Открыть Арену в приложении"
	arenaTrophy  = "🏆 "
	testTelegram = 42
)

type fakeBoards struct {
	blocks map[uuid.UUID]leaderboard.BlockRef
	err    error
	calls  int
}

func (f *fakeBoards) ClientBlocks(context.Context, uuid.UUID, uuid.UUID) (map[uuid.UUID]leaderboard.BlockRef, error) {
	f.calls++
	return f.blocks, f.err
}

type arenaBot struct {
	bot    *Bot
	api    *fakeTelegramAPI
	boards *fakeBoards
	store  *fakeWorkoutStore
	day    []program.DayBlock
}

// newArenaBot has a day with one block per title; an empty title is a block without a
// leaderboard the client takes part in.
func newArenaBot(t *testing.T, titles []string, opts ...BotOption) arenaBot {
	t.Helper()
	clients := &fakeTrainerClient{program: programWithAssignment(uuid.New())}
	day := &clients.program.Program.Weeks[0].Days[0]
	exercises := day.Blocks[0].Exercises
	day.Blocks = nil
	boards := &fakeBoards{blocks: map[uuid.UUID]leaderboard.BlockRef{}}
	for _, title := range titles {
		block := program.DayBlock{BlockKey: uuid.New(), Exercises: exercises}
		day.Blocks = append(day.Blocks, block)
		if title != "" {
			boards.blocks[block.BlockKey] = leaderboard.BlockRef{LeaderboardID: uuid.New(), Title: title}
		}
	}
	a := arenaBot{api: &fakeTelegramAPI{}, boards: boards, store: &fakeWorkoutStore{}, day: day.Blocks}
	opts = append([]BotOption{
		WithWorkoutCompletions(workoutcompletion.New(a.store), workoutcompletion.NewMemoryPendingStore()),
		WithLeaderboards(boards),
	}, opts...)
	a.bot = New(a.api, clients, opts...)
	return a
}

func (a arenaBot) press(data string) {
	a.bot.handleCallbackQuery(context.Background(), &tgbotapi.CallbackQuery{
		ID: "cb", Data: data, From: &tgbotapi.User{ID: testTelegram},
		Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 7}},
	})
}

func (a arenaBot) showDay(t *testing.T) tgbotapi.MessageConfig {
	t.Helper()
	a.press(programDayCallbackData(1, 1))
	if len(a.api.sent) == 0 {
		t.Fatal("no day message")
	}
	return a.api.sent[len(a.api.sent)-1]
}

func keyboardRows(t *testing.T, msg tgbotapi.MessageConfig) [][]tgbotapi.InlineKeyboardButton {
	t.Helper()
	markup, ok := msg.ReplyMarkup.(tgbotapi.InlineKeyboardMarkup)
	if !ok {
		t.Fatalf("keyboard = %#v", msg.ReplyMarkup)
	}
	return markup.InlineKeyboard
}

func (a arenaBot) url(block int) string {
	return testAppBase + "/open/arena/" + a.boards.blocks[a.day[block].BlockKey].LeaderboardID.String()
}

func TestBot_dayMessageNamesTheLeaderboard(t *testing.T) {
	a := newArenaBot(t, []string{"Fran", ""})
	msg := a.showDay(t)
	if strings.Count(msg.Text, arenaTrophy) != 1 || !strings.Contains(msg.Text, "\n\n🏆 Fran\n🏋 Присед") {
		t.Errorf("text = %q", msg.Text)
	}
	if rows := keyboardRows(t, msg); rows[0][0].Text != btnCompleteWorkout {
		t.Errorf("a button without the setting: %+v", rows)
	}
}

func TestBot_dayMessageLinksTheArenaAboveTheOtherButtons(t *testing.T) {
	a := newArenaBot(t, []string{"Fran"}, WithAppLinkBase(testAppBase))
	rows := keyboardRows(t, a.showDay(t))
	if len(rows) != 3 || rows[0][0].Text != arenaLabel || rows[0][0].URL == nil || *rows[0][0].URL != a.url(0) ||
		rows[1][0].Text != btnCompleteWorkout {
		t.Errorf("rows = %+v", rows)
	}
}

func TestBot_dayMessageTellsSeveralLeaderboardsApart(t *testing.T) {
	long := strings.Repeat("я", 90)
	a := newArenaBot(t, []string{"Fran", "Fran", long}, WithAppLinkBase(testAppBase))
	rows := keyboardRows(t, a.showDay(t))
	want := []string{
		"🏆 Fran · " + arenaLabel,
		"🏆 Fran (2) · " + arenaLabel,
		"🏆 " + string([]rune(long)[:60]) + "… · " + arenaLabel,
	}
	for i, label := range want {
		if rows[i][0].Text != label || *rows[i][0].URL != a.url(i) {
			t.Errorf("row %d = %q", i, rows[i][0].Text)
		}
	}
	if rows[len(want)][0].Text != btnCompleteWorkout {
		t.Errorf("rows = %+v", rows)
	}
}

func TestBot_dayMessageEscapesTheTitle(t *testing.T) {
	a := newArenaBot(t, []string{"a_b *c* [d] `e`\nf"})
	if text := a.showDay(t).Text; !strings.Contains(text, "🏆 a\\_b \\*c\\* \\[d] \\`e\\` f\n") {
		t.Errorf("text = %q", text)
	}
}

func TestBot_aBlockWithNothingElseStillShowsItsLeaderboard(t *testing.T) {
	a := newArenaBot(t, []string{"", "Fran"}, WithAppLinkBase(testAppBase))
	a.day[1].Exercises = nil
	msg := a.showDay(t)
	if !strings.HasSuffix(msg.Text, "\n\n🏆 Fran") || keyboardRows(t, msg)[0][0].Text != arenaLabel {
		t.Errorf("message = %q %+v", msg.Text, msg.ReplyMarkup)
	}
}

func TestBot_dayMessageWithTrophiesKeepsTheLimit(t *testing.T) {
	a := newArenaBot(t, []string{"Fran", "Grace"}, WithAppLinkBase(testAppBase))
	a.day[0].Instruction = strings.Repeat("a", 1500)
	a.day[1].Instruction = strings.Repeat("b", 1500)
	a.day[0].BlockType, a.day[1].BlockType = program.BlockTypeAMRAP, program.BlockTypeAMRAP
	a.day[0].Exercises[0].Instruction = strings.Repeat("c", 1500)
	a.showDay(t)
	if len(a.api.sent) < 2 {
		t.Fatalf("messages = %d", len(a.api.sent))
	}
	for i, msg := range a.api.sent {
		if utf16Units(msg.Text) > messageLimit {
			t.Errorf("message %d is %d units", i, utf16Units(msg.Text))
		}
		_, inline := msg.ReplyMarkup.(tgbotapi.InlineKeyboardMarkup)
		if inline != (i == len(a.api.sent)-1) {
			t.Errorf("message %d keyboard = %#v", i, msg.ReplyMarkup)
		}
	}
}

func TestBot_aFailedLeaderboardReadCostsOnlyTheTrophy(t *testing.T) {
	a := newArenaBot(t, []string{"Fran"}, WithAppLinkBase(testAppBase))
	a.boards.err = errors.New("database down")
	msg := a.showDay(t)
	if strings.Contains(msg.Text, arenaTrophy) || !strings.Contains(msg.Text, "Присед") {
		t.Errorf("text = %q", msg.Text)
	}
	if rows := keyboardRows(t, msg); rows[0][0].Text != btnCompleteWorkout {
		t.Errorf("rows = %+v", rows)
	}
}

func TestBot_leaderboardsAreReadForTheDayMessageOnly(t *testing.T) {
	a := newArenaBot(t, []string{"Fran"}, WithAppLinkBase(testAppBase))
	a.press(programWeekCallbackData(1))
	a.press(programDayDoneCallbackData(1, 1))
	a.bot.handleProgram(context.Background(), 7, "42")
	if a.boards.calls != 0 {
		t.Errorf("reads = %d", a.boards.calls)
	}
}

func TestBot_theLeaderboardStaysOutOfTheSnapshot(t *testing.T) {
	a := newArenaBot(t, []string{"Fran"}, WithAppLinkBase(testAppBase))
	a.showDay(t)
	a.press(programDayDoneCallbackData(1, 1))
	a.bot.handleMessage(context.Background(), &tgbotapi.Message{
		Chat: &tgbotapi.Chat{ID: 7}, From: &tgbotapi.User{ID: testTelegram}, Text: "done",
	})
	if a.store.insertions != 1 {
		t.Fatalf("insertions = %d", a.store.insertions)
	}
	snapshot := string(a.store.snapshot)
	if !json.Valid(a.store.snapshot) || strings.Contains(snapshot, "Fran") || strings.Contains(snapshot, "leaderboard") {
		t.Errorf("snapshot = %s", snapshot)
	}
}
