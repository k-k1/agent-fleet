package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// swapAround puts another directory at real while the opened one is read and puts the opened
// one back before it is re-checked: the answer must describe the opened directory, not the one
// that stood at its path meanwhile.
func swapAround(t *testing.T, real string, other func(t *testing.T, at string)) {
	t.Helper()
	setHook(t, &beforeCacheList, func() {
		if err := os.Rename(real, real+".opened"); err != nil {
			t.Fatal(err)
		}
		other(t, real)
	})
	setHook(t, &afterCacheList, func() {
		if err := os.Rename(real, real+".other"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(real+".opened", real); err != nil {
			t.Fatal(err)
		}
	})
}

func decodeEmptied(t *testing.T, code int, body []byte) toolCacheEmptied {
	t.Helper()
	if code != http.StatusOK {
		t.Fatalf("delete = %d %s, want 200", code, body)
	}
	var got toolCacheEmptied
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestEmptiedCountsAreTheOpenedDirectorys(t *testing.T) {
	home, _ := isolateToolCaches(t)
	real := filepath.Join(home, ".cache", "pip")
	writeSized(t, filepath.Join(real, "http", "x"), 500)
	swapAround(t, real, func(t *testing.T, at string) {
		writeSized(t, filepath.Join(at, "a"), 7000)
		writeSized(t, filepath.Join(at, "b"), 7000)
	})
	rec := deleteRow(t, "pip")
	got := decodeEmptied(t, rec.Code, rec.Body.Bytes())
	if got.Bytes != 500 || got.Files != 1 {
		t.Fatalf("emptied %d bytes in %d files, want the opened directory's 500 in 1", got.Bytes, got.Files)
	}
	if pathExists(filepath.Join(real, "http")) {
		t.Fatal("the opened directory was not emptied")
	}
	if !pathExists(filepath.Join(real+".other", "a")) || !pathExists(filepath.Join(real+".other", "b")) {
		t.Fatal("the directory swapped in meanwhile was touched")
	}
}

// The Gradle plan is the opened directory's too: a version only the swapped-in directory holds
// is not planned, one only the opened directory holds is, and both are sized from the opened
// directory (7.6 differs in size between the two).
func TestGradlePlanIsTheOpenedDirectorys(t *testing.T) {
	home, _ := isolateToolCaches(t)
	real := filepath.Join(home, ".gradle", "caches")
	writeSized(t, filepath.Join(real, "7.6", "x"), 100)
	writeSized(t, filepath.Join(real, "7.7", "x"), 50) // only the opened directory has it
	writeSized(t, filepath.Join(real, "8.1.1", "x"), 100)
	wrapperProps(t, filepath.Join(home, "repos", "app"), "gradle-8.1.1-bin.zip")
	swapAround(t, real, func(t *testing.T, at string) {
		writeSized(t, filepath.Join(at, "6.9", "x"), 9000)
		writeSized(t, filepath.Join(at, "7.6", "x"), 9000)
	})
	rec := deleteRow(t, "gradle-caches")
	got := decodeEmptied(t, rec.Code, rec.Body.Bytes())
	if got.Bytes != 150 || got.Files != 2 {
		t.Fatalf("emptied %d bytes in %d files, want 7.6's and 7.7's 150 in 2", got.Bytes, got.Files)
	}
	if pathExists(filepath.Join(real, "7.6")) || pathExists(filepath.Join(real, "7.7")) || !pathExists(filepath.Join(real, "8.1.1", "x")) {
		t.Fatal("the opened directory's plan was not applied as planned")
	}
	if !pathExists(filepath.Join(real+".other", "6.9", "x")) || !pathExists(filepath.Join(real+".other", "7.6", "x")) {
		t.Fatal("the directory swapped in meanwhile was touched")
	}
}

// A cache moved while one of its entries is being removed recursively is left alone from the
// next unlink on: what is still in it stays where it went.
func TestCacheMovedDuringARecursiveRemovalStops(t *testing.T) {
	for _, tc := range []struct{ row, rel, entry string }{
		{"pip", ".cache/pip", "http"},
		{"gradle-caches", ".gradle/caches", "7.6"},
	} {
		t.Run(tc.row, func(t *testing.T) {
			home, _ := isolateToolCaches(t)
			real := filepath.Join(home, filepath.FromSlash(tc.rel))
			for _, f := range []string{"a", "b", "c", "d"} {
				writeSized(t, filepath.Join(real, tc.entry, "sub", f), 10)
			}
			wrapperProps(t, filepath.Join(home, "repos", "app"), "gradle-8.1.1-bin.zip")
			moved := filepath.Join(home, "spaces", "q3-abc123", "archive")
			if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
				t.Fatal(err)
			}
			unlinks := 0
			setHook(t, &beforeCacheUnlink, func() {
				// Asked before the entry, sub and the first file, which goes: the move lands mid-removal.
				if unlinks++; unlinks == 4 {
					if err := os.Rename(real, moved); err != nil {
						t.Fatal(err)
					}
				}
			})
			if code, errCode := deleteToolCache(tc.row); code != http.StatusConflict || errCode != "cache_changed" {
				t.Fatalf("delete = %d %q, want 409 cache_changed", code, errCode)
			}
			left := 0
			for _, f := range []string{"a", "b", "c", "d"} {
				if pathExists(filepath.Join(moved, tc.entry, "sub", f)) {
					left++
				}
			}
			if left != 3 {
				t.Fatalf("%d of the 3 files not yet removed at the move stayed where it went", left)
			}
		})
	}
}

// The size walk inside an opened directory counts what a removal through it reaches: no link
// is followed, the walked name's own included, and names that are not UTF-8 are walked too.
func TestWalkSizeInFollowsNoLinkAndAnyName(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	writeSized(t, filepath.Join(outside, "big"), 9000)
	writeSized(t, filepath.Join(dir, "in", "f"), 10)
	writeSized(t, filepath.Join(dir, "in", "\xff\xfe", "g"), 20)
	mustSymlink(t, outside, filepath.Join(dir, "in", "link"))
	mustSymlink(t, outside, filepath.Join(dir, "top-link"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, tc := range []struct {
		name  string
		bytes int64
		files int
	}{
		{".", 30, 2},
		{"in", 30, 2},
		{"top-link", 0, 0},
	} {
		budget := toolCacheMaxEntries
		if b, f := walkSizeIn(root, tc.name, &budget); b != tc.bytes || f != tc.files {
			t.Errorf("%s: %d bytes in %d files, want %d in %d", tc.name, b, f, tc.bytes, tc.files)
		}
	}
}

// walkSizeIn counts what walkSize counts, in the same order, so a budget that runs out stops
// both at the same entry.
func TestWalkSizeInMatchesWalkSizeUnderAnyBudget(t *testing.T) {
	dir := t.TempDir()
	for i, rel := range []string{"z/big", "a/1", "a/2/x", "m", "b/c/d/e", "b/f", "aa/hidden", "ab/inner/q", "ab/r"} {
		writeSized(t, filepath.Join(dir, rel), 10<<i)
	}
	// aa is unreadable, so it is listed by neither walk: each spends one more unit on the error.
	// ab is readable but not searchable: its entries are listed but cannot be stat'ed or opened.
	for d, mode := range map[string]os.FileMode{"aa": 0o300, "ab": 0o400} {
		if err := os.Chmod(filepath.Join(dir, d), mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, d), 0o755) })
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for n := 0; n <= 22; n++ {
		pb, ib := n, n
		wb, wf := walkSize(dir, &pb)
		gb, gf := walkSizeIn(root, ".", &ib)
		if gb != wb || gf != wf || ib != pb {
			t.Errorf("budget %d: walkSizeIn %d bytes %d files (%d left), walkSize %d %d (%d left)", n, gb, gf, ib, wb, wf, pb)
		}
	}
}

// A cache that loses read permission after it was listed is still emptied, as on main: the
// removal goes through the opened directory, which needs none.
func TestCacheMadeUnreadableAfterTheListingIsEmptied(t *testing.T) {
	home, _ := isolateToolCaches(t)
	real := filepath.Join(home, ".cache", "pip")
	writeSized(t, filepath.Join(real, "http", "x"), 500)
	writeSized(t, filepath.Join(real, "top"), 5)
	setHook(t, &afterCacheList, func() {
		if err := os.Chmod(real, 0o300); err != nil {
			t.Fatal(err)
		}
	})
	t.Cleanup(func() { _ = os.Chmod(real, 0o755) })
	rec := deleteRow(t, "pip")
	got := decodeEmptied(t, rec.Code, rec.Body.Bytes())
	if got.Files != 2 {
		t.Fatalf("emptied %d files, want 2", got.Files)
	}
	_ = os.Chmod(real, 0o755)
	if pathExists(filepath.Join(real, "http")) || pathExists(filepath.Join(real, "top")) {
		t.Fatal("the cache was not emptied")
	}
}
