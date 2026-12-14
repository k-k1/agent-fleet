package gocachetrim

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fakeGoCache builds a cache tree: entries (dir/name, age, size) plus the top-level files.
func fakeGoCache(t *testing.T, now time.Time, ents map[string]time.Duration) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".cache", "go-build")
	for rel, age := range ents {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, 1000), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// dirBytes is the size of every regular file under dir.
func dirBytes(dir string) (n uint64) {
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, _ error) error {
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			n += uint64(info.Size())
		}
		return nil
	})
	return n
}

// trimmerFor fakes free space as `free` plus whatever has been deleted from dir since: removing
// a file really frees its bytes, as on a disk.
func trimmerFor(dir string, now time.Time, free, total uint64, on bool) trimmer {
	start := dirBytes(dir)
	return trimmer{
		dir:     func() string { return dir },
		allowed: func(string) bool { return true },
		free:    func() (uint64, uint64, bool) { return free + start - dirBytes(dir), total, true },
		enabled: func() bool { return on },
		now:     func() time.Time { return now },
	}
}

func TestTrimRemovesOnlyOldEntries(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{
		"README":    10 * day, // top-level files are never touched
		"trim.txt":  10 * day,
		"ab/old1-a": 5 * day,
		"ab/old2-d": 3 * day,
		"cd/old3-a": 2 * day,
		"cd/new-a":  time.Hour, // used within the last day: stays
		"zz/odd-a":  9 * day,   // not an entry directory: stays
	})
	// 10% free of 100000: the target needs 10000 bytes, only 3000 are old enough.
	res, trimmed, done := trimmerFor(dir, now, 10000, 100000, true).pass()
	if !trimmed || res.Files != 3 || res.Bytes != 3000 {
		t.Fatalf("res=%+v trimmed=%v", res, trimmed)
	}
	if done {
		t.Fatal("target out of reach: done must be false so the caller backs off")
	}
	for _, gone := range []string{"ab/old1-a", "ab/old2-d", "cd/old3-a"} {
		if exists(filepath.Join(dir, gone)) {
			t.Errorf("%s should be removed", gone)
		}
	}
	for _, kept := range []string{"README", "trim.txt", "cd/new-a", "zz/odd-a"} {
		if !exists(filepath.Join(dir, kept)) {
			t.Errorf("%s must stay", kept)
		}
	}
}

func TestTrimGoesOldestFirstAndStopsAtTheTarget(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{
		"ab/a-a": 9 * day, "ab/b-a": 8 * day, "ab/c-a": 7 * day, "ab/d-a": 6 * day,
	})
	// total 50000: threshold 7500, target 10000; free 7000 needs 3000 = three entries.
	res, _, done := trimmerFor(dir, now, 7000, 50000, true).pass()
	if res.Files != 3 || !done {
		t.Fatalf("res=%+v done=%v", res, done)
	}
	for _, gone := range []string{"ab/a-a", "ab/b-a", "ab/c-a"} {
		if exists(filepath.Join(dir, gone)) {
			t.Errorf("%s is among the three oldest and must go", gone)
		}
	}
	if !exists(filepath.Join(dir, "ab/d-a")) {
		t.Fatal("the newest old entry must stay once the target is met")
	}
}

func TestTrimDoesNothingWhenFreeSpaceIsFine(t *testing.T) {
	now := time.Now()
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * 24 * time.Hour})
	if _, trimmed, _ := trimmerFor(dir, now, 15000, 100000, true).pass(); trimmed || !exists(filepath.Join(dir, "ab/a-a")) {
		t.Fatal("free space at the threshold must trim nothing")
	}
}

func TestTrimDoesNothingWhenDisabled(t *testing.T) {
	now := time.Now()
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * 24 * time.Hour})
	g := trimmerFor(dir, now, 1000, 100000, false)
	if _, trimmed, _ := g.pass(); trimmed || !exists(filepath.Join(dir, "ab/a-a")) {
		t.Fatal("the switch is off: nothing may be removed")
	}
}

// An empty directory means "do not trim" (the caller refuses a cache that overlaps ~/spaces).
// filepath.EvalSymlinks("") answers ".", so without the check the trimmer would work on the
// Agent's own working directory.
func TestTrimWithNoDirectoryNeverTouchesTheWorkingDirectory(t *testing.T) {
	now := time.Now()
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * 24 * time.Hour})
	home := filepath.Dir(filepath.Dir(dir))
	old := filepath.Join(home, "ab", "old")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, make([]byte, 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := now.Add(-9 * 24 * time.Hour)
	if err := os.Chtimes(old, mt, mt); err != nil {
		t.Fatal(err)
	}
	t.Chdir(home)
	g := trimmerFor(dir, now, 1000, 100000, true)
	g.dir = func() string { return "" }
	if _, trimmed, _ := g.pass(); trimmed || !exists(old) {
		t.Fatal("no directory: nothing may be removed, least of all from the working directory")
	}
}

