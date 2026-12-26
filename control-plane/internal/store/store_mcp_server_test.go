package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

func TestMCPServerOAuthClientSQLite(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkMCPServerOAuthClient(t, st)
	t.Run("batch rollback", func(t *testing.T) { checkCreateMCPServersRollsBack(t, st) })
	t.Run("label only", func(t *testing.T) { checkLabelMCPServers(t, st) })
	t.Run("concurrent names", func(t *testing.T) { checkMCPServerConcurrentNames(t, st) })
	t.Run("tenant limit", func(t *testing.T) { checkMCPServerLimit(t, st) })
	t.Run("catalog reference", func(t *testing.T) { checkMCPServerCatalogRef(t, st) })
	t.Run("catalog adoption", func(t *testing.T) { checkMCPServerCatalogAdopt(t, st) })
	t.Run("catalog issuer confirmation", func(t *testing.T) { checkMCPServerCatalogIssuerConfirm(t, st) })
	t.Run("catalog pin generation", func(t *testing.T) { checkMCPServerCatalogPinGen(t, st) })
	t.Run("catalog issuer report", func(t *testing.T) { checkMCPServerCatalogIssuerReport(t, st) })
}

func TestMCPServerOAuthClientPostgres(t *testing.T) {
	url, ok := pgtest.Schema(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
	}
	st, err := OpenPostgres(url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkMCPServerOAuthClient(t, st)
	t.Run("batch rollback", func(t *testing.T) { checkCreateMCPServersRollsBack(t, st) })
	t.Run("label only", func(t *testing.T) { checkLabelMCPServers(t, st) })
	t.Run("concurrent names", func(t *testing.T) { checkMCPServerConcurrentNames(t, st) })
	t.Run("tenant limit", func(t *testing.T) { checkMCPServerLimit(t, st) })
	t.Run("tenant deletion lock order", func(t *testing.T) { checkMCPServerTenantDeleteOrder(t, st) })
	t.Run("catalog reference", func(t *testing.T) { checkMCPServerCatalogRef(t, st) })
	t.Run("catalog adoption", func(t *testing.T) { checkMCPServerCatalogAdopt(t, st) })
	t.Run("catalog issuer confirmation", func(t *testing.T) { checkMCPServerCatalogIssuerConfirm(t, st) })
	t.Run("catalog pin generation", func(t *testing.T) { checkMCPServerCatalogPinGen(t, st) })
	t.Run("catalog issuer report", func(t *testing.T) { checkMCPServerCatalogIssuerReport(t, st) })
}

// checkMCPServerOAuthClient checks the tenant client and OAuth definition options against each
// dialect's own migrations.
func checkMCPServerOAuthClient(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tn, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	now := NowTS()
	m := MCPServerRow{
		ID: "M1", TenantID: tn.ID, Name: "docs", Transport: "http", URL: "https://mcp.example.com/mcp",
		Targets: "sessions", TimeoutMS: 0, Enabled: true, Auth: "oauth",
		OAuthIssuer: "https://as.example.com", OAuthClientID: "af-client",
		OAuthSecretEnc: "sealed", OAuthKeyRef: "k1", OAuthScopes: "openid email",
		Elicitation: "relay", GroupLabel: "Google Workspace",
		CreatedBy: "I1", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateMCPServer(ctx, m); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.GetMCPServer(ctx, tn.ID, "M1")
	if err != nil || !ok {
		t.Fatalf("get = %v %v", ok, err)
	}
	if got.Auth != "oauth" || got.OAuthIssuer != m.OAuthIssuer || got.OAuthClientID != m.OAuthClientID ||
		got.OAuthSecretEnc != "sealed" || got.OAuthKeyRef != "k1" || got.OAuthScopes != "openid email" || got.Elicitation != "relay" || got.GroupLabel != "Google Workspace" {
		t.Fatalf("after create = %+v", got)
	}

	// Dropping to a public client clears the secret and its key.
	got.OAuthClientID, got.OAuthSecretEnc, got.OAuthKeyRef = "af-public", "", ""
	got.OAuthScopes = "https://www.googleapis.com/auth/drive.readonly openid"
	got.Elicitation, got.GroupLabel = "", "Workspace"
	if err := st.UpdateMCPServer(ctx, got); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListMCPServers(ctx, tn.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v %v", list, err)
	}
	if l := list[0]; l.OAuthIssuer != m.OAuthIssuer || l.OAuthClientID != "af-public" || l.OAuthSecretEnc != "" || l.OAuthKeyRef != "" ||
		l.OAuthScopes != "https://www.googleapis.com/auth/drive.readonly openid" || l.Elicitation != "" || l.GroupLabel != "Workspace" {
		t.Fatalf("after update = %+v", l)
	}
}

func checkCreateMCPServersRollsBack(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "batch", "Batch")
	if err != nil {
		t.Fatal(err)
	}
	first := MCPServerRow{ID: "first", TenantID: tn.ID, Name: "Google-GMAIL"}
	conflict := MCPServerRow{ID: "other", TenantID: tn.ID, Name: "google-gmail"}
	if name, err := st.CreateMCPServers(ctx, tn.ID, []MCPServerRow{first, conflict}); err != nil || name != conflict.Name {
		t.Fatalf("batch conflict: name=%q err=%v", name, err)
	}
	if rows, err := st.ListMCPServers(ctx, first.TenantID); err != nil || len(rows) != 0 {
		t.Fatalf("partial batch: %d rows, err=%v", len(rows), err)
	}
}

// A tenant holds at most MaxTenantMCPServers definitions: a single save or a batch that would go
// past it is refused whole, and one that reaches it exactly is taken.
func checkMCPServerLimit(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "limit", "Limit")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(i int) MCPServerRow {
		return MCPServerRow{ID: fmt.Sprintf("lim-%d", i), TenantID: tn.ID, Name: fmt.Sprintf("s%d", i)}
	}
	var rows []MCPServerRow
	for i := range MaxTenantMCPServers - 1 {
		rows = append(rows, mk(i))
	}
	if name, err := st.CreateMCPServers(ctx, tn.ID, rows); err != nil || name != "" {
		t.Fatalf("below the limit: name=%q err=%v", name, err)
	}
	if _, err := st.CreateMCPServers(ctx, tn.ID, []MCPServerRow{mk(1000), mk(1001)}); !errors.Is(err, ErrMCPServerLimit) {
		t.Fatalf("a batch past the limit: %v", err)
	}
	if err := st.CreateMCPServer(ctx, mk(1002)); err != nil {
		t.Fatalf("the last one under the limit: %v", err)
	}
	if err := st.CreateMCPServer(ctx, mk(1003)); !errors.Is(err, ErrMCPServerLimit) {
		t.Fatalf("one past the limit: %v", err)
	}
	if got, err := st.ListMCPServers(ctx, tn.ID); err != nil || len(got) != MaxTenantMCPServers {
		t.Fatalf("rows: %d, err=%v", len(got), err)
	}
	// Another tenant has its own count.
	other, err := st.CreateTenant(ctx, "limit-other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateMCPServer(ctx, MCPServerRow{ID: "lim-other", TenantID: other.ID, Name: "s0"}); err != nil {
		t.Fatalf("another tenant: %v", err)
	}
}

