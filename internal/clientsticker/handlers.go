package clientsticker

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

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
	e.GET("/client/stickers", h.List, jwt)
	// The body is a small JSON object. The limit comes after the token check, so a bad
	// token is answered first.
	e.PUT("/client/stickers/:date", h.Put, jwt, middleware.BodyLimit("16K"))
	e.DELETE("/client/stickers/:date", h.Delete, jwt)
}

func (h *Handlers) List(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	items, err := h.svc.List(c.Request().Context(), userID, c.QueryParam("from"), c.QueryParam("to"))
	if err != nil {
		return stickerError(err)
	}
	return c.JSON(http.StatusOK, ListResponse{Items: items})
}

func (h *Handlers) Put(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	var req PutRequest
	if err := c.Bind(&req); err != nil {
		return bindError(err)
	}
	sticker, err := h.svc.Put(c.Request().Context(), userID, c.Param("date"), req)
	if err != nil {
		return stickerError(err)
	}
	return c.JSON(http.StatusOK, sticker)
}

func (h *Handlers) Delete(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	if err := h.svc.Delete(c.Request().Context(), userID, c.Param("date")); err != nil {
		return stickerError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

// stickerError maps a service error to its response: validation is 400 with its text, a
// vanished account is 404, anything else is a plain 500 whose cause stays in the request log
// and never reaches the body.
func stickerError(err error) *echo.HTTPError {
	switch {
	case errors.Is(err, ErrValidation):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrUserNotFound):
		return httpx.NewError(http.StatusNotFound, httpx.CodeUserNotFound, httpx.MsgUserNotFound)
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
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
