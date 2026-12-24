package program

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"mentorix-backend/internal/exercise"
)

var (
	ErrValidation              = errors.New("validation failed")
	ErrForbidden               = errors.New("forbidden")
	ErrNotFound                = errors.New("program not found")
	ErrInvalidStatusTransition = errors.New("invalid status transition")
	ErrReadOnly                = errors.New("program is read-only")
	ErrClientNotLinked         = errors.New("client is not linked to trainer")
	ErrClientBlocked           = errors.New("client is blocked")
	ErrClientNotFound          = errors.New("client not found")
	ErrProgramNotPublished     = errors.New("program is not published")
	ErrAlreadyAssigned         = errors.New("program already assigned")
	ErrNoUnpublishedChanges    = errors.New("no unpublished changes")
	ErrInvalidSyncRequest      = errors.New("invalid sync request")
	ErrVersionHasAssignments   = errors.New("version has assignments")
	ErrSoleProgramVersion      = errors.New("cannot delete the only program version")
	ErrLatestProgramVersion    = errors.New("cannot delete the latest program version")
	ErrLastWeek                = errors.New("cannot delete the last week")
	ErrLastDay                 = errors.New("cannot delete the last day in week")
	ErrMaxDaysPerWeek          = errors.New("week cannot have more than 7 days")
	ErrInvalidReorder          = errors.New("invalid reorder")

	ErrLastSharedBlock            = errors.New("day would have no shared block")
	ErrClientNotAssignedToProgram = errors.New("client is not assigned to this program")
)

var volumePattern = regexp.MustCompile(`^[0-9]+([/-][0-9]+)?$`)

const DefaultWeekDays = 7

type Status string

const (
	StatusDraft     Status = "draft"
	StatusPublished Status = "published"
	StatusArchived  Status = "archived"
)

type Category string

const (
	CategoryWeightLoss     Category = "weight_loss"
	CategoryMuscleGain     Category = "muscle_gain"
	CategoryRehabilitation Category = "rehabilitation"
	CategoryEndurance      Category = "endurance"
	CategoryFunctional     Category = "functional"
)

type Difficulty = exercise.Difficulty

type Program struct {
	ID                     uuid.UUID   `json:"id"`
	CreatedBy              uuid.UUID   `json:"created_by"`
	CreatedByName          string      `json:"created_by_name"`
	ModifiedBy             uuid.UUID   `json:"modified_by"`
	Status                 Status      `json:"status"`
	Name                   string      `json:"name"`
	NameRu                 string      `json:"name_ru"`
	Description            string      `json:"description"`
	DescriptionRu          string      `json:"description_ru"`
	Category               *Category   `json:"category,omitempty"`
	Difficulty             *Difficulty `json:"difficulty,omitempty"`
	PreviewImageURL        string      `json:"preview_image_url"`
	LatestProgramVersionID *uuid.UUID  `json:"latest_program_version_id"`
	LatestClientPlanAt     *time.Time  `json:"latest_client_plan_at"`
	HasUnpublishedChanges  bool        `json:"has_unpublished_changes"`
	AssignmentCount        int         `json:"assignment_count"`
	TrainingDaysCount      int         `json:"training_days_count"`
	CreatedAt              time.Time   `json:"created_at"`
	ModifiedAt             time.Time   `json:"modified_at"`
	DeletedAt              *time.Time  `json:"deleted_at,omitempty"`
}

type DayExercise struct {
	ID             uuid.UUID `json:"id"`
	ExerciseID     uuid.UUID `json:"exercise_id"`
	ExerciseName   string    `json:"exercise_name"`
	ExerciseNameRu string    `json:"exercise_name_ru"`
	SortOrder      int       `json:"sort_order"`
	Sets           *string   `json:"sets,omitempty"`
	Reps           *string   `json:"reps,omitempty"`
	Instruction    string    `json:"instruction"`
	CreatedAt      time.Time `json:"created_at"`

	// Catalog media, read live with the names. Only the client app serializes them
	// (trainerclient.ClientProgramExercise), so they stay out of this type's JSON and
	// out of the trainer API, the bot output and completion snapshots.
	VideoURL        string `json:"-"`
	PreviewImageURL string `json:"-"`
	Description     string `json:"-"`
	DescriptionRu   string `json:"-"`
}

type DayBlock struct {
	ID            uuid.UUID     `json:"id"`
	BlockKey      uuid.UUID     `json:"-"`
	BlockType     BlockType     `json:"block_type"`
	Instruction   string        `json:"instruction"`
	SortOrder     int           `json:"sort_order"`
	ClientUserIDs []uuid.UUID   `json:"client_user_ids"`
	Exercises     []DayExercise `json:"exercises"`
	CreatedAt     time.Time     `json:"created_at"`
	Rounds        *int          `json:"rounds"`
	DurationSec   *int          `json:"duration_sec"`
	TimeCapSec    *int          `json:"time_cap_sec"`
	WorkSec       *int          `json:"work_sec"`
	RestSec       *int          `json:"rest_sec"`
	// Leaderboard is filled in the working tree only; frozen versions leave it nil.
	Leaderboard *BlockLeaderboard `json:"leaderboard"`
}

