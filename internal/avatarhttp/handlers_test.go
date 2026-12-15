package avatarhttp

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/avatar"
	httpx "mentorix-backend/internal/http"
)

const (
	testSecret   = "test-jwt-secret-at-least-32-chars-long"
	testBotToken = "123:bot"
)

type storedPhoto struct {
	Data []byte
	ETag string
}

type fakeStore struct {
	photos     map[uuid.UUID]storedPhoto
	telegram   map[uuid.UUID]string
	upsertErr  error
	imageCalls int
}

func newFakeStore() *fakeStore {
	return &fakeStore{photos: map[uuid.UUID]storedPhoto{}, telegram: map[uuid.UUID]string{}}
}

func (f *fakeStore) Etag(_ context.Context, id uuid.UUID) (string, error) {
	p, ok := f.photos[id]
	if !ok {
		return "", avatar.ErrNotFound
	}
	return p.ETag, nil
}

func (f *fakeStore) Image(_ context.Context, id uuid.UUID) (avatar.Photo, error) {
	f.imageCalls++
	p, ok := f.photos[id]
	if !ok {
		return avatar.Photo{}, avatar.ErrNotFound
	}
	return avatar.Photo{Data: p.Data, ETag: p.ETag}, nil
}

func (f *fakeStore) Upsert(_ context.Context, id uuid.UUID, data []byte, _, _ int, etag string) error {
	if f.upsertErr != nil {
		return f.upsertErr
	}
	f.photos[id] = storedPhoto{Data: data, ETag: etag}
	return nil
}

func (f *fakeStore) Delete(_ context.Context, id uuid.UUID) error {
	delete(f.photos, id)
	return nil
}

func (f *fakeStore) TelegramFilePath(_ context.Context, id uuid.UUID) (string, error) {
	return f.telegram[id], nil
}

func newTestService(store *fakeStore) *avatar.Service {
	return avatar.NewServiceWithStore(store, testSecret)
}

func solidPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{G: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// pngHeader is a PNG signature and an IHDR chunk of the given size and nothing else.
func pngHeader(t *testing.T, w, h uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 2
	var word [4]byte
	binary.BigEndian.PutUint32(word[:], uint32(len(ihdr)))
	buf.Write(word[:])
	chunk := append([]byte("IHDR"), ihdr...)
	buf.Write(chunk)
	binary.BigEndian.PutUint32(word[:], crc32.ChecksumIEEE(chunk))
	buf.Write(word[:])
	return buf.Bytes()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// telegramClient answers every file request with status and body and records the URLs.
func telegramClient(status int, body string, seen *[]string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		*seen = append(*seen, r.URL.String())
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    r,
		}, nil
	})}
}

func avatarEcho(t *testing.T, store *fakeStore, client *http.Client) *echo.Echo {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	e.Use(middleware.BodyLimitWithConfig(middleware.BodyLimitConfig{Skipper: SkipGlobalBodyLimit, Limit: "1M"}))
	e.PUT("/other", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) })
	NewHandlers(newTestService(store), testSecret, testBotToken, client).Mount(e)
	return e
}

