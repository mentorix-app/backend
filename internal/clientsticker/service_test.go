package clientsticker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeStore struct {
	listed   []Sticker
	listErr  error
	upserted Sticker
	putErr   error
	delErr   error

	listUser          uuid.UUID
	listFrom, listTo  time.Time
	putUser           uuid.UUID
	putDate           time.Time
	putIcon, putColor string
	putText           string
	delUser           uuid.UUID
	delDate           time.Time
	calls             int
}

func (f *fakeStore) List(_ context.Context, userID uuid.UUID, from, to time.Time) ([]Sticker, error) {
	f.calls++
	f.listUser, f.listFrom, f.listTo = userID, from, to
	return f.listed, f.listErr
}

func (f *fakeStore) Upsert(_ context.Context, userID uuid.UUID, date time.Time, icon, color, text string) (Sticker, error) {
	f.calls++
	f.putUser, f.putDate, f.putIcon, f.putColor, f.putText = userID, date, icon, color, text
	return f.upserted, f.putErr
}

func (f *fakeStore) Delete(_ context.Context, userID uuid.UUID, date time.Time) error {
	f.calls++
	f.delUser, f.delDate = userID, date
	return f.delErr
}

// fixedNow is 2026-12-09 23:30 UTC.
var fixedNow = time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)

func newTestService(store *fakeStore) *Service {
	return NewServiceWithStore(store, WithClock(func() time.Time { return fixedNow }))
}

