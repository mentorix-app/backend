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

	trainer := auth.TrainerMiddleware(h.pool)
	e.GET("/trainer/programs/:program_id/leaderboards", h.TrainerList, jwt, trainer)
	e.GET("/trainer/programs/:program_id/leaderboards/:leaderboard_id", h.TrainerRanking, jwt, trainer)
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
	if err := c.Bind(&body); err != nil {
		var he *echo.HTTPError
		if errors.As(err, &he) && he.Code == http.StatusRequestEntityTooLarge {
			return he
		}
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidJSON)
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
	case errors.Is(err, ErrInvalidInput):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
}
