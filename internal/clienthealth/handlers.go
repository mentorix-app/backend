package clienthealth

import (
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
)

type Handlers struct {
	svc       *Service
	trainer   echo.MiddlewareFunc
	jwtSecret string
}

// NewHandlers takes the trainer role check that guards the trainer's route.
func NewHandlers(svc *Service, trainer echo.MiddlewareFunc, jwtSecret string) *Handlers {
	return &Handlers{svc: svc, trainer: trainer, jwtSecret: jwtSecret}
}

// Mount registers the routes with per-route middleware, as a /client group would also guard
// the public signed-link GET /client/analytics. Any signed-in user may use the owner's routes.
func (h *Handlers) Mount(e *echo.Echo) {
	jwt := auth.JWTMiddleware(h.jwtSecret)
	e.GET("/client/health/daily", h.List, jwt)
	// A full packet of 31 days is under 10K. The limit comes after the token check, so a
	// bad token is answered first.
	e.PUT("/client/health/daily", h.Put, jwt, middleware.BodyLimit("16K"))
	e.DELETE("/client/health/daily", h.Delete, jwt)
	e.GET("/trainer/clients/:client_user_id/health", h.TrainerList, jwt, h.trainer)
}

// TrainerList serves a client's days to their trainer. The id and the range are checked before
// the link is read.
func (h *Handlers) TrainerList(c echo.Context) error {
	trainerUserID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	clientUserID, err := uuid.Parse(c.Param("client_user_id"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidID)
	}
	items, err := h.svc.ListForTrainer(c.Request().Context(), trainerUserID, clientUserID, c.QueryParam("from"), c.QueryParam("to"))
	if err != nil {
		return healthError(err)
	}
	return listJSON(c, items)
}

func (h *Handlers) List(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	items, err := h.svc.List(c.Request().Context(), userID, c.QueryParam("from"), c.QueryParam("to"))
	if err != nil {
		return healthError(err)
	}
	return listJSON(c, items)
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
	if err := h.svc.Sync(c.Request().Context(), userID, req); err != nil {
		return healthError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handlers) Delete(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	if err := h.svc.DeleteAll(c.Request().Context(), userID); err != nil {
		return healthError(err)
	}
	return c.NoContent(http.StatusNoContent)
}

// listJSON answers with health days, which no proxy or dashboard server may store.
func listJSON(c echo.Context, items []Day) error {
	c.Response().Header().Set(echo.HeaderCacheControl, "private, no-store")
	return c.JSON(http.StatusOK, ListResponse{Items: items})
}

// healthError maps a service error to its response: validation is 400 with its text, a
// vanished account or a missing link is 404, a link without consent is 403, anything else is a plain 500 whose cause stays in the request log.
func healthError(err error) *echo.HTTPError {
	switch {
	case errors.Is(err, ErrValidation):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrUserNotFound):
		return httpx.NewError(http.StatusNotFound, httpx.CodeUserNotFound, httpx.MsgUserNotFound)
	case errors.Is(err, ErrClientNotFound):
		return httpx.NewError(http.StatusNotFound, httpx.CodeClientNotFound, ErrClientNotFound.Error())
	case errors.Is(err, ErrSharingDisabled):
		return httpx.NewError(http.StatusForbidden, httpx.CodeSharingDisabled, ErrSharingDisabled.Error())
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
}

// bindError is the answer for a body that did not decode. The decoder's own text is dropped
// because it can quote a value of the body. A body over the route's size limit is 413, also
// when the reader hit the limit while decoding, which the binder wraps as a 400.
func bindError(err error) *echo.HTTPError {
	for e := error(err); e != nil; e = errors.Unwrap(e) {
		if he, ok := e.(*echo.HTTPError); ok && he.Code == http.StatusRequestEntityTooLarge {
			return he
		}
	}
	return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidJSON)
}
