package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/homeusage"
)

func deleteToolCache(name string) (int, string) {
	req := httptest.NewRequest("DELETE", "/cleanup/tool-caches/"+name, nil)
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	handleDeleteToolCache(rec, req)
	var body struct {
		Error struct{ Code string }
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body.Error.Code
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
// reclaimable row: the survey offers no row, the empty button is refused, the go-build trim is
// off and the home breakdown still files the bytes under Spaces. The spellings are the folder
// itself, a place inside it, a link to it, a not-yet-created place under that link, and a
// folder that holds it.
func TestCacheVariableOverlappingSpacesIsProtected(t *testing.T) {
	for _, tc := range []struct {
		name  string
		point func(t *testing.T, home string) string
	}{
		{"the folder", func(t *testing.T, home string) string { return filepath.Join(home, "spaces") }},
		{"inside it", func(t *testing.T, home string) string {
			d := filepath.Join(home, "spaces", "q3-abc123", ".cache")
			writeSized(t, filepath.Join(d, "blob"), 7000)
			return d
		}},
		{"a link to it", func(t *testing.T, home string) string {
			l := filepath.Join(home, "alias")
			if err := os.Symlink(filepath.Join(home, "spaces"), l); err != nil {
				t.Fatal(err)
			}
			return l
		}},
		{"a missing place under a link to it", func(t *testing.T, home string) string {
			l := filepath.Join(home, "alias")
			if err := os.Symlink(filepath.Join(home, "spaces"), l); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(l, "q3-abc123", "not-yet")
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
			if code, errCode := deleteToolCache("pip"); code != http.StatusConflict || errCode != "cache_overlaps_spaces" {
				t.Fatalf("delete = %d %q, want 409 cache_overlaps_spaces", code, errCode)
			}
			if _, err := os.Stat(keep); err != nil {
				t.Fatalf("the member's file was touched: %v", err)
			}
			if blob := filepath.Join(dir, "blob"); tc.name == "inside it" && !pathExists(blob) {
				t.Fatal("the file inside the cache directory was removed")
			}
			if d := goBuildCacheDir(); d != "" {
				t.Fatalf("go-build trim dir = %q, want none", d)
			}
			roots := homeRoots(home)
			if r := roots[filepath.Join(home, "spaces")]; r.Cat != homeusage.CatSpaces || r.Reclaimable {
				t.Fatalf("~/spaces root = %+v, want Spaces and not reclaimable", r)
			}
			if r, ok := roots[dir]; ok && dir != filepath.Join(home, "spaces") {
				t.Fatalf("the cache path is a root: %+v", r)
			}

			var scanned atomic.Int64
			u, err := homeusage.Measure(context.Background(), homeUsageConfig(), &scanned)
			if err != nil {
				t.Fatal(err)
			}
			if sp := homeCat(u, homeusage.CatSpaces); sp.Bytes < 25000 {
				t.Fatalf("spaces = %d bytes, want the member's files filed there", sp.Bytes)
			}
			if tcat := homeCat(u, homeusage.CatToolCache); tcat.Reclaimable != 0 {
				t.Fatalf("tool_cache reclaimable = %d: ~/spaces bytes offered for cleanup", tcat.Reclaimable)
			}
		})
	}
}

// The two Gradle rows are partial (only unpinned versions go) and are checked before their plan
// is read, so a GRADLE_USER_HOME inside ~/spaces offers nothing and removes nothing.
func TestGradleHomeInsideSpacesIsProtected(t *testing.T) {
	home, _ := isolateToolCaches(t)
	g := filepath.Join(home, "spaces", "q3-abc123", "gradle")
	for _, v := range []string{"7.6", "8.14.3"} {
		writeSized(t, filepath.Join(g, "caches", v, "x"), 100)
		writeSized(t, filepath.Join(g, "wrapper", "dists", "gradle-"+v+"-bin", "h", "dist"), 1000)
	}
	wrapperProps(t, filepath.Join(home, "repos", "app"), "gradle-8.1.1-bin.zip")
	t.Setenv("GRADLE_USER_HOME", g)

	got := surveyedToolCaches(t)
	for _, name := range []string{"gradle-caches", "gradle-wrapper"} {
		if got[name] {
			t.Fatalf("the survey lists %s over ~/spaces", name)
		}
		if code, errCode := deleteToolCache(name); code != http.StatusConflict || errCode != "cache_overlaps_spaces" {
			t.Fatalf("%s delete = %d %q, want 409 cache_overlaps_spaces", name, code, errCode)
		}
	}
	for _, p := range []string{"caches/7.6/x", "caches/8.14.3/x", "wrapper/dists/gradle-7.6-bin/h/dist"} {
		if !pathExists(filepath.Join(g, p)) {
			t.Fatalf("%s was removed", p)
		}
	}
}

// linkedSpaces lays out ~/spaces -> ~/cache/alias -> ~/data/spaces, so the middle link lives
// under ~/cache while neither end does.
func linkedSpaces(t *testing.T, home, aliasTarget string) (alias string) {
	t.Helper()
	data := filepath.Join(home, "data", "spaces")
	writeSized(t, filepath.Join(data, "q3-abc123", "doc"), 100)
	writeSized(t, filepath.Join(home, "cache", "blob"), 500)
	alias = filepath.Join(home, "cache", "alias")
	mustSymlink(t, data, alias)
	mustSymlink(t, aliasTarget, filepath.Join(home, "spaces"))
	return alias
}

// Emptying a folder that holds a link ~/spaces goes through would leave ~/spaces dangling,
// whether the target is written absolute, relative, or with ".." after a folder in the cache.
func TestCacheHoldingAnIntermediateSpacesLinkIsProtected(t *testing.T) {
	for _, tc := range []struct{ name, target string }{
		{"absolute", "cache/alias"},
		{"relative", "./cache/alias"},
		{"dot-dot through the cache", "cache/sub/../alias"},
		{"dot-dot after a link", "stage/hop/../alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, _ := isolateToolCaches(t)
			target := tc.target
			if tc.name == "absolute" {
				target = home + "/" + target
			}
			if err := os.MkdirAll(filepath.Join(home, "cache", "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			// stage/hop -> cache/sub: ".." after it is cache, while by spelling it is stage.
			if err := os.MkdirAll(filepath.Join(home, "stage"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, "../cache/sub", filepath.Join(home, "stage", "hop"))
			alias := linkedSpaces(t, home, target)
			t.Setenv("PIP_CACHE_DIR", filepath.Join(home, "cache"))

			if surveyedToolCaches(t)["pip"] {
				t.Fatal("the survey lists a pip row over a link ~/spaces goes through")
			}
			if code, errCode := deleteToolCache("pip"); code != http.StatusConflict || errCode != "cache_overlaps_spaces" {
				t.Fatalf("delete = %d %q, want 409 cache_overlaps_spaces", code, errCode)
			}
			if !pathExists(alias) || !pathExists(filepath.Join(home, "spaces", "q3-abc123", "doc")) {
				t.Fatal("~/spaces no longer resolves")
			}
		})
	}
}

// A folder ~/spaces only passes through on its way (".." back out of it) is needed too.
func TestCacheHoldingATraversedFolderIsProtected(t *testing.T) {
	home, _ := isolateToolCaches(t)
	cache := filepath.Join(home, "cache")
	writeSized(t, filepath.Join(cache, "sub", "x"), 100)
	writeSized(t, filepath.Join(home, "data", "q3-abc123", "doc"), 100)
	mustSymlink(t, "cache/sub/../../data", filepath.Join(home, "spaces"))
	t.Setenv("PIP_CACHE_DIR", cache)
	if code, errCode := deleteToolCache("pip"); code != http.StatusConflict || errCode != "cache_overlaps_spaces" {
		t.Fatalf("delete = %d %q, want 409 cache_overlaps_spaces", code, errCode)
	}
	if !pathExists(filepath.Join(home, "spaces", "q3-abc123", "doc")) {
		t.Fatal("~/spaces no longer resolves")
	}
}

// A ~/spaces chain that the kernel cannot follow (a missing element, a file in the middle, a
// loop) reaches nothing past that point, so it holds back no cache.
func TestUnreachableSpacesChainDoesNotProtectACache(t *testing.T) {
	for _, tc := range []struct{ name, target string }{
		{"missing element", "missing/../cache/alias"},
		{"file in the middle", "file/../cache/alias"},
		{"file inside the cache in the middle", "cache/blob/../../data"},
		{"unsearchable folder", "locked/../cache/alias"},
		{"loop", "spaces"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, _ := isolateToolCaches(t)
			if tc.name == "unsearchable folder" {
				if os.Geteuid() == 0 {
					t.Skip("root searches any folder")
				}
				locked := filepath.Join(home, "locked")
				if err := os.Mkdir(locked, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
			}
			writeSized(t, filepath.Join(home, "file"), 1)
			writeSized(t, filepath.Join(home, "cache", "blob"), 500)
			mustSymlink(t, filepath.Join(home, "data"), filepath.Join(home, "cache", "alias"))
			mustSymlink(t, tc.target, filepath.Join(home, "spaces"))
			t.Setenv("PIP_CACHE_DIR", filepath.Join(home, "cache"))
			if !surveyedToolCaches(t)["pip"] {
				t.Fatal("pip row missing")
			}
			if code, errCode := deleteToolCache("pip"); code != http.StatusOK {
				t.Fatalf("delete = %d %q", code, errCode)
			}
		})
	}
}

// repoint swaps the link at p to target.
func repoint(t *testing.T, p, target string) {
	t.Helper()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, target, p)
}

func setHook(t *testing.T, hook *func(), f func()) {
	t.Helper()
	old := *hook
	*hook = f
	t.Cleanup(func() { *hook = old })
}

// A cache link repointed at ~/spaces while a DELETE is running is never followed: before the
// directory is resolved the request is refused, after it the checked directory is emptied, and
// a directory exchanged under the checked path is refused.
func TestCacheRepointedAtSpacesDuringDelete(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hook     *func()
		swapReal bool
		code     int
		errCode  string
		emptied  bool
	}{
		{"before it is resolved", &beforeCacheResolve, false, http.StatusConflict, "cache_overlaps_spaces", false},
		{"after it is checked", &beforeCacheOpen, false, http.StatusOK, "", true},
		{"its target replaced after the check", &beforeCacheOpen, true, http.StatusConflict, "cache_changed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, _ := isolateToolCaches(t)
			spaces := filepath.Join(home, "spaces")
			keep := filepath.Join(spaces, "q3-abc123", "doc")
			writeSized(t, keep, 100)
			real := filepath.Join(home, "elsewhere", "pip")
			writeSized(t, filepath.Join(real, "http", "x"), 500)
			link := filepath.Join(home, "pip-link")
			mustSymlink(t, real, link)
			t.Setenv("PIP_CACHE_DIR", link)
			setHook(t, tc.hook, func() {
				if !tc.swapReal {
					repoint(t, link, spaces)
					return
				}
				if err := os.Rename(real, real+".moved"); err != nil {
					t.Fatal(err)
				}
				mustSymlink(t, spaces, real)
			})

			if code, errCode := deleteToolCache("pip"); code != tc.code || errCode != tc.errCode {
				t.Fatalf("delete = %d %q, want %d %q", code, errCode, tc.code, tc.errCode)
			}
			if !pathExists(keep) {
				t.Fatal("the member's file was removed")
			}
			moved := real
			if tc.swapReal {
				moved += ".moved"
			}
			if got := !pathExists(filepath.Join(moved, "http")); got != tc.emptied {
				t.Fatalf("checked directory emptied = %v, want %v", got, tc.emptied)
			}
		})
	}
}

// The Gradle rows plan and remove inside the checked directory too.
func TestGradleHomeRepointedAfterTheCheck(t *testing.T) {
	home, _ := isolateToolCaches(t)
	real := filepath.Join(home, "elsewhere", "gradle")
	other := filepath.Join(home, "spaces", "q3-abc123", "gradle")
	for _, g := range []string{real, other} {
		writeSized(t, filepath.Join(g, "caches", "7.6", "x"), 100)
	}
	wrapperProps(t, filepath.Join(home, "repos", "app"), "gradle-8.1.1-bin.zip")
	link := filepath.Join(home, "gradle-link")
	mustSymlink(t, real, link)
	t.Setenv("GRADLE_USER_HOME", link)
	setHook(t, &beforeCacheOpen, func() { repoint(t, link, other) })

	if code, errCode := deleteToolCache("gradle-caches"); code != http.StatusOK {
		t.Fatalf("delete = %d %q", code, errCode)
	}
	if !pathExists(filepath.Join(other, "caches", "7.6", "x")) {
		t.Fatal("the repointed directory was emptied")
	}
	if pathExists(filepath.Join(real, "caches", "7.6")) {
		t.Fatal("the checked directory was not emptied")
	}
}

// The resolved directory itself can change once it was there: gone, turned into another kind of
// entry, or (noFollow rows) become a link. None of these is "already empty".
func TestCacheDirectoryChangedUnderTheDelete(t *testing.T) {
	moveAway := func(t *testing.T, real string) {
		if err := os.Rename(real, real+".moved"); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, row, rel string
		hook           *func()
		change         func(t *testing.T, home, real string)
	}{
		{"gone", "pip", ".cache/pip", &beforeCacheOpen, func(t *testing.T, _, real string) { moveAway(t, real) }},
		{"a dangling link", "pip", ".cache/pip", &beforeCacheOpen, func(t *testing.T, _, real string) {
			moveAway(t, real)
			mustSymlink(t, "nowhere", real)
		}},
		{"a file", "pip", ".cache/pip", &beforeCacheOpen, func(t *testing.T, _, real string) {
			moveAway(t, real)
			writeSized(t, real, 1)
		}},
		{"a file before it is resolved", "pip", ".cache/pip", &beforeCacheResolve, func(t *testing.T, _, real string) {
			moveAway(t, real)
			writeSized(t, real, 1)
		}},
		{"its parent a file before it is resolved", "pip", ".cache/pip", &beforeCacheResolve, func(t *testing.T, _, real string) {
			moveAway(t, filepath.Dir(real))
			writeSized(t, filepath.Dir(real), 1)
		}},
		{"gone before it is resolved", "pip", ".cache/pip", &beforeCacheResolve, func(t *testing.T, _, real string) { moveAway(t, real) }},
		{"a link before a noFollow row is resolved", "maven", ".m2/repository", &beforeCacheResolve, func(t *testing.T, home, real string) {
			moveAway(t, real)
			mustSymlink(t, filepath.Join(home, "other"), real)
		}},
		{"moved into ~/spaces after the open", "pip", ".cache/pip", &beforeCacheRemove, func(t *testing.T, home, real string) {
			if err := os.Rename(real, filepath.Join(home, "spaces", "q3-abc123", "archive")); err != nil {
				t.Fatal(err)
			}
		}},
		{"its parent moved into ~/spaces behind a link", "pip", ".cache/pip", &beforeCacheRemove, func(t *testing.T, home, real string) {
			to := filepath.Join(home, "spaces", "q3-abc123", "archive")
			if err := os.Rename(filepath.Dir(real), to); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, to, filepath.Dir(real))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, _ := isolateToolCaches(t)
			writeSized(t, filepath.Join(home, "spaces", "q3-abc123", "doc"), 100)
			writeSized(t, filepath.Join(home, "other", "keep"), 100)
			real := filepath.Join(home, filepath.FromSlash(tc.rel))
			writeSized(t, filepath.Join(real, "http", "x"), 500)
			done := false
			setHook(t, tc.hook, func() {
				if !done {
					done = true
					tc.change(t, home, real)
				}
			})
			if code, errCode := deleteToolCache(tc.row); code != http.StatusConflict || errCode != "cache_changed" {
				t.Fatalf("delete = %d %q, want 409 cache_changed", code, errCode)
			}
			survivors := 0
			_ = filepath.WalkDir(home, func(p string, d os.DirEntry, _ error) error {
				if d != nil && d.Name() == "x" {
					survivors++
				}
				return nil
			})
			if survivors != 1 || !pathExists(filepath.Join(home, "other", "keep")) {
				t.Fatalf("something was removed (cache files left: %d)", survivors)
			}
		})
	}
}

