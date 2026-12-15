package avatar

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type storedPhoto struct {
	Data   []byte
	ETag   string
	Width  int
	Height int
}

type fakeStore struct {
	photos      map[uuid.UUID]storedPhoto
	telegram    map[uuid.UUID]string
	upsertErr   error
	deleteErr   error
	etagCalls   int
	imageCalls  int
	deleteCalls []uuid.UUID
}

func newFakeStore() *fakeStore {
	return &fakeStore{photos: map[uuid.UUID]storedPhoto{}, telegram: map[uuid.UUID]string{}}
}

func (f *fakeStore) Etag(_ context.Context, id uuid.UUID) (string, error) {
	f.etagCalls++
	p, ok := f.photos[id]
	if !ok {
		return "", ErrNotFound
	}
	return p.ETag, nil
}

func (f *fakeStore) Image(_ context.Context, id uuid.UUID) (Photo, error) {
	f.imageCalls++
	p, ok := f.photos[id]
	if !ok {
		return Photo{}, ErrNotFound
	}
	return Photo{Data: p.Data, ETag: p.ETag}, nil
}

func (f *fakeStore) Upsert(_ context.Context, id uuid.UUID, data []byte, width, height int, etag string) error {
	if f.upsertErr != nil {
		return f.upsertErr
	}
	f.photos[id] = storedPhoto{Data: data, ETag: etag, Width: width, Height: height}
	return nil
}

func (f *fakeStore) Delete(_ context.Context, id uuid.UUID) error {
	f.deleteCalls = append(f.deleteCalls, id)
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.photos, id)
	return nil
}

func (f *fakeStore) TelegramFilePath(_ context.Context, id uuid.UUID) (string, error) {
	return f.telegram[id], nil
}

func newTestService(store *fakeStore) *Service {
	return NewServiceWithStore(store, testSecret)
}

func TestService_uploadStoresTheProcessedPhotoAndReturnsASignedURL(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)
	user := uuid.New()

	got, err := svc.Upload(context.Background(), user, "image/png", bytes.NewReader(encodePNG(t, threeBands(300, 200))))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	p, ok := store.photos[user]
	if !ok {
		t.Fatal("nothing stored")
	}
	if p.Width != 512 || p.Height != 512 {
		t.Fatalf("stored size = %dx%d, want 512x512", p.Width, p.Height)
	}
	if len(p.Data) == 0 || len(p.Data) > maxJPEGBytes {
		t.Fatalf("stored %d bytes, want 1..%d", len(p.Data), maxJPEGBytes)
	}
	sum := sha256.Sum256(p.Data)
	if want := hex.EncodeToString(sum[:]); p.ETag != want {
		t.Fatalf("etag = %q, want the hex SHA-256 of the stored JPEG %q", p.ETag, want)
	}
	u := mustParse(t, got)
	if want := "/users/" + user.String() + "/avatar"; u.Path != want {
		t.Fatalf("path = %q, want %q", u.Path, want)
	}
	if v := u.Query().Get("v"); v != p.ETag[:16] {
		t.Fatalf("v = %q, want %q", v, p.ETag[:16])
	}
	if u.Query().Get("sig") == "" || u.Query().Get("exp") == "" {
		t.Fatalf("url %q is not signed", got)
	}
}

func TestService_uploadReplacesThePreviousPhoto(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)
	user := uuid.New()
	first, err := svc.Upload(context.Background(), user, "image/png", bytes.NewReader(encodePNG(t, threeBands(100, 100))))
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Upload(context.Background(), user, "image/jpeg", bytes.NewReader(encodeTestJPEG(t, topBands(100, 100))))
	if err != nil {
		t.Fatal(err)
	}
	if mustParse(t, first).Query().Get("v") == mustParse(t, second).Query().Get("v") {
		t.Fatal("a different photo must give a different v")
	}
	if len(store.photos) != 1 {
		t.Fatalf("photos = %d, want 1", len(store.photos))
	}
}

func TestService_uploadRejectsBeforeReadingOrStoring(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)
	r := &countingReader{}
	if _, err := svc.Upload(context.Background(), uuid.New(), "text/plain", r); !errors.Is(err, ErrUnsupportedMediaType) {
		t.Fatalf("error = %v, want ErrUnsupportedMediaType", err)
	}
	if r.reads != 0 {
		t.Fatalf("body was read %d times for an unsupported type", r.reads)
	}
	if _, err := svc.Upload(context.Background(), uuid.New(), "image/png", strings.NewReader("junk")); !errors.Is(err, ErrInvalidImage) {
		t.Fatalf("error = %v, want ErrInvalidImage", err)
	}
	if len(store.photos) != 0 {
		t.Fatalf("stored %d photos after rejections", len(store.photos))
	}
}