type Week struct {
	ID         uuid.UUID `json:"id"`
	WeekNumber int       `json:"week_number"`
	SortOrder  int       `json:"sort_order"`
	Days       []Day     `json:"days"`
	CreatedAt  time.Time `json:"created_at"`
}

type Day struct {
	ID        uuid.UUID  `json:"id"`
	DayKey    uuid.UUID  `json:"day_key"`
	DayNumber int        `json:"day_number"`
	SortOrder int        `json:"sort_order"`
	Blocks    []DayBlock `json:"blocks"`
	CreatedAt time.Time  `json:"created_at"`
}

type Detail struct {
	Program
	Weeks []Week `json:"weeks"`
}

type UpdateInput struct {
	Name            *string
	NameRu          *string
	Description     *string
	DescriptionRu   *string
	Category        *Category
	Difficulty      *Difficulty
	PreviewImageURL *string
}

type DayExerciseInput struct {
	ExerciseID  uuid.UUID
	Sets        *string
	Reps        *string
	Instruction *string
}

type CreateDayBlockInput struct {
	BlockType   BlockType
	SortOrder   int // 0 = append to day
	Exercise    *DayExerciseInput
	Instruction *string // text of a note; ignored for a single block
}

const maxNoteLen = 1000

// noteInstruction returns the trimmed text of a note. A note needs 1 to maxNoteLen characters
// once the surrounding whitespace is gone.
func noteInstruction(v *string) (string, error) {
	if v == nil {
		return "", fmt.Errorf("%w: instruction is required for note block", ErrValidation)
	}
	text := strings.TrimSpace(*v)
	if text == "" {
		return "", fmt.Errorf("%w: note instruction must not be empty", ErrValidation)
	}
	if hasNoteControlCharacter(text) {
		return "", fmt.Errorf("%w: note instruction contains control characters", ErrValidation)
	}
	if !hasVisibleRune(text) {
		return "", fmt.Errorf("%w: note instruction must contain visible text", ErrValidation)
	}
	if utf8.RuneCountInString(text) > maxNoteLen {
		return "", fmt.Errorf("%w: note instruction exceeds %d characters", ErrValidation, maxNoteLen)
	}
	return text, nil
}

// hasNoteControlCharacter reports a control character other than a line break or a tab, or a
// Unicode format character (category Cf) such as U+202E right-to-left override, which can
// reorder the text a client shows. Postgres refuses a NUL in text, and the others have no use
// in a note. The zero-width space, non-joiner and joiner (U+200B to U+200D) stay allowed:
// scripts and emoji sequences need them, and a note made only of them is refused elsewhere.
// Variation selectors (U+FE00 to U+FE0F) are category Mn, so they pass.
func hasNoteControlCharacter(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return true
		}
		if unicode.Is(unicode.Cf, r) && r != '\u200b' && r != '\u200c' && r != '\u200d' {
			return true
		}
	}
	return false
}

// hasVisibleRune reports a rune that shows something: a zero-width space is not graphic.
func hasVisibleRune(s string) bool {
	for _, r := range s {
		if unicode.IsGraphic(r) && !unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func (in CreateDayBlockInput) ValidateDraft() error {
	blockType := in.BlockType
	if blockType == "" {
		blockType = BlockTypeSingle
	}
	if blockType == BlockTypeNote {
		if in.Exercise != nil {
			return fmt.Errorf("%w: note block cannot have an exercise", ErrValidation)
		}
		_, err := noteInstruction(in.Instruction)
		return err
	}
	if blockType != BlockTypeSingle {
		return fmt.Errorf("%w: only single and note blocks can be created directly; use merge for groups", ErrValidation)
	}
	if in.Exercise == nil {
		return fmt.Errorf("%w: exercise is required for single block", ErrValidation)
	}
	return in.Exercise.ValidateDraft()
}

type BlockPatchInput struct {
	BlockType   *BlockType
	Instruction *string
	Rounds      OptionalInt
	DurationSec OptionalInt
	TimeCapSec  OptionalInt
	WorkSec     OptionalInt
	RestSec     OptionalInt
}

type WeekBlockReorderDay struct {
	DayID    uuid.UUID
	BlockIDs []uuid.UUID
}

type BlockExerciseReorder struct {
	BlockID         uuid.UUID
	ExerciseItemIDs []uuid.UUID
}

func (s Status) valid() bool {
	switch s {
	case StatusDraft, StatusPublished, StatusArchived:
		return true
	default:
		return false
	}
}

func (c Category) valid() bool {
	switch c {
	case CategoryWeightLoss, CategoryMuscleGain, CategoryRehabilitation,
		CategoryEndurance, CategoryFunctional:
		return true
	default:
		return false
	}
}

const (
	maxNameLen = 1000
	maxTextLen = 5000
)

func validateMaxRunes(name string, v *string, max int) error {
	if v != nil && utf8.RuneCountInString(*v) > max {
		return fmt.Errorf("%w: %s exceeds %d characters", ErrValidation, name, max)
	}
	return nil
}

func (in UpdateInput) Validate() error {
	if in.Category != nil && !in.Category.valid() {
		return fmt.Errorf("%w: invalid category", ErrValidation)
	}
	if in.Difficulty != nil && !difficultyValid(*in.Difficulty) {
		return fmt.Errorf("%w: invalid difficulty", ErrValidation)
	}
	for _, f := range []struct {
		name string
		v    *string
		max  int
	}{
		{"name", in.Name, maxNameLen},
		{"name_ru", in.NameRu, maxNameLen},
		{"description", in.Description, maxTextLen},
		{"description_ru", in.DescriptionRu, maxTextLen},
	} {
		if err := validateMaxRunes(f.name, f.v, f.max); err != nil {
			return err
		}
	}
	return nil
}

func (in DayExerciseInput) ValidateDraft() error {
	if in.ExerciseID == uuid.Nil {
		return fmt.Errorf("%w: exercise_id is required", ErrValidation)
	}
	if err := validateVolumeField("sets", in.Sets); err != nil {
		return err
	}
	if err := validateVolumeField("reps", in.Reps); err != nil {
		return err
	}
	return validateMaxRunes("instruction", in.Instruction, maxTextLen)
}

func validateVolumeField(name string, v *string) error {
	if v == nil {
		return nil
	}
	if !volumePattern.MatchString(*v) {
		return fmt.Errorf("%w: invalid %s", ErrValidation, name)
	}
	return nil
}

// NormalizeVolume trims sets/reps and clears empty strings to nil.
func (in *DayExerciseInput) NormalizeVolume() {
	in.Sets = normalizeVolumePtr(in.Sets)
	in.Reps = normalizeVolumePtr(in.Reps)
}

func normalizeVolumePtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return nil
	}
	return &v
}