// A Gradle plan is read by path: when another directory has taken that path, its plan is not
// applied to the one that was opened.
func TestGradlePlanOfAnotherDirectoryIsNotApplied(t *testing.T) {
	home, _ := isolateToolCaches(t)
	real := filepath.Join(home, ".gradle", "caches")
	for _, v := range []string{"7.6", "8.14.3"} {
		writeSized(t, filepath.Join(real, v, "x"), 100)
	}
	wrapperProps(t, filepath.Join(home, "repos", "app"), "gradle-8.1.1-bin.zip")
	done := false
	setHook(t, &beforeCacheRemove, func() {
		if done {
			return
		}
		done = true
		if err := os.Rename(real, real+".moved"); err != nil {
			t.Fatal(err)
		}
		writeSized(t, filepath.Join(real, "8.14.3", "x"), 100)
	})
	if code, errCode := deleteToolCache("gradle-caches"); code != http.StatusConflict || errCode != "cache_changed" {
		t.Fatalf("delete = %d %q, want 409 cache_changed", code, errCode)
	}
	if !pathExists(filepath.Join(real+".moved", "8.14.3", "x")) || !pathExists(filepath.Join(real+".moved", "7.6", "x")) {
		t.Fatal("removed from a directory the plan was not read from")
	}
}

