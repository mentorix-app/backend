package program

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	httpx "mentorix-backend/internal/http"
)

func TestBlockTypeNote_ruleAndGroup(t *testing.T) {
	r, ok := BlockTypeNote.rule()
	if !ok || r != (blockRule{noSets: true}) {
		t.Fatalf("rule = %+v, ok = %v, want noSets only", r, ok)
	}
	if !BlockTypeNote.valid() {
		t.Fatal("note should be a valid block type")
	}
	if BlockTypeNote.isGroup() {
		t.Fatal("note must not be a group")
	}
	if BlockTypeNote.allowsSets() {
		t.Fatal("note must not allow sets")
	}
}

func TestBlockPatchInput_Validate_note(t *testing.T) {
	note := BlockTypeNote
	err := BlockPatchInput{BlockType: &note}.Validate()
	if !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), "note") {
		t.Fatalf("Validate() error = %v, want a validation error that names note", err)
	}
}

func TestCreateDayBlockInput_ValidateDraft_note(t *testing.T) {
	ex := &DayExerciseInput{ExerciseID: uuid.New()}
	tests := []struct {
		name    string
		in      CreateDayBlockInput
		wantErr bool
	}{
		{"text", CreateDayBlockInput{BlockType: BlockTypeNote, Instruction: strPtr("Rest day, walk 30 minutes")}, false},
		{"text is trimmed before counting", CreateDayBlockInput{BlockType: BlockTypeNote, Instruction: strPtr("  x  ")}, false},
		{"1000 runes", CreateDayBlockInput{BlockType: BlockTypeNote, Instruction: strPtr(strings.Repeat("я", 1000))}, false},
		{"1001 runes", CreateDayBlockInput{BlockType: BlockTypeNote, Instruction: strPtr(strings.Repeat("я", 1001))}, true},
		{"1000 runes plus padding", CreateDayBlockInput{BlockType: BlockTypeNote, Instruction: strPtr("  " + strings.Repeat("я", 1000) + "\n")}, false},
		{"missing instruction", CreateDayBlockInput{BlockType: BlockTypeNote}, true},
		{"empty instruction", CreateDayBlockInput{BlockType: BlockTypeNote, Instruction: strPtr("")}, true},
		{"blank instruction", CreateDayBlockInput{BlockType: BlockTypeNote, Instruction: strPtr(" \n\t ")}, true},
		{"exercise forbidden", CreateDayBlockInput{BlockType: BlockTypeNote, Instruction: strPtr("text"), Exercise: ex}, true},
		{"single still needs an exercise", CreateDayBlockInput{BlockType: BlockTypeSingle}, true},
		{"single ignores instruction", CreateDayBlockInput{BlockType: BlockTypeSingle, Instruction: strPtr(""), Exercise: ex}, false},
		{"group still refused", CreateDayBlockInput{BlockType: BlockTypeEMOM, Instruction: strPtr("x")}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.in.ValidateDraft()
			if tt.wantErr && !errors.Is(err, ErrValidation) {
				t.Fatalf("ValidateDraft() error = %v, want ErrValidation", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("ValidateDraft() error = %v, want nil", err)
			}
		})
	}
}

func TestNoteInstruction(t *testing.T) {
	got, err := noteInstruction(strPtr("  Walk \n 30 min \n"))
	if err != nil || got != "Walk \n 30 min" {
		t.Fatalf("noteInstruction() = %q, %v, want trimmed text", got, err)
	}
	for _, bad := range []*string{nil, strPtr(""), strPtr("   "), strPtr(strings.Repeat("a", 1001))} {
		if _, err := noteInstruction(bad); !errors.Is(err, ErrValidation) {
			t.Fatalf("noteInstruction(%v) error = %v, want ErrValidation", bad, err)
		}
	}
}

func TestNoteInstruction_characters(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"NUL", "a\x00b", "", true},
		{"NUL only", "\x00", "", true},
		{"bell", "a\u0007b", "", true},
		{"DEL", "a\x7fb", "", true},
		{"next line C1", "a\u0085b", "", true},
		{"only zero-width spaces", "\u200b\u200b", "", true},
		{"zero-width space between spaces", " \u200b ", "", true},
		{"zero-width space around text", "\u200bWalk\u200b", "\u200bWalk\u200b", false},
		{"right-to-left override", "abc\u202edef", "", true},
		{"left-to-right isolate", "abc\u2066def", "", true},
		{"byte order mark inside text", "abc\ufeffdef", "", true},
		{"zero-width joiner in emoji sequence", "\U0001F468\u200d\U0001F469\u200d\U0001F467", "\U0001F468\u200d\U0001F469\u200d\U0001F467", false},
		{"zero-width non-joiner", "a\u200cb", "a\u200cb", false},
		{"variation selector", "\u2764\ufe0f", "\u2764\ufe0f", false},
		{"newline tab and CR inside text", "Walk\n\tthen\r\nstretch", "Walk\n\tthen\r\nstretch", false},
		{"emoji and cyrillic", "Отдых 🙂", "Отдых 🙂", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := noteInstruction(&tt.in)
			if tt.wantErr {
				if !errors.Is(err, ErrValidation) {
					t.Fatalf("noteInstruction(%q) error = %v, want ErrValidation", tt.in, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("noteInstruction(%q) = %q, %v, want %q", tt.in, got, err, tt.want)
			}
		})
	}
}

