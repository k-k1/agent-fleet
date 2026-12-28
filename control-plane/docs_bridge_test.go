package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// docsShipped and docsNeverShipped are the files of the docs source the tests lay out: what every
// container receives, and what none may, however wide AF_DOCS_DIR is.
var docsShipped = []string{
	// The entry page the Console's user-guide button opens, plus one file per shelf.
	"README.md", "README.ja.md",
	"user/start/without-terminal.md", "user/integrations/github-cli.md",
	"ref/agents.md", "admin/resources/overview.md", "operate/install.md",
}

var docsNeverShipped = []string{
	"build/04-workspace-agent.md", "decisions/0011-console.md", "log/p3-10.md",
	"dev/04-workspace-agent.md",
	// Only the README is taken from the top of the tree — a wider AF_DOCS_DIR must
	// not turn every stray root file into shipped documentation.
	"CONVENTIONS.md",
}

func docsTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range append(append([]string{}, docsShipped...), docsNeverShipped...) {
		p := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// docsTestEnv wires an in-memory store plus the docs bridge over a miniature docs tree.
type docsTestEnv struct {
	a       docsAPI
	st      *store.SQL
	signKey []byte
}

func newDocsTestEnv(t *testing.T) *docsTestEnv {
	t.Helper()
	ctx := context.Background()
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	master := []byte("master-key-for-docs-bridge-tests0")
	t.Setenv("AF_DOCS_DIR", docsTree(t))
	return &docsTestEnv{
		a:       newDocsAPI(&manager{store: st, master32: master, dataRoot: t.TempDir()}),
		st:      st,
		signKey: docsSignKey(master),
	}
}

// addMembership mirrors the git bridge's helper: identity + tenant + membership row.
func (e *docsTestEnv) addMembership(t *testing.T, tenantSlug, role string) string {
	t.Helper()
	ctx := context.Background()
	tn, err := e.st.CreateTenant(ctx, tenantSlug, tenantSlug)
	if err != nil {
		got, ok, gerr := e.st.GetTenantBySlug(ctx, tenantSlug)
		if gerr != nil || !ok {
			t.Fatalf("tenant %s: %v / %v", tenantSlug, err, gerr)
		}
		tn = got
	}
	ident, err := e.st.UpsertIdentity(ctx, tenantSlug+"-"+role+"@x", "key-"+tenantSlug+"-"+role, "")
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	mid := store.NewID()
	if _, err := e.st.DB().ExecContext(ctx,
		`INSERT INTO membership(id, identity_id, tenant_id, role, status, created_at) VALUES(?,?,?,?, 'active', ?)`,
		mid, ident.ID, tn.ID, role, store.NowTS()); err != nil {
		t.Fatalf("membership: %v", err)
	}
	return mid
}

func (e *docsTestEnv) do(token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "/internal/docs", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	e.a.download(w, r)
	return w
}

// tarNames lists the file paths in a gzipped tar body.
func tarNames(t *testing.T, body []byte) map[string]bool {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	names := map[string]bool{}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		names[hdr.Name] = true
	}
	return names
}

// The bridge must hand a container exactly what the bind-mount would have staged: the
// guide, and the same guide for every role (ADR 0064). The leak this mechanism still
// exists to prevent is the developer tree — the decision records and the frozen work
// journals — which no role and no shape of request can reach.
func TestDocsBridgeServesTheGuideToEveryRole(t *testing.T) {
	e := newDocsTestEnv(t)
	for _, role := range []string{"member", "tenant_admin", "super_admin"} {
		t.Run(role, func(t *testing.T) {
			mid := e.addMembership(t, "t-"+role, role)
			w := e.do(mintDocsToken(e.signKey, mid))
			if w.Code != http.StatusOK {
				t.Fatalf("want 200 got %d (%s)", w.Code, w.Body.String())
			}
			names := tarNames(t, w.Body.Bytes())
			for _, f := range docsShipped {
				if !names[f] {
					t.Errorf("role %s: expected %s present, got %v", role, f, names)
				}
			}
			for _, f := range docsNeverShipped {
				if names[f] {
					t.Errorf("role %s: LEAK — %s must not be served, got %v", role, f, names)
				}
			}
		})
	}
}

func TestDocsBridgeAuth(t *testing.T) {
	e := newDocsTestEnv(t)
	mid := e.addMembership(t, "default", "member")
	tok := mintDocsToken(e.signKey, mid)

	if w := e.do(""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: want 401 got %d", w.Code)
	}
	if w := e.do("afd_bogus.tag"); w.Code != http.StatusUnauthorized {
		t.Fatalf("bad token: want 401 got %d", w.Code)
	}
	// A token minted with someone else's key must not pass (tag is an HMAC, not an id).
	if w := e.do(mintDocsToken(docsSignKey([]byte("some-other-master-key-000000000x")), mid)); w.Code != http.StatusUnauthorized {
		t.Fatalf("foreign key: want 401 got %d", w.Code)
	}
	if w := e.do(tok); w.Code != http.StatusOK {
		t.Fatalf("valid token: want 200 got %d", w.Code)
	}
	// Deactivating the membership stops the same deterministic token immediately —
	// role/scope is resolved live, never carried in the token.
	if _, err := e.st.DB().ExecContext(context.Background(),
		`UPDATE membership SET status='disabled' WHERE id=?`, mid); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if w := e.do(tok); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked: want 401 got %d", w.Code)
	}
}

// A deployment with no baked docs must say so, rather than serving an empty archive the
// agent would happily "install" (leaving the guide broken with no trace of why).
func TestDocsBridgeNoBakedDocs(t *testing.T) {
	e := newDocsTestEnv(t)
	mid := e.addMembership(t, "default", "member")
	t.Setenv("AF_DOCS_DIR", filepath.Join(t.TempDir(), "does-not-exist"))
	w := e.do(mintDocsToken(e.signKey, mid))
	if w.Code != http.StatusNotFound {
		t.Fatalf("want 404 got %d (%s)", w.Code, w.Body.String())
	}
}
