package gitx

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

func TestWorktreeCreatorRecordedOnceAndListed(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	parent := filepath.Join(home, "repos", "app")
	gitInit(t, parent)

	wt, created, err := EnsureWorktreeNew(parent, "main", "feat-a", "")
	if err != nil || !created {
		t.Fatalf("first call: created=%v err=%v", created, err)
	}
	if got := ReadWorktreeCreator(wt); got != "" {
		t.Fatalf("creator before it is recorded = %q", got)
	}
	if err := WriteWorktreeCreator(wt, "sess-a"); err != nil {
		t.Fatal(err)
	}
	// Write-once: a second session reusing the copy must not take it over.
	if err := WriteWorktreeCreator(wt, "sess-b"); err != nil {
		t.Fatal(err)
	}
	if got := ReadWorktreeCreator(wt); got != "sess-a" {
		t.Fatalf("creator = %q, want sess-a", got)
	}
	// A relaunch reuses the copy and reports that it did not create it.
	if _, created, err := EnsureWorktreeNew(parent, "feat-a", "", ""); err != nil || created {
		t.Fatalf("reuse: created=%v err=%v", created, err)
	}
	// The parent clone and a copy with no record carry nothing.
	if got := ReadWorktreeCreator(parent); got != "" {
		t.Fatalf("parent creator = %q", got)
	}
	other, _, err := EnsureWorktreeNew(parent, "main", "feat-b", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := ReadWorktreeCreator(other); got != "" {
		t.Fatalf("unrecorded copy creator = %q", got)
	}
	// The list wire carries it.
	repos := []Repo{{Name: filepath.Base(wt), Path: wt}, {Name: filepath.Base(other), Path: other}}
	fillGitFacts(listCache, repos, []int{0, 1}, gitGlobals{})
	if repos[0].CreatedBy != "sess-a" || repos[1].CreatedBy != "" {
		t.Fatalf("createdBy = %q, %q", repos[0].CreatedBy, repos[1].CreatedBy)
	}
}

func TestWorktreeCreatorPlaceholderUnreadableAndTombstone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	parent := filepath.Join(home, "repos", "app")
	gitInit(t, parent)
	wt, _, err := EnsureWorktreeNew(parent, "main", "feat-a", "")
	if err != nil {
		t.Fatal(err)
	}
	// Created with no session yet (a launch that failed afterwards).
	if s, st := ReadWorktreeCreatorState(wt); s != "" || st != CreatorStateNone {
		t.Fatalf("placeholder = %q,%q", s, st)
	}
	if raw := worktreeCreatorRaw(wt); raw != "-" {
		t.Fatalf("raw = %q", raw)
	}
	// The launch's own session replaces the placeholder; a later one cannot replace that.
	if err := WriteWorktreeCreator(wt, "sess-a"); err != nil {
		t.Fatal(err)
	}
	if err := WriteWorktreeCreator(wt, "sess-b"); err != nil {
		t.Fatal(err)
	}
	if s, st := ReadWorktreeCreatorState(wt); s != "sess-a" || st != "" {
		t.Fatalf("after upgrade = %q,%q", s, st)
	}
	// A record that cannot be read is told apart from none: an empty file stands for a torn write,
	// a directory in its place for an I/O error.
	assertUnreadable := func() {
		t.Helper()
		if err := RecordWorktreeCreated(wt); err != nil {
			t.Fatal(err)
		}
		if err := WriteWorktreeCreator(wt, "sess-b"); err != nil {
			t.Fatal(err)
		}
		if creator, state := ReadWorktreeCreatorState(wt); creator != "" || state != CreatorStateUnreadable {
			t.Fatalf("existing unreadable marker = %q,%q after writes", creator, state)
		}
	}
	p := worktreeCreatorPath(wt)
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	assertUnreadable()
	_ = os.Remove(p)
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	assertUnreadable()
	_ = os.Remove(p)
	// No temp files are left behind by the writes.
	if m, _ := filepath.Glob(p + ".tmp-*"); len(m) != 0 {
		t.Fatalf("temp files left: %v", m)
	}
	// The tombstone keeps the record and a restore puts it back.
	if err := WriteWorktreeCreator(wt, "sess-a"); err != nil {
		t.Fatal(err)
	}
	tomb, ok, err := PrepareTombstone(wt, parent)
	if err != nil || !ok || tomb.Creator != "sess-a" {
		t.Fatalf("tombstone ok=%v err=%v creator=%q", ok, err, tomb.Creator)
	}
	dir2 := filepath.Join(home, "repos", "restored")
	if _, err := Run(parent, "worktree", "add", "-b", "feat-r", dir2); err != nil {
		t.Fatal(err)
	}
	RestoreWorktreeCreator(dir2, tomb.Creator)
	if got := ReadWorktreeCreator(dir2); got != "sess-a" {
		t.Fatalf("restored creator = %q", got)
	}
	dir3 := filepath.Join(home, "repos", "restored2")
	if _, err := Run(parent, "worktree", "add", "-b", "feat-r2", dir3); err != nil {
		t.Fatal(err)
	}
	RestoreWorktreeCreator(dir3, "-")
	if _, st := ReadWorktreeCreatorState(dir3); st != CreatorStateNone {
		t.Fatalf("restored placeholder state = %q", st)
	}
}