func TestService_Put_validation(t *testing.T) {
	user := uuid.New()
	tests := []struct {
		name    string
		date    string
		req     PutRequest
		wantErr bool
		want    string // expected stored text when valid
	}{
		{name: "valid", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "yellow", Text: "Morning 5k"}, want: "Morning 5k"},
		{name: "text is trimmed", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "yellow", Text: " \t hi \n"}, want: "hi"},
		{name: "inner line break kept", date: "2026-12-09", req: PutRequest{Icon: "gym", Color: "pink", Text: "a\nb\tc"}, want: "a\nb\tc"},
		{name: "unknown icon", date: "2026-12-09", req: PutRequest{Icon: "rocket", Color: "yellow", Text: "x"}, wantErr: true},
		{name: "empty icon", date: "2026-12-09", req: PutRequest{Icon: "", Color: "yellow", Text: "x"}, wantErr: true},
		{name: "icon wrong case", date: "2026-12-09", req: PutRequest{Icon: "Run", Color: "yellow", Text: "x"}, wantErr: true},
		{name: "unknown color", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "red", Text: "x"}, wantErr: true},
		{name: "empty color", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "", Text: "x"}, wantErr: true},
		{name: "empty text", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: ""}, wantErr: true},
		{name: "whitespace-only text", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: " \n\t "}, wantErr: true},
		{name: "text of 200 runes", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: strings.Repeat("a", 200)}, want: strings.Repeat("a", 200)},
		{name: "text of 201 runes", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: strings.Repeat("a", 201)}, wantErr: true},
		{name: "200 emoji count as 200", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: strings.Repeat("\U0001F3C3", 200)}, want: strings.Repeat("\U0001F3C3", 200)},
		{name: "201 emoji refused", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: strings.Repeat("\U0001F3C3", 201)}, wantErr: true},
		{name: "length is counted after trim", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "  " + strings.Repeat("a", 200) + "  "}, want: strings.Repeat("a", 200)},
		{name: "NUL refused", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a\x00b"}, wantErr: true},
		{name: "bell refused", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a\x07b"}, wantErr: true},
		{name: "DEL refused", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a\x7fb"}, wantErr: true},
		{name: "bidi override refused", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a‮b"}, wantErr: true},
		{name: "zero-width joiner allowed", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a‍b"}, want: "a‍b"},
		{name: "zero-width space allowed", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a\u200bb"}, want: "a\u200bb"},
		{name: "zero-width non-joiner allowed", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a\u200cb"}, want: "a\u200cb"},
		{name: "left-to-right mark refused", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a\u200eb"}, wantErr: true},
		{name: "isolate refused", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a\u2066b"}, wantErr: true},
		{name: "byte order mark refused", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a\ufeffb"}, wantErr: true},
		{name: "soft hyphen refused", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "a\u00adb"}, wantErr: true},
		{name: "only zero-width space not visible", date: "2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "​​"}, wantErr: true},
		{name: "malformed date without padding", date: "2026-1-5", req: PutRequest{Icon: "run", Color: "sky", Text: "x"}, wantErr: true},
		{name: "impossible date", date: "2026-02-30", req: PutRequest{Icon: "run", Color: "sky", Text: "x"}, wantErr: true},
		{name: "date with time", date: "2026-12-09T00:00:00Z", req: PutRequest{Icon: "run", Color: "sky", Text: "x"}, wantErr: true},
		{name: "empty date", date: "", req: PutRequest{Icon: "run", Color: "sky", Text: "x"}, wantErr: true},
		{name: "date with spaces", date: " 2026-12-09", req: PutRequest{Icon: "run", Color: "sky", Text: "x"}, wantErr: true},
		{name: "old date allowed", date: "1999-01-01", req: PutRequest{Icon: "run", Color: "sky", Text: "x"}, want: "x"},
		{name: "today plus 367 days allowed", date: "2027-12-11", req: PutRequest{Icon: "run", Color: "sky", Text: "x"}, want: "x"},
		{name: "today plus 368 days refused", date: "2027-12-12", req: PutRequest{Icon: "run", Color: "sky", Text: "x"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{upserted: Sticker{Text: "stored"}}
			svc := newTestService(store)
			got, err := svc.Put(context.Background(), user, tt.date, tt.req)
			if tt.wantErr {
				if !errors.Is(err, ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if store.calls != 0 {
					t.Fatalf("store called %d times for a refused request", store.calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("Put: %v", err)
			}
			if got.Text != "stored" {
				t.Fatalf("returned %+v, want the store row", got)
			}
			if store.putText != tt.want || store.putUser != user || store.putIcon != tt.req.Icon || store.putColor != tt.req.Color {
				t.Fatalf("store got user=%s icon=%q color=%q text=%q", store.putUser, store.putIcon, store.putColor, store.putText)
			}
			if store.putDate.Format(time.DateOnly) != tt.date {
				t.Fatalf("store date = %s, want %s", store.putDate.Format(time.DateOnly), tt.date)
			}
		})
	}
}

func TestService_Put_everyIconAndColorIsAccepted(t *testing.T) {
	icons := []string{"run", "swim", "football", "yoga", "bike", "gym", "hike", "birthday", "weight", "sleep", "target", "sparkles"}
	colors := []string{"yellow", "lime", "sky", "pink", "violet"}
	svc := newTestService(&fakeStore{})
	for _, icon := range icons {
		for _, color := range colors {
			if _, err := svc.Put(context.Background(), uuid.New(), "2026-12-09", PutRequest{Icon: icon, Color: color, Text: "x"}); err != nil {
				t.Fatalf("icon %q color %q: %v", icon, color, err)
			}
		}
	}
}

func TestService_Put_storeErrorIsNotValidation(t *testing.T) {
	boom := errors.New("db down")
	svc := newTestService(&fakeStore{putErr: boom})
	_, err := svc.Put(context.Background(), uuid.New(), "2026-12-09", PutRequest{Icon: "run", Color: "sky", Text: "x"})
	if !errors.Is(err, boom) || errors.Is(err, ErrValidation) {
		t.Fatalf("err = %v, want the store error", err)
	}
}

func TestService_List_validation(t *testing.T) {
	user := uuid.New()
	tests := []struct {
		name     string
		from, to string
		wantErr  bool
	}{
		{name: "single day", from: "2026-12-01", to: "2026-12-01"},
		{name: "93 days inclusive", from: "2026-10-01", to: "2027-01-01"},
		{name: "94 days inclusive", from: "2026-10-01", to: "2027-01-02", wantErr: true},
		{name: "93 days across a leap day", from: "2028-01-01", to: "2028-04-02"},
		{name: "94 days across a leap day", from: "2028-01-01", to: "2028-04-03", wantErr: true},
		{name: "from after to", from: "2026-12-02", to: "2026-12-01", wantErr: true},
		{name: "missing from", from: "", to: "2026-12-01", wantErr: true},
		{name: "missing to", from: "2026-12-01", to: "", wantErr: true},
		{name: "both missing", wantErr: true},
		{name: "malformed from", from: "2026-1-5", to: "2026-12-01", wantErr: true},
		{name: "malformed to", from: "2026-12-01", to: "tomorrow", wantErr: true},
		{name: "far past is fine", from: "1990-01-01", to: "1990-01-31"},
		{name: "far future is fine for reading", from: "2040-01-01", to: "2040-01-31"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{listed: []Sticker{{Text: "a"}}}
			svc := newTestService(store)
			got, err := svc.List(context.Background(), user, tt.from, tt.to)
			if tt.wantErr {
				if !errors.Is(err, ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if store.calls != 0 {
					t.Fatalf("store called for a refused request")
				}
				return
			}
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(got) != 1 || store.listUser != user {
				t.Fatalf("got %+v, store user %s", got, store.listUser)
			}
			if store.listFrom.Format(time.DateOnly) != tt.from || store.listTo.Format(time.DateOnly) != tt.to {
				t.Fatalf("store range = %s..%s", store.listFrom.Format(time.DateOnly), store.listTo.Format(time.DateOnly))
			}
		})
	}
}

func TestService_List_nilFromStoreBecomesEmptySlice(t *testing.T) {
	svc := newTestService(&fakeStore{listed: nil})
	got, err := svc.List(context.Background(), uuid.New(), "2026-12-01", "2026-12-02")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("got %#v, want an empty non-nil slice", got)
	}
}

func TestService_Delete(t *testing.T) {
	user := uuid.New()
	for _, tt := range []struct {
		name    string
		date    string
		wantErr bool
	}{
		{name: "valid", date: "2026-12-09"},
		{name: "far future is not checked", date: "2040-01-01"},
		{name: "malformed", date: "2026-1-5", wantErr: true},
		{name: "empty", date: "", wantErr: true},
		{name: "impossible", date: "2026-13-01", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{}
			err := newTestService(store).Delete(context.Background(), user, tt.date)
			if tt.wantErr {
				if !errors.Is(err, ErrValidation) || store.calls != 0 {
					t.Fatalf("err = %v, calls = %d", err, store.calls)
				}
				return
			}
			if err != nil || store.delUser != user || store.delDate.Format(time.DateOnly) != tt.date {
				t.Fatalf("err = %v, user = %s, date = %s", err, store.delUser, store.delDate)
			}
		})
	}
}

func TestService_Delete_storeError(t *testing.T) {
	boom := errors.New("db down")
	err := newTestService(&fakeStore{delErr: boom}).Delete(context.Background(), uuid.New(), "2026-12-09")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}
