package program

import (
	"net/http"

	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
)

func (h *Handlers) SetBlockLeaderboard(c echo.Context) error {
	uid, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	programID, weekID, blockID, err := parseWeekBlockIDs(c)
	if err != nil {
		return err
	}
	var body BlockLeaderboardSetRequest
	if err := c.Bind(&body); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidJSON)
	}
	d, err := h.svc.SetBlockLeaderboard(c.Request().Context(), uid, programID, weekID, blockID, LeaderboardInput(body))
	if err != nil {
		return mapProgramError(err)
	}
	return c.JSON(http.StatusOK, d)
}

func (h *Handlers) DisableBlockLeaderboard(c echo.Context) error {
	uid, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	programID, weekID, blockID, err := parseWeekBlockIDs(c)
	if err != nil {
		return err
	}
	if err := h.svc.DisableBlockLeaderboard(c.Request().Context(), uid, programID, weekID, blockID); err != nil {
		return mapProgramError(err)
	}
	return c.NoContent(http.StatusNoContent)
}
