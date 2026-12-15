package avatar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// maxConcurrentProcessing bounds the uploads that decode and encode at the same time: a 2048 px
// image takes tens of megabytes while decoded.
const maxConcurrentProcessing = 2

type photoStore interface {
	Etag(ctx context.Context, userID uuid.UUID) (string, error)
	Image(ctx context.Context, userID uuid.UUID) (Photo, error)
	Upsert(ctx context.Context, userID uuid.UUID, image []byte, width, height int, etag string) error
	Delete(ctx context.Context, userID uuid.UUID) error
	TelegramFilePath(ctx context.Context, userID uuid.UUID) (string, error)
}

// Service processes uploads and reads and removes photos. It is safe for concurrent use.
type Service struct {
	store     photoStore
	jwtSecret string
	sem       chan struct{}
}

func NewService(pool *pgxpool.Pool, jwtSecret string) *Service {
	return NewServiceWithStore(NewStore(pool), jwtSecret)
}

func NewServiceWithStore(store photoStore, jwtSecret string) *Service {
	return &Service{store: store, jwtSecret: jwtSecret, sem: make(chan struct{}, maxConcurrentProcessing)}
}

// Upload checks, crops, scales and stores the photo from body, replacing the previous one, and
// returns the signed URL of the new photo. body must already be limited in size; a read error
// wraps ErrReadBody and the reader's own error, so the caller can tell a size limit from a bad
// image and from a client that went away.
func (s *Service) Upload(ctx context.Context, userID uuid.UUID, contentType string, body io.Reader) (string, error) {
	if _, err := declaredFormat(contentType); err != nil {
		return "", err
	}
	// The slot is held for the whole of reading, decoding and encoding, so the raw bodies in
	// memory are bounded as well as the decoded images.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	photo, err := func() (prepared, error) {
		defer func() { <-s.sem }()
		raw, err := io.ReadAll(body)
		if err != nil {
			return prepared{}, fmt.Errorf("%w: %w", ErrReadBody, err)
		}
		return prepare(contentType, raw)
	}()
	if err != nil {
		return "", err
	}

	sum := sha256.Sum256(photo.JPEG)
	etag := hex.EncodeToString(sum[:])
	if err := s.store.Upsert(ctx, userID, photo.JPEG, photo.Width, photo.Height, etag); err != nil {
		return "", err
	}
	return BuildURL(userID, "", etag, s.jwtSecret), nil
}

// Delete removes the user's uploaded photo. It succeeds when there is none, so the Telegram
// photo, if any, shows again.
func (s *Service) Delete(ctx context.Context, userID uuid.UUID) error {
	return s.store.Delete(ctx, userID)
}

// Etag returns the etag of the user's uploaded photo, or ErrNotFound.
func (s *Service) Etag(ctx context.Context, userID uuid.UUID) (string, error) {
	return s.store.Etag(ctx, userID)
}

// Image returns the user's uploaded photo, or ErrNotFound.
func (s *Service) Image(ctx context.Context, userID uuid.UUID) (Photo, error) {
	return s.store.Image(ctx, userID)
}

// TelegramFilePath returns the Telegram file path of the user's photo, "" when there is none.
func (s *Service) TelegramFilePath(ctx context.Context, userID uuid.UUID) (string, error) {
	return s.store.TelegramFilePath(ctx, userID)
}
