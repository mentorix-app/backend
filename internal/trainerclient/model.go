package trainerclient

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

var (
	ErrInviteNotFound      = errors.New("invite not found")
	ErrInviteExpired       = errors.New("invite expired")
	ErrInviteConsumed      = errors.New("invite already consumed")
	ErrInviteNotConfigured = errors.New("telegram invite not configured")
	ErrClientLimitReached  = errors.New("client limit reached")
	ErrSelfInvite          = errors.New("trainer cannot accept own invite")
	ErrUserNotFound        = errors.New("user not found")
	ErrAdminCannotAccept   = errors.New("admin cannot accept an invite")
)

type Invite struct {
	ID        uuid.UUID `json:"id"`
	InviteURL string    `json:"invite_url"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

type ClientProgramSummary struct {
	AssignmentID      uuid.UUID `json:"assignment_id"`
	ProgramID         uuid.UUID `json:"program_id"`
	ProgramVersionID  uuid.UUID `json:"program_version_id"`
	AssignedAt        time.Time `json:"assigned_at"`
	ProgramName       string    `json:"program_name"`
	ProgramNameRu     string    `json:"program_name_ru"`
	CompletionCycleID uuid.UUID `json:"-"`
	IsBehindLatest    *bool     `json:"is_behind_latest,omitempty"`
}

type Client struct {
	ClientUserID       uuid.UUID             `json:"client_user_id"`
	TrainerUserID      uuid.UUID             `json:"trainer_user_id"`
	TrainerDisplayName string                `json:"trainer_display_name"`
	DisplayName        string                `json:"display_name"`
	Status             string                `json:"status"`
	LinkedAt           time.Time             `json:"linked_at"`
	LastActiveAt       *time.Time            `json:"last_active_at"`
	AvatarURL          string                `json:"avatar_url"`
	ProgramAssignment  *ClientProgramSummary `json:"program_assignment"`

	avatarFilePath string `json:"-"`
	avatarEtag     string `json:"-"`
}

type ClientListResult struct {
	Items      []Client   `json:"items"`
	Pagination Pagination `json:"pagination"`
}

type AcceptInviteRequest struct {
	Token          string `json:"token"`
	TelegramUserID string `json:"telegram_user_id"`
	DisplayName    string `json:"display_name"`
}

type AcceptInviteResult struct {
	UserID             uuid.UUID `json:"user_id"`
	TrainerID          uuid.UUID `json:"trainer_id"`
	TrainerDisplayName string    `json:"trainer_display_name"`
	AlreadyLinked      bool      `json:"already_linked"`
}

// ClientAcceptInviteRequest is the body of POST /client/invites/accept. Token is
// the bare invite token, inv_<token>, or the whole invite link.
type ClientAcceptInviteRequest struct {
	Token string `json:"token"`
}

type ClientAcceptInviteResponse struct {
	TrainerID          uuid.UUID `json:"trainer_id"`
	TrainerDisplayName string    `json:"trainer_display_name"`
	AlreadyLinked      bool      `json:"already_linked"`
}

// ClientTrainer is one active link of the signed-in client to a trainer.
// TrainerID is trainers.id, the id POST /client/invites/accept returns.
type ClientTrainer struct {
	TrainerID          uuid.UUID `json:"trainer_id"`
	TrainerDisplayName string    `json:"trainer_display_name"`
	LinkedAt           time.Time `json:"linked_at"`
	// AvatarURL is the signed relative URL of the trainer's photo, empty without one.
	AvatarURL string `json:"avatar_url"`
	// SharesHealth is whether the client shares health data with this trainer.
	SharesHealth bool `json:"shares_health"`
	// ProgramSummary is null while the trainer has no active assignment for the client.
	ProgramSummary *ClientTrainerProgramSummary `json:"program_summary"`

	trainerUserID  uuid.UUID
	avatarFilePath string
	avatarEtag     string
}

// SharingRequest is the body of PATCH /client/trainers/{trainer_id}/sharing. SharesHealth is a
// pointer so that a missing value can be told from false.
type SharingRequest struct {
	SharesHealth *bool `json:"shares_health"`
}

// SharingResponse is the answer to PATCH /client/trainers/{trainer_id}/sharing.
type SharingResponse struct {
	TrainerID    uuid.UUID `json:"trainer_id"`
	SharesHealth bool      `json:"shares_health"`
}

// ClientTrainerList is the body of GET /client/trainers, newest link first.
type ClientTrainerList struct {
	Items []ClientTrainer `json:"items"`
}