func TestValidatePublishDetail_noteBadCharacters(t *testing.T) {
	for name, text := range map[string]string{"NUL": "a\x00b", "zero-width only": "\u200b"} {
		t.Run(name, func(t *testing.T) {
			d := validPublishDetail("Program")
			d.Weeks[0].Days[0].Blocks = append(d.Weeks[0].Days[0].Blocks, noteDetailBlock(text, 0))
			if err := validatePublishDetail(d); !errors.Is(err, ErrValidation) {
				t.Fatalf("validatePublishDetail() error = %v, want ErrValidation", err)
			}
		})
	}
}

func TestHandlers_note_NULIsBadRequestNotServerError(t *testing.T) {
	userID := uuid.New()
	programID := uuid.New()
	detail := sampleDetail(userID, programID)
	weekID := detail.Weeks[0].ID
	dayID := detail.Weeks[0].Days[0].ID
	h := programHandler(&fakeProgramStore{program: detail.Program, detail: detail})
	// PATCH knows a block is a note only in the store, which refuses a bad note text there
	// (integration test TestPatchDayBlock_noteRefusesBadCharacters). Here the store is a fake
	// that returns that refusal, so this proves the handler turns it into 400 with a code.
	patchStore := &patchCaptureStore{err: fmt.Errorf("%w: note instruction contains control characters", ErrValidation)}
	patchStore.program = detail.Program
	patchH := programHandler(patchStore)

	run := func(t *testing.T, method, body string, params map[string]string, call func(echo.Context) error) {
		t.Helper()
		e := echo.New()
		e.HTTPErrorHandler = httpx.ErrorHandler
		c, rec := programContext(e, method, "/x", body, userID, params)
		if err := call(c); err != nil {
			e.HTTPErrorHandler(err, c)
		}
		assertStatus(t, rec, http.StatusBadRequest)
		if !strings.Contains(rec.Body.String(), `"code":"`) {
			t.Fatalf("body = %s, want an error body with a code", rec.Body.String())
		}
	}
	t.Run("create", func(t *testing.T) {
		run(t, http.MethodPost, `{"block_type":"note","instruction":"a\u0000b"}`, map[string]string{
			"id": programID.String(), "week_id": weekID.String(), "day_id": dayID.String(),
		}, h.CreateDayBlock)
	})
	t.Run("patch", func(t *testing.T) {
		run(t, http.MethodPatch, `{"instruction":"a\u0000b"}`, map[string]string{
			"id": programID.String(), "week_id": weekID.String(), "block_id": uuid.New().String(),
		}, patchH.PatchDayBlock)
	})
}

func noteDetailBlock(instruction string, exercises int) DayBlock {
	b := DayBlock{BlockType: BlockTypeNote, Instruction: instruction, Exercises: []DayExercise{}}
	for range exercises {
		b.Exercises = append(b.Exercises, DayExercise{ExerciseID: uuid.New(), SortOrder: 1})
	}
	return b
}

func TestValidatePublishDetail_note(t *testing.T) {
	withNote := func(note DayBlock) Detail {
		d := validPublishDetail("Program")
		d.Weeks[0].Days[0].Blocks = append(d.Weeks[0].Days[0].Blocks, note)
		return d
	}
	if err := validatePublishDetail(withNote(noteDetailBlock("Stretch after the session", 0))); err != nil {
		t.Fatalf("validatePublishDetail() error = %v, want nil for a note next to a training block", err)
	}
	for name, note := range map[string]DayBlock{
		"empty text":   noteDetailBlock("", 0),
		"blank text":   noteDetailBlock(" \n ", 0),
		"too long":     noteDetailBlock(strings.Repeat("a", 1001), 0),
		"has exercise": noteDetailBlock("text", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := validatePublishDetail(withNote(note)); !errors.Is(err, ErrValidation) {
				t.Fatalf("validatePublishDetail() error = %v, want ErrValidation", err)
			}
		})
	}
}

func TestValidatePublishDetail_noteDoesNotMakeTrainingDay(t *testing.T) {
	d := validPublishDetail("Program")
	d.Weeks[0].Days = []Day{{DayNumber: 1, Blocks: []DayBlock{noteDetailBlock("Rest", 0)}}}
	if err := validatePublishDetail(d); !errors.Is(err, ErrValidation) {
		t.Fatalf("validatePublishDetail() error = %v, want ErrValidation for a week with only notes", err)
	}
}