// LabelMCPServers writes the label column alone and only over rows that still match; one row that
// does not match rolls the whole set back.
func checkLabelMCPServers(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "labels", "Labels")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(id, name string) MCPServerRow {
		return MCPServerRow{ID: id, TenantID: tn.ID, Name: name, Transport: "http", URL: "https://" + name + ".example.com/mcp",
			Auth: "oauth", OAuthIssuer: "https://as.example.com", OAuthClientID: "c", Enabled: true}
	}
	a, b := mk("a", "a"), mk("b", "b")
	if name, err := st.CreateMCPServers(ctx, tn.ID, []MCPServerRow{a, b}); err != nil || name != "" {
		t.Fatalf("create: %q %v", name, err)
	}
	ta := MCPGroupLabelTarget{ID: "a", Name: "a", URL: a.URL, OAuthIssuer: "https://as.example.com", OAuthClientID: "c", Label: "G"}
	tb := MCPGroupLabelTarget{ID: "b", Name: "b", URL: b.URL, OAuthIssuer: "https://as.example.com", OAuthClientID: "c", Label: "G"}
	// b was edited meanwhile (another URL): nothing is labeled, a included.
	moved, _, _ := st.GetMCPServer(ctx, tn.ID, "b")
	moved.URL = "https://moved.example.com/mcp"
	if err := st.UpdateMCPServer(ctx, moved); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{ta, tb}); err != nil || ok {
		t.Fatalf("stale target: ok=%v err=%v", ok, err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "a"); got.GroupLabel != "" {
		t.Fatalf("a partial label was kept: %q", got.GroupLabel)
	}
	if ok, err := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{ta}); err != nil || !ok {
		t.Fatalf("label a: ok=%v err=%v", ok, err)
	}
	got, _, _ := st.GetMCPServer(ctx, tn.ID, "a")
	want := a
	// Created at revision 1; the label write raises it, so Agents re-adopt the definition.
	want.GroupLabel, want.UpdatedAt, want.Revision = "G", got.UpdatedAt, 2
	if got != want {
		t.Fatalf("more than the label changed: %+v", got)
	}
	if ok, _ := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{ta}); ok {
		t.Fatal("an already labeled row was overwritten")
	}

	// A target that already has its label is re-checked, not written: a labeled row deleted between
	// the read and the write stops the others from being labeled (c is unlabeled, d labeled then gone).
	c, d := mk("c", "c"), mk("d", "d")
	d.GroupLabel = "G"
	if name, err := st.CreateMCPServers(ctx, tn.ID, []MCPServerRow{c, d}); err != nil || name != "" {
		t.Fatalf("create c,d: %q %v", name, err)
	}
	tc := MCPGroupLabelTarget{ID: "c", Name: "c", URL: c.URL, OAuthIssuer: "https://as.example.com", OAuthClientID: "c", Label: "G"}
	td := MCPGroupLabelTarget{ID: "d", Name: "d", URL: d.URL, OAuthIssuer: "https://as.example.com", OAuthClientID: "c", Had: "G", Label: "G"}
	if ok, err := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{tc, td}); err != nil || !ok {
		t.Fatalf("labeled sibling still valid: ok=%v err=%v", ok, err)
	}
	e := mk("e", "e")
	e.GroupLabel = "G"
	if name, err := st.CreateMCPServers(ctx, tn.ID, []MCPServerRow{e}); err != nil || name != "" {
		t.Fatal(name, err)
	}
	te := MCPGroupLabelTarget{ID: "e", Name: "e", URL: e.URL, OAuthIssuer: "https://as.example.com", OAuthClientID: "c", Had: "G", Label: "G"}
	f := mk("f", "f")
	if name, err := st.CreateMCPServers(ctx, tn.ID, []MCPServerRow{f}); err != nil || name != "" {
		t.Fatal(name, err)
	}
	tf := MCPGroupLabelTarget{ID: "f", Name: "f", URL: f.URL, OAuthIssuer: "https://as.example.com", OAuthClientID: "c", Label: "G"}
	if err := st.DeleteMCPServer(ctx, tn.ID, "e"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{tf, te}); err != nil || ok {
		t.Fatalf("a vanished labeled target: ok=%v err=%v", ok, err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "f"); got.GroupLabel != "" {
		t.Fatalf("f was labeled although the snapshot was stale: %q", got.GroupLabel)
	}

	// An Absent target is a guard: a row of that name/URL/client that appeared since the read stops the
	// write (a same-run service that was not selected must stay absent).
	guard := MCPGroupLabelTarget{Absent: true, Name: "g", URL: "https://g.example.com/mcp", OAuthIssuer: "https://as.example.com", OAuthClientID: "c"}
	target := func(id string) MCPGroupLabelTarget {
		r := mk(id, id)
		if name, err := st.CreateMCPServers(ctx, tn.ID, []MCPServerRow{r}); err != nil || name != "" {
			t.Fatal(name, err)
		}
		return MCPGroupLabelTarget{ID: id, Name: id, URL: r.URL, OAuthIssuer: "https://as.example.com", OAuthClientID: "c", Label: "G"}
	}
	if ok, err := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{target("h"), guard}); err != nil || !ok {
		t.Fatalf("guard with no such row: ok=%v err=%v", ok, err)
	}
	if name, err := st.CreateMCPServers(ctx, tn.ID, []MCPServerRow{mk("g", "g")}); err != nil || name != "" {
		t.Fatal(name, err)
	}
	if ok, err := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{target("i"), guard}); err != nil || ok {
		t.Fatalf("a guarded row appeared: ok=%v err=%v", ok, err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "i"); got.GroupLabel != "" {
		t.Fatalf("i labeled despite the guard: %q", got.GroupLabel)
	}

	// KeepGroupLabel leaves whatever the database holds now: a label saved after the caller read the
	// row is not put back to the old value.
	stale, _, _ := st.GetMCPServer(ctx, tn.ID, "f")
	if ok, _ := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{tf}); !ok {
		t.Fatal("label f")
	}
	stale.Enabled, stale.KeepGroupLabel = false, true
	if err := st.UpdateMCPServer(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "f"); got.GroupLabel != "G" || got.Enabled {
		t.Fatalf("keep: label %q enabled %v", got.GroupLabel, got.Enabled)
	}
	stale.KeepGroupLabel, stale.GroupLabel = false, ""
	if err := st.UpdateMCPServer(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "f"); got.GroupLabel != "" {
		t.Fatalf("explicit clear kept %q", got.GroupLabel)
	}
}

