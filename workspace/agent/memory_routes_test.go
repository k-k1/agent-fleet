package main

// The two tests of the memory family that stay in package main.
//
// The family itself lives in internal/memoryx, but moving these two would leave them measuring
// nothing: neither touches an unexported memoryx symbol (so keeping them here demands no extra
// exports), and what they check can only be checked against the real route table — that the
// ten memory routes do not swallow the existing pattern route `/agents/{kind}/models`. The mux
// memoryx builds for itself (internal/memoryx/mux_test.go) has no `{kind}` route, so the claim
// would disappear on the way over.
//
// The other side — that memoryx's test mux has not drifted from routes.go — is covered by
// TestMemoryRoutesMatchAgentRouteTable in internal/memoryx/mux_test.go.

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
)

func TestMemoryRoutesRegistered(t *testing.T) {
	mux := buildMux()
	for _, c := range []struct{ method, path, want string }{
		{"GET", "/agents/memory/roots", "GET /agents/memory/roots"},
		{"GET", "/agents/memory/snapshots", "GET /agents/memory/snapshots"},
		{"POST", "/agents/memory/snapshots", "POST /agents/memory/snapshots"},
		{"GET", "/agents/memory/diff", "GET /agents/memory/diff"},
		{"GET", "/agents/memory/tree", "GET /agents/memory/tree"},
		{"POST", "/agents/memory/restore", "POST /agents/memory/restore"},
		{"PUT", "/agents/memory/settings", "PUT /agents/memory/settings"},
		{"GET", "/agents/memory/export", "GET /agents/memory/export"},
		{"POST", "/agents/memory/import", "POST /agents/memory/import"},
		{"POST", "/agents/memory/import/apply", "POST /agents/memory/import/apply"},
		// The existing pattern route still coexists: it is not swallowed by {kind}.
		{"GET", "/agents/codex/models", "GET /agents/{kind}/models"},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		if _, pattern := mux.Handler(req); pattern != c.want {
			t.Errorf("%s %s resolved to %q, want %q", c.method, c.path, pattern, c.want)
		}
	}
}

func TestMemoryP2RoutesRegistered(t *testing.T) {
	mux := buildMux()
	for _, c := range []struct{ method, path, want string }{
		{"GET", "/agents/memory/tree", "GET /agents/memory/tree"},
		{"POST", "/agents/memory/restore", "POST /agents/memory/restore"},
		{"PUT", "/agents/memory/settings", "PUT /agents/memory/settings"},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		if _, pattern := mux.Handler(req); pattern != c.want {
			t.Errorf("%s %s resolved to %q, want %q", c.method, c.path, pattern, c.want)
		}
	}
}

// The member writes are wrapped in the real route table, not only in memoryx's copy: AGENT_TOKEN
// and the relay hint alone are refused before any handler runs (ADR 0113).
func TestMemberWriteRoutesRequireTheMark(t *testing.T) {
	memberorigintest.Install(t)
	mux := buildMux()
	for _, p := range []string{
		"/agents/memory/entries/pin",
		"/agents/memory/entries/revert",
		"/agents/memory/entries/member-save",
		"/agents/memory/entries/lint-terms",
		"/agents/memory/entries/purge",
		"/agents/memory/entries/project-move",
		"/agents/memory/entries/supersede-document",
		"/agents/memory/entries/document-retarget",
		"/agents/memory/entries/document-restore",
		"/agents/memory/snapshots",
		"/agents/memory/import/apply",
		"/agents/memory-review/runs/revert",
		"/agents/memory-consolidation/proposals/approve",
		"/agents/memory-consolidation/proposals/reject",
		"/agents/memory-consolidation/proposals/retry",
		"/agents/memory-consolidation/run",
	} {
		req := httptest.NewRequest(http.MethodPost, p, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer agent-token")
		req.Header.Set("X-AF-Relay", "cp")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), memberorigin.CodeRequired) {
			t.Errorf("%s without a mark: %d %s", p, w.Code, w.Body)
		}
	}
}

