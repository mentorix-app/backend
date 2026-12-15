//go:build integration

package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/admin"
	"mentorix-backend/internal/analytics"
	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/avatar"
	"mentorix-backend/internal/avatarhttp"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/trainerclient"
)

const avatarTestSecret = "test-jwt-secret-at-least-32-chars-long"

var avatarTestEtag = strings.Repeat("ab", 32)

func putPhoto(t *testing.T, store *avatar.Store, user uuid.UUID, data []byte, etag string) {
	t.Helper()
	if err := store.Upsert(context.Background(), user, data, 512, 512, etag); err != nil {
		t.Fatalf("upsert photo: %v", err)
	}
}

func TestUserAvatarStore_upsertReplacesKeepingCreatedAt(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := avatar.NewStore(pool)
	user := newTrainer(t, pool, "avatar-upsert@test.com", "A")

	putPhoto(t, store, user, []byte("first"), "etag-1")
	var created1, modified1 time.Time
	if err := pool.QueryRow(ctx, `SELECT created_at, modified_at FROM mentorix.user_avatars WHERE user_id = $1`, user).Scan(&created1, &modified1); err != nil {
		t.Fatal(err)
	}
	putPhoto(t, store, user, []byte("second"), "etag-2")

	var created2, modified2 time.Time
	var rows int
	if err := pool.QueryRow(ctx, `SELECT created_at, modified_at, (SELECT count(*) FROM mentorix.user_avatars) FROM mentorix.user_avatars WHERE user_id = $1`, user).Scan(&created2, &modified2, &rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || !created2.Equal(created1) || !modified2.After(modified1) {
		t.Fatalf("rows = %d, created %v -> %v, modified %v -> %v, want one row, created kept, modified moved", rows, created1, created2, modified1, modified2)
	}
	photo, err := store.Image(ctx, user)
	if err != nil || string(photo.Data) != "second" || photo.ETag != "etag-2" {
		t.Fatalf("image = %+v, %v, want the second upload", photo, err)
	}
	if etag, err := store.Etag(ctx, user); err != nil || etag != "etag-2" {
		t.Fatalf("etag = %q, %v", etag, err)
	}
}

func TestUserAvatarStore_missingPhotoDeleteAndGoneUser(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := avatar.NewStore(pool)
	user := newTrainer(t, pool, "avatar-missing@test.com", "A")

	if _, err := store.Etag(ctx, user); !errors.Is(err, avatar.ErrNotFound) {
		t.Fatalf("Etag without a photo: %v, want ErrNotFound", err)
	}
	if _, err := store.Image(ctx, user); !errors.Is(err, avatar.ErrNotFound) {
		t.Fatalf("Image without a photo: %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, user); err != nil {
		t.Fatalf("Delete without a photo: %v", err)
	}
	if got, err := store.TelegramFilePath(ctx, user); err != nil || got != "" {
		t.Fatalf("TelegramFilePath = %q, %v, want empty", got, err)
	}
	if got, err := store.TelegramFilePath(ctx, uuid.New()); err != nil || got != "" {
		t.Fatalf("TelegramFilePath of an unknown user = %q, %v, want empty", got, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mentorix.users SET avatar_file_path = 'photos/tg.jpg' WHERE id = $1`, user); err != nil {
		t.Fatal(err)
	}
	if got, err := store.TelegramFilePath(ctx, user); err != nil || got != "photos/tg.jpg" {
		t.Fatalf("TelegramFilePath = %q, %v", got, err)
	}

	putPhoto(t, store, user, []byte("x"), "e")
	if err := store.Delete(ctx, user); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Etag(ctx, user); !errors.Is(err, avatar.ErrNotFound) {
		t.Fatalf("Etag after Delete: %v, want ErrNotFound", err)
	}

	if err := store.Upsert(ctx, uuid.New(), []byte("x"), 512, 512, "e"); !errors.Is(err, avatar.ErrUserNotFound) {
		t.Fatalf("Upsert for an unknown user: %v, want ErrUserNotFound", err)
	}
}

func avatarBearer(t *testing.T, user uuid.UUID) string {
	t.Helper()
	return avatarBearerWith(t, user, avatarTestSecret)
}

func avatarBearerWith(t *testing.T, user uuid.UUID, secret string) string {
	t.Helper()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Issuer:    auth.Issuer,
		Subject:   user.String(),
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return "Bearer " + signed
}

func avatarEcho(t *testing.T, svc *avatar.Service) *echo.Echo {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	avatarhttp.NewHandlers(svc, avatarTestSecret, "", nil).Mount(e)
	return e
}

func gradientPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 300, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 300; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAvatarHTTP_uploadServeConditionalAndDelete(t *testing.T) {
	pool := NewPool(t)
	svc := avatar.NewService(pool, avatarTestSecret)
	e := avatarEcho(t, svc)
	user := newTrainer(t, pool, "avatar-http@test.com", "A")

	put := httptest.NewRequest(http.MethodPut, "/client/avatar", bytes.NewReader(gradientPNG(t)))
	put.Header.Set(echo.HeaderContentType, "image/png")
	put.Header.Set(echo.HeaderAuthorization, avatarBearer(t, user))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, put)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: status = %d, body %s", rec.Code, rec.Body)
	}
	var out avatarhttp.UploadResponse
	decodeJSON(t, rec.Body.Bytes(), &out)
	if !strings.HasPrefix(out.AvatarURL, "/users/"+user.String()+"/avatar?exp=") || !strings.Contains(out.AvatarURL, "&v=") {
		t.Fatalf("avatar_url = %q", out.AvatarURL)
	}

	get := func(target, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		r := httptest.NewRecorder()
		e.ServeHTTP(r, req)
		return r
	}
	got := get(out.AvatarURL, "")
	if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("GET: status = %d, type %q", got.Code, got.Header().Get("Content-Type"))
	}
	img, err := jpeg.Decode(bytes.NewReader(got.Body.Bytes()))
	if err != nil || img.Bounds().Dx() != 512 || img.Bounds().Dy() != 512 {
		t.Fatalf("served image: %v, %v", img, err)
	}
	etag := got.Header().Get("ETag")
	if !strings.HasPrefix(out.AvatarURL[strings.Index(out.AvatarURL, "&v=")+3:], strings.Trim(etag, `"`)[:16]) {
		t.Fatalf("v in %q does not start the etag %s", out.AvatarURL, etag)
	}
	if r := get(out.AvatarURL, etag); r.Code != http.StatusNotModified || r.Body.Len() != 0 {
		t.Fatalf("conditional GET: status = %d, body %d bytes, want 304 and none", r.Code, r.Body.Len())
	}
	// The same signature opens the old path.
	u, err := url.Parse(out.AvatarURL)
	if err != nil {
		t.Fatal(err)
	}
	if r := get("/trainer/clients/"+user.String()+"/avatar?"+u.RawQuery, ""); r.Code != http.StatusOK {
		t.Fatalf("old path: status = %d, want 200", r.Code)
	}

	del := httptest.NewRequest(http.MethodDelete, "/client/avatar", nil)
	del.Header.Set(echo.HeaderAuthorization, avatarBearer(t, user))
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, del)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE: status = %d, want 204", rec.Code)
	}
	if r := get(out.AvatarURL, ""); r.Code != http.StatusNotFound {
		t.Fatalf("GET after DELETE: status = %d, want 404 (no Telegram photo, no bot token)", r.Code)
	}
}

func TestAvatarHTTP_tokenOfADeletedUserGets404(t *testing.T) {
	pool := NewPool(t)
	e := avatarEcho(t, avatar.NewService(pool, avatarTestSecret))
	user := newTrainer(t, pool, "avatar-gone@test.com", "A")
	if _, err := pool.Exec(context.Background(), `DELETE FROM mentorix.users WHERE id = $1`, user); err != nil {
		t.Fatal(err)
	}

	put := httptest.NewRequest(http.MethodPut, "/client/avatar", bytes.NewReader(gradientPNG(t)))
	put.Header.Set(echo.HeaderContentType, "image/png")
	put.Header.Set(echo.HeaderAuthorization, avatarBearer(t, user))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, put)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body %s", rec.Code, rec.Body)
	}
	var body httpx.ErrorBody
	decodeJSON(t, rec.Body.Bytes(), &body)
	if body.Code != httpx.CodeUserNotFound {
		t.Fatalf("code = %q, want %q", body.Code, httpx.CodeUserNotFound)
	}
}