func TestWorktreeCreatorPublishesAtomicallyWithoutHardLinks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	prevLink := linkWorktreeCreator
	linkWorktreeCreator = func(_, _ string) error { return syscall.EOPNOTSUPP }
	t.Cleanup(func() { linkWorktreeCreator = prevLink })
	for _, tc := range []struct {
		name       string
		priorState string
	}{
		{name: "absent"},
		{name: "placeholder", priorState: CreatorStateNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			parent := filepath.Join(home, "repos", "app")
			gitInit(t, parent)
			wt := filepath.Join(home, "repos", "app@feat-a")
			if _, err := Run(parent, "worktree", "add", "-b", "feat-a", wt); err != nil {
				t.Fatal(err)
			}
			if tc.priorState == CreatorStateNone {
				if err := RecordWorktreeCreated(wt); err != nil {
					t.Fatal(err)
				}
			}
			p := worktreeCreatorPath(wt)
			injected := errors.New("publish failed")
			var publications atomic.Int32
			prev := renameWorktreeCreator
			t.Cleanup(func() { renameWorktreeCreator = prev })
			renameWorktreeCreator = func(from, to string) error {
				if got, st := ReadWorktreeCreatorState(wt); got != "" || st != tc.priorState {
					t.Errorf("before rename = %q,%q, want empty creator and state %q", got, st, tc.priorState)
				}
				body, err := os.ReadFile(from)
				if err != nil {
					return err
				}
				if to != p || filepath.Dir(from) != filepath.Dir(p) {
					t.Errorf("rename %q to %q did not stage beside %q", from, to, p)
				}
				assertWorktreeCreatorLocked(t, p)
				switch string(body) {
				case "failed\n":
					return injected
				case "sess-a\n", "sess-b\n":
					publications.Add(1)
				default:
					t.Errorf("staged marker is incomplete or unexpected: %q", body)
				}
				return os.Rename(from, to)
			}
			if err := WriteWorktreeCreator(wt, "failed"); !errors.Is(err, injected) {
				t.Fatalf("failed publish returned %v, want %v", err, injected)
			}
			if got, state := ReadWorktreeCreatorState(wt); got != "" || state != tc.priorState {
				t.Fatalf("after failed publish = %q,%q, want empty creator and state %q", got, state, tc.priorState)
			}
			var writers sync.WaitGroup
			start := make(chan struct{})
			for _, creator := range []string{"sess-a", "sess-b"} {
				writers.Go(func() {
					<-start
					if err := WriteWorktreeCreator(wt, creator); err != nil {
						t.Error(err)
					}
				})
			}
			close(start)
			writers.Wait()
			if n := publications.Load(); n != 1 {
				t.Fatalf("published %d markers, want one", n)
			}
			winner, st := ReadWorktreeCreatorState(wt)
			if st != "" || (winner != "sess-a" && winner != "sess-b") {
				t.Fatalf("after racing writers = %q,%q", winner, st)
			}
			if err := RecordWorktreeCreated(wt); err != nil {
				t.Fatal(err)
			}
			if got := ReadWorktreeCreator(wt); got != winner {
				t.Fatalf("creator = %q, want first writer %q", got, winner)
			}
			if tmp, err := filepath.Glob(p + ".tmp-*"); err != nil || len(tmp) != 0 {
				t.Fatalf("temp files after publish: %v, err=%v", tmp, err)
			}
		})
	}
}

func TestWorktreeCreatorInitialLinkPreservesEarlierPublication(t *testing.T) {
	p := filepath.Join(t.TempDir(), worktreeCreatorFile)
	prevLink := linkWorktreeCreator
	linkWorktreeCreator = func(from, to string) error {
		// Model a legacy writer that publishes after the new writer checked the path.
		if err := os.WriteFile(to, []byte("first\n"), 0o600); err != nil {
			return err
		}
		return os.Link(from, to)
	}
	t.Cleanup(func() { linkWorktreeCreator = prevLink })
	if err := publishWorktreeCreator(p, "second"); err != nil {
		t.Fatal(err)
	}
	if got, ok := readCreatorFile(p); !ok || got != "first" {
		t.Fatalf("creator = %q, readable=%v, want first", got, ok)
	}
}

func assertWorktreeCreatorLocked(t *testing.T, marker string) {
	t.Helper()
	lock, err := os.OpenFile(marker+".lock", os.O_RDWR, 0)
	if err != nil {
		t.Error(err)
		return
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("exclusive lock during rename returned %v, want EWOULDBLOCK", err)
	}
}

// The placeholder is written inside the worktree creation, so a launch refused afterwards leaves it.
func TestEnsureWorktreeNewLeavesAPlaceholder(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	parent := filepath.Join(home, "repos", "app")
	gitInit(t, parent)
	wt, created, err := EnsureWorktreeNew(parent, "main", "feat-a", "")
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	if _, st := ReadWorktreeCreatorState(wt); st != CreatorStateNone {
		t.Fatalf("state = %q, want none", st)
	}
	// A relaunch reusing the copy does not touch it.
	if _, _, err := EnsureWorktreeNew(parent, "feat-a", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, st := ReadWorktreeCreatorState(wt); st != CreatorStateNone {
		t.Fatalf("state after reuse = %q", st)
	}
}
