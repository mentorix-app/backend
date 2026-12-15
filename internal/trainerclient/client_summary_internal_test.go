package trainerclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"mentorix-backend/internal/program"
	"mentorix-backend/internal/workoutcompletion"
)

func trainingDay(key uuid.UUID, number int) program.Day {
	return dayWith(key, number, blockWithExercise())
}

func noteBlock() program.DayBlock {
	return program.DayBlock{BlockType: program.BlockTypeNote, Instruction: "stretch", Exercises: []program.DayExercise{}}
}

func emptyBlock() program.DayBlock {
	return program.DayBlock{BlockType: program.BlockTypeSkillWork, Exercises: []program.DayExercise{}}
}

func detailOf(weeks ...program.Week) program.Detail {
	return program.Detail{Program: program.Program{Name: "Strength", NameRu: "Сила"}, Weeks: weeks}
}

func weekOf(number int, days ...program.Day) program.Week {
	return program.Week{WeekNumber: number, Days: days}
}

func done(at time.Time, keys ...uuid.UUID) []workoutcompletion.CycleCompletion {
	out := make([]workoutcompletion.CycleCompletion, 0, len(keys))
	for i, k := range keys {
		out = append(out, workoutcompletion.CycleCompletion{DayKey: k, CompletedAt: at.Add(time.Duration(i) * time.Hour)})
	}
	return out
}