func checkMCPServerConcurrentNames(t *testing.T, st *SQL) {
	t.Helper()
	for _, rename := range []bool{false, true} {
		slug := "create"
		if rename {
			slug = "rename"
		}
		t.Run(slug, func(t *testing.T) {
			ctx := context.Background()
			tn, err := st.CreateTenant(ctx, slug, slug)
			if err != nil {
				t.Fatal(err)
			}
			manual := MCPServerRow{ID: NewID(), TenantID: tn.ID, Name: "wiki"}
			if rename {
				if err := st.CreateMCPServer(ctx, manual); err != nil {
					t.Fatal(err)
				}
			}
			manual.Name = "Google-GMAIL"
			start := make(chan struct{})
			manualResult := make(chan error, 1)
			type result struct {
				name string
				err  error
			}
			batchResult := make(chan result, 1)
			go func() {
				<-start
				if rename {
					manualResult <- st.UpdateMCPServer(ctx, manual)
				} else {
					manualResult <- st.CreateMCPServer(ctx, manual)
				}
			}()
			go func() {
				<-start
				name, err := st.CreateMCPServers(ctx, tn.ID, []MCPServerRow{
					{ID: NewID(), Name: "google-drive"}, {ID: NewID(), Name: "google-gmail"},
				})
				batchResult <- result{name, err}
			}()
			close(start)
			merr, batch := <-manualResult, <-batchResult
			rows, err := st.ListMCPServers(ctx, tn.ID)
			if batch.err != nil || err != nil {
				t.Fatalf("batch: %v, list: %v", batch.err, err)
			}
			switch {
			case merr == nil:
				if batch.name != "google-gmail" || len(rows) != 1 || rows[0].Name != manual.Name {
					t.Fatalf("manual write won but batch was not rolled back: conflict=%q, rows=%+v", batch.name, rows)
				}
			case errors.Is(merr, ErrMCPServerNameTaken):
				want := 2
				if rename {
					want++
				}
				if batch.name != "" || len(rows) != want || rows[0].Name != "google-drive" || rows[1].Name != "google-gmail" || (rename && rows[2].Name != "wiki") {
					t.Fatalf("batch won but manual write persisted: conflict=%q, rows=%+v", batch.name, rows)
				}
			default:
				t.Fatalf("manual write: %v", merr)
			}
		})
	}
}

