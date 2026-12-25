//go:build integration

package storetest

import "testing"

func TestMigration45_clientHealthUpAndDown(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	tables := func() int {
		return countRows(t, pool, `SELECT count(*) FROM information_schema.tables
			WHERE table_schema = 'mentorix' AND table_name = 'client_health_daily_metrics'`)
	}
	if n := tables(); n != 1 {
		t.Fatalf("tables = %d, want 1", n)
	}
	stepMigration(t, connStr, -1)
	if n := tables(); n != 0 {
		t.Fatalf("tables after down = %d, want 0", n)
	}
	stepMigration(t, connStr, 1)
	if n := tables(); n != 1 {
		t.Fatalf("tables after up = %d, want 1", n)
	}
}