func TestAdminRemoveAvatar_removesOnlyTheUploadedPhoto(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := avatar.NewStore(pool)
	svc := admin.NewService(pool)
	user := newTrainer(t, pool, "avatar-admin@test.com", "A")
	other := newTrainer(t, pool, "avatar-admin-other@test.com", "B")
	putPhoto(t, store, user, []byte("x"), "e")
	putPhoto(t, store, other, []byte("y"), "f")
	if _, err := pool.Exec(ctx, `UPDATE mentorix.users SET avatar_file_path = 'photos/tg.jpg' WHERE id = $1`, user); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		if err := svc.RemoveAvatar(ctx, user); err != nil {
			t.Fatalf("RemoveAvatar %d: %v", i, err)
		}
	}
	if _, err := store.Etag(ctx, user); !errors.Is(err, avatar.ErrNotFound) {
		t.Fatalf("photo still there: %v", err)
	}
	if _, err := store.Etag(ctx, other); err != nil {
		t.Fatalf("another user's photo was removed: %v", err)
	}
	if got, _ := store.TelegramFilePath(ctx, user); got != "photos/tg.jpg" {
		t.Fatalf("the Telegram photo path = %q, want it kept", got)
	}
}

// photoURLFor asserts the URL names the user's photo with the version of avatarTestEtag.
func requireUploadedURL(t *testing.T, where, got string, user uuid.UUID) {
	t.Helper()
	if !strings.HasPrefix(got, "/users/"+user.String()+"/avatar?exp=") || !strings.HasSuffix(got, "&v="+avatarTestEtag[:16]) {
		t.Fatalf("%s: avatar_url = %q, want a signed /users/%s/avatar url ending in v=%s", where, got, user, avatarTestEtag[:16])
	}
}

