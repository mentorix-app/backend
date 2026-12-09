//go:build integration

package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"mentorix-backend/internal/clientsticker"
)

func stickerDate(t *testing.T, raw string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return d
}

func TestClientStickerStore_upsertCreatesThenReplacesKeepingCreatedAt(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := clientsticker.NewStore(pool)
	user := newTrainer(t, pool, "sticker-upsert@test.com", "")
	day := stickerDate(t, "2026-12-09")

	first, err := store.Upsert(ctx, user, day, "run", "sky", "5k")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if first.Date != "2026-12-09" || first.Icon != "run" || first.Color != "sky" || first.Text != "5k" {
		t.Fatalf("created = %+v", first)
	}
	if first.CreatedAt.IsZero() || first.CreatedAt.Location() != time.UTC {
		t.Fatalf("created_at = %v", first.CreatedAt)
	}

	second, err := store.Upsert(ctx, user, day, "gym", "pink", "legs")
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if second.Icon != "gym" || second.Color != "pink" || second.Text != "legs" {
		t.Fatalf("replaced = %+v", second)
	}
	if !second.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("created_at changed: %v -> %v", first.CreatedAt, second.CreatedAt)
	}
	if !second.ModifiedAt.After(first.ModifiedAt) {
		t.Fatalf("modified_at did not advance: %v -> %v", first.ModifiedAt, second.ModifiedAt)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mentorix.client_day_stickers WHERE user_id = $1`, user).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows = %d, err = %v, want one", rows, err)
	}
}

func TestClientStickerStore_listIsInclusiveAscendingAndPerUser(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := clientsticker.NewStore(pool)
	user := newTrainer(t, pool, "sticker-list@test.com", "")
	other := newTrainer(t, pool, "sticker-list-other@test.com", "")

	for _, d := range []string{"2026-12-12", "2026-12-10", "2026-12-09", "2026-12-14", "2026-12-08"} {
		if _, err := store.Upsert(ctx, user, stickerDate(t, d), "run", "sky", "mine "+d); err != nil {
			t.Fatalf("seed %s: %v", d, err)
		}
	}
	if _, err := store.Upsert(ctx, other, stickerDate(t, "2026-12-10"), "gym", "pink", "not mine"); err != nil {
		t.Fatalf("seed other: %v", err)
	}

	got, err := store.List(ctx, user, stickerDate(t, "2026-12-09"), stickerDate(t, "2026-12-12"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var dates []string
	for _, s := range got {
		dates = append(dates, s.Date)
		if !strings.HasPrefix(s.Text, "mine ") {
			t.Fatalf("another user's sticker in the list: %+v", s)
		}
	}
	if want := "2026-12-09,2026-12-10,2026-12-12"; strings.Join(dates, ",") != want {
		t.Fatalf("dates = %v, want %s", dates, want)
	}

	empty, err := store.List(ctx, user, stickerDate(t, "2030-01-01"), stickerDate(t, "2030-01-31"))
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty range = %#v, err = %v, want a non-nil empty slice", empty, err)
	}
}

func TestClientStickerStore_deleteIsScopedAndIdempotent(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := clientsticker.NewStore(pool)
	user := newTrainer(t, pool, "sticker-delete@test.com", "")
	other := newTrainer(t, pool, "sticker-delete-other@test.com", "")
	day := stickerDate(t, "2026-12-09")

	if err := store.Delete(ctx, user, day); err != nil {
		t.Fatalf("delete of an absent sticker: %v", err)
	}
	for _, u := range []uuid.UUID{user, other} {
		if _, err := store.Upsert(ctx, u, day, "run", "sky", "x"); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if err := store.Delete(ctx, user, day); err != nil {
		t.Fatalf("delete: %v", err)
	}
	mine, _ := store.List(ctx, user, day, day)
	theirs, _ := store.List(ctx, other, day, day)
	if len(mine) != 0 || len(theirs) != 1 {
		t.Fatalf("after delete mine = %d, other's = %d, want 0 and 1", len(mine), len(theirs))
	}
}

func TestClientStickerTable_textCheckAndCascade(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	user := newTrainer(t, pool, "sticker-check@test.com", "")

	def := constraintDef(t, pool, "client_day_stickers_text_check")
	if !strings.Contains(def, "char_length") || !strings.Contains(def, "btrim") || !strings.Contains(def, "200") {
		t.Fatalf("text CHECK = %q", def)
	}
	insert := func(text string) error {
		_, err := pool.Exec(ctx, `
INSERT INTO mentorix.client_day_stickers (user_id, sticker_date, icon, color, text)
VALUES ($1, '2026-12-09', 'run', 'sky', $2)
ON CONFLICT (user_id, sticker_date) DO UPDATE SET text = EXCLUDED.text`, user, text)
		return err
	}
	for name, text := range map[string]string{
		"empty":           "",
		"whitespace only": " \t\r\n ",
		"201 characters":  strings.Repeat("a", 201),
	} {
		if err := insert(text); err == nil {
			t.Errorf("%s: the CHECK accepted %q", name, text)
		}
	}
	if err := insert(strings.Repeat("\U0001F3C3", 200)); err != nil {
		t.Errorf("200 emoji refused: %v", err)
	}

	if _, err := pool.Exec(ctx, `DELETE FROM mentorix.users WHERE id = $1`, user); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mentorix.client_day_stickers WHERE user_id = $1`, user).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("stickers after the user is gone = %d, err = %v", rows, err)
	}
}

func TestClientStickerStore_upsertForAMissingUserIsErrUserNotFound(t *testing.T) {
	pool := NewPool(t)
	store := clientsticker.NewStore(pool)
	_, err := store.Upsert(context.Background(), uuid.New(), stickerDate(t, "2026-12-09"), "run", "sky", "x")
	if !errors.Is(err, clientsticker.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound", err)
	}
}
