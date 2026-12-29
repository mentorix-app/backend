//go:build integration

package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/avatar"
	"mentorix-backend/internal/clientsticker"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

const (
	mergeTelegram = "tg-keepsakes"
	olderStamp    = "2026-01-02 03:04:05.123456+00"
	newerStamp    = "2026-02-03 04:05:06.654321+00"
	stickerDay    = "2026-03-04"
)

// keepsake is one of the two things a user makes in the app that must outlive a merge: the
// sticker of one day, or the uploaded photo.
type keepsake struct {
	name string
	// seed stores a row labelled by label, created a day before it was last modified, at
	// modified, so a move that rewrote any column would show.
	seed func(t *testing.T, pool *pgxpool.Pool, user uuid.UUID, label, modified string)
	// read is every column but the owner of the user's rows, "" when there is none.
	read  func(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) string
	label func(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) string
	// edit saves through the query the app uses, inside the caller's transaction.
	edit func(ctx context.Context, tx pgx.Tx, user uuid.UUID, label string) error
	// save saves through the store, as a request does.
	save         func(ctx context.Context, pool *pgxpool.Pool, user uuid.UUID, label string) error
	userNotFound error
}

func queryString(t *testing.T, pool *pgxpool.Pool, query string, args ...any) string {
	t.Helper()
	var out string
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&out); err != nil {
		t.Fatalf("query: %v", err)
	}
	return out
}

func seedStickerOn(t *testing.T, pool *pgxpool.Pool, user uuid.UUID, date, label, modified string) {
	t.Helper()
	execSQL(t, pool, "sticker", `INSERT INTO mentorix.client_day_stickers
		(user_id, sticker_date, icon, color, text, created_at, modified_at)
		VALUES ($1, $2::text::date, 'star', 'red', $3, $4::text::timestamptz - interval '1 day', $4::text::timestamptz)`,
		user, date, label, modified)
}

func keepsakes(t *testing.T) []keepsake {
	t.Helper()
	date := stickerDate(t, stickerDay)
	pgDate := pgtype.Date{Time: date, Valid: true}
	return []keepsake{
		{
			name: "sticker",
			seed: func(t *testing.T, pool *pgxpool.Pool, user uuid.UUID, label, modified string) {
				t.Helper()
				seedStickerOn(t, pool, user, stickerDay, label, modified)
			},
			read: func(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) string {
				t.Helper()
				return queryString(t, pool, `SELECT coalesce(string_agg((to_jsonb(x) - 'user_id')::text, ',' ORDER BY x.sticker_date), '')
					FROM mentorix.client_day_stickers x WHERE user_id = $1`, user)
			},
			label: func(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) string {
				t.Helper()
				return queryString(t, pool, `SELECT text FROM mentorix.client_day_stickers
					WHERE user_id = $1 AND sticker_date = $2::text::date`, user, stickerDay)
			},
			edit: func(ctx context.Context, tx pgx.Tx, user uuid.UUID, label string) error {
				_, err := sqlc.New(tx).UpsertClientDaySticker(ctx, sqlc.UpsertClientDayStickerParams{
					UserID: pgconv.ToPGUUID(user), StickerDate: pgDate, Icon: "star", Color: "red", Text: label,
				})
				return err
			},
			save: func(ctx context.Context, pool *pgxpool.Pool, user uuid.UUID, label string) error {
				_, err := clientsticker.NewStore(pool).Upsert(ctx, user, date, "star", "red", label)
				return err
			},
			userNotFound: clientsticker.ErrUserNotFound,
		},
		{
			name: "photo",
			seed: func(t *testing.T, pool *pgxpool.Pool, user uuid.UUID, label, modified string) {
				t.Helper()
				execSQL(t, pool, "photo", `INSERT INTO mentorix.user_avatars
					(user_id, content_type, image, width, height, etag, created_at, modified_at)
					VALUES ($1, 'image/jpeg', convert_to($2::text, 'UTF8'), 512, 256, $2::text,
						$3::text::timestamptz - interval '1 day', $3::text::timestamptz)`, user, label, modified)
			},
			read: func(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) string {
				t.Helper()
				return queryString(t, pool, `SELECT coalesce(string_agg((to_jsonb(x) - 'user_id')::text, ','), '')
					FROM mentorix.user_avatars x WHERE user_id = $1`, user)
			},
			label: func(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) string {
				t.Helper()
				return queryString(t, pool, `SELECT etag FROM mentorix.user_avatars WHERE user_id = $1`, user)
			},
			edit: func(ctx context.Context, tx pgx.Tx, user uuid.UUID, label string) error {
				return sqlc.New(tx).UpsertUserAvatar(ctx, sqlc.UpsertUserAvatarParams{
					UserID: pgconv.ToPGUUID(user), Image: []byte(label), Width: 512, Height: 256, Etag: label,
				})
			},
			save: func(ctx context.Context, pool *pgxpool.Pool, user uuid.UUID, label string) error {
				return avatar.NewStore(pool).Upsert(ctx, user, []byte(label), 512, 256, label)
			},
			userNotFound: avatar.ErrUserNotFound,
		},
	}
}

