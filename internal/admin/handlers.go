package admin

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/subscription"
)

type Handlers struct {
	svc       *Service
	jwtSecret string
	pool      *pgxpool.Pool
	logger    *slog.Logger
}

func NewHandlers(svc *Service, pool *pgxpool.Pool, jwtSecret string) *Handlers {
	return &Handlers{svc: svc, pool: pool, jwtSecret: jwtSecret}
}

// WithLogger sets where moderation actions are logged. Without it nothing is logged.
func (h *Handlers) WithLogger(l *slog.Logger) *Handlers {
	h.logger = l
	return h
}

func (h *Handlers) Mount(e *echo.Echo) {
	g := e.Group("/admin",
		auth.JWTMiddleware(h.jwtSecret),
		auth.AdminMiddleware(h.pool),
	)
	g.PUT("/trainers/:user_id/plan", h.GrantPlan)
	g.DELETE("/trainers/:user_id/plan", h.RevokePlan)
	g.DELETE("/users/:user_id/avatar", h.RemoveAvatar)
}

type GrantPlanRequest struct {
	Plan subscription.Plan `json:"plan"`
}

type planResponse struct {
	UserID       string                     `json:"user_id"`
	Subscription *subscription.Subscription `json:"subscription"`
}

func (h *Handlers) GrantPlan(c echo.Context) error {
	targetUserID, err := uuid.Parse(c.Param("user_id"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidUserID)
	}
	var body GrantPlanRequest
	if err := c.Bind(&body); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidJSON)
	}
	sub, err := h.svc.GrantPlan(c.Request().Context(), targetUserID, body.Plan)
	if err != nil {
		return planHTTPError(err)
	}
	return c.JSON(http.StatusOK, planResponse{UserID: targetUserID.String(), Subscription: sub})
}

func (h *Handlers) RevokePlan(c echo.Context) error {
	targetUserID, err := uuid.Parse(c.Param("user_id"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidUserID)
	}
	sub, err := h.svc.RevokePlan(c.Request().Context(), targetUserID)
	if err != nil {
		return planHTTPError(err)
	}
	return c.JSON(http.StatusOK, planResponse{UserID: targetUserID.String(), Subscription: sub})
}

// RemoveAvatar deletes the photo a user uploaded, as moderation. It answers 204 also when
// the user has none.
func (h *Handlers) RemoveAvatar(c echo.Context) error {
	targetUserID, err := uuid.Parse(c.Param("user_id"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidUserID)
	}
	if err := h.svc.RemoveAvatar(c.Request().Context(), targetUserID); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
	if h.logger != nil {
		adminID, _ := auth.UserIDFromContext(c)
		h.logger.InfoContext(c.Request().Context(), "admin removed a user's uploaded avatar",
			"admin_user_id", adminID, "target_user_id", targetUserID)
	}
	return c.NoContent(http.StatusNoContent)
}

func planHTTPError(err error) *echo.HTTPError {
	switch {
	case errors.Is(err, subscription.ErrInvalidPlan):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	case errors.Is(err, subscription.ErrTrainerNotFound):
		return echo.NewHTTPError(http.StatusNotFound, err.Error())
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, "plan operation failed")
	}
}