func TestTrimSkipsACacheOutsideHome(t *testing.T) {
	now := time.Now()
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * 24 * time.Hour})
	g := trimmerFor(dir, now, 1000, 100000, true)
	orig := sameVolumeFn
	sameVolumeFn = func(a, b string) bool { return false }
	defer func() { sameVolumeFn = orig }()
	if _, trimmed, _ := g.pass(); trimmed || !exists(filepath.Join(dir, "ab/a-a")) {
		t.Fatal("a cache on another volume frees nothing in home and must stay")
	}
}

// Removing a file that frees nothing (hard-linked elsewhere, still open) must not count as
// progress: the real free space decides, so the pass reports "not reached" and keeps going.
func TestTrimJudgesTheTargetByRealFreeSpace(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day, "ab/b-a": 8 * day, "ab/c-a": 7 * day})
	g := trimmerFor(dir, now, 7000, 50000, true) // logical need 3000: all three files
	g.free = func() (uint64, uint64, bool) { return 7000, 50000, true }
	res, _, done := g.pass()
	if done || res.Files != 3 {
		t.Fatalf("free space never rose: want all three tried and done=false, got res=%+v done=%v", res, done)
	}
}

// A two-hex-digit directory replaced by a link after the survey must not send a delete
// outside the cache.
func TestTrimNeverDeletesThroughASwappedDirectory(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day, "cd/b-a": 8 * day})
	outside := t.TempDir()
	victim := filepath.Join(outside, "a-a")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Old, so that only the no-follow handling (not the mtime re-check) can protect it.
	_ = os.Chtimes(victim, now.Add(-9*day), now.Add(-9*day))
	g := trimmerFor(dir, now, 1000, 50000, true)
	g.beforeRemove = func(rel string) {
		if rel == filepath.Join("ab", "a-a") {
			_ = os.Rename(filepath.Join(dir, "ab"), filepath.Join(dir, "ab.moved"))
			_ = os.Symlink(outside, filepath.Join(dir, "ab"))
		}
	}
	g.pass()
	if !exists(victim) {
		t.Fatal("a file outside the cache was deleted through a swapped directory")
	}
}

// An entry Go used after the survey (mtime refreshed) stays.
func TestTrimSkipsAnEntryUsedSinceTheSurvey(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day, "ab/b-a": 8 * day})
	g := trimmerFor(dir, now, 1000, 50000, true)
	g.beforeRemove = func(rel string) {
		if rel == filepath.Join("ab", "a-a") {
			_ = os.Chtimes(filepath.Join(dir, rel), now, now)
		}
	}
	g.pass()
	if !exists(filepath.Join(dir, "ab/a-a")) {
		t.Fatal("an entry used after the survey must stay")
	}
	if exists(filepath.Join(dir, "ab/b-a")) {
		t.Fatal("the other old entry should still go")
	}
}

// The cache directory itself may be a link (to a disk on the same volume): it is followed;
// links inside it (an entry directory, an entry) are not.
func TestTrimFollowsTheRootLinkButNotLinksInside(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	real := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day})
	outside := t.TempDir()
	outFile := filepath.Join(outside, "x-a")
	_ = os.WriteFile(outFile, []byte("keep"), 0o644)
	old := now.Add(-9 * day)
	_ = os.Chtimes(outFile, old, old)
	if err := os.Symlink(outside, filepath.Join(real, "cd")); err != nil { // linked entry directory
		t.Fatal(err)
	}
	if err := os.Symlink(outFile, filepath.Join(real, "ab", "l-a")); err != nil { // linked entry
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "gocache")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	g := trimmerFor(real, now, 1000, 50000, true)
	g.dir = func() string { return link }
	g.pass()
	if exists(filepath.Join(real, "ab/a-a")) {
		t.Fatal("the entry behind the root link should be trimmed")
	}
	if !exists(outFile) {
		t.Fatal("a link inside the cache was followed")
	}
}