func TestHandlers_CreateDayBlock_note(t *testing.T) {
	userID := uuid.New()
	programID := uuid.New()
	detail := sampleDetail(userID, programID)
	weekID := detail.Weeks[0].ID
	dayID := detail.Weeks[0].Days[0].ID
	h := programHandler(&fakeProgramStore{program: detail.Program, detail: detail})
	tests := []struct {
		name string
		body string
		want int
	}{
		{"note", `{"block_type":"note","instruction":"Walk 30 minutes"}`, http.StatusCreated},
		{"note with position", `{"block_type":"note","instruction":"Walk","sort_order":1}`, http.StatusCreated},
		{"note without text", `{"block_type":"note"}`, http.StatusBadRequest},
		{"note with blank text", `{"block_type":"note","instruction":"  "}`, http.StatusBadRequest},
		{"note with exercise", `{"block_type":"note","instruction":"x","exercise":{"exercise_id":"` + uuid.New().String() + `"}}`, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := echo.New()
			e.HTTPErrorHandler = httpx.ErrorHandler
			c, rec := programContext(e, http.MethodPost, "/programs/"+programID.String()+"/weeks/"+weekID.String()+"/days/"+dayID.String()+"/blocks", tt.body, userID, map[string]string{
				"id":      programID.String(),
				"week_id": weekID.String(),
				"day_id":  dayID.String(),
			})
			if err := h.CreateDayBlock(c); err != nil {
				e.HTTPErrorHandler(err, c)
			}
			assertStatus(t, rec, tt.want)
			if tt.want == http.StatusBadRequest && !strings.Contains(rec.Body.String(), `"code":"`) {
				t.Fatalf("body = %s, want an error body with a code", rec.Body.String())
			}
		})
	}
}

type createCaptureStore struct {
	fakeProgramStore
	got CreateDayBlockInput
}

func (s *createCaptureStore) CreateDayBlock(_ context.Context, _, _, _, _ uuid.UUID, in CreateDayBlockInput) (Detail, error) {
	s.got = in
	return s.detail, s.err
}

func TestHandlers_CreateDayBlock_notePassesInstruction(t *testing.T) {
	store := &createCaptureStore{}
	userID := uuid.New()
	programID := uuid.New()
	store.program = Program{ID: programID, CreatedBy: userID, Status: StatusDraft}
	e := echo.New()
	c, _ := programContext(e, http.MethodPost, "/x", `{"block_type":"note","instruction":"Walk","sort_order":2}`, userID, map[string]string{
		"id": programID.String(), "week_id": uuid.New().String(), "day_id": uuid.New().String(),
	})
	if err := programHandler(store).CreateDayBlock(c); err != nil {
		t.Fatalf("CreateDayBlock: %v", err)
	}
	got := store.got
	if got.BlockType != BlockTypeNote || got.Instruction == nil || *got.Instruction != "Walk" || got.SortOrder != 2 || got.Exercise != nil {
		t.Fatalf("input = %+v, want a note with instruction Walk at 2 and no exercise", got)
	}
}

func TestHandlers_PatchDayBlock_noteRefusalsAreBadRequest(t *testing.T) {
	// block_type "note" is refused by BlockPatchInput.Validate, before the store. The other
	// refusals need the stored block type, so the store is a fake returning what the real
	// store returns (integration test TestPatchDayBlock_note covers those for real).
	tests := []struct {
		name     string
		body     string
		storeErr error
	}{
		{"block_type note", `{"block_type":"note"}`, nil},
		{"block_type on a note", `{"block_type":"emom"}`, fmt.Errorf("%w: block_type of a note cannot be changed", ErrValidation)},
		{"rounds on a note", `{"rounds":3}`, fmt.Errorf("%w: rounds is not allowed for block_type note", ErrValidation)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userID := uuid.New()
			programID := uuid.New()
			e := echo.New()
			e.HTTPErrorHandler = httpx.ErrorHandler
			store := &patchCaptureStore{err: tt.storeErr}
			store.program = Program{ID: programID, CreatedBy: userID, Status: StatusDraft}
			c, rec := programContext(e, http.MethodPatch, "/x", tt.body, userID, map[string]string{
				"id": programID.String(), "week_id": uuid.New().String(), "block_id": uuid.New().String(),
			})
			if err := programHandler(store).PatchDayBlock(c); err != nil {
				e.HTTPErrorHandler(err, c)
			}
			assertStatus(t, rec, http.StatusBadRequest)
			if !strings.Contains(rec.Body.String(), `"code":"`) || !strings.Contains(rec.Body.String(), `"message":"`) {
				t.Fatalf("body = %s, want code and message", rec.Body.String())
			}
		})
	}
}
