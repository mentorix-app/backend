package leaderboard

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"mentorix-backend/internal/exercise"
)

var (
	// ErrNotFound is the one answer for a leaderboard that does not exist, is switched
	// off or that the caller takes no part in, so the reason is never told apart.
	ErrNotFound = errors.New("leaderboard not found")
	// ErrProgramNotFound means the program is not the trainer's own.
	ErrProgramNotFound = errors.New("program not found")
	// ErrProgramChanged means the athlete is no longer on the version the result was entered on.
	ErrProgramChanged = errors.New("program changed")
	// ErrInvalidScore marks a score that does not fit the leaderboard.
	ErrInvalidScore = errors.New("invalid score")
	// ErrLocked means the caller has no result there, so the ranking is closed to them.
	ErrLocked = errors.New("leaderboard is locked")
	// ErrOwnResult means the reaction is on the caller's own result.
	ErrOwnResult = errors.New("cannot react to your own result")
	// ErrOwnReport means the report is on the caller's own result.
	ErrOwnReport = errors.New("cannot report your own result")
	// ErrReportResolved means the action needs a report that is still open.
	ErrReportResolved = errors.New("report already resolved")
)

// MaxNoteLen is the longest note on a result, in characters.
const MaxNoteLen = 1000

// NormalizeNote returns the trimmed note. It may be empty and may hold line breaks and
// tabs, no other C0 control character.
func NormalizeNote(raw string) (string, error) {
	note := strings.TrimSpace(raw)
	if !utf8.ValidString(note) {
		return "", fmt.Errorf("%w: note is not valid UTF-8", ErrInvalidInput)
	}
	for _, r := range note {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return "", fmt.Errorf("%w: note contains control characters", ErrInvalidInput)
		}
	}
	if utf8.RuneCountInString(note) > MaxNoteLen {
		return "", fmt.Errorf("%w: note exceeds %d characters", ErrInvalidInput, MaxNoteLen)
	}
	return note, nil
}

// MyStatus says where the athlete stands with one leaderboard.
type MyStatus string

const (
	MyStatusNotSubmitted MyStatus = "not_submitted"
	MyStatusSubmitted    MyStatus = "submitted"
	// MyStatusHidden means the trainer took the caller's result off the ranking.
	MyStatusHidden MyStatus = "hidden"
)

// Hidden says when and why the trainer took a result off the ranking.
type Hidden struct {
	HiddenAt time.Time `json:"hidden_at"`
	Reason   string    `json:"reason"`
}

// Avatar is a teaser of a locked leaderboard: a photo and nothing that names its owner.
type Avatar struct {
	AvatarURL *string `json:"avatar_url"`
}

// TopEntry is one of the first places in the list of leaderboards.
type TopEntry struct {
	Rank        int     `json:"rank"`
	DisplayName string  `json:"display_name"`
	AvatarURL   *string `json:"avatar_url"`
	Score       Score   `json:"score"`
}

// Card is what the list and the ranking both say about a leaderboard.
type Card struct {
	LeaderboardID      uuid.UUID `json:"leaderboard_id"`
	Title              string    `json:"title"`
	ScoreType          ScoreType `json:"score_type"`
	TrainerID          uuid.UUID `json:"trainer_id"`
	TrainerDisplayName string    `json:"trainer_display_name"`
	ProgramID          uuid.UUID `json:"program_id"`
	ProgramName        string    `json:"program_name"`
	ProgramNameRu      string    `json:"program_name_ru"`
	DayKey             uuid.UUID `json:"day_key"`
	WeekNumber         int       `json:"week_number"`
	DayNumber          int       `json:"day_number"`
	ParticipantsCount  int       `json:"participants_count"`
	SubmittedCount     int       `json:"submitted_count"`
	NotSubmittedCount  int       `json:"not_submitted_count"`
	// TeaserAvatars is empty once the ranking is open to the caller.
	TeaserAvatars []Avatar `json:"teaser_avatars"`
}

// ListItem is one leaderboard in GET /client/leaderboards.
type ListItem struct {
	Card
	BlockType        string     `json:"block_type"`
	LastResultAt     *time.Time `json:"last_result_at"`
	MyStatus         MyStatus   `json:"my_status"`
	MyRank           *int       `json:"my_rank"`
	MyScore          *Score     `json:"my_score"`
	MyReactionsCount int        `json:"my_reactions_count"`
	// Top is empty while the ranking is locked.
	Top []TopEntry `json:"top"`
}