type mergeFixture struct {
	pool     *pgxpool.Pool
	store    *auth.Store
	bot, app uuid.UUID
}

func newMergeFixture(t *testing.T) mergeFixture {
	t.Helper()
	pool := NewPool(t)
	store := auth.NewStore(pool)
	return mergeFixture{
		pool:  pool,
		store: store,
		bot:   newClientWithIdentity(t, store, auth.ProviderTelegram, mergeTelegram, ""),
		app:   newClientWithIdentity(t, store, auth.ProviderGoogle, "g-keepsakes", ""),
	}
}

func (f mergeFixture) link(ctx context.Context) error {
	kept, err := f.store.LinkTelegram(ctx, f.app, mergeTelegram)
	if err == nil && kept != f.bot {
		return errors.New("the merge kept another account than the bot's")
	}
	return err
}

func (f mergeFixture) startLink(ctx context.Context) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f.link(ctx) }()
	return done
}

func (f mergeFixture) mustLink(t *testing.T) {
	t.Helper()
	if err := f.link(context.Background()); err != nil {
		t.Fatalf("LinkTelegram: %v", err)
	}
}

func keepsakeRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return countRows(t, pool, `SELECT (SELECT count(*) FROM mentorix.client_day_stickers)
		+ (SELECT count(*) FROM mentorix.user_avatars)`)
}

func TestTelegramLinkMerge_movesStickersAndPhoto(t *testing.T) {
	f := newMergeFixture(t)
	all := keepsakes(t)
	for _, k := range all {
		k.seed(t, f.pool, f.app, "app", olderStamp)
	}
	seedStickerOn(t, f.pool, f.app, "2026-03-05", "second day", newerStamp)
	moved := make([]string, len(all))
	for i, k := range all {
		moved[i] = k.read(t, f.pool, f.app)
	}

	f.mustLink(t)

	for i, k := range all {
		if got := k.read(t, f.pool, f.bot); got != moved[i] {
			t.Errorf("%s of the bot account = %s\nwant %s", k.name, got, moved[i])
		}
	}
	if n := keepsakeRows(t, f.pool); n != 3 {
		t.Errorf("rows = %d, want 3, none under the deleted user", n)
	}
}

// When both accounts have the row, the one modified later stays whole, and the surviving
// account's on equal times.
func TestTelegramLinkMerge_overlapKeepsTheLaterRow(t *testing.T) {
	tests := []struct {
		name                     string
		appModified, botModified string
		appStays                 bool
	}{
		{"app row is newer", newerStamp, olderStamp, true},
		{"surviving row is newer", olderStamp, newerStamp, false},
		{"equal times", olderStamp, olderStamp, false},
	}
	for _, k := range keepsakes(t) {
		for _, tt := range tests {
			t.Run(k.name+"/"+tt.name, func(t *testing.T) {
				f := newMergeFixture(t)
				k.seed(t, f.pool, f.app, "app", tt.appModified)
				k.seed(t, f.pool, f.bot, "bot", tt.botModified)
				want := k.read(t, f.pool, f.bot)
				if tt.appStays {
					want = k.read(t, f.pool, f.app)
				}

				f.mustLink(t)

				if got := k.read(t, f.pool, f.bot); got != want {
					t.Errorf("row of the bot account = %s\nwant %s", got, want)
				}
				if n := keepsakeRows(t, f.pool); n != 1 {
					t.Errorf("rows = %d, want 1", n)
				}
			})
		}
	}
}

func TestTelegramLinkMerge_refusedMovesNoStickersOrPhoto(t *testing.T) {
	tests := []struct {
		name   string
		refuse func(t *testing.T, f mergeFixture)
	}{
		{"app account is not empty", func(t *testing.T, f mergeFixture) {
			linkToNewTrainer(t, f.pool, f.store, f.app, "coach@test.com")
		}},
		// Refused by the delete of the app user, after everything has moved.
		{"app user is still referenced", func(t *testing.T, f mergeFixture) {
			execSQL(t, f.pool, "blocker table",
				`CREATE TABLE mentorix.merge_blocker (user_id uuid NOT NULL REFERENCES mentorix.users (id))`)
			execSQL(t, f.pool, "blocker row", `INSERT INTO mentorix.merge_blocker (user_id) VALUES ($1)`, f.app)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newMergeFixture(t)
			all := keepsakes(t)
			var before []string
			for _, k := range all {
				k.seed(t, f.pool, f.app, "app", newerStamp)
				k.seed(t, f.pool, f.bot, "bot", olderStamp)
				before = append(before, k.read(t, f.pool, f.app), k.read(t, f.pool, f.bot))
			}
			tt.refuse(t, f)

			err := f.link(context.Background())

			if !errors.Is(err, auth.ErrTelegramLinkConflict) {
				t.Fatalf("error = %v, want ErrTelegramLinkConflict", err)
			}
			var after []string
			for _, k := range all {
				after = append(after, k.read(t, f.pool, f.app), k.read(t, f.pool, f.bot))
			}
			for i := range before {
				if after[i] != before[i] {
					t.Errorf("row %d = %s\nwant %s", i, after[i], before[i])
				}
			}
		})
	}
}