// The same before the plan is read: another directory with nothing to remove, or one that
// cannot be listed, is neither a success nor its own plan's error.
func TestGradleDirectoryReplacedBeforeThePlan(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace func(t *testing.T, real string)
	}{
		{"by an empty one", func(t *testing.T, real string) {
			if err := os.Mkdir(real, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"by one with other versions", func(t *testing.T, real string) {
			writeSized(t, filepath.Join(real, "6.9", "x"), 100)
		}},
		{"by a file", func(t *testing.T, real string) { writeSized(t, real, 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, _ := isolateToolCaches(t)
			real := filepath.Join(home, ".gradle", "caches")
			writeSized(t, filepath.Join(real, "7.6", "x"), 100)
			wrapperProps(t, filepath.Join(home, "repos", "app"), "gradle-8.1.1-bin.zip")
			setHook(t, &beforeCacheList, func() {
				if err := os.Rename(real, real+".moved"); err != nil {
					t.Fatal(err)
				}
				tc.replace(t, real)
			})
			if code, errCode := deleteToolCache("gradle-caches"); code != http.StatusConflict || errCode != "cache_changed" {
				t.Fatalf("delete = %d %q, want 409 cache_changed", code, errCode)
			}
			if !pathExists(filepath.Join(real+".moved", "7.6", "x")) {
				t.Fatal("removed from the opened directory")
			}
		})
	}
}

// An opened cache with nothing to remove is checked too: the size walk may have read the
// directory that took its place.
func TestEmptyCacheReplacedBeforeTheSizeWalk(t *testing.T) {
	home, _ := isolateToolCaches(t)
	real := filepath.Join(home, ".cache", "pip")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	setHook(t, &beforeCacheList, func() {
		if err := os.Rename(real, real+".moved"); err != nil {
			t.Fatal(err)
		}
		writeSized(t, filepath.Join(real, "http", "x"), 500)
	})
	if code, errCode := deleteToolCache("pip"); code != http.StatusConflict || errCode != "cache_changed" {
		t.Fatalf("delete = %d %q, want 409 cache_changed", code, errCode)
	}
}

// A Gradle cache that cannot be listed stays pins_unknown, as its own plan would say.
func TestUnlistableGradleCacheIsPinsUnknown(t *testing.T) {
	home, _ := isolateToolCaches(t)
	writeSized(t, filepath.Join(home, ".gradle", "caches"), 1)
	if code, errCode := deleteToolCache("gradle-caches"); code != http.StatusConflict || errCode != "pins_unknown" {
		t.Fatalf("delete = %d %q, want 409 pins_unknown", code, errCode)
	}
}

// The trim resolves the cache directory again, so it asks about what it resolved.
func TestGoBuildCacheResolvedIntoSpacesIsRefused(t *testing.T) {
	home, _ := isolateToolCaches(t)
	writeSized(t, filepath.Join(home, "spaces", "q3-abc123", "doc"), 100)
	for dir, want := range map[string]bool{
		filepath.Join(home, "spaces", "q3-abc123"): false,
		filepath.Join(home, ".cache", "go-build"):  true,
	} {
		if got := goBuildCacheAllowed(dir); got != want {
			t.Errorf("goBuildCacheAllowed(%s) = %v, want %v", dir, got, want)
		}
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
	if code, _ := deleteToolCache("pip"); code != http.StatusOK {
		t.Fatalf("delete status = %d, want 200", code)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("not emptied: %v", ents)
	}
}
