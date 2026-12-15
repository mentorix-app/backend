package admin

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/avatar"
	"mentorix-backend/internal/subscription"
)

type planService interface {
	GrantAdminPlan(ctx context.Context, trainerUserID uuid.UUID, plan subscription.Plan) (*subscription.Subscription, error)
	RevokeAdminPlan(ctx context.Context, trainerUserID uuid.UUID) (*subscription.Subscription, error)
}

type avatarRemover interface {
	Delete(ctx context.Context, userID uuid.UUID) error
}

type Service struct {
	plans   planService
	avatars avatarRemover
}

func NewService(pool *pgxpool.Pool) *Service {
	// Removing a photo needs no signing secret, so the avatar service gets an empty one.
	return &Service{plans: subscription.NewService(pool), avatars: avatar.NewService(pool, "")}
}

// GrantPlan issues a perpetual admin grant (advance/elite) to a trainer;
// "free" removes the grant.
func (s *Service) GrantPlan(ctx context.Context, trainerUserID uuid.UUID, plan subscription.Plan) (*subscription.Subscription, error) {
	return s.plans.GrantAdminPlan(ctx, trainerUserID, plan)
}

// RevokePlan removes the active admin grant of a trainer.
func (s *Service) RevokePlan(ctx context.Context, trainerUserID uuid.UUID) (*subscription.Subscription, error) {
	return s.plans.RevokeAdminPlan(ctx, trainerUserID)
}

// RemoveAvatar deletes the photo a user uploaded. It succeeds when there is none. The user's
// Telegram photo is not touched, so it may show again.
func (s *Service) RemoveAvatar(ctx context.Context, userID uuid.UUID) error {
	return s.avatars.Delete(ctx, userID)
}
