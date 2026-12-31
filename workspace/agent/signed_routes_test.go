package main

// Parity between the Agent's member-origin registrations and the checked-in list of signed
// routes (internal/memberorigin/signed_routes.txt). The Control Plane module checks the same
// file against its relay rows, so the two sides cannot drift apart without one test failing.
//
// The Agent side is read from routes.go's syntax tree rather than probed over HTTP: probing an
// unmarked POST would run the real handler of every route that is not behind the mark.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const signedRoutesPath = "internal/memberorigin/signed_routes.txt"

// conditionalMarkHandlers maps a route that asks for the mark only for part of a request to the
// handler function that must ask memberorigin for it.
var conditionalMarkHandlers = map[string]struct{ dir, fn, call string }{
	"POST /env/ui-prefs/edit": {".", "editPrefsLocked", "RequireBody"},
	"POST /assistant/main":    {"internal/assistmain", "handleOpen", "Verify"},
}

// funcAsksForMark reports whether the named top-level function of the package in dir contains an
// actual call to that function of memberorigin. A string search would pass on a comment or on another
// function that still mentions the name.
func funcAsksForMark(t *testing.T, dir, name, call string) bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Name.Name != name || fd.Body == nil {
				continue
			}
			found := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == call {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "memberorigin" {
							found = true
						}
					}
				}
				return !found
			})
			return found
		}
	}
	t.Fatalf("handler %s not found in %s", name, dir)
	return false
}

type signedEntry struct {
	route, cp   string
	conditional bool
	refused     bool // see the column of that name in the list
}

func readSignedRoutes(t *testing.T) []signedEntry {
	t.Helper()
	raw, err := os.ReadFile(signedRoutesPath)
	if err != nil {
		t.Fatal(err)
	}
	var out []signedEntry
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 || (f[2] != "relay" && f[2] != "direct" && f[2] != "planned") {
			t.Fatalf("%s: malformed line %q", signedRoutesPath, line)
		}
		if f[len(f)-1] == "refused" && (len(f) != 4 || f[2] != "relay") {
			t.Fatalf("%s: %q: only a relayed route can be refused, and the Control Plane must sign it", signedRoutesPath, line)
		}
		out = append(out, signedEntry{f[0] + " " + f[1], f[2], len(f) > 3 && f[len(f)-1] == "conditional", len(f) > 3 && f[len(f)-1] == "refused"})
	}
	if len(out) == 0 {
		t.Fatalf("%s lists no routes", signedRoutesPath)
	}
	return out
}

// requireRegistrations returns the "METHOD path" literals routes.go registers behind a
// member-origin wrapper: a mux.Handle call whose handler expression mentions
// memberorigin.Require or memoryx.MemberImportHandler (which wraps RequireUpload), and the keys
// of a route map ranged over by a loop that calls memberorigin.Require.
func requireRegistrations(t *testing.T) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "routes.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	wraps := func(n ast.Node) bool {
		found := false
		ast.Inspect(n, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok {
					name := id.Name + "." + sel.Sel.Name
					if name == "memberorigin.Require" || name == "memberorigin.RequireUpload" || name == "memoryx.MemberImportHandler" {
						found = true
					}
				}
			}
			return !found
		})
		return found
	}
	routeLit := func(n ast.Node) (string, bool) {
		bl, ok := n.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(bl.Value)
		if err != nil || !strings.Contains(s, " /") {
			return "", false
		}
		return s, true
	}
	got := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Handle" || len(n.Args) != 2 || !wraps(n.Args[1]) {
				return true
			}
			if s, ok := routeLit(n.Args[0]); ok {
				got[s] = true
			}
		case *ast.RangeStmt:
			if !wraps(n.Body) {
				return true
			}
			ast.Inspect(n.X, func(n ast.Node) bool {
				if kv, ok := n.(*ast.KeyValueExpr); ok {
					if s, ok := routeLit(kv.Key); ok {
						got[s] = true
					}
				}
				return true
			})
		}
		return true
	})
	if len(got) == 0 {
		t.Fatal("no memberorigin.Require registration found in routes.go: the scan is broken")
	}
	return got
}

func TestSignedRoutesMatchRequireRegistrations(t *testing.T) {
	entries := readSignedRoutes(t)
	registered := map[string]bool{}
	mux := buildMux()
	for _, r := range muxRoutes(t, mux) {
		registered[r] = true
	}
	want := map[string]bool{}
	for _, e := range entries {
		if !registered[e.route] {
			t.Errorf("%s lists %q, which buildMux does not register", signedRoutesPath, e.route)
		}
		if e.refused { // with a real body: TestTheSaveOfTheWholePrefsIsRefused
			method, path, _ := strings.Cut(e.route, " ")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
			if rec.Code != http.StatusGone {
				t.Errorf("%q is marked refused but answers %d", e.route, rec.Code)
			}
			continue
		}
		if e.conditional {
			handler, ok := conditionalMarkHandlers[e.route]
			if !ok {
				t.Errorf("%q is marked conditional but conditionalMarkHandlers does not name its handler", e.route)
				continue
			}
			if !funcAsksForMark(t, handler.dir, handler.fn, handler.call) {
				t.Errorf("%q is conditional but %s no longer calls memberorigin.%s", e.route, handler.fn, handler.call)
			}
			continue
		}
		want[e.route] = true
	}
	got := requireRegistrations(t)
	var problems []string
	for r := range got {
		if !want[r] {
			problems = append(problems, "routes.go wraps "+r+" in memberorigin.Require but "+signedRoutesPath+" does not list it (and the CP must sign it)")
		}
	}
	for r := range want {
		if !got[r] {
			problems = append(problems, signedRoutesPath+" lists "+r+" but routes.go does not wrap it in memberorigin.Require")
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}