func TestAvatarProducers_aUserWithOnlyAnUploadedPhotoGetsAURL(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := avatar.NewStore(pool)
	svc := trainerclient.NewService(pool, program.NewService(pool), trainerclient.InviteSettings{
		TelegramBotUsername: "mentorix_bot",
		InviteTTL:           time.Hour,
	}, trainerclient.NewMemoryActiveTrainerStore(), nil, trainerclient.WithAvatarSupport(avatarTestSecret, nil))
	trainer := newTrainer(t, pool, "avp-trainer@test.com", "Trainer")
	plain := newTrainer(t, pool, "avp-plain@test.com", "Plain Trainer")
	client := newTrainer(t, pool, "avp-client@test.com", "Client")
	noPhotoClient := newTrainer(t, pool, "avp-client-none@test.com", "No Photo")
	insertLinkAt(t, pool, trainer, client, "active", time.Now().UTC().Add(-time.Hour))
	insertLinkAt(t, pool, plain, client, "active", time.Now().UTC().Add(-2*time.Hour))
	insertLinkAt(t, pool, trainer, noPhotoClient, "active", time.Now().UTC().Add(-3*time.Hour))
	putPhoto(t, store, trainer, []byte("t"), avatarTestEtag)
	putPhoto(t, store, client, []byte("c"), avatarTestEtag)

	// GET /client/trainers: the trainer's photo.
	trainers, err := svc.ListClientTrainers(ctx, client)
	if err != nil || len(trainers) != 2 {
		t.Fatalf("ListClientTrainers: %v, %d items", err, len(trainers))
	}
	requireUploadedURL(t, "client trainers", trainers[0].AvatarURL, trainer)
	if trainers[1].AvatarURL != "" {
		t.Fatalf("a trainer without any photo: avatar_url = %q, want empty", trainers[1].AvatarURL)
	}

	// The trainer's client list.
	list, err := svc.ListClients(ctx, trainer, trainerclient.DefaultListParams())
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("ListClients: %v, %d items", err, len(list.Items))
	}
	for _, item := range list.Items {
		switch item.ClientUserID {
		case client:
			requireUploadedURL(t, "trainer client list", item.AvatarURL, client)
		case noPhotoClient:
			if item.AvatarURL != "" {
				t.Fatalf("a client without a photo: avatar_url = %q", item.AvatarURL)
			}
		}
	}

	// The admin's list of every client.
	admin := newTrainer(t, pool, "avp-admin@test.com", "Admin")
	promoteToAdminOnly(t, pool, admin)
	all, err := svc.ListClients(ctx, admin, trainerclient.DefaultListParams())
	if err != nil {
		t.Fatalf("admin ListClients: %v", err)
	}
	found := false
	for _, item := range all.Items {
		if item.ClientUserID == client {
			found = true
			requireUploadedURL(t, "admin client list", item.AvatarURL, client)
		}
	}
	if !found {
		t.Fatal("the client is missing from the admin list")
	}
}