func (in BlockPatchInput) Validate() error {
	if in.BlockType != nil {
		if !in.BlockType.valid() {
			return fmt.Errorf("%w: invalid block_type", ErrValidation)
		}
		if *in.BlockType == BlockTypeNote {
			return fmt.Errorf("%w: note block_type cannot be set via patch", ErrValidation)
		}
		if !in.BlockType.isGroup() {
			return fmt.Errorf("%w: single block_type cannot be set via patch", ErrValidation)
		}
	}
	if err := in.validateBounds(); err != nil {
		return err
	}
	return validateMaxRunes("instruction", in.Instruction, maxTextLen)
}

func (in DayExerciseInput) ValidatePublish() error {
	return in.ValidateDraft()
}

func validatePublishDetail(d Detail) error {
	if strings.TrimSpace(d.Name) == "" {
		return fmt.Errorf("%w: name is required", ErrValidation)
	}
	if d.Category == nil {
		return fmt.Errorf("%w: category is required", ErrValidation)
	}
	if d.Difficulty == nil {
		return fmt.Errorf("%w: difficulty is required", ErrValidation)
	}
	if len(d.Weeks) == 0 {
		return fmt.Errorf("%w: at least one week is required", ErrValidation)
	}
	for _, week := range d.Weeks {
		hasTrainingDay := false
		for _, day := range week.Days {
			dayHasExercises := false
			for _, block := range day.Blocks {
				if block.BlockType == BlockTypeNote {
					if len(block.Exercises) != 0 {
						return fmt.Errorf("%w: note block cannot have exercises", ErrValidation)
					}
					if _, err := noteInstruction(&block.Instruction); err != nil {
						return err
					}
				} else if block.BlockType == BlockTypeSingle {
					if len(block.Exercises) != 1 {
						return fmt.Errorf("%w: single block must have exactly one exercise", ErrValidation)
					}
				} else if len(block.Exercises) < 1 {
					return fmt.Errorf("%w: group block must have at least one exercise", ErrValidation)
				}
				if len(block.Exercises) > 0 {
					dayHasExercises = true
				}
				for _, ex := range block.Exercises {
					in := DayExerciseInput{
						ExerciseID: ex.ExerciseID,
						Sets:       ex.Sets,
						Reps:       ex.Reps,
					}
					if err := in.ValidatePublish(); err != nil {
						return err
					}
				}
			}
			if dayHasExercises && !dayHasSharedBlock(day) {
				return fmt.Errorf("%w: week %d day %d has no shared block",
					ErrLastSharedBlock, week.WeekNumber, day.DayNumber)
			}
			if dayHasExercises {
				hasTrainingDay = true
			}
		}
		if !hasTrainingDay {
			return fmt.Errorf("%w: week %d must have at least one day with exercises", ErrValidation, week.WeekNumber)
		}
	}
	return nil
}

func difficultyValid(d Difficulty) bool {
	switch d {
	case exercise.DifficultyBeginner, exercise.DifficultyIntermediate,
		exercise.DifficultyAdvanced, exercise.DifficultyExpert:
		return true
	default:
		return false
	}
}