func checkMCPServerTenantDeleteOrder(t *testing.T, st *SQL) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tn, err := st.CreateTenant(ctx, "deleted", "Deleted")
	if err != nil {
		t.Fatal(err)
	}
	row := MCPServerRow{ID: NewID(), TenantID: tn.ID, Name: "google-gmail"}
	if err := st.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	edit, err := st.beginMCPServerWrite(ctx, tn.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer edit.Rollback()
	var pid int
	if err := edit.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- st.DeleteTenant(ctx, tn.ID) }()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		if err := st.db.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-deleted:
			t.Fatalf("tenant deletion bypassed the edit's lock: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
	// A deletion waiting on the tenant must not have locked or removed the MCP row first.
	var id string
	if err := edit.QueryRowContext(ctx, `SELECT id FROM mcp_server WHERE id=? FOR UPDATE NOWAIT`, row.ID).Scan(&id); err != nil {
		t.Fatalf("delete touched the MCP row before the edit could: %v", err)
	}
	if _, err := edit.ExecContext(ctx, `UPDATE mcp_server SET label=? WHERE tenant_id=? AND id=?`, "Edited", tn.ID, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := edit.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-deleted:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if rows, err := st.ListMCPServers(ctx, tn.ID); err != nil || len(rows) != 0 {
		t.Fatalf("deleted tenant retained %d definitions: %v", len(rows), err)
	}
}

// checkMCPServerCatalogRef checks the catalog reference columns against each dialect's own
// migrations: a create stores them, an update never takes them from the caller, and an update
// that would move the URL, the auth, the member-credential choice or the OAuth issuer is refused
// with nothing written, while metadata edits and removing the registered client still save.
func checkMCPServerCatalogRef(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "catalog-ref", "Catalog ref")
	if err != nil {
		t.Fatal(err)
	}
	ref := MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/x", Version: "1.0.0", RemoteIndex: 2,
		URL: "https://x.example/mcp", Issuer: "https://as.example/realm", NoOAuth: true, VerdictAt: "2026-12-01T00:00:00Z",
		IssuerPending: "https://as.example/other", PinGen: 1}
	row := MCPServerRow{ID: "ref-1", TenantID: tn.ID, Name: "x", Transport: "http", URL: "https://x.example/mcp",
		Auth: "oauth", OAuthIssuer: "https://as.example/realm", OAuthClientID: "c", Catalog: ref}
	if err := st.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	get := func() MCPServerCatalog {
		t.Helper()
		got, ok, err := st.GetMCPServer(ctx, tn.ID, "ref-1")
		if err != nil || !ok {
			t.Fatalf("get: %v %v", ok, err)
		}
		return got.Catalog
	}
	if got := get(); got != ref {
		t.Fatalf("stored %+v", got)
	}
	row.Label = "relabeled"
	row.Catalog = MCPServerCatalog{Registry: "https://evil.example", Issuer: "https://evil.example"}
	if err := st.UpdateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	if got := get(); got != ref {
		t.Fatalf("an update wrote or lost the reference: %+v", got)
	}
	for name, edit := range map[string]func(*MCPServerRow){
		"url":         func(r *MCPServerRow) { r.URL = "https://y.example/mcp" },
		"url bytes":   func(r *MCPServerRow) { r.URL = "https://X.example/mcp" },
		"auth":        func(r *MCPServerRow) { r.Auth = "" },
		"issuer":      func(r *MCPServerRow) { r.OAuthIssuer = "https://as.example/realm/" },
		"user secret": func(r *MCPServerRow) { r.UserSecret = !r.UserSecret },
	} {
		moved := row
		edit(&moved)
		if err := st.UpdateMCPServer(ctx, moved); !errors.Is(err, ErrMCPServerCatalogPinned) {
			t.Errorf("%s change: %v", name, err)
		}
		if got := get(); got != ref {
			t.Errorf("%s change touched the reference: %+v", name, got)
		}
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "ref-1"); got.URL != row.URL || got.Auth != "oauth" || got.OAuthIssuer != row.OAuthIssuer || got.UserSecret != row.UserSecret {
		t.Fatalf("a refused save was stored: %+v", got)
	}

	// Positive controls: metadata and the removal of the registered client are not the pin's.
	meta := row
	meta.Label, meta.Enabled, meta.Targets = "metadata", false, "session"
	if err := st.UpdateMCPServer(ctx, meta); err != nil {
		t.Fatalf("metadata save of a pinned row: %v", err)
	}
	noClient := meta
	noClient.OAuthIssuer, noClient.OAuthClientID = "", ""
	if err := st.UpdateMCPServer(ctx, noClient); err != nil {
		t.Fatalf("removing the registered client of a pinned row: %v", err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "ref-1"); got.Label != "metadata" || got.OAuthClientID != "" || got.Catalog != ref {
		t.Fatalf("allowed saves: %+v", got)
	}

	// A pin without OAuth: the member-credential choice is the pin's too.
	plainRef := MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/y", Version: "1.0.0",
		URL: "https://y.example/mcp", NoOAuth: true, PinGen: 1}
	plain := MCPServerRow{ID: "ref-2", TenantID: tn.ID, Name: "y", Transport: "http", URL: plainRef.URL, Catalog: plainRef}
	if err := st.CreateMCPServer(ctx, plain); err != nil {
		t.Fatal(err)
	}
	flipped := plain
	flipped.UserSecret = true
	if err := st.UpdateMCPServer(ctx, flipped); !errors.Is(err, ErrMCPServerCatalogPinned) {
		t.Fatalf("member-credential change of a no-OAuth pin: %v", err)
	}
	relabeled := plain
	relabeled.Label = "plain metadata"
	if err := st.UpdateMCPServer(ctx, relabeled); err != nil {
		t.Fatalf("metadata save of a no-OAuth pin: %v", err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "ref-2"); got.UserSecret || got.Label != "plain metadata" {
		t.Fatalf("no-OAuth pin after saves: %+v", got)
	}
}

// checkMCPServerCatalogAdopt checks an adoption in place against each dialect's own migrations:
// one write of the URL, auth, issuer and reference at the revision it was decided on, the limit's
// revision moved with the limit in force, and every refusal writing nothing.
func checkMCPServerCatalogAdopt(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "catalog-adopt", "Catalog adopt")
	if err != nil {
		t.Fatal(err)
	}
	ref := MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/x", Version: "1.0.0",
		URL: "https://x.example/v1", Issuer: "https://as.example/realm", IssuerPending: "https://as.example/p", PinGen: 1}
	mk := func(id, clientID string) MCPServerRow {
		row := MCPServerRow{ID: id, TenantID: tn.ID, Name: id, Transport: "http", URL: ref.URL, Enabled: true,
			Auth: "oauth", DailyCallLimit: 5, Catalog: ref}
		if clientID != "" {
			row.OAuthIssuer, row.OAuthClientID = ref.Issuer, clientID
		}
		if err := st.CreateMCPServer(ctx, row); err != nil {
			t.Fatal(err)
		}
		got, _, _ := st.GetMCPServer(ctx, tn.ID, id)
		return got
	}
	next := MCPServerCatalog{Registry: ref.Registry, Name: ref.Name, Version: "2.0.0", RemoteIndex: 1,
		URL: "https://x.example/v2", NoOAuth: true, VerdictAt: "2026-12-01T00:00:00Z", PinGen: 2}
	before := mk("a1", "")
	rev, err := st.AdoptMCPServerCatalog(ctx, MCPServerAdopt{TenantID: tn.ID, ID: "a1", Revision: before.Revision,
		URL: next.URL, Auth: "", Catalog: next, UpdatedAt: "t"})
	if err != nil {
		t.Fatal(err)
	}
	got, _, _ := st.GetMCPServer(ctx, tn.ID, "a1")
	if rev != before.Revision+1 || got.Revision != rev || got.URL != next.URL || got.Auth != "" || got.Catalog != next ||
		got.LimitRevision != rev || got.UpdatedAt != "t" {
		t.Fatalf("adopted %+v (revision %d)", got, rev)
	}
	b2 := mk("a2", "corp")
	for name, c := range map[string]struct {
		a    MCPServerAdopt
		want error
	}{
		"gone":            {MCPServerAdopt{ID: "none", Revision: 1}, ErrMCPServerNotFound},
		"saved since":     {MCPServerAdopt{ID: "a2", Revision: b2.Revision + 1, Auth: "oauth", OAuthIssuer: ref.Issuer, Catalog: ref}, ErrMCPServerChanged},
		"another entry":   {MCPServerAdopt{ID: "a2", Revision: b2.Revision, Auth: "oauth", OAuthIssuer: ref.Issuer, Catalog: MCPServerCatalog{Registry: ref.Registry, Name: "io.example/y"}}, ErrMCPServerAdoptOther},
		"client moved":    {MCPServerAdopt{ID: "a2", Revision: b2.Revision, Auth: "oauth", OAuthIssuer: ref.Issuer + "/", Catalog: ref}, ErrMCPServerAdoptClient},
		"client, no auth": {MCPServerAdopt{ID: "a2", Revision: b2.Revision, Auth: "", OAuthIssuer: ref.Issuer, Catalog: ref}, ErrMCPServerAdoptClient},
	} {
		c.a.TenantID, c.a.URL = tn.ID, "https://x.example/v3"
		if _, err := st.AdoptMCPServerCatalog(ctx, c.a); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "a2"); got.Revision != b2.Revision || got.URL != ref.URL || got.Catalog != ref {
		t.Fatalf("a refused adoption wrote %+v", got)
	}
	// Headers of either kind, set for the old address, never follow the definition to a new one.
	for id, set := range map[string]string{"h1": `headers_enc='sealed', key_ref='k'`, "h2": `user_secret=1`} {
		h := mk(id, "")
		if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_server SET auth='', `+set+` WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AdoptMCPServerCatalog(ctx, MCPServerAdopt{TenantID: tn.ID, ID: id, Revision: h.Revision,
			URL: next.URL, Catalog: next, UpdatedAt: "t"}); !errors.Is(err, ErrMCPServerAdoptHeaders) {
			t.Errorf("%s: %v", id, err)
		}
		if got, _, _ := st.GetMCPServer(ctx, tn.ID, id); got.URL != ref.URL || got.Catalog != ref {
			t.Errorf("%s: a refused adoption wrote %+v", id, got)
		}
	}
	// A client kept at its issuer: the reference moves, the client stays.
	keep := MCPServerCatalog{Registry: ref.Registry, Name: ref.Name, Version: "3.0.0", URL: "https://x.example/v3", Issuer: ref.Issuer,
		PinGen: 2}
	if _, err := st.AdoptMCPServerCatalog(ctx, MCPServerAdopt{TenantID: tn.ID, ID: "a2", Revision: b2.Revision,
		URL: keep.URL, Auth: "oauth", OAuthIssuer: ref.Issuer, Catalog: keep}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "a2"); got.OAuthClientID != "corp" || got.Catalog != keep || got.LimitRevision != b2.LimitRevision {
		t.Fatalf("%+v", got)
	}
}

