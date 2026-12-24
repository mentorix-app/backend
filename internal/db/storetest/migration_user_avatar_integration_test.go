//go:build integration

package storetest

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestMigration39_userAvatarConstraints(t *testing.T) {
	pool, _ := NewPoolWithURL(t)
	ctx := context.Background()
	user := newTrainer(t, pool, "migration-39-avatar@test.com", "A")

	insertSized := func(contentType string, image []byte, width, height int, etag string) error {
		_, err := pool.Exec(ctx, `
			INSERT INTO mentorix.user_avatars (user_id, content_type, image, width, height, etag)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (user_id) DO UPDATE SET content_type = EXCLUDED.content_type, image = EXCLUDED.image,
			  width = EXCLUDED.width, height = EXCLUDED.height, etag = EXCLUDED.etag`,
			user, contentType, image, width, height, etag)
		return err
	}
	insert := func(contentType string, image []byte) error {
		return insertSized(contentType, image, 512, 512, "e")
	}

	if err := insert("image/jpeg", []byte{0xff}); err != nil {
		t.Fatalf("one byte jpeg: %v", err)
	}
	if err := insert("image/jpeg", bytes.Repeat([]byte{1}, 307200)); err != nil {
		t.Fatalf("300 KiB jpeg: %v", err)
	}
	for name, tc := range map[string]struct {
		contentType string
		image       []byte
	}{
		"png":        {"image/png", []byte{1}},
		"empty":      {"image/jpeg", []byte{}},
		"over limit": {"image/jpeg", bytes.Repeat([]byte{1}, 307201)},
	} {
		if err := insert(tc.contentType, tc.image); err == nil || !strings.Contains(err.Error(), "violates check constraint") {
			t.Errorf("%s: error = %v, want a CHECK violation", name, err)
		}
	}
	for name, tc := range map[string]struct {
		width, height int
		etag, check   string
	}{
		"zero width":  {0, 512, "e", "user_avatars_size_check"},
		"zero height": {512, 0, "e", "user_avatars_size_check"},
		"negative":    {-1, 512, "e", "user_avatars_size_check"},
		"empty etag":  {512, 512, "", "user_avatars_etag_check"},
	} {
		if err := insertSized("image/jpeg", []byte{1}, tc.width, tc.height, tc.etag); err == nil || !strings.Contains(err.Error(), tc.check) {
			t.Errorf("%s: error = %v, want a violation of %s", name, err, tc.check)
		}
	}
}

func TestMigration39_avatarGoesWithTheUser(t *testing.T) {
	pool, _ := NewPoolWithURL(t)
	ctx := context.Background()
	user := newTrainer(t, pool, "migration-39-cascade@test.com", "A")
	if _, err := pool.Exec(ctx, `
		INSERT INTO mentorix.user_avatars (user_id, content_type, image, width, height, etag)
		VALUES ($1, 'image/jpeg', '\xff'::bytea, 512, 512, 'e')`, user); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM mentorix.users WHERE id = $1`, user); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mentorix.user_avatars`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("avatars after user delete = %d, %v, want 0", n, err)
	}
}

func TestMigration39_sharingColumnsDefaultToOff(t *testing.T) {
	pool, _ := NewPoolWithURL(t)
	ctx := context.Background()
	trainer := newTrainer(t, pool, "migration-39-sharing-t@test.com", "T")
	client := newTrainer(t, pool, "migration-39-sharing-c@test.com", "C")
	var trainerID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM mentorix.trainers WHERE user_id = $1`, trainer).Scan(&trainerID); err != nil {
		t.Fatalf("trainer id: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mentorix.trainer_clients (trainer_id, client_user_id) VALUES ($1, $2)`, trainerID, client); err != nil {
		t.Fatalf("link: %v", err)
	}
	var shares bool
	var modifiedNull bool
	if err := pool.QueryRow(ctx, `SELECT shares_health, sharing_modified_at IS NULL FROM mentorix.trainer_clients WHERE client_user_id = $1`, client).Scan(&shares, &modifiedNull); err != nil {
		t.Fatalf("read link: %v", err)
	}
	if shares || !modifiedNull {
		t.Fatalf("shares_health = %v, sharing_modified_at null = %v, want false and null", shares, modifiedNull)
	}
}

func TestMigration39_downDropsAndUpRestores(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	ctx := context.Background()

	stepMigration(t, connStr, -5)
	var tables, columns int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'mentorix' AND table_name = 'user_avatars'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = 'mentorix' AND table_name = 'trainer_clients' AND column_name IN ('shares_health', 'sharing_modified_at')`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if tables != 0 || columns != 0 {
		t.Fatalf("after down: tables = %d, columns = %d, want 0 and 0", tables, columns)
	}
	stepMigration(t, connStr, 5)
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'mentorix' AND table_name = 'user_avatars'`).Scan(&tables); err != nil || tables != 1 {
		t.Fatalf("after up: tables = %d, %v, want 1", tables, err)
	}
}