// ListResponse is the body of GET /client/leaderboards.
type ListResponse struct {
	Items []ListItem `json:"items"`
}

// BlockExercise is an exercise of the block as the client program shows it.
type BlockExercise struct {
	ID              uuid.UUID `json:"id"`
	ExerciseID      uuid.UUID `json:"exercise_id"`
	ExerciseName    string    `json:"exercise_name"`
	ExerciseNameRu  string    `json:"exercise_name_ru"`
	SortOrder       int       `json:"sort_order"`
	Sets            *string   `json:"sets,omitempty"`
	Reps            *string   `json:"reps,omitempty"`
	Instruction     string    `json:"instruction"`
	CreatedAt       time.Time `json:"created_at"`
	VideoURL        string    `json:"video_url"`
	PreviewImageURL string    `json:"preview_image_url"`
	Description     string    `json:"description"`
	DescriptionRu   string    `json:"description_ru"`
}

// Block is the block of the caller's assigned version.
type Block struct {
	BlockType   string          `json:"block_type"`
	Instruction string          `json:"instruction"`
	Rounds      *int            `json:"rounds"`
	DurationSec *int            `json:"duration_sec"`
	TimeCapSec  *int            `json:"time_cap_sec"`
	WorkSec     *int            `json:"work_sec"`
	RestSec     *int            `json:"rest_sec"`
	Exercises   []BlockExercise `json:"exercises"`
}

// MyResult is the caller's own result; only here is the note.
type MyResult struct {
	ResultID    uuid.UUID `json:"result_id"`
	Rank        *int      `json:"rank"` // null while the result is hidden
	Score       Score     `json:"score"`
	Note        string    `json:"note"`
	Hidden      *Hidden   `json:"hidden"`
	SubmittedAt time.Time `json:"submitted_at"`
	ModifiedAt  time.Time `json:"modified_at"`
}

// Entry is one row of an open ranking.
type Entry struct {
	Rank           int       `json:"rank"`
	ResultID       uuid.UUID `json:"result_id"`
	UserID         uuid.UUID `json:"user_id"`
	DisplayName    string    `json:"display_name"`
	AvatarURL      *string   `json:"avatar_url"`
	Score          Score     `json:"score"`
	IsMe           bool      `json:"is_me"`
	ReactionsCount int       `json:"reactions_count"`
	ReactedByMe    bool      `json:"reacted_by_me"`
}

// Ranking is one leaderboard as the athlete sees it. Locked means the caller has no
// result: there are counts and avatars, and no name, result or place of anyone.
type Ranking struct {
	Card
	Block    Block     `json:"block"`
	Locked   bool      `json:"locked"`
	MyResult *MyResult `json:"my_result"`
	Entries  []Entry   `json:"entries"`
}

// ResultRequest is the body of PUT /client/leaderboards/{leaderboard_id}/result.
type ResultRequest struct {
	// ProgramVersionID is the version the screen showed when the result was entered.
	ProgramVersionID uuid.UUID `json:"program_version_id"`
	Score
	Note string `json:"note"`
}

// ResultResponse is the ranking after the write and the caller's place before it.
type ResultResponse struct {
	Ranking
	PreviousRank *int `json:"previous_rank"`
}

// ReactionState is the answer to putting or taking back a reaction.
type ReactionState struct {
	ReactionsCount int  `json:"reactions_count"`
	ReactedByMe    bool `json:"reacted_by_me"`
}

// TrainerListItem is one leaderboard of a program for its trainer.
type TrainerListItem struct {
	LeaderboardID uuid.UUID `json:"leaderboard_id"`
	Title         string    `json:"title"`
	ScoreType     ScoreType `json:"score_type"`
	Enabled       bool      `json:"enabled"`
	// BlockType, WeekNumber and DayNumber are null when neither the working tree nor a
	// saved version has the block any more.
	BlockType         *string    `json:"block_type"`
	WeekNumber        *int       `json:"week_number"`
	DayNumber         *int       `json:"day_number"`
	ParticipantsCount int        `json:"participants_count"`
	SubmittedCount    int        `json:"submitted_count"`
	HiddenCount       int        `json:"hidden_count"`
	OpenReportsCount  int        `json:"open_reports_count"`
	LastResultAt      *time.Time `json:"last_result_at"`
}

