package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

func TestMCPCatalogStatusSQLite(t *testing.T) {
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkMCPCatalogStatus(t, st)
}

func TestMCPCatalogStatusPostgres(t *testing.T) {
	url, ok := pgtest.Schema(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
	}
	st, err := OpenPostgres(url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkMCPCatalogStatus(t, st)
}

// checkMCPCatalogStatus: naming keys makes rows up to the bound and refreshes seen_at; due rows
// come longest overdue first, seen ones only; a success replaces the snapshot and clears the
// failures, a failure counts and keeps the last success; prune deletes the unseen.
func checkMCPCatalogStatus(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	k := func(name, version string) MCPCatalogStatusKey {
		return MCPCatalogStatusKey{Registry: "https://registry.example", Name: name, Version: version}
	}
	a, b, c := k("a/s", "1"), k("b/s", "1"), k("c/s", "1")
	n, err := st.SeeMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a, b, a}, 1000, 2)
	if err != nil || n != 2 {
		t.Fatalf("see a, b, a: %d %v", n, err)
	}
	// The bound: a third key gets no row; a known one is still refreshed.
	n, err = st.SeeMCPCatalogStatus(ctx, []MCPCatalogStatusKey{c, b}, 2000, 2)
	if err != nil || n != 0 {
		t.Fatalf("see c past the bound: %d %v", n, err)
	}
	rows, err := st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a, b, c, a})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[a].SeenAt != 1000 || rows[b].SeenAt != 2000 || rows[a].NextAt != 0 || rows[a].Snapshot != "" {
		t.Fatalf("rows %+v", rows)
	}

	if err := st.RecordMCPCatalogCheck(ctx, a, `{"status":"active"}`, 3000, 9000); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, b, "", 3000, 5000); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, b, "", 5000, 6000); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, a, "", 9000, 9500); err != nil {
		t.Fatal(err)
	}
	rows, err = st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if r := rows[a]; r.Snapshot != `{"status":"active"}` || r.CheckedAt != 3000 || r.Failures != 1 || r.AttemptAt != 9000 || r.NextAt != 9500 {
		t.Errorf("a after a success and a failure: %+v", r)
	}
	if r := rows[b]; r.Snapshot != "" || r.CheckedAt != 0 || r.Failures != 2 || r.NextAt != 6000 {
		t.Errorf("b after two failures: %+v", r)
	}
	if err := st.RecordMCPCatalogCheck(ctx, a, `{"status":"deleted"}`, 9600, 20000); err != nil {
		t.Fatal(err)
	}
	if rows, _ = st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a}); rows[a].Failures != 0 || rows[a].Snapshot != `{"status":"deleted"}` {
		t.Errorf("a after a success: %+v", rows[a])
	}

	// Due at 10000: b (next 6000) only; a is due at 20000.
	due, err := st.DueMCPCatalogStatus(ctx, 20000, 10)
	if err != nil || len(due) != 2 || due[0].Name != "b/s" || due[1].Name != "a/s" {
		t.Fatalf("due at 20000: %+v %v", due, err)
	}
	if due, _ = st.DueMCPCatalogStatus(ctx, 10000, 10); len(due) != 1 || due[0].Name != "b/s" {
		t.Errorf("due at 10000: %+v", due)
	}
	if due, _ = st.DueMCPCatalogStatus(ctx, 20000, 1); len(due) != 1 {
		t.Errorf("limit 1: %+v", due)
	}

	if n, err := st.PruneMCPCatalogStatus(ctx, 1500); err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if rows, _ = st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a, b}); len(rows) != 1 || rows[b].Name != "b/s" {
		t.Errorf("after prune: %+v", rows)
	}
	// Room again: c gets its row.
	if n, err := st.SeeMCPCatalogStatus(ctx, []MCPCatalogStatusKey{c}, 3000, 2); err != nil || n != 1 {
		t.Errorf("see c after prune: %d %v", n, err)
	}
}
