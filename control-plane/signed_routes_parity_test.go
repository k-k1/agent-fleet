package main

// Parity between the CP's signing and the checked-in list of member-origin signed routes. The
// list lives with the Agent (workspace/agent/internal/memberorigin/signed_routes.txt) because
// the two Go modules cannot import each other; the Agent module checks the same file against
// its memberorigin.Require registrations. A route signed here without a line there, or a line
// without a relay row, fails this test.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const signedRoutesList = "../workspace/agent/internal/memberorigin/signed_routes.txt"

func TestSignedRoutesMatchRelayRows(t *testing.T) {
	raw, err := os.ReadFile(signedRoutesList)
	if err != nil {
		t.Fatal(err)
	}
	listedRelay := map[string]bool{}
	planned := map[string]bool{}
	type directRoute struct{ route, fn string }
	var direct []directRoute
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 {
			t.Fatalf("malformed line %q", line)
		}
		// Refused by this Agent, but still used by older ones, which want the mark.
		if f[len(f)-1] == "refused" && (len(f) != 4 || f[2] != "relay") {
			t.Fatalf("%q: only a relayed route can be refused, and it must be signed", line)
		}
		switch f[2] {
		case "relay":
			listedRelay[f[0]+" /api"+f[1]] = true
		case "planned":
			// The Agent requires the mark already; no CP code signs it yet, so every call is
			// refused. The issue named builds the caller and turns the line into relay or direct.
			if len(f) < 4 || !strings.HasPrefix(f[3], "#") {
				t.Fatalf("planned line %q must name the issue that builds its CP caller in a fourth column", line)
			}
			planned[f[0]+" /api"+f[1]] = true
		case "direct":
			if len(f) < 4 {
				t.Fatalf("direct line %q must name the signing function in a fourth column", line)
			}
			direct = append(direct, directRoute{f[0] + " " + f[1], f[3]})
		default:
			t.Fatalf("unknown CP-SIDE %q in %q", f[2], line)
		}
	}

	signed, _ := signedRelayRoutes()
	if len(signed) == 0 {
		t.Fatal("no relay row has sign: the derivation is broken")
	}
	var problems []string
	for r := range signed {
		if !listedRelay[r] {
			problems = append(problems, "relay row "+r+" has sign but the list does not carry it as relay")
		}
	}
	for r := range signed {
		if planned[r] {
			problems = append(problems, "relay row "+r+" signs a route the list carries as planned: make it relay")
		}
	}
	for r := range listedRelay {
		if !signed[r] {
			problems = append(problems, "the list carries "+r+" as relay but no relay row signs it")
		}
	}

	// Direct signing: the functions that call memberOriginSign, other than the relay path's own
	// (manager.memberOriginMarkBuffered, which signs by relay row), are the CP handlers that sign
	// for themselves. Each listed route must name its function, that function must be the one
	// signing, and its body must carry the route's path literals; moving or deleting the signing
	// call fails here whatever strings remain elsewhere. A handler set in a package of its own
	// signs through its seam's SignMember and is named with its package (workitemsrv.API.Merge).
	signers := directSigners(t)
	listed := map[string]bool{}
	for _, d := range direct {
		listed[d.fn] = true
		lits, ok := signers[d.fn]
		if !ok {
			problems = append(problems, "direct route "+d.route+": "+d.fn+" does not sign (memberOriginSign, or SignMember in a package)")
			continue
		}
		for _, piece := range strings.FieldsFunc(d.route[strings.Index(d.route, " ")+1:], func(r rune) bool { return r == '{' || r == '}' }) {
			if strings.Contains(d.route, "{"+piece+"}") {
				continue // a placeholder name, not a literal piece
			}
			if !lits[piece] {
				problems = append(problems, "direct route "+d.route+": "+d.fn+" has no string literal "+strconv.Quote(piece))
			}
		}
	}
	for fn := range signers {
		if !listed[fn] {
			problems = append(problems, fn+" signs but no direct route in the list names it")
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}

// directSigners maps every non-test function that signs to the string literals in its body: one that
// calls memberOriginSign, or SignMember, through which a package under internal/ signs. Left out are
// the relay path's own and the seams behind SignMember, which must themselves call memberOriginSign.
func directSigners(t *testing.T) map[string]map[string]bool {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seams := map[string]bool{"workItemsCP.SignMember": false, "catalogSigner.SignMember": false, "cpTeams.SignMember": false}
	out := map[string]map[string]bool{}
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
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				rt := fd.Recv.List[0].Type
				if st, ok := rt.(*ast.StarExpr); ok {
					rt = st.X
				}
				if id, ok := rt.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			if dir := filepath.Dir(f); dir != "." {
				name = filepath.Base(dir) + "." + name
			}
			signs, signsItself := false, false
			lits := map[string]bool{}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "memberOriginSign" || sel.Sel.Name == "SignMember") {
						signs = true
						signsItself = signsItself || sel.Sel.Name == "memberOriginSign"
					}
				case *ast.BasicLit:
					if n.Kind == token.STRING {
						if v, err := strconv.Unquote(n.Value); err == nil {
							lits[v] = true
						}
					}
				}
				return true
			})
			if _, seam := seams[name]; seam {
				seams[name] = signsItself
				continue
			}
			if signs && name != "manager.memberOriginMarkBuffered" {
				out[name] = lits
			}
		}
	}
	for seam, signs := range seams {
		if !signs {
			t.Errorf("%s does not call memberOriginSign: the package behind it would not sign", seam)
		}
	}
	return out
}