// TrainerListResponse is the body of GET /trainer/programs/{program_id}/leaderboards.
type TrainerListResponse struct {
	Items []TrainerListItem `json:"items"`
}

// TrainerEntry is one result for the trainer. Rank is null for a former participant and
// for a hidden result.
type TrainerEntry struct {
	Rank             *int      `json:"rank"`
	ResultID         uuid.UUID `json:"result_id"`
	UserID           uuid.UUID `json:"user_id"`
	DisplayName      string    `json:"display_name"`
	AvatarURL        *string   `json:"avatar_url"`
	Score            Score     `json:"score"`
	Note             string    `json:"note"`
	SubmittedAt      time.Time `json:"submitted_at"`
	ModifiedAt       time.Time `json:"modified_at"`
	VersionNumber    *int      `json:"version_number"`
	IsParticipant    bool      `json:"is_participant"`
	ReactionsCount   int       `json:"reactions_count"`
	Hidden           *Hidden   `json:"hidden"`
	OpenReportsCount int       `json:"open_reports_count"`
	// EditedAfterHidden says the athlete changed or re-entered the result since the hide.
	EditedAfterHidden bool `json:"edited_after_hidden"`
	// Reports are the open ones, oldest first.
	Reports []TrainerReport `json:"reports"`
}

// ReportReason is why an athlete reports a result.
type ReportReason string

const (
	ReportReasonInappropriateName   ReportReason = "inappropriate_name"
	ReportReasonInappropriateAvatar ReportReason = "inappropriate_avatar"
	ReportReasonFakeResult          ReportReason = "fake_result"
	ReportReasonOther               ReportReason = "other"
)

// ReportRequest is the body of POST /client/leaderboard-results/{result_id}/reports.
type ReportRequest struct {
	Reason  ReportReason `json:"reason"`
	Comment string       `json:"comment"`
}

// OwnReport is a report as its author gets it.
type OwnReport struct {
	ReportID  uuid.UUID    `json:"report_id"`
	ResultID  uuid.UUID    `json:"result_id"`
	Reason    ReportReason `json:"reason"`
	Comment   string       `json:"comment"`
	CreatedAt time.Time    `json:"created_at"`
}

// Person names a user to a trainer or an admin.
type Person struct {
	UserID      uuid.UUID `json:"user_id"`
	DisplayName string    `json:"display_name"`
}

// TrainerReport is an open report on a result, with who made it. The athlete of the
// result never gets it.
type TrainerReport struct {
	ReportID  uuid.UUID    `json:"report_id"`
	Reason    ReportReason `json:"reason"`
	Comment   string       `json:"comment"`
	CreatedAt time.Time    `json:"created_at"`
	Reporter  Person       `json:"reporter"`
}

// AdminAction is what an admin does with a report.
type AdminAction string

const (
	ActionDismiss      AdminAction = "dismiss"
	ActionHideResult   AdminAction = "hide_result"
	ActionRemoveAvatar AdminAction = "remove_avatar"
)

// AdminResolveRequest is the body of POST /admin/leaderboard-reports/{report_id}/resolve.
type AdminResolveRequest struct {
	Action AdminAction `json:"action"`
	// Reason is used by hide_result only, and may be empty.
	Reason string `json:"reason"`
}

// ResolvedReport names what an admin's action was on.
type ResolvedReport struct {
	ResultID      uuid.UUID
	AthleteUserID uuid.UUID
}

// AdminListParams is a page of the admin queue.
type AdminListParams struct {
	Page  int
	Limit int
}

// AdminReportResult is the reported result.
type AdminReportResult struct {
	ResultID  uuid.UUID `json:"result_id"`
	Score     Score     `json:"score"`
	ScoreType ScoreType `json:"score_type"`
	Note      string    `json:"note"`
	Hidden    *Hidden   `json:"hidden"`
}

// AdminReportLeaderboard is the leaderboard of a reported result.
type AdminReportLeaderboard struct {
	LeaderboardID uuid.UUID `json:"leaderboard_id"`
	Title         string    `json:"title"`
}

// AdminReportProgram is the program of a reported result.
type AdminReportProgram struct {
	ProgramID uuid.UUID `json:"program_id"`
	Name      string    `json:"name"`
	NameRu    string    `json:"name_ru"`
}