func TestTickSetsTheWaitAndRecordsTheLastTrim(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day})
	last.mu.Lock()
	last.last = nil
	last.mu.Unlock()
	if w := trimmerFor(dir, now, 40000, 100000, true).tick(); w != checkEvery || Last() != nil {
		t.Fatalf("free space fine: wait=%v last=%v", w, Last())
	}
	if w := trimmerFor(dir, now, 1000, 100000, true).tick(); w != retryAfter {
		t.Fatalf("target out of reach must back off: wait=%v", w)
	}
	if r := Last(); r == nil || r.Files != 1 || r.Bytes != 1000 {
		t.Fatalf("last=%+v", r)
	}
	if w := trimmerFor(dir, now, 1000, 100000, true).tick(); w != retryAfter {
		t.Fatalf("nothing old left: want back-off, wait=%v", w)
	}
}

func TestRunStopsWhenAskedTo(t *testing.T) {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		Run(func() string { return t.TempDir() }, func(string) bool { return true }, stop)
		close(done)
	}()
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

// A swap to a link that points INSIDE the cache ("." here) must not make a top-level file the
// target of an entry's delete.
func TestTrimNeverReachesTopLevelFilesThroughAnInwardLink(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"README": 9 * day, "trim.txt": 9 * day, "ab/README": 9 * day, "ab/trim.txt": 8 * day})
	g := trimmerFor(dir, now, 1000, 50000, true)
	g.beforeRemove = func(rel string) {
		if rel == filepath.Join("ab", "README") {
			_ = os.Rename(filepath.Join(dir, "ab"), filepath.Join(dir, "ab.moved"))
			_ = os.Symlink(".", filepath.Join(dir, "ab"))
		}
	}
	g.pass()
	if !exists(filepath.Join(dir, "README")) || !exists(filepath.Join(dir, "trim.txt")) {
		t.Fatal("a top-level file was deleted through a swapped directory")
	}
}

// The cache directory replaced by a link between resolving and opening it must not be followed.
func TestTrimDoesNotFollowACacheDirectorySwappedBeforeOpen(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day})
	outside := t.TempDir()
	_ = os.MkdirAll(filepath.Join(outside, "ab"), 0o755)
	victim := filepath.Join(outside, "ab", "a-a")
	_ = os.WriteFile(victim, []byte("keep"), 0o644)
	_ = os.Chtimes(victim, now.Add(-9*day), now.Add(-9*day))
	g := trimmerFor(dir, now, 1000, 50000, true)
	g.beforeOpen = func(real string) {
		_ = os.Rename(real, real+".moved")
		_ = os.Symlink(outside, real)
	}
	g.pass()
	if !exists(victim) {
		t.Fatal("a swapped cache directory was followed")
	}
}

// The cache link can be repointed after dir() answered: what is judged is the directory the
// pass resolved, and a refused one is left alone.
func TestTrimJudgesTheDirectoryItResolved(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day})
	other := filepath.Join(filepath.Dir(dir), "other")
	victim := filepath.Join(other, "ab", "a-a")
	_ = os.MkdirAll(filepath.Dir(victim), 0o755)
	_ = os.WriteFile(victim, []byte("keep"), 0o644)
	_ = os.Chtimes(victim, now.Add(-9*day), now.Add(-9*day))
	link := filepath.Join(filepath.Dir(dir), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	g := trimmerFor(dir, now, 1000, 50000, true)
	g.dir = func() string {
		_ = os.Remove(link)
		_ = os.Symlink(other, link)
		return link
	}
	refused, err := filepath.EvalSymlinks(other)
	if err != nil {
		t.Fatal(err)
	}
	g.allowed = func(real string) bool { return real != refused }
	if _, trimmed, _ := g.pass(); trimmed || !exists(victim) {
		t.Fatal("a refused directory was trimmed")
	}
}

// Blocks round file sizes up, so the space that comes back can exceed the summed sizes: the
// pass stops at the real target and leaves the rest.
func TestTrimStopsAtTheRealTargetWhenMoreSpaceReturnsThanTheFileSizes(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day, "ab/b-a": 8 * day, "ab/c-a": 7 * day})
	g := trimmerFor(dir, now, 7000, 50000, true) // target 10000
	g.free = func() (uint64, uint64, bool) {
		return 7000 + 4096*uint64(3-countFiles(dir)), 50000, true // 4 KiB back per file
	}
	res, _, done := g.pass()
	if !done || res.Files != 1 {
		t.Fatalf("one removal returns 4096 B, past the target: want 1 file and done, got res=%+v done=%v", res, done)
	}
}

func countFiles(dir string) (n int) {
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*"))
	return len(files)
}

// One failed free-space read after a removal is no evidence the target was reached.
func TestTrimBacksOffWhenFreeSpaceCannotBeReadAfterARemoval(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day, "ab/b-a": 8 * day})
	g := trimmerFor(dir, now, 1000, 50000, true)
	calls := 0
	g.free = func() (uint64, uint64, bool) {
		calls++
		return 1000, 50000, calls == 1 // the first read passes the threshold check, the next fails
	}
	res, trimmed, done := g.pass()
	if done || !trimmed || res.Files != 1 {
		t.Fatalf("want one file removed then a stop with done=false, got res=%+v done=%v", res, done)
	}
}

