package notification

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
)

// Handlers serves the notification settings of the signed-in user.
type Handlers struct {
	svc       settingsService
	jwtSecret string
}

// NewHandlers builds the settings handlers.
func NewHandlers(svc settingsService, jwtSecret string) *Handlers {
	return &Handlers{svc: svc, jwtSecret: jwtSecret}
}

// Mount registers the routes with per-route middleware: a /client group would also guard
// the public signed-link GET /client/analytics. Any signed-in user may use them, no role.
func (h *Handlers) Mount(e *echo.Echo) {
	jwt := auth.JWTMiddleware(h.jwtSecret)
	e.GET("/client/notification-settings", h.Get, jwt)
	// The limit comes after the token check, so a bad token is answered first.
	e.PUT("/client/notification-settings", h.Put, jwt, middleware.BodyLimit("16K"))
}

// Get answers GET /client/notification-settings.
func (h *Handlers) Get(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	settings, err := h.svc.Get(c.Request().Context(), userID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
	return c.JSON(http.StatusOK, settings)
}

// Put answers PUT /client/notification-settings, a full replace.
func (h *Handlers) Put(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	var req SettingsRequest
	if err := c.Bind(&req); err != nil {
		return bindError(err)
	}
	if req.TrainerReplies == nil || req.ProgramUpdates == nil || req.LeaderboardNew == nil ||
		req.LeaderboardOvertaken == nil || req.LeaderboardReactions == nil {
		return echo.NewHTTPError(http.StatusBadRequest, "all five notification settings are required")
	}
	settings := Settings{
		TrainerReplies:       *req.TrainerReplies,
		ProgramUpdates:       *req.ProgramUpdates,
		LeaderboardNew:       *req.LeaderboardNew,
		LeaderboardOvertaken: *req.LeaderboardOvertaken,
		LeaderboardReactions: *req.LeaderboardReactions,
	}
	if err := h.svc.Put(c.Request().Context(), userID, settings); err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return httpx.NewError(http.StatusNotFound, httpx.CodeUserNotFound, httpx.MsgUserNotFound)
		}
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
	return c.JSON(http.StatusOK, settings)
}

// bindError is the answer for a body that did not decode. A body over the route's size
// limit is 413, also when the reader hit the limit while decoding, which the binder wraps
// as a 400.
func bindError(err error) *echo.HTTPError {
	for e := error(err); e != nil; e = errors.Unwrap(e) {
		if he, ok := e.(*echo.HTTPError); ok && he.Code == http.StatusRequestEntityTooLarge {
			return he
		}
	}
	return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidJSON)
}
