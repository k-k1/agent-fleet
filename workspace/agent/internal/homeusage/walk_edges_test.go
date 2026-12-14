package homeusage

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// blocksOf is the allocated bytes of p's own entry, a link not followed.
func blocksOf(t *testing.T, p string) int64 {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Blocks * 512
}

// treeBelow sums the allocated bytes of everything under root, root's own entry left out and
// no link followed: what the walk should report as the total of a home it can read in full.
func treeBelow(t *testing.T, root string) int64 {
	t.Helper()
	var n int64
	err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if p != root {
			n += fi.Sys().(*syscall.Stat_t).Blocks * 512
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func catSum(u *Usage) int64 {
	var s int64
	for _, c := range u.Categories {
		s += c.Bytes
	}
	return s
}

func cfgFor(home string) Config {
	return Config{Home: home, Repos: filepath.Join(home, "repos"), AfWork: filepath.Join(home, ".af-work")}
}

// A directory the walk cannot list is counted in Unreadable, its own entry is still a byte of
// home, and the walk goes on: one locked folder must not blank the whole breakdown.
func TestMeasureSurvivesAnUnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 directory")
	}
	home := t.TempDir()
	write(t, filepath.Join(home, "a", "one"), 8000)
	write(t, filepath.Join(home, "locked", "hidden"), 5000)
	write(t, filepath.Join(home, "z", "two"), 4000) // sorts after "locked": proves the walk went on
	locked := filepath.Join(home, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	u := measure(t, cfgFor(home))
	if u.Unreadable != 1 {
		t.Fatalf("unreadable = %d, want 1", u.Unreadable)
	}
	want := blocksOf(t, filepath.Join(home, "a")) + blocksOf(t, filepath.Join(home, "a", "one")) +
		blocksOf(t, locked) +
		blocksOf(t, filepath.Join(home, "z")) + blocksOf(t, filepath.Join(home, "z", "two"))
	if u.Total != want {
		t.Fatalf("total = %d, want %d (what the locked folder holds is in no figure)", u.Total, want)
	}
	if catSum(u) != u.Total {
		t.Fatalf("categories sum to %d, total %d", catSum(u), u.Total)
	}
}

// No link is followed: a link into a sibling directory, to another copy's node_modules, out
// of home and to nothing each count as the link alone, so the tree they point at is counted
// once, where it lives.
func TestMeasureFollowsNoLink(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(home, "data", "big"), 50000)
	write(t, filepath.Join(home, "repos", "app", "node_modules", "pkg", "index.js"), 40000)
	write(t, filepath.Join(home, "repos", "app@wip", "README"), 100)
	write(t, filepath.Join(outside, "huge"), 90000)
	links := map[string]string{
		filepath.Join(home, "sibling"):                          filepath.Join(home, "data"),
		filepath.Join(home, "repos", "app@wip", "node_modules"): filepath.Join(home, "repos", "app", "node_modules"),
		filepath.Join(home, "out"):                              outside,
		filepath.Join(home, "dangling"):                         filepath.Join(home, "nowhere"),
	}
	for l, target := range links {
		if err := os.Symlink(target, l); err != nil {
			t.Fatal(err)
		}
	}

	u := measure(t, cfgFor(home))
	if want := treeBelow(t, home); u.Total != want {
		t.Fatalf("total = %d, want %d: a link was followed or a target counted twice", u.Total, want)
	}
	if catSum(u) != u.Total {
		t.Fatalf("categories sum to %d, total %d", catSum(u), u.Total)
	}
	wt := filepath.Join(home, "repos", "app@wip")
	want := blocksOf(t, wt) + treeBelow(t, wt) // the link's own entry, not its target's tree
	found := false
	for _, r := range u.Repos {
		if r.Name == "app@wip" {
			found = true
			if r.Bytes != want {
				t.Fatalf("app@wip = %d bytes, want %d: its node_modules link was followed", r.Bytes, want)
			}
		}
	}
	if !found {
		t.Fatalf("no app@wip row in %+v", u.Repos)
	}
}

// Two names for one file are one file's bytes, wherever the second is met.
func TestMeasureCountsAHardLinkOnce(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, "a", "big"), 70000)
	if err := os.MkdirAll(filepath.Join(home, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(home, "a", "big"), filepath.Join(home, "b", "big-again")); err != nil {
		t.Fatal(err)
	}

	u := measure(t, cfgFor(home))
	want := treeBelow(t, home) - blocksOf(t, filepath.Join(home, "a", "big"))
	if u.Total != want {
		t.Fatalf("total = %d, want %d (the file counted once)", u.Total, want)
	}
	if u.Approximate {
		t.Fatal("approximate with one hard link")
	}
}