func TestClientTrainerProgramSummary_freshProgramPointsAtTheFirstTrainingDay(t *testing.T) {
	programID := uuid.New()
	k1, k2 := uuid.New(), uuid.New()
	d := detailOf(weekOf(1, trainingDay(k1, 1), trainingDay(k2, 2)))

	got := newClientTrainerProgramSummary(programID, d, nil)

	want := ClientTrainerProgramSummary{
		ProgramID: programID, Name: "Strength", NameRu: "Сила",
		TotalTrainingDays: 2, CompletedDays: 0,
		NextDay: &ClientTrainerNextDay{WeekNumber: 1, DayNumber: 1, DayKey: k1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
}

func TestClientTrainerProgramSummary_restDaysAreNeitherCountedNorNext(t *testing.T) {
	kEmpty, kNotes, kBlank, kTrain := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	d := detailOf(weekOf(1,
		dayWith(kEmpty, 1),
		dayWith(kNotes, 2, noteBlock()),
		dayWith(kBlank, 3, emptyBlock()),
		trainingDay(kTrain, 4),
	))

	got := newClientTrainerProgramSummary(uuid.New(), d, nil)

	if got.TotalTrainingDays != 1 {
		t.Fatalf("total_training_days = %d, want 1", got.TotalTrainingDays)
	}
	if got.NextDay == nil || got.NextDay.DayKey != kTrain || got.NextDay.DayNumber != 4 {
		t.Fatalf("next_day = %+v, want the only training day", got.NextDay)
	}
}

func TestClientTrainerProgramSummary_hiddenBlocksMakeARestDayForThisClient(t *testing.T) {
	me, other := uuid.New(), uuid.New()
	kHidden, kShared := uuid.New(), uuid.New()
	detail := detailOf(weekOf(1,
		dayWith(kHidden, 1, blockWithExercise(other)),
		trainingDay(kShared, 2),
	))

	// The same filter the program endpoint applies.
	got := newClientTrainerProgramSummary(uuid.New(), program.FilterDetailForClient(detail, me), nil)

	if got.TotalTrainingDays != 1 || got.NextDay == nil || got.NextDay.DayKey != kShared {
		t.Fatalf("summary = %+v, want one training day and the shared day next", got)
	}
	forOther := newClientTrainerProgramSummary(uuid.New(), program.FilterDetailForClient(detail, other), nil)
	if forOther.TotalTrainingDays != 2 || forOther.NextDay == nil || forOther.NextDay.DayKey != kHidden {
		t.Fatalf("summary for the client who sees the block = %+v, want two days, hidden-block day next", forOther)
	}
}

func TestClientTrainerProgramSummary_nextDayIsTheFirstNotCompletedInDisplayOrder(t *testing.T) {
	k11, k12, k21, k22 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	// Week 2 is displayed before week 1 and day 2 before day 1: the order is the slice's.
	d := detailOf(
		weekOf(2, trainingDay(k22, 2), trainingDay(k21, 1)),
		weekOf(1, trainingDay(k12, 2), trainingDay(k11, 1)),
	)

	got := newClientTrainerProgramSummary(uuid.New(), d, done(time.Now(), k22))

	if got.CompletedDays != 1 || got.TotalTrainingDays != 4 {
		t.Fatalf("completed/total = %d/%d, want 1/4", got.CompletedDays, got.TotalTrainingDays)
	}
	want := &ClientTrainerNextDay{WeekNumber: 2, DayNumber: 1, DayKey: k21}
	if !reflect.DeepEqual(got.NextDay, want) {
		t.Fatalf("next_day = %+v, want %+v", got.NextDay, want)
	}
}

func TestClientTrainerProgramSummary_allDoneHasNoNextDay(t *testing.T) {
	k1, k2 := uuid.New(), uuid.New()
	at := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	d := detailOf(weekOf(1, trainingDay(k1, 1), trainingDay(k2, 2)))

	got := newClientTrainerProgramSummary(uuid.New(), d, done(at, k1, k2))

	if got.CompletedDays != 2 || got.NextDay != nil {
		t.Fatalf("summary = %+v, want 2 completed and no next day", got)
	}
	wantLast := at.Add(time.Hour)
	if got.LastCompletedAt == nil || !got.LastCompletedAt.Equal(wantLast) {
		t.Fatalf("last_completed_at = %v, want %v", got.LastCompletedAt, wantLast)
	}
}

func TestClientTrainerProgramSummary_noTrainingDays(t *testing.T) {
	d := detailOf(weekOf(1, dayWith(uuid.New(), 1), dayWith(uuid.New(), 2, noteBlock())))

	got := newClientTrainerProgramSummary(uuid.New(), d, nil)

	if got.TotalTrainingDays != 0 || got.CompletedDays != 0 || got.NextDay != nil || got.LastCompletedAt != nil {
		t.Fatalf("summary = %+v, want zeroes and nulls", got)
	}
}

func TestClientTrainerProgramSummary_programWithoutWeeks(t *testing.T) {
	got := newClientTrainerProgramSummary(uuid.New(), program.Detail{}, nil)

	if got.TotalTrainingDays != 0 || got.NextDay != nil {
		t.Fatalf("summary = %+v, want nothing to do", got)
	}
}

// A mark of a day that is a rest day for this client does not count as a done day; the
// day keys of another cycle never reach the function (the store reads one cycle).
func TestClientTrainerProgramSummary_completionOfARestDayOrAnUnknownDayIsNotCounted(t *testing.T) {
	kTrain, kRest, kGone := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	d := detailOf(weekOf(1, trainingDay(kTrain, 1), dayWith(kRest, 2, noteBlock())))

	got := newClientTrainerProgramSummary(uuid.New(), d, done(at, kRest, kGone))

	if got.CompletedDays != 0 {
		t.Fatalf("completed_days = %d, want 0", got.CompletedDays)
	}
	if got.NextDay == nil || got.NextDay.DayKey != kTrain {
		t.Fatalf("next_day = %+v, want the training day", got.NextDay)
	}
	// last_completed_at is the latest completion of the cycle, whatever the day.
	wantLast := at.Add(time.Hour)
	if got.LastCompletedAt == nil || !got.LastCompletedAt.Equal(wantLast) {
		t.Fatalf("last_completed_at = %v, want %v", got.LastCompletedAt, wantLast)
	}
}

func TestClientTrainerProgramSummary_lastCompletedAtIsTheLatestNotTheLast(t *testing.T) {
	k1, k2 := uuid.New(), uuid.New()
	late := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	early := late.Add(-72 * time.Hour)
	d := detailOf(weekOf(1, trainingDay(k1, 1), trainingDay(k2, 2)))
	completions := []workoutcompletion.CycleCompletion{
		{DayKey: k1, CompletedAt: late},
		{DayKey: k2, CompletedAt: early},
	}

	got := newClientTrainerProgramSummary(uuid.New(), d, completions)

	if got.LastCompletedAt == nil || !got.LastCompletedAt.Equal(late) || got.LastCompletedAt.Location() != time.UTC {
		t.Fatalf("last_completed_at = %v, want %v in UTC", got.LastCompletedAt, late)
	}
}

func TestClientTrainerProgramSummary_jsonKeysAreAlwaysPresent(t *testing.T) {
	raw, err := json.Marshal(newClientTrainerProgramSummary(uuid.New(), program.Detail{}, nil))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"completed_days", "has_leaderboard_next", "last_completed_at", "name", "name_ru", "next_day", "program_id", "total_training_days"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	if string(got["next_day"]) != "null" || string(got["last_completed_at"]) != "null" || string(got["has_leaderboard_next"]) != "false" {
		t.Fatalf("next_day=%s last_completed_at=%s has_leaderboard_next=%s, want null null false",
			got["next_day"], got["last_completed_at"], got["has_leaderboard_next"])
	}
}

func TestNewClientProgram_exercisesCarryTheCatalogFields(t *testing.T) {
	me := uuid.New()
	block := program.DayBlock{
		BlockType: program.BlockTypeSingle,
		Exercises: []program.DayExercise{{
			ExerciseName: "Squat", VideoURL: "https://v", PreviewImageURL: "https://p",
			Description: "Bar on the back", DescriptionRu: "Штанга на спине",
		}, {ExerciseName: "Bare"}},
	}
	detail := detailOf(weekOf(1, dayWith(uuid.New(), 1, block)))

	got := newClientProgram(detail, me)

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var tree struct {
		Weeks []struct {
			Days []struct {
				Blocks []struct {
					Exercises []map[string]any `json:"exercises"`
				} `json:"blocks"`
			} `json:"days"`
		} `json:"weeks"`
	}
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	exercises := tree.Weeks[0].Days[0].Blocks[0].Exercises
	if len(exercises) != 2 {
		t.Fatalf("exercises = %d, want 2: %s", len(exercises), raw)
	}
	first := exercises[0]
	for key, want := range map[string]string{
		"video_url": "https://v", "preview_image_url": "https://p",
		"description": "Bar on the back", "description_ru": "Штанга на спине",
	} {
		if first[key] != want {
			t.Errorf("%s = %v, want %q", key, first[key], want)
		}
	}
	for _, key := range []string{"video_url", "preview_image_url", "description", "description_ru"} {
		if v, ok := exercises[1][key]; !ok || v != "" {
			t.Errorf("bare exercise %s = %v (present %v), want an empty string", key, v, ok)
		}
	}
	// What the app already read stays.
	for _, key := range []string{"id", "exercise_id", "exercise_name", "exercise_name_ru", "sort_order", "instruction", "created_at"} {
		if _, ok := first[key]; !ok {
			t.Errorf("exercise lost %q: %s", key, raw)
		}
	}
}

func TestEnrichClientTrainers_skipsALinkThatWentAwayMidRequest(t *testing.T) {
	for name, gone := range map[string]error{
		"not linked":         program.ErrClientNotLinked,
		"blocked":            program.ErrClientBlocked,
		"wrapped not linked": fmt.Errorf("view: %w", program.ErrClientNotLinked),
	} {
		t.Run(name, func(t *testing.T) {
			kept, dropped := uuid.New(), uuid.New()
			items := []ClientTrainer{{TrainerID: dropped}, {TrainerID: kept}}
			load := func(_ context.Context, _, trainerID uuid.UUID) (*ClientTrainerProgramSummary, error) {
				if trainerID == dropped {
					return nil, gone
				}
				return &ClientTrainerProgramSummary{Name: "P"}, nil
			}

			got, err := enrichClientTrainers(context.Background(), uuid.New(), items, "", load)

			if err != nil {
				t.Fatalf("err = %v, want the list without the gone trainer", err)
			}
			if len(got) != 1 || got[0].TrainerID != kept || got[0].ProgramSummary == nil || got[0].ProgramSummary.Name != "P" {
				t.Fatalf("items = %+v, want only the kept trainer with its summary", got)
			}
		})
	}
}

func TestEnrichClientTrainers_otherErrorsFailTheList(t *testing.T) {
	boom := errors.New("cycle completions: db down")
	load := func(context.Context, uuid.UUID, uuid.UUID) (*ClientTrainerProgramSummary, error) { return nil, boom }

	got, err := enrichClientTrainers(context.Background(), uuid.New(), []ClientTrainer{{TrainerID: uuid.New()}}, "", load)

	if !errors.Is(err, boom) || got != nil {
		t.Fatalf("got %+v, %v, want nil and the cause", got, err)
	}
}

func TestEnrichClientTrainers_emptyAndAllSkippedListsAreNotNil(t *testing.T) {
	load := func(context.Context, uuid.UUID, uuid.UUID) (*ClientTrainerProgramSummary, error) {
		return nil, program.ErrClientBlocked
	}
	for name, items := range map[string][]ClientTrainer{"empty": {}, "all skipped": {{TrainerID: uuid.New()}}} {
		got, err := enrichClientTrainers(context.Background(), uuid.New(), items, "", load)
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("%s: got %#v, %v, want a non-nil empty slice", name, got, err)
		}
	}
}

func TestEnrichClientTrainers_signsTheAvatarOfTheTrainersUser(t *testing.T) {
	userID := uuid.New()
	load := func(context.Context, uuid.UUID, uuid.UUID) (*ClientTrainerProgramSummary, error) { return nil, nil }
	items := []ClientTrainer{
		{TrainerID: uuid.New(), trainerUserID: userID, avatarFilePath: "p.jpg"},
		{TrainerID: uuid.New()},
		{TrainerID: uuid.New(), trainerUserID: userID, avatarEtag: "0123456789abcdef0123456789abcdef"},
	}

	got, err := enrichClientTrainers(context.Background(), uuid.New(), items, "secret", load)

	if err != nil || len(got) != 3 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if !strings.HasPrefix(got[0].AvatarURL, "/users/"+userID.String()+"/avatar?exp=") || strings.Contains(got[0].AvatarURL, "&v=") || got[1].AvatarURL != "" {
		t.Fatalf("avatar urls = %q / %q", got[0].AvatarURL, got[1].AvatarURL)
	}
	if !strings.HasSuffix(got[2].AvatarURL, "&v=0123456789abcdef") {
		t.Fatalf("a trainer with only an uploaded photo: avatar_url = %q, want a url with v", got[2].AvatarURL)
	}
}

func TestSafeMediaURL(t *testing.T) {
	long := "https://example.com/" + strings.Repeat("a", 2048)
	atLimit := "https://example.com/" + strings.Repeat("a", 2048-len("https://example.com/"))
	for _, tt := range []struct{ name, in, want string }{
		{"https", "https://cdn.example.com/a.mp4?x=1", "https://cdn.example.com/a.mp4?x=1"},
		{"http refused", "http://cdn.example.com/a.mp4", ""},
		{"javascript", "javascript:alert(1)", ""},
		{"data", "data:text/html;base64,AAAA", ""},
		{"file", "file:///etc/passwd", ""},
		{"missing host", "https:///a.mp4", ""},
		{"userinfo", "https://user:pw@example.com/a", ""},
		{"user only", "https://user@example.com/a", ""},
		{"over long", long, ""},
		{"exactly the limit", atLimit, atLimit},
		{"trimmed", "  https://example.com/a  ", "https://example.com/a"},
		{"empty", "", ""},
		{"blank", "   ", ""},
		{"unparsable", "https://exa mple.com/%zz", ""},
		{"upper-case scheme", "HTTPS://example.com/a", "HTTPS://example.com/a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := safeMediaURL(tt.in); got != tt.want {
				t.Fatalf("safeMediaURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestNewClientProgram_filtersUnsafeMediaURLs(t *testing.T) {
	block := program.DayBlock{BlockType: program.BlockTypeSingle, Exercises: []program.DayExercise{{
		VideoURL: "javascript:alert(1)", PreviewImageURL: " https://p.example/a.jpg ",
	}}}

	got := newClientProgram(detailOf(weekOf(1, dayWith(uuid.New(), 1, block))), uuid.New())

	ex := got.Weeks[0].Days[0].Blocks[0].Exercises[0]
	if ex.VideoURL != "" || ex.PreviewImageURL != "https://p.example/a.jpg" {
		t.Fatalf("media = %q / %q, want an empty video and the trimmed https picture", ex.VideoURL, ex.PreviewImageURL)
	}
}
