package leaderboard

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
)

type api interface {
	List(ctx context.Context, userID uuid.UUID, programID *uuid.UUID) (ListResponse, error)
	Get(ctx context.Context, userID, leaderboardID uuid.UUID) (Ranking, error)
	PutResult(ctx context.Context, userID, leaderboardID uuid.UUID, req ResultRequest) (ResultResponse, error)
	DeleteResult(ctx context.Context, userID, leaderboardID uuid.UUID) error
	PutReaction(ctx context.Context, userID, resultID uuid.UUID) (ReactionState, error)
	DeleteReaction(ctx context.Context, userID, resultID uuid.UUID) (ReactionState, error)
	TrainerList(ctx context.Context, trainerUserID, programID uuid.UUID) (TrainerListResponse, error)
	TrainerRanking(ctx context.Context, trainerUserID, programID, leaderboardID uuid.UUID) (TrainerRanking, error)
	HideResult(ctx context.Context, trainerUserID, resultID uuid.UUID, reason string) error
	UnhideResult(ctx context.Context, trainerUserID, resultID uuid.UUID) error
	ReportResult(ctx context.Context, userID, resultID uuid.UUID, req ReportRequest) (OwnReport, bool, error)
	ResolveReport(ctx context.Context, trainerUserID, reportID uuid.UUID) error
}

type Handlers struct {
	svc       api
	pool      *pgxpool.Pool
	jwtSecret string
}

func NewHandlers(svc *Service, pool *pgxpool.Pool, jwtSecret string) *Handlers {
	return &Handlers{svc: svc, pool: pool, jwtSecret: jwtSecret}
}

// Mount registers the routes with per-route middleware: a /client group would also guard
// the public signed-link GET /client/analytics. Any signed-in user may take part in a
// leaderboard; taking part is what the service checks.
func (h *Handlers) Mount(e *echo.Echo) {
	jwt := auth.JWTMiddleware(h.jwtSecret)
	e.GET("/client/leaderboards", h.List, jwt)
	e.GET("/client/leaderboards/:leaderboard_id", h.Get, jwt)
	e.PUT("/client/leaderboards/:leaderboard_id/result", h.PutResult, jwt, middleware.BodyLimit("16K"))
	e.DELETE("/client/leaderboards/:leaderboard_id/result", h.DeleteResult, jwt)

	e.PUT("/client/leaderboard-results/:result_id/reaction", h.PutReaction, jwt)
	e.DELETE("/client/leaderboard-results/:result_id/reaction", h.DeleteReaction, jwt)
	e.POST("/client/leaderboard-results/:result_id/reports", h.ReportResult, jwt, middleware.BodyLimit("16K"))

	trainer := auth.TrainerMiddleware(h.pool)
	e.GET("/trainer/programs/:program_id/leaderboards", h.TrainerList, jwt, trainer)
	e.GET("/trainer/programs/:program_id/leaderboards/:leaderboard_id", h.TrainerRanking, jwt, trainer)
	e.POST("/trainer/leaderboard-results/:result_id/hide", h.HideResult, jwt, trainer, middleware.BodyLimit("16K"))
	e.POST("/trainer/leaderboard-results/:result_id/unhide", h.UnhideResult, jwt, trainer, middleware.BodyLimit("16K"))
	e.POST("/trainer/leaderboard-reports/:report_id/resolve", h.ResolveReport, jwt, trainer, middleware.BodyLimit("16K"))
}

// ids returns the caller and the path parameters.
func ids(c echo.Context, params ...string) (uuid.UUID, []uuid.UUID, error) {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return uuid.Nil, nil, echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	out := make([]uuid.UUID, len(params))
	for i, name := range params {
		id, err := uuid.Parse(c.Param(name))
		if err != nil {
			return uuid.Nil, nil, echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidID)
		}
		out[i] = id
	}
	return userID, out, nil
}

// bind reads the JSON body; a body over the limit keeps its own status.
func bind(c echo.Context, body any) error {
	err := c.Bind(body)
	if err == nil {
		return nil
	}
	var he *echo.HTTPError
	if errors.As(err, &he) && he.Code == http.StatusRequestEntityTooLarge {
		return he
	}
	return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidJSON)
}

func (h *Handlers) List(c echo.Context) error {
	userID, _, err := ids(c)
	if err != nil {
		return err
	}
	var programID *uuid.UUID
	if raw := c.QueryParam("program_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidID)
		}
		programID = &id
	}
	out, err := h.svc.List(c.Request().Context(), userID, programID)
	if err != nil {
		return apiError(err)
	}
	return c.JSON(http.StatusOK, out)
}

func (h *Handlers) Get(c echo.Context) error {
	userID, path, err := ids(c, "leaderboard_id")
	if err != nil {
		return err
	}
	out, err := h.svc.Get(c.Request().Context(), userID, path[0])
	if err != nil {
		return apiError(err)
	}
	return c.JSON(http.StatusOK, out)
}

