package sendgen_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
)

func TestMain(m *testing.M) { os.Exit(testguard.Run(m, nil)) }

// Every function that writes in the stores a send depends on is listed, with the count it raises: "" for
// what no send depends on. A new writer fails here until it is decided about.
func TestEveryWriteOfTheStoresIsListed(t *testing.T) {
	want := map[string]map[string]string{
		"assistsrc": {"writeJSONChecked": "Write", "removeFile": "Write"},
		"assistmain": {
			"saveHides": "Decide", "saveSummaryVoice": "Decide", "setVoice": "Decide",
			// The conversation and what was claimed of it.
			"save": "", "saveClaims": "", "saveDayBook": "", "saveThreads": "", "changeAnswers": "",
		},
	}
	// Saving and deleting a source and taking a consent back are the member's decisions on top of being
	// writes. A consent given and the words raise nothing: they take no send back, and a planner call
	// made with the earlier words is refused by its own last look at the entry.
	decides := map[string][]string{"assistsrc": {"Delete", "Save", "takeBack"}, "mcpreg": {"writeTenantCacheWith"}}
	for _, pkg := range []string{"assistsrc", "assistmain", "mcpreg"} {
		files, err := filepath.Glob("../" + pkg + "/*.go")
		if err != nil || len(files) == 0 {
			t.Fatal(pkg, err)
		}
		got, decided := map[string]string{}, []string{}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				writes, raised := false, ""
				ast.Inspect(fn, func(n ast.Node) bool {
					sel, ok := n.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					x, ok := sel.X.(*ast.Ident)
					if !ok {
						return true
					}
					switch {
					case x.Name == "fstore" && strings.HasPrefix(sel.Sel.Name, "Write"),
						x.Name == "os" && slices.Contains([]string{"Remove", "RemoveAll", "Rename", "WriteFile", "Create", "OpenFile"}, sel.Sel.Name):
						writes = true
					case x.Name == "sendgen" && (sel.Sel.Name == "Decide" || sel.Sel.Name == "Write"):
						raised = sel.Sel.Name
					}
					return true
				})
				if pkg != "mcpreg" && writes {
					got[fn.Name.Name] = raised
				}
				if pkg != "assistmain" && raised == "Decide" {
					decided = append(decided, fn.Name.Name)
				}
			}
		}
		slices.Sort(decided)
		if pkg != "mcpreg" && !maps.Equal(got, want[pkg]) {
			t.Errorf("%s writes: %v, want %v", pkg, got, want[pkg])
		}
		if !slices.Equal(decided, decides[pkg]) {
			t.Errorf("%s decides: %v, want %v", pkg, decided, decides[pkg])
		}
	}
}
