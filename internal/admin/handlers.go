package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/subscription"
)

type reportModerator interface {
	ListReports(ctx context.Context, p leaderboard.AdminListParams) (leaderboard.AdminReportList, error)
	AdminResolveReport(
		ctx context.Context, adminUserID, reportID uuid.UUID, req leaderboard.AdminResolveRequest,
	) (leaderboard.ResolvedReport, error)
}

type Handlers struct {
	svc       *Service
	jwtSecret string
	pool      *pgxpool.Pool
	logger    *slog.Logger
	reports   reportModerator
}

func NewHandlers(svc *Service, reports reportModerator, pool *pgxpool.Pool, jwtSecret string) *Handlers {
	return &Handlers{svc: svc, reports: reports, pool: pool, jwtSecret: jwtSecret}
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
	g.GET("/leaderboard-reports", h.ListReports)
	g.POST("/leaderboard-reports/:report_id/resolve", h.ResolveReport, middleware.BodyLimit("16K"))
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

// ListReports answers the queue of open leaderboard reports.
func (h *Handlers) ListReports(c echo.Context) error {
	params, err := leaderboard.ParseAdminListParams(c.QueryParam("status"), c.QueryParam("page"), c.QueryParam("limit"))
	if err != nil {
		return leaderboard.HTTPError(err)
	}
	out, err := h.reports.ListReports(c.Request().Context(), params)
	if err != nil {
		return leaderboard.HTTPError(err)
	}
	return c.JSON(http.StatusOK, out)
}

// ResolveReport acts on a leaderboard report, as moderation.
func (h *Handlers) ResolveReport(c echo.Context) error {
	reportID, err := uuid.Parse(c.Param("report_id"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidID)
	}
	var body leaderboard.AdminResolveRequest
	if err := c.Bind(&body); err != nil {
		var he *echo.HTTPError
		if errors.As(err, &he) && he.Code == http.StatusRequestEntityTooLarge {
			return he
		}
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidJSON)
	}
	adminID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	resolved, err := h.reports.AdminResolveReport(c.Request().Context(), adminID, reportID, body)
	if err != nil {
		return leaderboard.HTTPError(err)
	}
	if h.logger != nil {
		h.logger.InfoContext(c.Request().Context(), "admin resolved a leaderboard report",
			"admin_user_id", adminID, "report_id", reportID, "result_id", resolved.ResultID,
			"target_user_id", resolved.AthleteUserID, "action", body.Action)
	}
	return c.NoContent(http.StatusNoContent)
}