// checkMCPServerCatalogIssuerConfirm checks the issuer confirmation against each dialect's own
// migrations: the pin moves to the pending issuer and the pending ends, in one write at the
// revision it was decided on, and every refusal writes nothing.
func checkMCPServerCatalogIssuerConfirm(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "catalog-issuer", "Catalog issuer")
	if err != nil {
		t.Fatal(err)
	}
	ref := MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/x", Version: "1.0.0",
		URL: "https://x.example/mcp", Issuer: "https://as.example/old", IssuerPending: "https://as.example/new", PinGen: 1}
	admin, err := st.UpsertIdentity(ctx, "issuer-admin@example.com", "issuer-admin", "")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := st.EnsureMembership(ctx, admin.ID, tn.ID, "tenant_admin")
	if err != nil {
		t.Fatal(err)
	}
	audit := func() AuditLog {
		return AuditLog{ID: NewID(), TenantID: tn.ID, ActorKind: "user", ActorID: admin.ID, Action: "mcp.catalog.issuer_confirm",
			Target: ref.Name, Detail: "d", At: NowTS()}
	}
	confirm := func(id string, revision int64, issuer string) (int64, error) {
		return st.ConfirmMCPServerCatalogIssuer(ctx, MCPServerIssuerConfirm{TenantID: tn.ID, ID: id, Revision: revision,
			Issuer: issuer, ActorID: admin.ID, UpdatedAt: "t", Audit: audit()})
	}
	mk := func(id, set string) MCPServerRow {
		if err := st.CreateMCPServer(ctx, MCPServerRow{ID: id, TenantID: tn.ID, Name: id, Transport: "http", URL: ref.URL,
			Enabled: true, Auth: "oauth", DailyCallLimit: 5, Catalog: ref}); err != nil {
			t.Fatal(err)
		}
		if set != "" {
			if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_server SET `+set+` WHERE id=?`, id); err != nil {
				t.Fatal(err)
			}
		}
		got, _, _ := st.GetMCPServer(ctx, tn.ID, id)
		return got
	}
	ok := mk("ok", "")
	before, _ := st.ListAuditByTenant(ctx, tn.ID, 100)
	rev, err := confirm("ok", ok.Revision, ref.IssuerPending)
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := st.ListAuditByTenant(ctx, tn.ID, 100); len(after) != len(before)+1 || after[0].Action != "mcp.catalog.issuer_confirm" {
		t.Fatalf("audit %d -> %d", len(before), len(after))
	}
	got, _, _ := st.GetMCPServer(ctx, tn.ID, "ok")
	want := ref
	want.Issuer, want.IssuerPending, want.PinGen = ref.IssuerPending, "", 2
	if rev != ok.Revision+1 || got.Revision != rev || got.Catalog != want || got.URL != ref.URL || got.Auth != "oauth" ||
		got.LimitRevision != ok.LimitRevision || got.UpdatedAt != "t" {
		t.Fatalf("confirmed %+v (revision %d)", got, rev)
	}
	for name, c := range map[string]struct {
		set    string
		issuer string
		rev    int64
		want   error
	}{
		"gone":              {"", ref.IssuerPending, 0, ErrMCPServerNotFound},
		"saved since":       {"", ref.IssuerPending, 1, ErrMCPServerChanged},
		"the pinned issuer": {"", ref.Issuer, 0, ErrMCPServerIssuerUnchanged},
		"plain":             {`catalog_registry=''`, ref.IssuerPending, 0, ErrMCPServerNotPinnedOAuth},
		"no OAuth pin":      {`catalog_no_oauth=1, auth=''`, ref.IssuerPending, 0, ErrMCPServerNotPinnedOAuth},
		"stale reference":   {`url='https://x.example/moved'`, ref.IssuerPending, 0, ErrMCPServerNotPinnedOAuth},
		"client old issuer": {`oauth_client_id='corp', oauth_issuer='https://as.example/old'`, ref.IssuerPending, 0, ErrMCPServerAdoptClient},
	} {
		id := "r-" + strings.ReplaceAll(name, " ", "-")
		b := mk(id, c.set)
		target := id
		if name == "gone" {
			target = "none"
		}
		if _, err := confirm(target, b.Revision+c.rev, c.issuer); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if after, _, _ := st.GetMCPServer(ctx, tn.ID, id); after.Revision != b.Revision || after.Catalog != b.Catalog {
			t.Errorf("%s: a refused confirmation wrote %+v", name, after)
		}
	}
	// The pending issuer is not read: nothing pending, or another issuer pending, the issuer named
	// is what the pin moves to.
	for _, set := range []string{`catalog_issuer_pending=''`, `catalog_issuer_pending='https://bogus.example.net'`} {
		h := mk("hint-"+strings.Fields(set)[0][len("catalog_issuer_pending="):][1:2], set)
		if _, err := confirm(h.ID, h.Revision, "https://as.example/other"); err != nil {
			t.Fatalf("%s: %v", set, err)
		}
		if got, _, _ := st.GetMCPServer(ctx, tn.ID, h.ID); got.Catalog.Issuer != "https://as.example/other" || got.Catalog.IssuerPending != "" {
			t.Fatalf("%s: %+v", set, got.Catalog)
		}
	}
	// A client at exactly the new issuer stays.
	k := mk("keep", `oauth_client_id='corp', oauth_issuer='https://as.example/new'`)
	if _, err := confirm("keep", k.Revision, ref.IssuerPending); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "keep"); got.OAuthClientID != "corp" || got.Catalog.Issuer != ref.IssuerPending {
		t.Fatalf("%+v", got)
	}

	// An audit row that cannot be written leaves the pin as it was.
	au := mk("audit", "")
	dup := audit()
	if err := st.InsertAudit(ctx, dup); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConfirmMCPServerCatalogIssuer(ctx, MCPServerIssuerConfirm{TenantID: tn.ID, ID: "audit", Revision: au.Revision,
		Issuer: ref.IssuerPending, ActorID: admin.ID, UpdatedAt: "t", Audit: dup}); err == nil {
		t.Fatal("confirmed with an audit row that could not be written")
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "audit"); got.Catalog != au.Catalog || got.Revision != au.Revision {
		t.Fatalf("the pin moved without its audit row: %+v", got)
	}

	// A demotion that commits while the confirmation waits is seen: the write is refused.
	dm := mk("demoted", "")
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE membership SET role='member' WHERE id=?`, ms.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := confirm("demoted", dm.Revision, ref.IssuerPending)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the confirmation did not wait for the demotion: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrMCPServerNotTenantAdmin) {
		t.Fatalf("after a demotion: %v", err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "demoted"); got.Catalog != dm.Catalog || got.Revision != dm.Revision {
		t.Fatalf("a demoted administrator moved the pin: %+v", got)
	}
	// Removed (inactive) is no administrator either; a platform operator is one without a membership.
	if _, err := st.DB().ExecContext(ctx, `UPDATE membership SET role='tenant_admin', status='removed' WHERE id=?`, ms.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := confirm("demoted", dm.Revision, ref.IssuerPending); !errors.Is(err, ErrMCPServerNotTenantAdmin) {
		t.Fatalf("inactive: %v", err)
	}
	op, err := st.UpsertIdentity(ctx, "op@example.com", "op", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE identity SET role='super_admin' WHERE id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConfirmMCPServerCatalogIssuer(ctx, MCPServerIssuerConfirm{TenantID: tn.ID, ID: "demoted", Revision: dm.Revision,
		Issuer: ref.IssuerPending, ActorID: op.ID, UpdatedAt: "t", Audit: audit()}); err != nil {
		t.Fatalf("platform operator: %v", err)
	}
}

// checkMCPServerCatalogPinGen checks the pin generation against each dialect's own migrations: 1 for
// a new pin and 0 without one; an adoption that keeps the URL and authorization server keeps it;
// every move of either, a move back to an earlier issuer included, and an issuer confirmation
// count up; and a caller's own value is never stored.
func checkMCPServerCatalogPinGen(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "catalog-pin-gen", "Catalog pin generation")
	if err != nil {
		t.Fatal(err)
	}
	const issuerA, issuerB = "https://as.example/a", "https://as.example/b"
	ref := MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/x", Version: "1.0.0",
		URL: "https://x.example/v1", Issuer: issuerA, PinGen: 42}
	if err := st.CreateMCPServer(ctx, MCPServerRow{ID: "pin-gen", TenantID: tn.ID, Name: "g", Transport: "http", URL: ref.URL,
		Enabled: true, Auth: "oauth", Catalog: ref}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateMCPServer(ctx, MCPServerRow{ID: "pin-gen-plain", TenantID: tn.ID, Name: "plain", Transport: "http",
		URL: "https://p.example/mcp"}); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := st.GetMCPServer(ctx, tn.ID, "pin-gen-plain"); p.Catalog.PinGen != 0 {
		t.Fatalf("no reference: %d", p.Catalog.PinGen)
	}
	gen := func(want int64) {
		t.Helper()
		if got, _, _ := st.GetMCPServer(ctx, tn.ID, "pin-gen"); got.Catalog.PinGen != want {
			t.Fatalf("generation %d, want %d (%+v)", got.Catalog.PinGen, want, got.Catalog)
		}
	}
	gen(1)
	adopt := func(url, issuer string, noOAuth bool) {
		t.Helper()
		cur, _, _ := st.GetMCPServer(ctx, tn.ID, "pin-gen")
		c := ref
		c.Version, c.URL, c.Issuer, c.NoOAuth, c.PinGen = cur.Catalog.Version+".1", url, issuer, noOAuth, 99
		auth := "oauth"
		if noOAuth {
			auth = ""
		}
		if _, err := st.AdoptMCPServerCatalog(ctx, MCPServerAdopt{TenantID: tn.ID, ID: "pin-gen", Revision: cur.Revision,
			URL: url, Auth: auth, Catalog: c, UpdatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	adopt(ref.URL, issuerA, false) // another version, the same pin
	gen(1)
	adopt(ref.URL, issuerB, false) // A -> B
	gen(2)
	adopt(ref.URL, issuerA, false) // B -> A: not the first A again
	gen(3)
	adopt("https://x.example/v2", issuerA, false) // another URL
	gen(4)
	adopt("https://x.example/v2", "", true) // no OAuth
	gen(5)
	adopt("https://x.example/v2", issuerA, false)
	gen(6)
	if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_server SET catalog_issuer_pending=? WHERE id='pin-gen'`, issuerB); err != nil {
		t.Fatal(err)
	}
	admin, err := st.UpsertIdentity(ctx, "pin-gen-admin@example.com", "pin-gen-admin", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureMembership(ctx, admin.ID, tn.ID, "tenant_admin"); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := st.GetMCPServer(ctx, tn.ID, "pin-gen")
	if _, err := st.ConfirmMCPServerCatalogIssuer(ctx, MCPServerIssuerConfirm{TenantID: tn.ID, ID: "pin-gen", Revision: cur.Revision,
		Issuer: issuerB, ActorID: admin.ID, UpdatedAt: "t", Audit: AuditLog{ID: NewID(), TenantID: tn.ID, ActorKind: "user",
			ActorID: admin.ID, Action: "mcp.catalog.issuer_confirm", At: NowTS()}}); err != nil {
		t.Fatal(err)
	}
	gen(7)
}

// checkMCPServerCatalogIssuerReport checks a workspace's changed-issuer report against each dialect:
// an active member's report of another issuer, at the pin's generation, of an enabled definition
// pinned to an OAuth issuer at its own URL, becomes the pending issuer once, with one audit row
// whose actor is the member's identity; anything else, and the same report again, writes nothing.
func checkMCPServerCatalogIssuerReport(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "catalog-issuer-report", "Catalog issuer report")
	if err != nil {
		t.Fatal(err)
	}
	member := func(key string) (string, string) {
		t.Helper()
		id, err := st.UpsertIdentity(ctx, key+"@example.com", key, "")
		if err != nil {
			t.Fatal(err)
		}
		m, err := st.EnsureMembership(ctx, id.ID, tn.ID, "member")
		if err != nil {
			t.Fatal(err)
		}
		return m.ID, id.ID
	}
	mid, identity := member("report-member")
	removed, _ := member("report-removed")
	if err := st.SetMembershipStatus(ctx, removed, "removed"); err != nil {
		t.Fatal(err)
	}
	const pinned, moved = "https://as.example/pinned", "https://as.example/moved"
	row := MCPServerRow{ID: "rep", TenantID: tn.ID, Name: "rep", Transport: "http", URL: "https://rep.example/mcp", Enabled: true,
		Auth: "oauth", CreatedAt: "t0", UpdatedAt: "t0", Catalog: MCPServerCatalog{Registry: "https://registry.example",
			Name: "io.example/rep", Version: "1", URL: "https://rep.example/mcp", Issuer: pinned}}
	if err := st.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := st.GetMCPServer(ctx, tn.ID, "rep")
	n := 0
	reportAt := func(mid string, revision, gen int64, issuer string) (bool, error) {
		n++
		return st.ReportMCPServerCatalogIssuer(ctx, MCPServerIssuerReport{TenantID: tn.ID, ID: "rep", MembershipID: mid,
			Revision: revision, Gen: gen, Issuer: issuer, UpdatedAt: "t1", Audit: AuditLog{ID: fmt.Sprintf("rep-audit-%d", n), TenantID: tn.ID,
				ActorKind: "user", Action: "mcp.catalog.issuer_reported", Target: "io.example/rep", At: "t1"}})
	}
	report := func(mid string, gen int64, issuer string) bool {
		t.Helper()
		pending, err := reportAt(mid, cur.Revision, gen, issuer)
		if err != nil {
			t.Fatal(err)
		}
		return pending
	}
	audits := func() []string {
		t.Helper()
		rows, err := st.DB().QueryContext(ctx, `SELECT actor_id FROM audit_log WHERE action='mcp.catalog.issuer_reported' AND tenant_id=?`, tn.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}
	if report(removed, cur.Catalog.PinGen, moved) || report(mid, cur.Catalog.PinGen+1, moved) || report(mid, cur.Catalog.PinGen, pinned) {
		t.Fatal("a removed member, another generation or the pinned issuer was taken")
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_server SET enabled=0 WHERE tenant_id=? AND id='rep'`, tn.ID); err != nil {
		t.Fatal(err)
	}
	if report(mid, cur.Catalog.PinGen, moved) {
		t.Fatal("a disabled definition was taken")
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_server SET enabled=1 WHERE tenant_id=? AND id='rep'`, tn.ID); err != nil {
		t.Fatal(err)
	}
	// A definition saved since the caller read it is to be read again.
	if _, err := reportAt(mid, cur.Revision-1, cur.Catalog.PinGen, moved); !errors.Is(err, ErrMCPServerChanged) {
		t.Fatalf("an older revision: %v", err)
	}
	if !report(mid, cur.Catalog.PinGen, moved) || !report(mid, cur.Catalog.PinGen, moved) {
		t.Fatal("the report was not taken")
	}
	// The first report of the generation stands: another issuer changes nothing.
	if report(mid, cur.Catalog.PinGen, "https://as.example/other") {
		t.Fatal("another issuer replaced the first report")
	}
	got, _, _ := st.GetMCPServer(ctx, tn.ID, "rep")
	if got.Catalog.IssuerPending != moved || got.Revision != cur.Revision || got.Catalog.PinGen != cur.Catalog.PinGen || got.Catalog.Issuer != pinned {
		t.Fatalf("after the report: %+v", got)
	}
	if a := audits(); len(a) != 1 || a[0] != identity {
		t.Fatalf("audits %v, want one by %s", a, identity)
	}
	// Once the pin moves (a confirmation counts the generation up), a report made under the old
	// generation is no longer taken.
	if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_server SET catalog_pin_gen=catalog_pin_gen+1, catalog_issuer_pending=''
		WHERE tenant_id=? AND id='rep'`, tn.ID); err != nil {
		t.Fatal(err)
	}
	if report(mid, cur.Catalog.PinGen, "https://as.example/late") {
		t.Fatal("a report of a past generation was taken")
	}
	// The new generation takes its own first report.
	if !report(mid, cur.Catalog.PinGen+1, "https://as.example/next") {
		t.Fatal("the next generation's first report was not taken")
	}
	if a := audits(); len(a) != 2 {
		t.Fatalf("audits %v", a)
	}
	// A pending issuer already held is acknowledged only under the same eligibility as a write: not
	// for a report of another generation, not once the definition is disabled.
	if report(mid, cur.Catalog.PinGen, "https://as.example/next") || report(mid, cur.Catalog.PinGen+2, "https://as.example/next") {
		t.Fatal("a held pending issuer was acknowledged at another generation")
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_server SET enabled=0 WHERE tenant_id=? AND id='rep'`, tn.ID); err != nil {
		t.Fatal(err)
	}
	if report(mid, cur.Catalog.PinGen+1, "https://as.example/next") {
		t.Fatal("a held pending issuer was acknowledged on a disabled definition")
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_server SET enabled=1 WHERE tenant_id=? AND id='rep'`, tn.ID); err != nil {
		t.Fatal(err)
	}
	// An administrator's adoption of another version under the same pin keeps the generation and
	// clears the pending issuer: one more report is taken after it, and only one.
	before, _, _ := st.GetMCPServer(ctx, tn.ID, "rep")
	c := before.Catalog
	c.Version, c.IssuerPending = "2", ""
	if _, err := st.AdoptMCPServerCatalog(ctx, MCPServerAdopt{TenantID: tn.ID, ID: "rep", Revision: before.Revision,
		URL: before.URL, Auth: "oauth", Catalog: c, UpdatedAt: "t2"}); err != nil {
		t.Fatal(err)
	}
	after, _, _ := st.GetMCPServer(ctx, tn.ID, "rep")
	if after.Catalog.PinGen != before.Catalog.PinGen || after.Catalog.IssuerPending != "" {
		t.Fatalf("after the adoption: %+v", after.Catalog)
	}
	cur = after
	if !report(mid, after.Catalog.PinGen, "https://as.example/next") || report(mid, after.Catalog.PinGen, "https://as.example/third") {
		t.Fatal("after the adoption: not exactly one report taken")
	}
	if a := audits(); len(a) != 3 {
		t.Fatalf("audits %v, want one more after the adoption", a)
	}
}

// On Postgres a removal of the reporter's membership under way when the report starts is waited
// for and read back: a member removed in a transaction that commits while the report waits sets
// nothing. Concurrent reports of one generation write one pending issuer and one audit row.
func TestMCPServerCatalogIssuerReportIsSerializedPostgres(t *testing.T) {
	st := openCatalogStatusPostgres(t)
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "report-serial", "Report serial")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, key := range []string{"rs-a", "rs-b", "rs-c", "rs-d"} {
		id, err := st.UpsertIdentity(ctx, key+"@example.com", key, "")
		if err != nil {
			t.Fatal(err)
		}
		m, err := st.EnsureMembership(ctx, id.ID, tn.ID, "member")
		if err != nil {
			t.Fatal(err)
		}
		ids[key] = m.ID
	}
	row := MCPServerRow{ID: "rs", TenantID: tn.ID, Name: "rs", Transport: "http", URL: "https://rs.example/mcp", Enabled: true,
		Auth: "oauth", CreatedAt: "t0", UpdatedAt: "t0", Catalog: MCPServerCatalog{Registry: "https://registry.example",
			Name: "io.example/rs", Version: "1", URL: "https://rs.example/mcp", Issuer: "https://as.example/pinned"}}
	if err := st.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := st.GetMCPServer(ctx, tn.ID, "rs")
	report := func(mid, issuer, audit string) (bool, error) {
		return st.ReportMCPServerCatalogIssuer(ctx, MCPServerIssuerReport{TenantID: tn.ID, ID: "rs", MembershipID: mid,
			Revision: cur.Revision, Gen: cur.Catalog.PinGen, Issuer: issuer, UpdatedAt: "t1",
			Audit: AuditLog{ID: audit, TenantID: tn.ID, ActorKind: "user", Action: "mcp.catalog.issuer_reported", At: "t1"}})
	}
	raw := st.DB()
	other, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback()
	if _, err := other.ExecContext(ctx, `UPDATE membership SET status='removed' WHERE id=$1`, ids["rs-a"]); err != nil {
		t.Fatal(err)
	}
	type result struct {
		pending bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		p, err := report(ids["rs-a"], "https://as.example/a", "rs-audit-a")
		done <- result{p, err}
	}()
	// The report has to be seen waiting on the removal's lock before the removal commits: that is
	// the ordering under test.
	deadline := time.Now().Add(10 * time.Second)
	for blocked := false; !blocked; {
		select {
		case r := <-done:
			t.Fatalf("the report finished before the removal committed: %+v", r)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the report was never seen waiting on the membership lock")
		}
		if err := raw.QueryRowContext(ctx, `SELECT count(*) > 0 FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%FROM membership%FOR SHARE%'`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := other.Commit(); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.pending {
		t.Fatalf("a removed member's report: %+v", r)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "rs"); got.Catalog.IssuerPending != "" {
		t.Fatalf("pending %q after the removal", got.Catalog.IssuerPending)
	}
	// Three members report different issuers at once: one stands, with one audit row.
	errs := make(chan error, 3)
	for i, key := range []string{"rs-b", "rs-c", "rs-d"} {
		go func() {
			_, err := report(ids[key], fmt.Sprintf("https://as.example/%d", i), "rs-audit-"+key)
			errs <- err
		}()
	}
	for i := 0; i < 3; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var audits int
	if err := raw.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE action='mcp.catalog.issuer_reported' AND tenant_id=$1`, tn.ID).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := st.GetMCPServer(ctx, tn.ID, "rs"); got.Catalog.IssuerPending == "" || audits != 1 {
		t.Fatalf("pending %q, %d audit rows", got.Catalog.IssuerPending, audits)
	}
}