func TestAvatarProducers_analyticsUseTheUploadedPhoto(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	fx := seedAnalyticsFixture(t, pool, "avp-an")
	svc := analytics.NewService(pool, avatarTestSecret)
	putPhoto(t, avatar.NewStore(pool), fx.clientUserID, []byte("c"), avatarTestEtag)

	header, err := svc.ClientAnalytics(ctx, fx.trainerUserID, fx.clientUserID)
	if err != nil {
		t.Fatalf("ClientAnalytics: %v", err)
	}
	requireUploadedURL(t, "client analytics", header.Client.AvatarURL, fx.clientUserID)

	prog, err := svc.ProgramAnalytics(ctx, fx.trainerUserID, fx.programID)
	if err != nil || len(prog.Clients) != 1 {
		t.Fatalf("ProgramAnalytics: %v, %d clients", err, len(prog.Clients))
	}
	requireUploadedURL(t, "program analytics", prog.Clients[0].AvatarURL, fx.clientUserID)

	week, err := svc.ProgramWeekResults(ctx, fx.trainerUserID, fx.programID, 1)
	if err != nil || len(week.Clients) != 1 {
		t.Fatalf("ProgramWeekResults: %v, %d clients", err, len(week.Clients))
	}
	requireUploadedURL(t, "week results", week.Clients[0].AvatarURL, fx.clientUserID)
}

func TestAuthProfile_carriesBothPhotoSources(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := auth.NewStore(pool)
	user := newTrainer(t, pool, "avp-me@test.com", "Me")

	p, err := store.UserProfile(ctx, user)
	if err != nil || p.AvatarFilePath != "" || p.AvatarEtag != "" {
		t.Fatalf("no photo: %+v, %v", p, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mentorix.users SET avatar_file_path = 'photos/tg.jpg' WHERE id = $1`, user); err != nil {
		t.Fatal(err)
	}
	putPhoto(t, avatar.NewStore(pool), user, []byte("x"), avatarTestEtag)
	p, err = store.UserProfile(ctx, user)
	if err != nil || p.AvatarFilePath != "photos/tg.jpg" || p.AvatarEtag != avatarTestEtag {
		t.Fatalf("both photos: %+v, %v", p, err)
	}
}

func decodeJSON(t *testing.T, data []byte, into any) {
	t.Helper()
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
}
