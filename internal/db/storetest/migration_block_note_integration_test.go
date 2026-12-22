//go:build integration

package storetest

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/program"
)

// stepMigrationErr is stepMigration for a step that may fail.
func stepMigrationErr(t *testing.T, connStr string, n int) error {
	t.Helper()
	m, err := migrate.New(fmt.Sprintf("file://%s", filepath.Join(repoRoot(t), "db", "migrations")), connStr)
	if err != nil {
		t.Fatalf("migrate new: %v", err)
	}
	defer func() {
		if srcErr, dbErr := m.Close(); srcErr != nil || dbErr != nil {
			t.Logf("migrate close: source %v, db %v", srcErr, dbErr)
		}
	}()
	return m.Steps(n)
}

// constraintDef returns the definition of a constraint, or "" when it does not exist.
func constraintDef(t *testing.T, pool *pgxpool.Pool, name string) string {
	t.Helper()
	var def string
	err := pool.QueryRow(context.Background(),
		`SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = $1`, name).Scan(&def)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("constraint %s: %v", name, err)
	}
	return def
}

var noteBlockTables = []string{"program_week_day_blocks", "program_version_week_day_blocks"}

func TestMigration37_acceptsNotesInBothTrees(t *testing.T) {
	pool, _ := NewPoolWithURL(t)
	for _, table := range noteBlockTables {
		if def := constraintDef(t, pool, table+"_block_type_check"); !strings.Contains(def, "'note'") || !strings.Contains(def, "'weightlifting'") {
			t.Fatalf("%s block_type CHECK = %s, want the 12 old values and note", table, def)
		}
		if def := constraintDef(t, pool, table+"_note_instruction_check"); def == "" {
			t.Fatalf("%s has no note instruction CHECK", table)
		}
	}
}

// TestMigration37_downRefusesWhileNotesExist pins that the down fails closed and changes nothing.
func TestMigration37_downRefusesWhileNotesExist(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	ctx := context.Background()
	store := program.NewStore(pool)
	trainer, _ := seedTrainerAndExercise(t, pool, "migration-37-refuse")
	draft, err := store.CreateDraft(ctx, trainer)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := createNoteBlockStore(ctx, store, trainer, draft.ID, draft.Weeks[0].ID, draft.Weeks[0].Days[0].ID, "Rest", 0); err != nil {
		t.Fatalf("create note: %v", err)
	}

	// Leave versions 40, 39 and 38 first, so the step below is the down of 37.
	stepMigration(t, connStr, -3)
	err = stepMigrationErr(t, connStr, -1)
	if err == nil || !strings.Contains(err.Error(), "note blocks exist") {
		t.Fatalf("down error = %v, want a refusal that names the note blocks", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mentorix.program_week_day_blocks WHERE block_type = 'note'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("notes after the refused down = %d, %v, want 1", n, err)
	}
	for _, table := range noteBlockTables {
		if def := constraintDef(t, pool, table+"_block_type_check"); !strings.Contains(def, "'note'") {
			t.Fatalf("%s CHECK = %s, want the refused down to leave note allowed", table, def)
		}
	}
}

func TestMigration37_downRestoresTheTwelveValueCheck(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)

	stepMigration(t, connStr, -4)
	for _, table := range noteBlockTables {
		if def := constraintDef(t, pool, table+"_block_type_check"); def == "" || strings.Contains(def, "'note'") {
			t.Fatalf("%s CHECK after down = %q, want the 12 values without note", table, def)
		}
		if def := constraintDef(t, pool, table+"_note_instruction_check"); def != "" {
			t.Fatalf("%s note instruction CHECK survived the down: %s", table, def)
		}
	}
	stepMigration(t, connStr, 4)
	for _, table := range noteBlockTables {
		if def := constraintDef(t, pool, table+"_block_type_check"); !strings.Contains(def, "'note'") {
			t.Fatalf("%s CHECK after up = %s, want note allowed", table, def)
		}
	}
}