// An edit that is being written when the merge runs is waited for, and its result is what
// the merge compares and moves.
func TestTelegramLinkMerge_editInFlightIsKept(t *testing.T) {
	for _, k := range keepsakes(t) {
		for _, side := range []string{"app account", "surviving account"} {
			t.Run(k.name+"/"+side, func(t *testing.T) {
				f := newMergeFixture(t)
				ctx := raceContext(t)
				edited := f.app
				if side == "surviving account" {
					// Without the edit the app's row would win.
					edited = f.bot
					k.seed(t, f.pool, f.app, "app", newerStamp)
				}
				k.seed(t, f.pool, edited, "before", olderStamp)
				tx := holdTx(t, f.pool)
				if err := k.edit(ctx, tx, edited, "edited"); err != nil {
					t.Fatalf("edit: %v", err)
				}

				done := f.startLink(ctx)
				waitForLockWait(t, f.pool)

				if err := finish(t, tx, done); err != nil {
					t.Fatalf("LinkTelegram: %v", err)
				}
				if got := k.label(t, f.pool, f.bot); got != "edited" {
					t.Errorf("%s of the bot account = %q, want the edit", k.name, got)
				}
			})
		}
	}
}

// An edit of the app account that arrives after the merge has taken the row waits for it,
// and is told the account is gone rather than that it was saved.
func TestTelegramLinkMerge_editAfterTheMoveIsUserNotFound(t *testing.T) {
	for _, k := range keepsakes(t) {
		t.Run(k.name, func(t *testing.T) {
			f := newMergeFixture(t)
			ctx := raceContext(t)
			k.seed(t, f.pool, f.app, "before", olderStamp)
			// The delete of the app user cascades to its sessions, so holding one stops the
			// merge after the moves.
			if err := f.store.InsertRefreshSession(ctx, f.app, []byte("hash"), time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("session: %v", err)
			}
			tx := holdTx(t, f.pool)
			mustExec(t, tx, `SELECT 1 FROM mentorix.auth_refresh_sessions WHERE user_id = $1 FOR UPDATE`, f.app)
			linkDone := f.startLink(ctx)
			waitForLockWait(t, f.pool)

			saveDone := make(chan error, 1)
			go func() { saveDone <- k.save(ctx, f.pool, f.app, "too late") }()
			if finished, err := waitForWaitersOrResult(t, f.pool, 2, saveDone); finished {
				t.Fatalf("the edit did not wait for the merge: %v", err)
			}

			if err := finish(t, tx, linkDone); err != nil {
				t.Fatalf("LinkTelegram: %v", err)
			}
			if err := receiveWithin(t, "save", saveDone); !errors.Is(err, k.userNotFound) {
				t.Errorf("save = %v, want %v", err, k.userNotFound)
			}
			if got := k.label(t, f.pool, f.bot); got != "before" {
				t.Errorf("%s of the bot account = %q, want the row from before the merge", k.name, got)
			}
		})
	}
}

// The surviving account saves, for the first time, the row the merge is about to move to it.
// Neither side may end in a deadlock, and the save, being later, is what stays.
func TestTelegramLinkMerge_firstSaveOfTheSurvivorDoesNotDeadlock(t *testing.T) {
	for _, k := range keepsakes(t) {
		t.Run(k.name, func(t *testing.T) {
			f := newMergeFixture(t)
			ctx := raceContext(t)
			k.seed(t, f.pool, f.app, "app", olderStamp)
			// Holding the app's row stops the merge with both users locked, before the move.
			tx := holdTx(t, f.pool)
			if err := k.edit(ctx, tx, f.app, "app edited"); err != nil {
				t.Fatalf("edit: %v", err)
			}
			linkDone := f.startLink(ctx)
			waitForLockWait(t, f.pool)

			saveDone := make(chan error, 1)
			go func() { saveDone <- k.save(ctx, f.pool, f.bot, "bot") }()
			saved, saveErr := waitForWaitersOrResult(t, f.pool, 2, saveDone)

			if err := finish(t, tx, linkDone); err != nil {
				t.Errorf("LinkTelegram: %v", err)
			}
			if !saved {
				saveErr = receiveWithin(t, "save", saveDone)
			}
			if saveErr != nil {
				t.Errorf("save: %v", saveErr)
			}
			if got := k.label(t, f.pool, f.bot); got != "bot" {
				t.Errorf("%s of the bot account = %q, want the later save", k.name, got)
			}
		})
	}
}