func bearer(t *testing.T, userID uuid.UUID) string {
	t.Helper()
	claims := jwt.RegisteredClaims{
		Issuer:    auth.Issuer,
		Subject:   userID.String(),
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return "Bearer " + token
}

func serve(e *echo.Echo, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func errorBody(t *testing.T, rec *httptest.ResponseRecorder) httpx.ErrorBody {
	t.Helper()
	var body httpx.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body
}

func putAvatar(e *echo.Echo, authz, contentType string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, "/client/avatar", body)
	if contentType != "" {
		req.Header.Set(echo.HeaderContentType, contentType)
	}
	if authz != "" {
		req.Header.Set(echo.HeaderAuthorization, authz)
	}
	return serve(e, req)
}

// signedQuery is a valid exp and sig for the user, taken from a URL the package built.
func signedQuery(t *testing.T, user uuid.UUID) string {
	t.Helper()
	u, err := url.Parse(avatar.BuildURL(user, "photos/x.jpg", "", testSecret))
	if err != nil {
		t.Fatalf("parse built url: %v", err)
	}
	q := u.Query()
	return "exp=" + q.Get("exp") + "&sig=" + q.Get("sig")
}

// --- upload ---

func TestPut_requiresAToken(t *testing.T) {
	e := avatarEcho(t, newFakeStore(), nil)
	body := solidPNG(t, 10, 10)
	if rec := putAvatar(e, "", "image/png", bytes.NewReader(body)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("PUT: status = %d, want 401", rec.Code)
	}
	req := httptest.NewRequest(http.MethodDelete, "/client/avatar", nil)
	if rec := serve(e, req); rec.Code != http.StatusUnauthorized {
		t.Fatalf("DELETE: status = %d, want 401", rec.Code)
	}
}

func TestPut_storesThePhotoAndAnswersWithTheURL(t *testing.T) {
	store := newFakeStore()
	e := avatarEcho(t, store, nil)
	user := uuid.New()

	rec := putAvatar(e, bearer(t, user), "image/png", bytes.NewReader(solidPNG(t, 300, 200)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var got struct {
		AvatarURL string `json:"avatar_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.HasPrefix(got.AvatarURL, "/users/"+user.String()+"/avatar?exp=") {
		t.Fatalf("avatar_url = %q", got.AvatarURL)
	}
	if _, ok := store.photos[user]; !ok {
		t.Fatal("photo not stored for the token's user")
	}
}

func TestPut_rejectsWhatIsNotAPhoto(t *testing.T) {
	e := avatarEcho(t, newFakeStore(), nil)
	user := bearer(t, uuid.New())
	png := solidPNG(t, 10, 10)

	cases := []struct {
		name, contentType string
		body              []byte
		wantStatus        int
	}{
		{"gif type", "image/gif", png, http.StatusUnsupportedMediaType},
		{"no type", "", png, http.StatusUnsupportedMediaType},
		{"type and bytes differ", "image/jpeg", png, http.StatusBadRequest},
		{"corrupt", "image/png", png[:len(png)/2], http.StatusBadRequest},
		{"empty body", "image/png", nil, http.StatusBadRequest},
		{"too wide", "image/png", pngHeader(t, 2049, 10), http.StatusBadRequest},
	}
	for _, tc := range cases {
		rec := putAvatar(e, user, tc.contentType, bytes.NewReader(tc.body))
		if rec.Code != tc.wantStatus {
			t.Errorf("%s: status = %d, want %d (%s)", tc.name, rec.Code, tc.wantStatus, rec.Body)
			continue
		}
		if body := errorBody(t, rec); body.Code == "" || body.Message == "" {
			t.Errorf("%s: error body = %+v, want code and message", tc.name, body)
		}
	}
}

func TestPut_bodyOverFiveMiBIs413AndTheGlobalLimitDoesNotApply(t *testing.T) {
	e := avatarEcho(t, newFakeStore(), nil)
	user := bearer(t, uuid.New())

	// Known length.
	rec := putAvatar(e, user, "image/png", bytes.NewReader(bytes.Repeat([]byte{0}, 5<<20+1)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("5 MiB + 1: status = %d, want 413", rec.Code)
	}
	// Unknown length (chunked): the reader hits the limit while the service reads.
	req := httptest.NewRequest(http.MethodPut, "/client/avatar", io.MultiReader(bytes.NewReader(bytes.Repeat([]byte{0}, 5<<20+1))))
	req.ContentLength = -1
	req.Header.Set(echo.HeaderContentType, "image/png")
	req.Header.Set(echo.HeaderAuthorization, user)
	if rec := serve(e, req); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked 5 MiB + 1: status = %d, want 413", rec.Code)
	}

	// 2 MiB is over the global 1M but within the route limit: it reaches the image check (400,
	// the zeros are not an image), not a 413.
	rec = putAvatar(e, user, "image/png", bytes.NewReader(bytes.Repeat([]byte{0}, 2<<20)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("2 MiB: status = %d, want 400 from the image check", rec.Code)
	}

	// The global limit still holds everywhere else.
	other := httptest.NewRequest(http.MethodPut, "/other", bytes.NewReader(bytes.Repeat([]byte{0}, 2<<20)))
	if rec := serve(e, other); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("PUT /other 2 MiB: status = %d, want 413", rec.Code)
	}
}

func TestSkipGlobalBodyLimit_skipsOnlyTheMatchedPutClientAvatarRoute(t *testing.T) {
	e := echo.New()
	for _, tc := range []struct {
		method, path, routePath string
		want                    bool
	}{
		{http.MethodPut, "/client/avatar", "/client/avatar", true},
		{http.MethodPost, "/client/avatar", "/client/avatar", false},
		{http.MethodDelete, "/client/avatar", "/client/avatar", false},
		{http.MethodPut, "/client/avatar/", "/client/avatar/", false},
		{http.MethodPut, "/client/avatars", "/client/avatars", false},
		{http.MethodPut, "/client/stickers/2026-12-09", "/client/stickers/:date", false},
		{http.MethodPut, "/other", "/other", false},
		// The URL looks like the upload but no such route matched.
		{http.MethodPut, "/client/avatar", "", false},
		{http.MethodPut, "/client/avatar", "/*", false},
	} {
		c := e.NewContext(httptest.NewRequest(tc.method, tc.path, nil), httptest.NewRecorder())
		c.SetPath(tc.routePath)
		if got := SkipGlobalBodyLimit(c); got != tc.want {
			t.Errorf("%s %s (route %q): skip = %v, want %v", tc.method, tc.path, tc.routePath, got, tc.want)
		}
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestPut_aBodyThatCannotBeReadIs400NotAServerError(t *testing.T) {
	e := avatarEcho(t, newFakeStore(), nil)
	user := bearer(t, uuid.New())
	for name, err := range map[string]error{
		"unexpected EOF": io.ErrUnexpectedEOF,
		"timeout":        context.DeadlineExceeded,
		"closed":         io.ErrClosedPipe,
	} {
		req := httptest.NewRequest(http.MethodPut, "/client/avatar", errReader{err})
		req.ContentLength = -1
		req.Header.Set(echo.HeaderContentType, "image/png")
		req.Header.Set(echo.HeaderAuthorization, user)
		rec := serve(e, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", name, rec.Code, rec.Body)
			continue
		}
		if got := errorBody(t, rec).Code; got != "bad_request" {
			t.Errorf("%s: code = %q, want bad_request", name, got)
		}
	}
}

func TestPut_aCancelledRequestIs400(t *testing.T) {
	e := avatarEcho(t, newFakeStore(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPut, "/client/avatar", bytes.NewReader(solidPNG(t, 10, 10))).WithContext(ctx)
	req.Header.Set(echo.HeaderContentType, "image/png")
	req.Header.Set(echo.HeaderAuthorization, bearer(t, uuid.New()))
	if rec := serve(e, req); rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
}

func TestPut_jpgAliasIsAccepted(t *testing.T) {
	store := newFakeStore()
	e := avatarEcho(t, store, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 20, 20)), nil); err != nil {
		t.Fatal(err)
	}
	user := uuid.New()
	if rec := putAvatar(e, bearer(t, user), "image/jpg", &buf); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	if _, ok := store.photos[user]; !ok {
		t.Fatal("not stored")
	}
}

func TestGet_responsesCarryNosniff(t *testing.T) {
	store := newFakeStore()
	var seen []string
	e := avatarEcho(t, store, telegramClient(http.StatusOK, "tg-bytes", &seen))
	uploaded, _, etag := uploadedFixture(store)
	tgUser := uuid.New()
	store.telegram[tgUser] = "photos/tg.jpg"

	for name, rec := range map[string]*httptest.ResponseRecorder{
		"uploaded 200": getAvatar(e, "/users/"+uploaded.String()+"/avatar", signedQuery(t, uploaded), nil),
		"uploaded 304": getAvatar(e, "/users/"+uploaded.String()+"/avatar", signedQuery(t, uploaded), http.Header{"If-None-Match": {`"` + etag + `"`}}),
		"telegram":     getAvatar(e, "/users/"+tgUser.String()+"/avatar", signedQuery(t, tgUser), nil),
	} {
		if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
			t.Errorf("%s: status = %d", name, rec.Code)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, want nosniff", name, got)
		}
	}
}

func TestPut_userGoneIs404(t *testing.T) {
	store := newFakeStore()
	store.upsertErr = avatar.ErrUserNotFound
	e := avatarEcho(t, store, nil)
	rec := putAvatar(e, bearer(t, uuid.New()), "image/png", bytes.NewReader(solidPNG(t, 10, 10)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if got := errorBody(t, rec).Code; got != httpx.CodeUserNotFound {
		t.Fatalf("code = %q, want %q", got, httpx.CodeUserNotFound)
	}
}

func TestPut_storeFailureIs500WithoutTheCause(t *testing.T) {
	store := newFakeStore()
	store.upsertErr = io.ErrClosedPipe
	e := avatarEcho(t, store, nil)
	rec := putAvatar(e, bearer(t, uuid.New()), "image/png", bytes.NewReader(solidPNG(t, 10, 10)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), io.ErrClosedPipe.Error()) {
		t.Fatalf("the cause leaked into the body: %s", rec.Body)
	}
}

func TestDelete_is204WithOrWithoutAPhoto(t *testing.T) {
	store := newFakeStore()
	e := avatarEcho(t, store, nil)
	user := uuid.New()
	store.photos[user] = storedPhoto{Data: []byte{1}, ETag: "e"}
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodDelete, "/client/avatar", nil)
		req.Header.Set(echo.HeaderAuthorization, bearer(t, user))
		if rec := serve(e, req); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE %d: status = %d, want 204", i, rec.Code)
		}
	}
	if len(store.photos) != 0 {
		t.Fatal("photo not removed")
	}
}

// --- serving ---

func getAvatar(e *echo.Echo, path, query string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path+"?"+query, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	return serve(e, req)
}

func uploadedFixture(store *fakeStore) (uuid.UUID, []byte, string) {
	user := uuid.New()
	data := []byte("\xff\xd8jpeg-bytes")
	etag := "0123456789abcdef0123456789abcdef"
	store.photos[user] = storedPhoto{Data: data, ETag: etag}
	return user, data, etag
}

func TestGet_servesTheUploadedPhoto(t *testing.T) {
	store := newFakeStore()
	var seen []string
	e := avatarEcho(t, store, telegramClient(http.StatusOK, "tg", &seen))
	user, data, etag := uploadedFixture(store)
	store.telegram[user] = "photos/tg.jpg" // the uploaded photo wins

	rec := getAvatar(e, "/users/"+user.String()+"/avatar", signedQuery(t, user), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	if !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatal("body is not the stored image")
	}
	h := rec.Header()
	if h.Get("Content-Type") != "image/jpeg" {
		t.Errorf("Content-Type = %q", h.Get("Content-Type"))
	}
	if h.Get("ETag") != `"`+etag+`"` {
		t.Errorf("ETag = %q, want the quoted etag", h.Get("ETag"))
	}
	if h.Get("Cache-Control") != "private, max-age=86400" {
		t.Errorf("Cache-Control = %q", h.Get("Cache-Control"))
	}
	if len(seen) != 0 {
		t.Errorf("Telegram was called %v although a photo was uploaded", seen)
	}
}

func TestGet_conditionalRequestAnswers304WithoutLoadingTheImage(t *testing.T) {
	store := newFakeStore()
	e := avatarEcho(t, store, nil)
	user, _, etag := uploadedFixture(store)
	path := "/users/" + user.String() + "/avatar"

	for _, inm := range []string{`"` + etag + `"`, `W/"` + etag + `"`, `"other", "` + etag + `"`, "*"} {
		store.imageCalls = 0
		rec := getAvatar(e, path, signedQuery(t, user), http.Header{"If-None-Match": {inm}})
		if rec.Code != http.StatusNotModified {
			t.Errorf("If-None-Match %q: status = %d, want 304", inm, rec.Code)
			continue
		}
		if rec.Body.Len() != 0 {
			t.Errorf("If-None-Match %q: 304 has a body", inm)
		}
		if rec.Header().Get("ETag") != `"`+etag+`"` || rec.Header().Get("Cache-Control") != "private, max-age=86400" {
			t.Errorf("If-None-Match %q: 304 headers = %v", inm, rec.Header())
		}
		if store.imageCalls != 0 {
			t.Errorf("If-None-Match %q: the image was loaded for a 304", inm)
		}
	}

	rec := getAvatar(e, path, signedQuery(t, user), http.Header{"If-None-Match": {`"stale"`}})
	if rec.Code != http.StatusOK {
		t.Fatalf("a stale validator: status = %d, want 200", rec.Code)
	}
}

func TestGet_telegramFallbackWhenNothingWasUploaded(t *testing.T) {
	store := newFakeStore()
	var seen []string
	e := avatarEcho(t, store, telegramClient(http.StatusOK, "tg-bytes", &seen))
	user := uuid.New()
	store.telegram[user] = "photos/tg.jpg"

	rec := getAvatar(e, "/users/"+user.String()+"/avatar", signedQuery(t, user), nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "tg-bytes" {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body)
	}
	if rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("Cache-Control") != "private, max-age=3600" {
		t.Fatalf("headers = %v, want the Telegram stream headers", rec.Header())
	}
	if len(seen) != 1 || !strings.Contains(seen[0], "/file/bot"+testBotToken+"/photos/tg.jpg") {
		t.Fatalf("telegram requests = %v", seen)
	}
}

func TestGet_notFoundAndUpstreamErrors(t *testing.T) {
	user := uuid.New()
	path := "/users/" + user.String() + "/avatar"

	store := newFakeStore()
	if rec := getAvatar(avatarEcho(t, store, nil), path, signedQuery(t, user), nil); rec.Code != http.StatusNotFound {
		t.Errorf("no photo at all: status = %d, want 404", rec.Code)
	}

	store.telegram[user] = "photos/tg.jpg"
	var seen []string
	if rec := getAvatar(avatarEcho(t, store, telegramClient(http.StatusNotFound, "", &seen)), path, signedQuery(t, user), nil); rec.Code != http.StatusNotFound {
		t.Errorf("Telegram 404: status = %d, want 404", rec.Code)
	}
	if rec := getAvatar(avatarEcho(t, store, telegramClient(http.StatusInternalServerError, "", &seen)), path, signedQuery(t, user), nil); rec.Code != http.StatusBadGateway {
		t.Errorf("Telegram 500: status = %d, want 502", rec.Code)
	}

	// A bot without a token cannot reach Telegram.
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	NewHandlers(newTestService(store), testSecret, "", nil).Mount(e)
	if rec := getAvatar(e, path, signedQuery(t, user), nil); rec.Code != http.StatusNotFound {
		t.Errorf("no bot token: status = %d, want 404", rec.Code)
	}
}

func TestGet_rejectsBadIDsAndSignatures(t *testing.T) {
	store := newFakeStore()
	e := avatarEcho(t, store, nil)
	user, _, _ := uploadedFixture(store)
	other := uuid.New()
	expired := time.Now().Add(-time.Hour).Unix()

	for _, tc := range []struct {
		name, path, query string
		want              int
	}{
		{"bad uuid", "/users/not-a-uuid/avatar", "exp=1&sig=x", http.StatusBadRequest},
		{"bad uuid, old path", "/trainer/clients/not-a-uuid/avatar", "exp=1&sig=x", http.StatusBadRequest},
		{"bad signature", "/users/" + user.String() + "/avatar", "exp=1&sig=bad", http.StatusUnauthorized},
		{"no query", "/users/" + user.String() + "/avatar", "", http.StatusUnauthorized},
		{"exp is not a number", "/users/" + user.String() + "/avatar", "exp=soon&sig=x", http.StatusUnauthorized},
		{"expired", "/users/" + user.String() + "/avatar", "exp=" + strconv.FormatInt(expired, 10) + "&sig=" + strings.Repeat("0", 64), http.StatusUnauthorized},
		{"another user's signature", "/users/" + user.String() + "/avatar", signedQuery(t, other), http.StatusUnauthorized},
	} {
		if rec := getAvatar(e, tc.path, tc.query, nil); rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}

func TestGet_theSameSignatureWorksOnBothPathsAndVIsIgnored(t *testing.T) {
	store := newFakeStore()
	e := avatarEcho(t, store, nil)
	user, data, _ := uploadedFixture(store)
	q := signedQuery(t, user)

	for _, path := range []string{"/users/" + user.String() + "/avatar", "/trainer/clients/" + user.String() + "/avatar"} {
		for _, extra := range []string{"", "&v=0123456789abcdef", "&v=anything-at-all"} {
			rec := getAvatar(e, path, q+extra, nil)
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), data) {
				t.Errorf("%s ?%s: status = %d", path, extra, rec.Code)
			}
		}
	}
}

func TestGet_aURLIssuedBeforeTheDeployStillWorks(t *testing.T) {
	store := newFakeStore()
	var seen []string
	e := avatarEcho(t, store, telegramClient(http.StatusOK, "tg-bytes", &seen))
	user := uuid.New()
	store.telegram[user] = "photos/tg.jpg"

	// The old format: /trainer/clients/{id}/avatar?exp=&sig=, no v.
	rec := getAvatar(e, "/trainer/clients/"+user.String()+"/avatar", signedQuery(t, user), nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "tg-bytes" {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body)
	}
}

func TestEtagMatches(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   bool
	}{
		{"", false},
		{`"abc"`, true},
		{`W/"abc"`, true},
		{`"x","abc"`, true},
		{`"x" , W/"abc"`, true},
		{"*", true},
		{`"abcd"`, false},
		{`abc`, false},
		{`"ab"`, false},
	} {
		if got := etagMatches(tc.header, "abc"); got != tc.want {
			t.Errorf("etagMatches(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}
