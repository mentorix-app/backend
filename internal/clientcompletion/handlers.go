package clientcompletion

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
)

type Handlers struct {
	svc       *Service
	jwtSecret string
}

func NewHandlers(svc *Service, jwtSecret string) *Handlers {
	return &Handlers{svc: svc, jwtSecret: jwtSecret}
}

// Mount registers the routes with per-route middleware: a /client group would also guard
// the public signed-link GET /client/analytics. Any signed-in user may use them, no role.
func (h *Handlers) Mount(e *echo.Echo) {
	jwt := auth.JWTMiddleware(h.jwtSecret)
	e.GET("/client/completions", h.List, jwt)
	e.GET("/client/completions/:completion_id", h.Get, jwt)
}

func (h *Handlers) List(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	items, err := h.svc.List(c.Request().Context(), userID, c.QueryParam("from"), c.QueryParam("to"))
	if err != nil {
		return completionError(err)
	}
	return c.JSON(http.StatusOK, ListResponse{Items: items})
}

func (h *Handlers) Get(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	item, err := h.svc.Get(c.Request().Context(), userID, c.Param("completion_id"))
	if err != nil {
		return completionError(err)
	}
	return c.JSON(http.StatusOK, item)
}

// completionError maps a service error to its response: validation is 400 with its text,
// a completion the caller cannot see is 404, anything else is a plain 500 whose cause stays
// in the request log and never reaches the body.
func completionError(err error) *echo.HTTPError {
	switch {
	case errors.Is(err, ErrValidation):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNotFound):
		return echo.NewHTTPError(http.StatusNotFound, "completion not found")
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
}
