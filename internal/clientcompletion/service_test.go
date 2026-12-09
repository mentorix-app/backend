package clientcompletion

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeStore struct {
	listed  []Item
	listErr error
	got     Item
	getErr  error

	listUser         uuid.UUID
	listFrom, listTo time.Time
	getUser, getID   uuid.UUID
	calls            int
}

func (f *fakeStore) List(_ context.Context, userID uuid.UUID, from, to time.Time) ([]Item, error) {
	f.calls++
	f.listUser, f.listFrom, f.listTo = userID, from, to
	return f.listed, f.listErr
}

func (f *fakeStore) Get(_ context.Context, userID, completionID uuid.UUID) (Item, error) {
	f.calls++
	f.getUser, f.getID = userID, completionID
	return f.got, f.getErr
}

func TestService_List_validation(t *testing.T) {
	const from = "2026-12-01T00:00:00Z"
	tests := []struct {
		name     string
		from, to string
		wantErr  bool
	}{
		{"valid one day", from, "2026-12-02T00:00:00Z", false},
		{"missing from", "", "2026-12-02T00:00:00Z", true},
		{"missing to", from, "", true},
		{"both missing", "", "", true},
		{"date only from", "2026-12-01", "2026-12-02T00:00:00Z", true},
		{"date only to", from, "2026-12-02", true},
		{"no zone", "2026-12-01T00:00:00", "2026-12-02T00:00:00Z", true},
		{"garbage", "yesterday", "today", true},
		{"from equals to", from, from, true},
		{"from after to", "2026-12-02T00:00:00Z", from, true},
		{"exactly 93 days", from, "2027-03-04T00:00:00Z", false},
		{"93 days and one second", from, "2027-03-04T00:00:01Z", true},
		{"offsets are compared as instants", "2026-12-01T03:00:00+03:00", "2026-12-02T00:00:00Z", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{}
			_, err := NewServiceWithStore(store).List(context.Background(), uuid.New(), tt.from, tt.to)
			if tt.wantErr {
				if !errors.Is(err, ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if store.calls != 0 {
					t.Fatalf("store called for a refused range")
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestService_List_passesUTCBoundsAndNeverReturnsNil(t *testing.T) {
	user := uuid.New()
	store := &fakeStore{}
	items, err := NewServiceWithStore(store).List(context.Background(), user, "2026-12-01T03:00:00+03:00", "2026-12-05T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if items == nil || len(items) != 0 {
		t.Fatalf("items = %#v, want an empty non-nil slice", items)
	}
	if store.listUser != user {
		t.Fatalf("user = %s", store.listUser)
	}
	if want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC); !store.listFrom.Equal(want) || store.listFrom.Location() != time.UTC {
		t.Fatalf("from = %v (%v), want %v in UTC", store.listFrom, store.listFrom.Location(), want)
	}
}

func TestService_Get(t *testing.T) {
	user, id := uuid.New(), uuid.New()
	store := &fakeStore{got: Item{CompletionID: id}}
	svc := NewServiceWithStore(store)

	got, err := svc.Get(context.Background(), user, id.String())
	if err != nil || got.CompletionID != id {
		t.Fatalf("got %+v, err %v", got, err)
	}
	if store.getUser != user || store.getID != id {
		t.Fatalf("store called with %s / %s", store.getUser, store.getID)
	}

	for _, raw := range []string{"", "nope", "123"} {
		if _, err := svc.Get(context.Background(), user, raw); !errors.Is(err, ErrValidation) {
			t.Errorf("%q: err = %v, want ErrValidation", raw, err)
		}
	}

	store.getErr = ErrNotFound
	if _, err := svc.Get(context.Background(), user, id.String()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}