// A parent of the cache directory (here ~/.cache) swapped for a link to another place on the
// same volume between resolving and opening must not be followed.
func TestTrimDoesNotFollowAParentSwappedBeforeOpen(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day})
	other := t.TempDir()
	victim := filepath.Join(other, "go-build", "ab", "a-a")
	_ = os.MkdirAll(filepath.Dir(victim), 0o755)
	_ = os.WriteFile(victim, []byte("keep"), 0o644)
	_ = os.Chtimes(victim, now.Add(-9*day), now.Add(-9*day))
	g := trimmerFor(dir, now, 1000, 50000, true)
	g.beforeOpen = func(real string) {
		parent := filepath.Dir(real)
		_ = os.Rename(parent, parent+".moved")
		_ = os.Symlink(other, parent)
	}
	g.pass()
	if !exists(victim) {
		t.Fatal("a swapped parent directory was followed")
	}
}

// The cache directory exchanged for another real directory (no link anywhere) between the
// check and the open is refused by the identity check.
func TestTrimRefusesADirectoryExchangedBeforeOpen(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day})
	other := filepath.Join(filepath.Dir(dir), "other-go-build")
	victim := filepath.Join(other, "ab", "a-a")
	_ = os.MkdirAll(filepath.Dir(victim), 0o755)
	_ = os.WriteFile(victim, []byte("keep"), 0o644)
	_ = os.Chtimes(victim, now.Add(-9*day), now.Add(-9*day))
	g := trimmerFor(dir, now, 1000, 50000, true)
	g.beforeOpen = func(real string) {
		_ = os.Rename(real, real+".moved")
		_ = os.Rename(other, real)
	}
	g.pass()
	if !exists(filepath.Join(dir, "ab", "a-a")) {
		t.Fatal("a directory exchanged before the open was trimmed")
	}
}

// Where openat2 is unavailable the trim still works, and a swap is still refused.
func TestTrimFallsBackWhenOpenat2IsUnavailable(t *testing.T) {
	orig := openat2Fn
	openat2Fn = func(int, string, *unix.OpenHow) (int, error) { return -1, unix.ENOSYS }
	defer func() { openat2Fn = orig }()
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day})
	if _, trimmed, _ := trimmerFor(dir, now, 1000, 50000, true).pass(); !trimmed || exists(filepath.Join(dir, "ab", "a-a")) {
		t.Fatal("the trim must work without openat2")
	}
	// A parent swapped for a link is caught by the identity check in the fallback.
	dir = fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day})
	other := t.TempDir()
	victim := filepath.Join(other, "go-build", "ab", "a-a")
	_ = os.MkdirAll(filepath.Dir(victim), 0o755)
	_ = os.WriteFile(victim, []byte("keep"), 0o644)
	_ = os.Chtimes(victim, now.Add(-9*day), now.Add(-9*day))
	g := trimmerFor(dir, now, 1000, 50000, true)
	g.beforeOpen = func(real string) {
		parent := filepath.Dir(real)
		_ = os.Rename(parent, parent+".moved")
		_ = os.Symlink(other, parent)
	}
	g.pass()
	if !exists(victim) {
		t.Fatal("the fallback followed a swapped parent")
	}
}

// A cache directory moved after it was opened is not trimmed where it went: the pass stops at
// the next entry.
func TestTrimStopsWhenTheOpenedDirectoryIsMoved(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	dir := fakeGoCache(t, now, map[string]time.Duration{"ab/a-a": 9 * day, "cd/b-a": 8 * day, "ef/c-a": 7 * day})
	moved := filepath.Join(filepath.Dir(dir), "moved")
	g := trimmerFor(dir, now, 1000, 50000, true)
	removals := 0
	g.beforeRemove = func(string) {
		if removals++; removals == 2 {
			if err := os.Rename(dir, moved); err != nil {
				t.Fatal(err)
			}
		}
	}
	res, trimmed, done := g.pass()
	if !trimmed || res.Files != 1 || done {
		t.Fatalf("pass = %+v trimmed=%v done=%v, want the one entry before the move and not done", res, trimmed, done)
	}
	for _, rel := range []string{"cd/b-a", "ef/c-a"} {
		if !exists(filepath.Join(moved, rel)) {
			t.Fatalf("%s was trimmed after the directory moved", rel)
		}
	}
}
