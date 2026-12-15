package trainerclient_test

import (
	"context"
	"testing"

	"mentorix-backend/internal/trainerclient"
)

type stubPhotos struct {
	path string
	ok   bool
	err  error
}

func (s stubPhotos) ProfilePhotoFilePath(context.Context, string) (string, bool, error) {
	return s.path, s.ok, s.err
}

func TestService_WithAvatarSupport(t *testing.T) {
	svc := trainerclient.NewService(nil, nil, trainerclient.InviteSettings{}, trainerclient.NewMemoryActiveTrainerStore(), nil,
		trainerclient.WithAvatarSupport("test-jwt-secret-at-least-32-chars-long", stubPhotos{path: "photos/a.jpg", ok: true}),
	)
	if svc == nil {
		t.Fatal("expected a service")
	}
}
