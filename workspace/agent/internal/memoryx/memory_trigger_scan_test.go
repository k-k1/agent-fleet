package memoryx

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A directory is entered only while something beneath it could match an Include glob; that is
// what keeps the walk out of the per-session directories (#5752).
func TestMemoryDirCanHold(t *testing.T) {
	claude := memoryRoot{Include: []string{memoryClaudeInclude}}
	muse := memoryRoot{Include: []string{"personal/**/*.md", "projects/**/*.md"}}
	codex := memoryRoot{Include: []string{"**"}}
	cases := []struct {
		name string
		r    memoryRoot
		rel  string
		want bool
	}{
		{"claude: project dir", claude, "-home-dev-repos-demo", true},
		{"claude: memory dir", claude, "-home-dev-repos-demo/memory", true},
		{"claude: nested memory dir", claude, "-home-dev-repos-demo/memory/nested", true},
		{"claude: session dir", claude, "-home-dev-repos-demo/0f1e2d3c", false},
		{"claude: subagents dir", claude, "-home-dev-repos-demo/subagents", false},
		{"claude: memory-like dir below a session", claude, "-home-dev-repos-demo/0f1e2d3c/memory", false},
		{"muse: personal", muse, "personal", true},
		{"muse: nested under projects", muse, "projects/x/y", true},
		{"muse: unrelated top-level dir", muse, "locks", false},
		{"literal pattern: a prefix of it", memoryRoot{Include: []string{"a/b"}}, "a", true},
		{"literal pattern: the file's own path is not a directory to enter", memoryRoot{Include: []string{"a/b"}}, "a/b", false},
		{"codex: anything", codex, "skills/demo", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := memoryDirCanHold(c.r, c.rel); got != c.want {
				t.Fatalf("memoryDirCanHold(%q) = %v, want %v", c.rel, got, c.want)
			}
		})
	}
}

// Pruning must not change what is collected: every real root yields the same files as an
// unpruned walk that applies only the file-level allowlist.
func TestMemoryCollectPruningKeepsEveryAllowedFile(t *testing.T) {
	_, cfg, slug := memoryTestEnv(t)
	// A session directory holding a file shaped like memory, which the glob never matched.
	memoryWrite(t, filepath.Join(cfg, "projects", slug, "0f1e2d3c", "memory", "x.md"), "no\n")
	for _, r := range memoryRoots() {
		want := map[string]bool{}
		_ = filepath.WalkDir(r.Dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			if rel, e := filepath.Rel(r.Dir, p); e == nil && memoryAllowed(r, rel) {
				want[filepath.ToSlash(rel)] = true
			}
			return nil
		})
		got := map[string]bool{}
		for _, f := range memoryCollect(r) {
			got[f.Rel] = true
		}
		if len(want) == 0 && r.Kind != "muse" { // the fixture has no muse store
			t.Fatalf("%s: the fixture has no allowed file, the comparison proves nothing", r.Kind)
		}
		for rel := range want {
			if !got[rel] {
				t.Errorf("%s: pruned walk lost %s", r.Kind, rel)
			}
		}
		for rel := range got {
			if !want[rel] {
				t.Errorf("%s: pruned walk gained %s", r.Kind, rel)
			}
		}
	}
}

func memoryTestClaudeRoot(t *testing.T) (memoryRoot, string) {
	t.Helper()
	r, ok := memoryRootByKind("claude")
	if !ok {
		t.Fatal("no claude root")
	}
	return r, r.Dir
}

