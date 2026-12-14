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
// is not planned, and a version only the opened one holds is removed.
func TestGradlePlanIsTheOpenedDirectorys(t *testing.T) {
	home, _ := isolateToolCaches(t)
	real := filepath.Join(home, ".gradle", "caches")
	writeSized(t, filepath.Join(real, "7.6", "x"), 100)
	writeSized(t, filepath.Join(real, "8.1.1", "x"), 100)
	wrapperProps(t, filepath.Join(home, "repos", "app"), "gradle-8.1.1-bin.zip")
	swapAround(t, real, func(t *testing.T, at string) {
		writeSized(t, filepath.Join(at, "6.9", "x"), 9000)
		writeSized(t, filepath.Join(at, "7.6", "x"), 9000)
	})
	rec := deleteRow(t, "gradle-caches")
	got := decodeEmptied(t, rec.Code, rec.Body.Bytes())
	if got.Bytes != 100 || got.Files != 1 {
		t.Fatalf("emptied %d bytes in %d files, want 7.6's 100 in 1", got.Bytes, got.Files)
	}
	if pathExists(filepath.Join(real, "7.6")) || !pathExists(filepath.Join(real, "8.1.1", "x")) {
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
				if unlinks++; unlinks == 2 { // one file already gone: the move lands mid-removal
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