// AdminReport is one open report in the admin queue.
type AdminReport struct {
	ReportID    uuid.UUID              `json:"report_id"`
	Reason      ReportReason           `json:"reason"`
	Comment     string                 `json:"comment"`
	CreatedAt   time.Time              `json:"created_at"`
	Reporter    Person                 `json:"reporter"`
	Result      AdminReportResult      `json:"result"`
	Athlete     Athlete                `json:"athlete"`
	Leaderboard AdminReportLeaderboard `json:"leaderboard"`
	Program     AdminReportProgram     `json:"program"`
	Trainer     Person                 `json:"trainer"`
}

// AdminReportList is the body of GET /admin/leaderboard-reports.
type AdminReportList struct {
	Items      []AdminReport       `json:"items"`
	Pagination exercise.Pagination `json:"pagination"`
}

// HideRequest is the body of POST /trainer/leaderboard-results/{result_id}/hide.
type HideRequest struct {
	Reason string `json:"reason"`
}

// Athlete is a participant without a result.
type Athlete struct {
	UserID      uuid.UUID `json:"user_id"`
	DisplayName string    `json:"display_name"`
	AvatarURL   *string   `json:"avatar_url"`
}

// TrainerRanking is the full ranking of one leaderboard for its trainer.
type TrainerRanking struct {
	TrainerListItem
	// OutdatedCount is the assignees whose version does not have the block yet.
	OutdatedCount int            `json:"outdated_count"`
	Entries       []TrainerEntry `json:"entries"`
	NotSubmitted  []Athlete      `json:"not_submitted"`
}

// BlockRef names the leaderboard of a block of the client program.
type BlockRef struct {
	LeaderboardID uuid.UUID `json:"leaderboard_id"`
	Title         string    `json:"title"`
	ScoreType     ScoreType `json:"score_type"`
}

// TrainerDay is a day of the program one trainer assigned.
type TrainerDay struct {
	TrainerID uuid.UUID
	DayKey    uuid.UUID
}

// DayResult is the client's own result in a leaderboard of one day.
type DayResult struct {
	LeaderboardID     uuid.UUID `json:"leaderboard_id"`
	Title             string    `json:"title"`
	ScoreType         ScoreType `json:"score_type"`
	Score             Score     `json:"score"`
	Rank              *int      `json:"rank"`
	ParticipantsCount int       `json:"participants_count"`
	SubmittedAt       time.Time `json:"submitted_at"`
}

// participation is a switched on leaderboard the athlete takes part in, with the block
// of the assigned version.
type participation struct {
	LeaderboardID      uuid.UUID
	BlockKey           uuid.UUID
	Title              string
	ScoreType          ScoreType
	TrainerID          uuid.UUID
	TrainerDisplayName string
	ProgramID          uuid.UUID
	ProgramVersionID   uuid.UUID
	ProgramName        string
	ProgramNameRu      string
	WeekNumber         int
	DayNumber          int
	DayKey             uuid.UUID
	BlockID            uuid.UUID
	BlockType          string
	Instruction        string
	Rounds             *int
	DurationSec        *int
	TimeCapSec         *int
	WorkSec            *int
	RestSec            *int
}

// standing is one athlete of a leaderboard. Result is nil until the athlete enters one.
type standing struct {
	UserID         uuid.UUID
	DisplayName    string
	AvatarFilePath string
	AvatarEtag     string
	Result         *storedResult
	// Rank is the place among the participants with a visible result. Without one it means
	// nothing; read it through place.
	Rank int
}

// visible says whether the athlete has a result that others can see and that ranks.
func (s standing) visible() bool { return s.Result != nil && s.Result.Hidden == nil }

// place is the athlete's place, nil without a visible result.
func (s standing) place() *int {
	if !s.visible() {
		return nil
	}
	rank := s.Rank
	return &rank
}

type storedResult struct {
	ID            uuid.UUID
	Score         Score
	Note          string
	VersionNumber *int
	SubmittedAt   time.Time
	ModifiedAt    time.Time
	// ReactionsCount includes reactions of athletes who no longer take part.
	ReactionsCount int
	ReactedByMe    bool
	// Hidden is set while the trainer keeps the result off the ranking.
	Hidden            *Hidden
	EditedAfterHidden bool
}