func memorySetMTime(t *testing.T, p string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

// The cached poll agrees with a full walk whenever the cache is cold, and a change to a known
// memory/ directory is seen on every call.
func TestMemoryRootNewestMatchesFullWalk(t *testing.T) {
	_, cfg, slug := memoryTestEnv(t)
	r, projects := memoryTestClaudeRoot(t)
	old := time.Now().Add(-time.Hour)
	for _, f := range memoryCollect(r) {
		memorySetMTime(t, f.Abs, old)
	}
	memorySetMTime(t, projects, old)
	now := time.Now()

	if got := memoryRootNewest(r, now); !got.Equal(time.Unix(old.Unix(), 0)) {
		t.Fatalf("cold poll = %v, want %v", got, old)
	}
	touched := now.Add(-time.Minute)
	memorySetMTime(t, filepath.Join(cfg, "projects", slug, "memory", "nested", "b.md"), touched)
	if got := memoryRootNewest(r, now); !got.Equal(time.Unix(touched.Unix(), 0)) {
		t.Fatalf("edit in a known memory dir not seen: %v, want %v", got, touched)
	}
}

// What the cache costs and what it must not: a new project directory moves projects/'s mtime
// and is seen at once; a memory/ directory born inside a known project is seen at the next
// full re-listing; a listing taken while projects/ was still being written is not trusted.
func TestMemoryRootNewestCache(t *testing.T) {
	memoryTestEnv(t)
	r, projects := memoryTestClaudeRoot(t)
	old := time.Now().Add(-time.Hour)
	for _, f := range memoryCollect(r) {
		memorySetMTime(t, f.Abs, old)
	}
	quiet := filepath.Join(projects, "-quiet") // a known project without a memory/ yet
	memoryMkdirAll(t, quiet)
	memorySetMTime(t, projects, old)
	now := time.Now()
	oldSec := time.Unix(old.Unix(), 0)

	if got := memoryRootNewest(r, now); !got.Equal(oldSec) {
		t.Fatalf("baseline = %v, want %v", got, oldSec)
	}

	// memory/ appears inside an already listed project: projects/ does not change.
	fresh := now.Add(-time.Minute)
	memoryWrite(t, filepath.Join(quiet, "memory", "new.md"), "x\n")
	memorySetMTime(t, filepath.Join(quiet, "memory", "new.md"), fresh)
	memorySetMTime(t, projects, old)
	if got := memoryRootNewest(r, now.Add(time.Minute)); !got.Equal(oldSec) {
		t.Fatalf("a memory dir in a known project was seen before the re-listing: %v", got)
	}
	if got := memoryRootNewest(r, now.Add(memoryTriggerRescanEvery+time.Minute)); !got.Equal(time.Unix(fresh.Unix(), 0)) {
		t.Fatalf("the re-listing missed the new memory dir: %v", got)
	}

	// A new project directory moves projects/'s mtime: seen on the next call.
	newer := now.Add(-30 * time.Second)
	memoryWrite(t, filepath.Join(projects, "-another", "memory", "n.md"), "y\n")
	memorySetMTime(t, filepath.Join(projects, "-another", "memory", "n.md"), newer)
	if got := memoryRootNewest(r, now.Add(memoryTriggerRescanEvery+2*time.Minute)); !got.Equal(time.Unix(newer.Unix(), 0)) {
		t.Fatalf("a new project directory was not seen: %v", got)
	}
}

func TestMemoryRootNewestDoesNotTrustAFreshProjectsMTime(t *testing.T) {
	memoryTestEnv(t)
	r, projects := memoryTestClaudeRoot(t)
	now := time.Now()
	// projects/ was just modified: the listing cannot rule out a second change in the same
	// timestamp tick, so the next poll must list again.
	memorySetMTime(t, projects, now)
	_ = memoryRootNewest(r, now)
	late := now.Add(time.Second)
	memoryWrite(t, filepath.Join(projects, "-late", "memory", "l.md"), "z\n")
	memorySetMTime(t, filepath.Join(projects, "-late", "memory", "l.md"), late)
	memorySetMTime(t, projects, now) // the mtime did not move
	if got := memoryRootNewest(r, now.Add(time.Second)); !got.Equal(time.Unix(late.Unix(), 0)) {
		t.Fatalf("an untrusted listing was reused: %v", got)
	}
}

// A symlinked root or project directory is not walked, in the cached poll as in memoryCollect.
func TestMemoryRootNewestIgnoresSymlinks(t *testing.T) {
	home, cfg, _ := memoryTestEnv(t)
	r, projects := memoryTestClaudeRoot(t)
	outside := filepath.Join(home, "outside")
	memoryWrite(t, filepath.Join(outside, "memory", "o.md"), "o\n")
	if err := os.Symlink(outside, filepath.Join(projects, "-linked")); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	memorySetMTime(t, filepath.Join(outside, "memory", "o.md"), future)
	if got := memoryRootNewest(r, time.Now()); got.After(time.Now()) {
		t.Fatalf("a symlinked project directory was followed: %v", got)
	}
	// And a root that is itself a symlink yields nothing.
	moved := filepath.Join(cfg, "projects-real")
	if err := os.Rename(projects, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, projects); err != nil {
		t.Fatal(err)
	}
	if got := memoryRootNewest(r, time.Now()); !got.IsZero() {
		t.Fatalf("a symlinked root was walked: %v", got)
	}
}