type countingReader struct{ reads int }

func (c *countingReader) Read([]byte) (int, error) {
	c.reads++
	return 0, errors.New("must not be read")
}

func TestService_uploadReadErrorIsReturned(t *testing.T) {
	boom := errors.New("connection reset")
	_, err := newTestService(newFakeStore()).Upload(context.Background(), uuid.New(), "image/png", &failingReader{err: boom})
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want the read error", err)
	}
	if errors.Is(err, ErrInvalidImage) {
		t.Fatal("a failed read is not an invalid image")
	}
	if !errors.Is(err, ErrReadBody) {
		t.Fatalf("error = %v, want ErrReadBody", err)
	}
}

type failingReader struct{ err error }

func (f *failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestService_uploadUserNotFoundPassesThrough(t *testing.T) {
	store := newFakeStore()
	store.upsertErr = ErrUserNotFound
	_, err := newTestService(store).Upload(context.Background(), uuid.New(), "image/png", bytes.NewReader(encodePNG(t, threeBands(20, 20))))
	if !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("error = %v, want ErrUserNotFound", err)
	}
}

func TestService_uploadWaitsForAFreeSlotAndHonoursCancellation(t *testing.T) {
	svc := newTestService(newFakeStore())
	for range cap(svc.sem) {
		svc.sem <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := svc.Upload(ctx, uuid.New(), "image/png", bytes.NewReader(encodePNG(t, threeBands(20, 20))))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Upload returned %v while every slot was taken", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Upload did not stop after the context was cancelled")
	}
}

func TestService_uploadReleasesItsSlot(t *testing.T) {
	svc := newTestService(newFakeStore())
	body := encodePNG(t, threeBands(20, 20))
	for i := 0; i < cap(svc.sem)+2; i++ {
		if _, err := svc.Upload(context.Background(), uuid.New(), "image/png", bytes.NewReader(body)); err != nil {
			t.Fatalf("upload %d: %v", i, err)
		}
	}
	if _, err := svc.Upload(context.Background(), uuid.New(), "image/png", strings.NewReader("junk")); err == nil {
		t.Fatal("junk accepted")
	}
	if len(svc.sem) != 0 {
		t.Fatalf("%d slots still held", len(svc.sem))
	}
}

func TestService_semaphoreHasTwoSlots(t *testing.T) {
	if got := cap(newTestService(newFakeStore()).sem); got != 2 {
		t.Fatalf("slots = %d, want 2", got)
	}
}

func TestService_deleteIsIdempotent(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)
	user := uuid.New()
	store.photos[user] = storedPhoto{Data: []byte{1}, ETag: "e"}
	for i := 0; i < 2; i++ {
		if err := svc.Delete(context.Background(), user); err != nil {
			t.Fatalf("Delete %d: %v", i, err)
		}
	}
	if len(store.photos) != 0 {
		t.Fatal("photo not removed")
	}
	store.deleteErr = errors.New("db down")
	if err := svc.Delete(context.Background(), user); err == nil {
		t.Fatal("a store failure must surface")
	}
}

// The slot is taken before the body is read, so concurrent raw bodies are bounded too.
func TestService_uploadTakesTheSlotBeforeReadingTheBody(t *testing.T) {
	svc := newTestService(newFakeStore())
	for range cap(svc.sem) {
		svc.sem <- struct{}{}
	}
	r := &countingReader{}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := svc.Upload(ctx, uuid.New(), "image/png", r)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the context error", err)
	}
	if r.reads != 0 {
		t.Fatalf("the body was read %d times while every slot was taken", r.reads)
	}
}

func TestService_uploadWithACancelledContextDoesNotRead(t *testing.T) {
	svc := newTestService(newFakeStore())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &countingReader{}
	if _, err := svc.Upload(ctx, uuid.New(), "image/png", r); !errors.Is(err, context.Canceled) || r.reads != 0 {
		t.Fatalf("error = %v, reads = %d, want context.Canceled and no read", err, r.reads)
	}
}
