package workoutcomment

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeStore struct {
	gotClientUserID uuid.UUID
	trainerID       uuid.UUID
	trainerErr      error
	completion      CompletionInfo
	completionErr   error
	comment         Comment
	commentErr      error

	gotCompletionID uuid.UUID
	gotTrainerID    uuid.UUID
	gotText         string
}

func (f *fakeStore) TrainerIDForUser(context.Context, uuid.UUID) (uuid.UUID, error) {
	return f.trainerID, f.trainerErr
}

func (f *fakeStore) CompletionForComment(_ context.Context, completionID, trainerID, _ uuid.UUID) (CompletionInfo, error) {
	f.gotCompletionID = completionID
	f.gotTrainerID = trainerID
	return f.completion, f.completionErr
}

func (f *fakeStore) CreateComment(_ context.Context, _, _, clientUserID uuid.UUID, text string) (Comment, error) {
	f.gotClientUserID = clientUserID
	f.gotText = text
	return f.comment, f.commentErr
}

func TestService_CreateComment_validation(t *testing.T) {
	svc := NewServiceWithStore(&fakeStore{})
	tests := []struct {
		name string
		text string
	}{
		{"empty", ""},
		{"whitespace only", "   \n\t "},
		{"too long", strings.Repeat("ы", MaxCommentTextLen+1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := svc.CreateComment(context.Background(), uuid.New(), uuid.New(), uuid.New(), tt.text)
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

func TestService_CreateComment_storeErrors(t *testing.T) {
	tests := []struct {
		name  string
		store *fakeStore
		want  error
	}{
		{"not a trainer", &fakeStore{trainerErr: ErrForbidden}, ErrForbidden},
		{"completion not found", &fakeStore{completionErr: ErrCompletionNotFound}, ErrCompletionNotFound},
		{"comment exists", &fakeStore{commentErr: ErrCommentExists}, ErrCommentExists},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewServiceWithStore(tt.store)
			_, err := svc.CreateComment(context.Background(), uuid.New(), uuid.New(), uuid.New(), "text")
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestService_CreateComment_success(t *testing.T) {
	clientUserID := uuid.New()
	trainerID := uuid.New()
	completionID := uuid.New()
	store := &fakeStore{
		trainerID:  trainerID,
		completion: CompletionInfo{ID: completionID, ClientUserID: clientUserID},
		comment:    Comment{ID: uuid.New(), Text: "Отличная работа!", CreatedAt: time.Now().UTC()},
	}
	svc := NewServiceWithStore(store)

	got, err := svc.CreateComment(context.Background(), uuid.New(), clientUserID, completionID, "  Отличная работа!  ")
	if err != nil {
		t.Fatalf("CreateComment: %v", err)
	}
	if got.Text != "Отличная работа!" {
		t.Fatalf("text = %q", got.Text)
	}
	if store.gotText != "Отличная работа!" {
		t.Fatalf("stored text = %q, want trimmed", store.gotText)
	}
	if store.gotCompletionID != completionID || store.gotTrainerID != trainerID || store.gotClientUserID != clientUserID {
		t.Fatalf("store args = %v %v %v", store.gotCompletionID, store.gotTrainerID, store.gotClientUserID)
	}
}
