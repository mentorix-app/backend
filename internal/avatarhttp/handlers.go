// Package avatarhttp serves and manages profile photos over HTTP. The photo URL, the upload
// pipeline and the storage are in package avatar, which auth and trainerclient import to build
// URLs, so the routes that need auth live here.
package avatarhttp

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/avatar"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/telegram"
)

const (
	// UploadPath is the route of the app's own photo.
	UploadPath = "/client/avatar"
	// uploadBodyLimit is the largest upload body. The global limit of the server is lower, so
	// the server skips PUT UploadPath (SkipGlobalBodyLimit) and this one applies.
	uploadBodyLimit = "5M"

	notFoundMessage = "avatar not found"
	nosniffHeader   = "X-Content-Type-Options"
	// uploadedCacheControl lets a client keep an uploaded photo for a day: its URL changes
	// (the v parameter) whenever the photo does.
	uploadedCacheControl = "private, max-age=86400"
)

type Handlers struct {
	svc        *avatar.Service
	jwtSecret  string
	botToken   string
	httpClient *http.Client
}

// NewHandlers returns the photo routes. A nil httpClient means the Telegram default client,
// and an empty botToken turns the Telegram fallback off.
func NewHandlers(svc *avatar.Service, jwtSecret, botToken string, httpClient *http.Client) *Handlers {
	if httpClient == nil {
		httpClient = telegram.HTTPClient
	}
	return &Handlers{svc: svc, jwtSecret: jwtSecret, botToken: botToken, httpClient: httpClient}
}

// SkipGlobalBodyLimit is the Skipper of the server-wide body limit: it skips exactly the
// photo upload, whose route has its own, larger limit.
func SkipGlobalBodyLimit(c echo.Context) bool {
	// The matched route, not the URL: only the route that has its own limit may skip the global one.
	return c.Request().Method == http.MethodPut && c.Path() == UploadPath
}

// Mount registers the routes with per-route middleware: a /client group would also guard the
// public signed-link GET /client/analytics. The two GET routes are public: the signature in
// the query is the credential, because an image tag cannot send a token.
func (h *Handlers) Mount(e *echo.Echo) {
	jwt := auth.JWTMiddleware(h.jwtSecret)
	e.GET("/users/:user_id/avatar", h.GetUserAvatar)
	// The path of the links issued before the photo could be uploaded; the same signature works.
	e.GET("/trainer/clients/:client_user_id/avatar", h.GetClientAvatar)
	// The limit comes after the token check, so a bad token is answered first.
	e.PUT(UploadPath, h.Put, jwt, middleware.BodyLimit(uploadBodyLimit))
	e.DELETE(UploadPath, h.Delete, jwt)
}

func (h *Handlers) GetUserAvatar(c echo.Context) error {
	return h.serve(c, c.Param("user_id"))
}

func (h *Handlers) GetClientAvatar(c echo.Context) error {
	return h.serve(c, c.Param("client_user_id"))
}

// Put stores the photo from the raw request body, which is a JPEG or a PNG.
func (h *Handlers) Put(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	url, err := h.svc.Upload(c.Request().Context(), userID, c.Request().Header.Get(echo.HeaderContentType), c.Request().Body)
	if err != nil {
		return uploadError(err)
	}
	return c.JSON(http.StatusOK, UploadResponse{AvatarURL: url})
}

// Delete removes the uploaded photo. It answers 204 also when there is none.
func (h *Handlers) Delete(c echo.Context) error {
	userID, ok := auth.UserIDFromContext(c)
	if !ok {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}
	if err := h.svc.Delete(c.Request().Context(), userID); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
	return c.NoContent(http.StatusNoContent)
}

// UploadResponse is the body of PUT /client/avatar.
type UploadResponse struct {
	AvatarURL string `json:"avatar_url"`
}

// uploadError maps an upload error to its response. A body over the route's size limit is
// 413: the reader reports it while the service reads, wrapped. The cause of anything
// unexpected stays in the request log and never reaches the body.
func uploadError(err error) *echo.HTTPError {
	var he *echo.HTTPError
	switch {
	case errors.As(err, &he) && he.Code == http.StatusRequestEntityTooLarge:
		return he
	case errors.Is(err, avatar.ErrUnsupportedMediaType):
		return echo.NewHTTPError(http.StatusUnsupportedMediaType, err.Error())
	case errors.Is(err, avatar.ErrInvalidImage):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	case errors.Is(err, avatar.ErrReadBody):
		// The client timed out or disconnected: not a server failure, and not worth an error log.
		return echo.NewHTTPError(http.StatusBadRequest, "could not read the request body")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return echo.NewHTTPError(http.StatusBadRequest, "request cancelled")
	case errors.Is(err, avatar.ErrUserNotFound):
		return httpx.NewError(http.StatusNotFound, httpx.CodeUserNotFound, httpx.MsgUserNotFound)
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
}

// serve answers a signed photo link: the uploaded photo first, then the user's Telegram photo.
func (h *Handlers) serve(c echo.Context, rawID string) error {
	userID, err := uuid.Parse(rawID)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, httpx.MsgInvalidID)
	}
	exp, err := strconv.ParseInt(c.QueryParam("exp"), 10, 64)
	if err != nil || !avatar.VerifyURL(h.jwtSecret, userID, exp, c.QueryParam("sig")) {
		return echo.NewHTTPError(http.StatusUnauthorized, httpx.MsgUnauthorized)
	}

	ctx := c.Request().Context()
	etag, err := h.svc.Etag(ctx, userID)
	switch {
	case err == nil:
		// The etag alone decides a conditional request: the image is not read for a 304.
		if etagMatches(c.Request().Header.Get("If-None-Match"), etag) {
			setUploadedHeaders(c, etag)
			return c.NoContent(http.StatusNotModified)
		}
		photo, err := h.svc.Image(ctx, userID)
		switch {
		case err == nil:
			setUploadedHeaders(c, photo.ETag)
			return c.Blob(http.StatusOK, "image/jpeg", photo.Data)
		case !errors.Is(err, avatar.ErrNotFound): // removed since the etag was read: fall through
			return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
		}
	case !errors.Is(err, avatar.ErrNotFound):
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}

	filePath, err := h.svc.TelegramFilePath(ctx, userID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, httpx.MsgInternal).SetInternal(err)
	}
	if filePath == "" || h.botToken == "" {
		return echo.NewHTTPError(http.StatusNotFound, notFoundMessage)
	}
	c.Response().Header().Set(nosniffHeader, "nosniff")
	if err := telegram.StreamBotFile(c.Response(), h.httpClient, h.botToken, filePath); err != nil {
		if errors.Is(err, telegram.ErrFileNotFound) {
			return echo.NewHTTPError(http.StatusNotFound, notFoundMessage)
		}
		return echo.NewHTTPError(http.StatusBadGateway, httpx.MsgInternal).SetInternal(err)
	}
	return nil
}

func setUploadedHeaders(c echo.Context, etag string) {
	h := c.Response().Header()
	h.Set("ETag", `"`+etag+`"`)
	h.Set(echo.HeaderCacheControl, uploadedCacheControl)
	h.Set(nosniffHeader, "nosniff")
}

// etagMatches reports whether an If-None-Match value names etag. A weak validator matches:
// the comparison for this header is weak. "*" matches any photo.
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "*" {
			return true
		}
		if strings.TrimPrefix(part, "W/") == `"`+etag+`"` {
			return true
		}
	}
	return false
}
