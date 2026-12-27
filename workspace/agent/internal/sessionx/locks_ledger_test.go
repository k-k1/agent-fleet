package sessionx

import (
	"os"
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
	for name, cut := range map[string][]byte{"half": whole[:len(whole)/2], "empty": {}} {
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