// The other half: a request the CP marked gets through the real route table to the handler. Without
// memberorigin.Require on a route the handler's own check refuses it, so the unmarked test above
// stays green; this one does not. An empty body is a validation error past the mark.
func TestMemberWriteRoutesAdmitAMarkedRequest(t *testing.T) {
	s := memberorigintest.Install(t)
	mux := buildMux()
	for _, p := range []string{
		"/agents/memory/entries/pin",
		"/agents/memory/entries/revert",
		"/agents/memory/entries/member-save",
		"/agents/memory/entries/lint-terms",
		"/agents/memory/entries/purge",
		"/agents/memory/entries/project-move",
		"/agents/memory/entries/supersede-document",
		"/agents/memory/entries/document-retarget",
		"/agents/memory/entries/document-restore",
		"/agents/memory/import/apply",
		"/agents/memory/snapshots",
		"/agents/memory-review/runs/revert",
		"/agents/memory-consolidation/proposals/approve",
		"/agents/memory-consolidation/proposals/reject",
		"/agents/memory-consolidation/proposals/retry",
		"/agents/memory-consolidation/run",
	} {
		// An empty body is a validation error past the mark (the run id is malformed).
		body := `{}`
		req := httptest.NewRequest(http.MethodPost, p, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer agent-token")
		req.Header.Set("Content-Type", "application/json")
		s.Sign(req, []byte(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		// A snapshot of an empty body is no validation error: it may succeed or fail on the
		// store, but never on the mark.
		// The run route has no body to validate: past the mark it is answered by the consolidator
		// (409 disabled here, the switch is off), never started by this test.
		if p == "/agents/memory/snapshots" || p == "/agents/memory-consolidation/run" {
			if w.Code == http.StatusForbidden || strings.Contains(w.Body.String(), "member_origin") {
				t.Errorf("%s with a mark: %d %s", p, w.Code, w.Body)
			}
			continue
		}
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "member_origin") {
			t.Errorf("%s with a mark: %d %s", p, w.Code, w.Body)
		}
	}
}

// The CP signs exactly the routes the Agent requires a mark on. A route the Agent requires but the CP
// does not sign locks the member out; one the CP signs but the Agent leaves open signs for nothing.
// The two modules cannot import each other, so this reads the CP's relay rows (control-plane/relays_*.go)
// from their parsed source and finds the Agent's by asking the real mux: a POST with an unparsable body
// gets member_origin_required from a wrapped route and a 400 from the handler of an open one, without
// touching the store.
func TestMemberOriginRoutesAgreeWithTheControlPlane(t *testing.T) {
	files, err := filepath.Glob("../../control-plane/relays_*.go")
	if err != nil {
		t.Fatal(err)
	}
	// Read the rows' real fields: a commented-out row, or one whose sign is unsigned, is not signed.
	var cp []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			var route, sign string
			for _, e := range lit.Elts {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, _ := kv.Key.(*ast.Ident)
				switch {
				case key == nil:
				case key.Name == "route":
					if v, ok := kv.Value.(*ast.BasicLit); ok {
						route, _ = strconv.Unquote(v.Value)
					}
				case key.Name == "sign":
					if v, ok := kv.Value.(*ast.Ident); ok {
						sign = v.Name
					}
				}
			}
			if route != "" && sign != "" && sign != "unsigned" {
				cp = append(cp, strings.Replace(route, " /api/", " /", 1))
			}
			return true
		})
	}
	if len(cp) == 0 {
		t.Fatal("no signed route parsed from control-plane/relays_*.go")
	}

	golden, err := os.ReadFile("testdata/routes.golden")
	if err != nil {
		t.Fatal(err)
	}
	memberorigintest.Install(t)
	mux := buildMux()
	var agent []string
	for _, line := range strings.Split(string(golden), "\n") {
		method, path, ok := strings.Cut(strings.TrimSpace(line), " ")
		// The held-call list is the one signed read (a GET, no body).
		isRead := method == http.MethodGet && path == "/mcp-elicitations"
		if !ok || !isRead && (method != http.MethodPost || !(strings.HasPrefix(path, "/agents/memory/") || strings.HasPrefix(path, "/agents/memory-review/") || strings.HasPrefix(path, "/agents/memory-consolidation/") || path == "/connections/unusable/remove" || path == "/mcp-elicitations/answer" || strings.HasPrefix(path, "/projects/") || path == "/assistant/start" || path == "/assistant/answer" || path == "/assistant/hide" || path == "/assistant/voice" || strings.HasPrefix(path, "/assistant/sources/") || strings.HasPrefix(path, "/assistant/servers/") || path == "/mcp-servers/catalog-issuer" || path == "/connections/teams/confirm" || path == "/user-notes/edit" || path == "/settings-backup" || path == "/settings-restore")) {
			continue
		}
		var reqBody io.Reader = strings.NewReader("not json")
		if isRead {
			reqBody = nil
		}
		req := httptest.NewRequest(method, path, reqBody)
		req.Header.Set("Authorization", "Bearer agent-token")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), memberorigin.CodeRequired) {
			agent = append(agent, method+" "+path)
		}
	}
	// A conditional requirement is not a route that always wants a mark: the settings writes ask
	// for one only when they switch on what is the member's to decide (prefsNeedMark).
	cp = slices.DeleteFunc(cp, func(r string) bool { return r == "PUT /env/ui-prefs" || r == "POST /env/ui-prefs/edit" })
	sort.Strings(cp)
	sort.Strings(agent)
	if strings.Join(cp, "\n") != strings.Join(agent, "\n") {
		t.Fatalf("the CP signs\n%s\nthe Agent requires a mark on\n%s", strings.Join(cp, "\n"), strings.Join(agent, "\n"))
	}
}

