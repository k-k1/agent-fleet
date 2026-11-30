package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/homeusage"
)

func deleteToolCacheStatus(name string) int {
	req := httptest.NewRequest("DELETE", "/cleanup/tool-caches/"+name, nil)
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	handleDeleteToolCache(rec, req)
	return rec.Code
}

func surveyedToolCaches(t *testing.T) map[string]bool {
	t.Helper()
	rec := httptest.NewRecorder()
	handleToolCacheUsage(rec, httptest.NewRequest("GET", "/cleanup/tool-caches", nil))
	var u toolCacheUsage
	if err := json.Unmarshal(rec.Body.Bytes(), &u); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, c := range u.Caches {
		got[c.Name] = true
	}
	return got
}

// A cache variable aimed at ~/spaces (the member's own work) must not turn the folder into a
// reclaimable row: the home breakdown keeps it as Spaces, the survey offers no row, the empty
// button is refused and the go-build trim is off. The spellings are the folder itself, a place
// inside it, a link to it and a folder that holds it (#5104).
func TestCacheVariableOverlappingSpacesIsProtected(t *testing.T) {
	for _, tc := range []struct {
		name  string
		point func(t *testing.T, home string) string
	}{
		{"the folder", func(t *testing.T, home string) string { return filepath.Join(home, "spaces") }},
		{"inside it", func(t *testing.T, home string) string { return filepath.Join(home, "spaces", "q3-abc123", ".cache") }},
		{"a link to it", func(t *testing.T, home string) string {
			l := filepath.Join(home, "alias")
			if err := os.Symlink(filepath.Join(home, "spaces"), l); err != nil {
				t.Fatal(err)
			}
			return l
		}},
		{"a folder that holds it", func(t *testing.T, home string) string { return home }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, _ := isolateToolCaches(t)
			keep := filepath.Join(home, "spaces", "q3-abc123", "attachments", "budget.xlsx")
			writeSized(t, keep, 25000)
			dir := tc.point(t, home)
			t.Setenv("PIP_CACHE_DIR", dir)
			t.Setenv("GOCACHE", dir)

			if surveyedToolCaches(t)["pip"] {
				t.Fatal("the survey lists a pip row over ~/spaces")
			}
			if code := deleteToolCacheStatus("pip"); code != http.StatusConflict {
				t.Fatalf("delete status = %d, want 409", code)
			}
			if _, err := os.Stat(keep); err != nil {
				t.Fatalf("the member's file was touched: %v", err)
			}
			if d := goBuildCacheDir(); d != "" {
				t.Fatalf("go-build trim dir = %q, want none", d)
			}
			r := homeRoots(home)[filepath.Join(home, "spaces")]
			if r.Cat != homeusage.CatSpaces || r.Reclaimable {
				t.Fatalf("~/spaces root = %+v, want Spaces and not reclaimable", r)
			}
		})
	}
}

// The control: a cache variable elsewhere in home is still a row, a reclaimable root and
// emptiable.
func TestCacheVariableBesideSpacesStaysACache(t *testing.T) {
	home, _ := isolateToolCaches(t)
	writeSized(t, filepath.Join(home, "spaces", "q3-abc123", "doc"), 100)
	dir := filepath.Join(home, "elsewhere", "pip")
	writeSized(t, filepath.Join(dir, "http", "x"), 500)
	t.Setenv("PIP_CACHE_DIR", dir)

	if !surveyedToolCaches(t)["pip"] {
		t.Fatal("pip row missing")
	}
	if r := homeRoots(home)[dir]; r.Cat != homeusage.CatToolCache || !r.Reclaimable {
		t.Fatalf("pip root = %+v", r)
	}
	if code := deleteToolCacheStatus("pip"); code != http.StatusOK {
		t.Fatalf("delete status = %d, want 200", code)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("not emptied: %v", ents)
	}
}
