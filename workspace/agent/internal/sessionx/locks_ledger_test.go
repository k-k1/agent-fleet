package sessionx

import (
	"os"
	"path/filepath"
	"testing"
)

// A cut ledger must refuse deletions and stay as it is: read as empty, it unlocks every copy
// and the next toggle saves that.
func TestUnreadableLockLedgerKeepsCopiesLocked(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	locked, other := t.TempDir(), t.TempDir()
	if RepoLocked(locked) {
		t.Fatal("a missing ledger must read as nothing locked")
	}
	if err := SetRepoLock(locked, true); err != nil {
		t.Fatal(err)
	}
	if !RepoLocked(locked) || RepoLocked(other) {
		t.Fatal("the ledger does not hold exactly the copy that was locked")
	}
	whole, err := os.ReadFile(lockLedgerPath())
	if err != nil {
		t.Fatal(err)
	}
	for name, cut := range map[string][]byte{"half": whole[:len(whole)/2], "empty": {}, "null": []byte("null\n")} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(lockLedgerPath(), cut, 0o600); err != nil {
				t.Fatal(err)
			}
			if !RepoLocked(locked) || !RepoLocked(other) {
				t.Error("an unreadable ledger let a copy read as unlocked")
			}
			for _, on := range []bool{true, false} {
				if err := SetRepoLock(other, on); err == nil {
					t.Errorf("SetRepoLock(%v) succeeded over an unreadable ledger", on)
				}
			}
			if got, _ := os.ReadFile(lockLedgerPath()); string(got) != string(cut) {
				t.Errorf("the unreadable ledger was rewritten: %q", got)
			}
		})
	}
}

// A ledger behind a link whose target is away is not a missing ledger. ~/.config itself can be such
// a link.
func TestLockLedgerBehindABrokenLinkKeepsCopiesLocked(t *testing.T) {
	for _, rel := range []string{".config", ".config/agent-fleet", ".config/agent-fleet/locks.json"} {
		t.Run(rel, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			link := filepath.Join(home, rel)
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if RepoLocked(t.TempDir()) {
				t.Error("a ledger that was never written locked a copy")
			}
			if err := os.Symlink(filepath.Join(t.TempDir(), "away"), link); err != nil {
				t.Fatal(err)
			}
			if !RepoLocked(t.TempDir()) {
				t.Error("a ledger behind a broken link let a copy read as unlocked")
			}
			if err := SetRepoLock(t.TempDir(), true); err == nil {
				t.Error("a toggle wrote past the broken link")
			}
		})
	}
}

// The storage comes back right after the ledger read as missing.
func TestLockLedgerThatComesBackIsReadAgain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	locked, other := t.TempDir(), t.TempDir()
	if err := SetRepoLock(locked, true); err != nil {
		t.Fatal(err)
	}
	conf, away := filepath.Join(home, ".config"), filepath.Join(home, "away")
	if err := os.Rename(conf, away); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "shared")
	if err := os.Symlink(target, conf); err != nil {
		t.Fatal(err)
	}
	afterLedgerMissing = func() {
		if err := os.Rename(away, target); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterLedgerMissing = nil })
	if !RepoLocked(locked) {
		t.Error("a ledger that came back during the read lost its lock")
	}
	afterLedgerMissing = nil
	if RepoLocked(other) {
		t.Error("a copy that was never locked reads as locked")
	}
}