func catBytes(u *Usage, key string) (int64, int64) {
	for _, c := range u.Categories {
		if c.Key == key {
			return c.Bytes, c.Reclaimable
		}
	}
	return 0, 0
}

// A root that is a link into the working copies or ~/.af-work keeps those bytes where they were
// classified: the deepest root wins, so ~/spaces -> ~/repos/app/sub would otherwise move sub out
// of "Working copies", and for an af-work folder the orphan figure would stay in that category.
func TestMeasureRootLinkedIntoAnotherRootKeepsItsClassification(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		cat          string
	}{
		{"repos", filepath.Join("repos", "app", "sub"), CatSource},
		{"af-work", filepath.Join(".af-work", "sgone01"), CatAfWork},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			write(t, filepath.Join(home, tc.target, "big"), 60000)
			write(t, filepath.Join(home, "repos", "app", "main.go"), 4000)
			target := filepath.Join(home, tc.target)
			if err := os.Symlink(target, filepath.Join(home, "spaces")); err != nil {
				t.Fatal(err)
			}
			cfg := cfgFor(home)
			cfg.Roots = map[string]Root{
				cfg.Repos:                     {Cat: CatSource},
				cfg.AfWork:                    {Cat: CatAfWork, Part: ".af-work"},
				filepath.Join(home, "spaces"): {Cat: CatSpaces, Part: "spaces"},
			}
			cfg.AfWorkOrphans = func() (map[string]bool, bool) { return map[string]bool{"sgone01": true}, true }
			u := measure(t, cfg)

			if b, _ := catBytes(u, CatSpaces); b != 0 {
				t.Fatalf("spaces = %d bytes: the link carved its target out of %s", b, tc.cat)
			}
			if b, _ := catBytes(u, tc.cat); b < 60000 {
				t.Fatalf("%s = %d bytes, want the target's 60000 kept in it", tc.cat, b)
			}
			if want := treeBelow(t, home); u.Total != want || catSum(u) != u.Total {
				t.Fatalf("total = %d, categories %d, want %d", u.Total, catSum(u), want)
			}
			if tc.cat == CatAfWork {
				// Only the folder's own bytes are orphans; the link entry sits outside it.
				var want int64
				for _, f := range u.AfWork {
					if f.Orphan {
						want += f.Bytes
					}
				}
				if _, rec := catBytes(u, CatAfWork); rec != want || want < 60000 {
					t.Fatalf("af_work reclaimable = %d, orphans hold %d", rec, want)
				}
			}
		})
	}
}

// The control: a root that is a link to a folder no other root covers is still filed by its
// target.
func TestMeasureRootLinkedToUnclassifiedFolderIsFiledByTarget(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, "disk", "ws", "doc"), 60000)
	if err := os.Symlink(filepath.Join(home, "disk", "ws"), filepath.Join(home, "spaces")); err != nil {
		t.Fatal(err)
	}
	cfg := cfgFor(home)
	cfg.Roots = map[string]Root{filepath.Join(home, "spaces"): {Cat: CatSpaces, Part: "spaces"}}
	u := measure(t, cfg)
	if b, _ := catBytes(u, CatSpaces); b < 60000 {
		t.Fatalf("spaces = %d bytes", b)
	}
}

