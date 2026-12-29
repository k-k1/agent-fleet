package codex

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// age moves the time of every directory below root past dirSettled, so that listings are kept.
func age(t *testing.T, root string, by time.Duration) {
	t.Helper()
	ageTo(t, root, time.Now().Add(-by))
}

func ageTo(t *testing.T, root string, at time.Time) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil || !e.IsDir() {
			return err
		}
		return os.Chtimes(p, at, at)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func countDirReads(t *testing.T) *int {
	t.Helper()
	n := 0
	orig := rolloutReadDir
	rolloutReadDir = func(d string) ([]os.DirEntry, error) { n++; return orig(d) }
	t.Cleanup(func() { rolloutReadDir = orig })
	return &n
}

func TestAMissReadsOnlyTheDirectoriesThatChanged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(os.Getenv("HOME"), ".codex", "sessions")
	other := putRollout(t, "01", "other")
	putRollout(t, "02", "other2")
	n := countDirReads(t)
	reads := func(what string, want int, path string) {
		t.Helper()
		*n = 0
		if got := rolloutPath(memoID); got != path {
			t.Errorf("%s: rolloutPath = %q, want %q", what, got, path)
		}
		if *n != want {
			t.Errorf("%s: %d directories read, want %d", what, *n, want)
		}
	}
	// The root, the year, the month and two days, all just written.
	reads("fresh", 5, "")
	reads("fresh again", 5, "")
	age(t, root, time.Hour)
	reads("settled", 5, "")
	reads("unchanged", 0, "")

	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	reads("an entry removed", 1, "")
	// A new day directory that lists the rollout.
	age(t, root, time.Hour)
	reads("settled again", 5, "")
	reads("settled, unchanged", 0, "")
	want := putRollout(t, "03", memoID)
	reads("a new day", 2, want)
}

func TestADirectoryReplacedAtTheSameTimeIsReadAgain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(os.Getenv("HOME"), ".codex", "sessions")
	day := filepath.Dir(putRollout(t, "01", "other"))
	at := time.Now().Add(-time.Hour)
	ageTo(t, root, at)
	if got := findRollouts(root, memoID); got != nil {
		t.Fatalf("found %q", got)
	}
	if err := os.Rename(day, filepath.Join(t.TempDir(), "old")); err != nil {
		t.Fatal(err)
	}
	want := putRollout(t, "01", memoID)
	ageTo(t, root, at)
	if got := findRollouts(root, memoID); !slices.Equal(got, []string{want}) {
		t.Errorf("found %q, want %q", got, want)
	}
}

func TestFindRolloutsAnswersLikeGlob(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(os.Getenv("HOME"), ".codex", "sessions")
	putRollout(t, "01", memoID)
	putRollout(t, "02", memoID)
	putRollout(t, "02", "other")
	for _, f := range []string{"stray", "2026/stray", "2026/10/02/rollout-" + memoID + ".json", "2026/10/02/x-" + memoID + ".jsonl"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "2026", "10"), filepath.Join(root, "2026", "11")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{memoID, "other", "none"} {
		want, err := filepath.Glob(filepath.Join(root, "*", "*", "*", "rollout-*"+id+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if got := findRollouts(root, id); !slices.Equal(got, want) {
			t.Errorf("%s: found %q, want %q", id, got, want)
		}
	}
}

func BenchmarkRolloutMiss(b *testing.B) {
	root := os.Getenv("AF_BENCH_CODEX_SESSIONS_DIR")
	if root == "" {
		b.Skip("AF_BENCH_CODEX_SESSIONS_DIR is not set")
	}
	findRollouts(root, memoID) // the first look reads every directory
	for b.Loop() {
		findRollouts(root, memoID)
	}
}