// import/apply names every selected slug, so its body can pass the save limit. Through the real
// route table a marked body above that limit and within the CP's 2 MiB cap must reach the handler,
// which refuses the unknown import with a 400.
func TestImportApplyTakesALargeMarkedSelection(t *testing.T) {
	s := memberorigintest.Install(t)
	slugs := make([]string, 5300)
	for i := range slugs {
		slugs[i] = strings.Repeat("a", 255)
	}
	list, _ := json.Marshal(slugs)
	body := `{"importId":"x","scope":{"projects":` + string(list) + `}}`
	if len(body) <= memoryx.MemberWriteMaxRequest || len(body) > 2<<20 {
		t.Fatalf("body %d is not between the save limit and 2 MiB", len(body))
	}
	req := httptest.NewRequest(http.MethodPost, "/agents/memory/import/apply", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer agent-token")
	req.Header.Set("Content-Type", "application/json")
	s.Sign(req, []byte(body))
	w := httptest.NewRecorder()
	buildMux().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "member_origin") {
		t.Fatalf("large marked apply: %d %.200s, want the handler's 400", w.Code, w.Body)
	}
}

// The review's routes are gone (ADR 0130 decision 2): an older Console that still calls one gets a
// plain 404, with or without the mark. Only the run revert remains.
func TestRemovedMemoryReviewRoutesAnswer404(t *testing.T) {
	s := memberorigintest.Install(t)
	mux := buildMux()
	for _, c := range []struct{ method, path string }{
		{"GET", "/agents/memory-review"},
		{"POST", "/agents/memory-review/run"},
		{"POST", "/agents/memory-review/proposals/list"},
		{"POST", "/agents/memory-review/proposals/approve"},
		{"POST", "/agents/memory-review/proposals/reject"},
		{"POST", "/agents/memory-review/proposals/reject-all"},
	} {
		body := `{}`
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer agent-token")
		req.Header.Set("Content-Type", "application/json")
		s.Sign(req, []byte(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s, want 404", c.method, c.path, w.Code, w.Body)
		}
	}
}