// A root written under the working copies is a real place there, not a link into them, and
// keeps its own category (a cache directory inside a copy) whether ~/repos is a real folder or
// itself a link; a link into the same copy still does not carve its target out.
func TestMeasureKeepsARootWrittenInsideAWorkingCopy(t *testing.T) {
	for _, linked := range []bool{false, true} {
		name := "repos real"
		if linked {
			name = "repos linked"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			real := filepath.Join(home, "repos")
			if linked {
				real = filepath.Join(home, "data", "repos")
			}
			write(t, filepath.Join(real, "app", "pip-downloads", "wheel"), 40000)
			write(t, filepath.Join(real, "app", "pip-direct", "wheel"), 20000)
			write(t, filepath.Join(real, "app", "sub", "doc"), 30000)
			write(t, filepath.Join(real, "app", "main.go"), 4000)
			if linked {
				if err := os.Symlink(real, filepath.Join(home, "repos")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(filepath.Join(real, "app", "sub"), filepath.Join(home, "spaces")); err != nil {
				t.Fatal(err)
			}
			cfg := cfgFor(home)
			pip := filepath.Join(cfg.Repos, "app", "pip-downloads")
			cfg.Roots = map[string]Root{
				cfg.Repos: {Cat: CatSource},
				pip:       {Cat: CatToolCache, Part: "pip", Reclaimable: true},
				// The same copy named by its real path (no link in it) is also a real place.
				filepath.Join(real, "app", "pip-direct"): {Cat: CatToolCache, Part: "pip-direct", Reclaimable: true},
				filepath.Join(home, "spaces"):            {Cat: CatSpaces, Part: "spaces"},
			}
			u := measure(t, cfg)
			if b, rec := catBytes(u, CatToolCache); b < 60000 || rec != b {
				t.Fatalf("tool_cache = %d, reclaimable %d: the root inside the copy was dropped", b, rec)
			}
			if b, _ := catBytes(u, CatSpaces); b != 0 {
				t.Fatalf("spaces = %d: the link carved its target out of the copy", b)
			}
			if b, _ := catBytes(u, CatSource); b < 34000 {
				t.Fatalf("source = %d, want the copy's files kept", b)
			}
		})
	}
}

// ~/.af-work and ~/repos as one folder (a link either way) is listed as working copies only:
// no af-work row, no af-work bytes and nothing of it offered as orphaned.
func TestMeasureFilesAFolderSharedByReposAndAfWorkAsWorkingCopies(t *testing.T) {
	for _, tc := range []struct{ name, real, link string }{
		{"af-work links to repos", "repos", ".af-work"},
		{"repos links to af-work", ".af-work", "repos"},
		{"both link elsewhere in home", "data", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			real := filepath.Join(home, tc.real)
			write(t, filepath.Join(real, "app", "main.go"), 40000)
			links := []string{tc.link}
			if tc.link == "" {
				links = []string{"repos", ".af-work"}
			}
			for _, l := range links {
				if err := os.Symlink(real, filepath.Join(home, l)); err != nil {
					t.Fatal(err)
				}
			}
			cfg := cfgFor(home)
			cfg.Roots = map[string]Root{
				cfg.AfWork: {Cat: CatAfWork, Part: ".af-work"},
				cfg.Repos:  {Cat: CatSource},
			}
			cfg.AfWorkOrphans = func() (map[string]bool, bool) { return map[string]bool{"app": true}, true }
			u := measure(t, cfg)

			if b, rec := catBytes(u, CatAfWork); b != 0 || rec != 0 || len(u.AfWork) != 0 {
				t.Fatalf("af_work = %d bytes, %d reclaimable, rows %+v: want none", b, rec, u.AfWork)
			}
			if b, _ := catBytes(u, CatSource); b < 40000 {
				t.Fatalf("source = %d, want the copy's files", b)
			}
			if len(u.Repos) != 1 || u.Repos[0].Name != "app" {
				t.Fatalf("repos = %+v", u.Repos)
			}
		})
	}
}

// Another root linked to the shared folder does not take it from the working copies either,
// its loose files included.
func TestMeasureSharedFolderIsNotClaimedByAnotherRoot(t *testing.T) {
	home := t.TempDir()
	cache := filepath.Join(home, ".cache")
	write(t, filepath.Join(cache, "app", "main.go"), 4000)
	write(t, filepath.Join(cache, "loose"), 40000)
	for _, l := range []string{"repos", ".af-work"} {
		if err := os.Symlink(cache, filepath.Join(home, l)); err != nil {
			t.Fatal(err)
		}
	}
	cfg := cfgFor(home)
	cfg.Roots = map[string]Root{
		cfg.AfWork: {Cat: CatAfWork, Part: ".af-work"},
		cache:      {Cat: CatToolCache, Part: ".cache", Reclaimable: true},
		cfg.Repos:  {Cat: CatSource},
	}
	u := measure(t, cfg)
	if b, rec := catBytes(u, CatToolCache); b != 0 || rec != 0 {
		t.Fatalf("tool_cache = %d bytes, %d reclaimable, want none", b, rec)
	}
	if b, _ := catBytes(u, CatSource); b < 44000 {
		t.Fatalf("source = %d, want the shared folder's files", b)
	}
}