func (h *Handlers) PutResult(c echo.Context) error {
	userID, path, err := ids(c, "leaderboard_id")
	if err != nil {
		return err
	}
	var body ResultRequest
	if err := bind(c, &body); err != nil {
		return err
	}
	if body.ProgramVersionID == uuid.Nil {
		return echo.NewHTTPError(http.StatusBadRequest, "program_version_id required")
	}
	out, err := h.svc.PutResult(c.Request().Context(), userID, path[0], body)
	if err != nil {
		return apiError(err)
	}
	return c.JSON(http.StatusOK, out)
}

func (h *Handlers) DeleteResult(c echo.Context) error {
	userID, path, err := ids(c, "leaderboard_id")
	if err != nil {
		return err
	}
	if err := h.svc.DeleteResult(c.Request().Context(), userID, path[0]); err != nil {
		return apiError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handlers) PutReaction(c echo.Context) error {
	return h.reaction(c, h.svc.PutReaction)
}

func (h *Handlers) DeleteReaction(c echo.Context) error {
	return h.reaction(c, h.svc.DeleteReaction)
}

func (h *Handlers) reaction(
	c echo.Context, apply func(context.Context, uuid.UUID, uuid.UUID) (ReactionState, error),
) error {
	userID, path, err := ids(c, "result_id")
	if err != nil {
		return err
	}
	out, err := apply(c.Request().Context(), userID, path[0])
	if err != nil {
		return apiError(err)
	}
	return c.JSON(http.StatusOK, out)
}

func (h *Handlers) TrainerList(c echo.Context) error {
	userID, path, err := ids(c, "program_id")
	if err != nil {
		return err
	}
	out, err := h.svc.TrainerList(c.Request().Context(), userID, path[0])
	if err != nil {
		return apiError(err)
	}
	return c.JSON(http.StatusOK, out)
}

func (h *Handlers) TrainerRanking(c echo.Context) error {
	userID, path, err := ids(c, "program_id", "leaderboard_id")
	if err != nil {
		return err
	}
	out, err := h.svc.TrainerRanking(c.Request().Context(), userID, path[0], path[1])
	if err != nil {
		return apiError(err)
	}
	return c.JSON(http.StatusOK, out)
}

func (h *Handlers) HideResult(c echo.Context) error {
	userID, path, err := ids(c, "result_id")
	if err != nil {
		return err
	}
	var body HideRequest
	if err := bind(c, &body); err != nil {
		return err
	}
	if err := h.svc.HideResult(c.Request().Context(), userID, path[0], body.Reason); err != nil {
		return apiError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handlers) UnhideResult(c echo.Context) error {
	userID, path, err := ids(c, "result_id")
	if err != nil {
		return err
	}
	if err := h.svc.UnhideResult(c.Request().Context(), userID, path[0]); err != nil {
		return apiError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

// apiError maps a service error to its response; the cause of an unexpected one stays in
// the request log.
func apiError(err error) *echo.HTTPError {
	switch {
	case errors.Is(err, ErrNotFound):
		return httpx.NewError(http.StatusNotFound, httpx.CodeLeaderboardNotFound, ErrNotFound.Error())
	case errors.Is(err, ErrProgramNotFound):
		return echo.NewHTTPError(http.StatusNotFound, httpx.MsgProgramNotFound)
	case errors.Is(err, ErrProgramChanged):
		return httpx.NewError(http.StatusConflict, httpx.CodeProgramChanged, ErrProgramChanged.Error())
	case errors.Is(err, ErrInvalidScore):
		return httpx.NewError(http.StatusBadRequest, httpx.CodeInvalidScore, err.Error())
	case errors.Is(err, ErrLocked):
		return httpx.NewError(http.StatusForbidden, httpx.CodeLeaderboardLocked, ErrLocked.Error())
	case errors.Is(err, ErrOwnResult):
		return httpx.NewError(http.StatusUnprocessableEntity, httpx.CodeCannotReactOwnResult, ErrOwnResult.Error())
	case errors.Is(err, ErrOwnReport):
		return httpx.NewError(http.StatusUnprocessableEntity, httpx.CodeCannotReportOwnResult, ErrOwnReport.Error())
	case errors.Is(err, ErrReportResolved):
		return httpx.NewError(http.StatusConflict, httpx.CodeReportAlreadyResolved, ErrReportResolved.Error())
	case errors.Is(err, ErrInvalidInput):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
}

// ReportResult answers 201 with a new report and 200 with the caller's open one.
func (h *Handlers) ReportResult(c echo.Context) error {
	userID, path, err := ids(c, "result_id")
	if err != nil {
		return err
	}
	var body ReportRequest
	if err := bind(c, &body); err != nil {
		return err
	}
	out, created, err := h.svc.ReportResult(c.Request().Context(), userID, path[0], body)
	if err != nil {
		return apiError(err)
	}
	if !created {
		return c.JSON(http.StatusOK, out)
	}
	return c.JSON(http.StatusCreated, out)
}

func (h *Handlers) ResolveReport(c echo.Context) error {
	userID, path, err := ids(c, "report_id")
	if err != nil {
		return err
	}
	if err := h.svc.ResolveReport(c.Request().Context(), userID, path[0]); err != nil {
		return apiError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

// HTTPError maps a service error to its response, for routes mounted outside this
// package.
func HTTPError(err error) *echo.HTTPError { return apiError(err) }
