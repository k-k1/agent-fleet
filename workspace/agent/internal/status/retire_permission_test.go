package status

import (
	"os"
	"testing"
	"time"
)

func permPrompt(t *testing.T, sid, msg string) PermissionPrompt {
	t.Helper()
	PublishPermissionPrompt(sid, msg, PersistRev(sid, "permission"))
	p, _ := ReadPermissionPrompt(sid)
	return p
}

func TestRetirePermissionIf(t *testing.T) {
	isolate(t)
	was := permPrompt(t, "rp-ok", "Bash · ls")
	if !RetirePermissionIf("rp-ok", was) {
		t.Fatal("unchanged prompt not retired")
	}
	if _, ok := ReadPendingPermission("rp-ok"); ok {
		t.Fatal("payload kept")
	}
	if st, _ := Read("rp-ok"); st.State != "working" {
		t.Fatalf("state %q", st.State)
	}

	// Any hook write since the check (working, a turn end) wins.
	was = permPrompt(t, "rp-rev", "Bash · ls")
	Persist("rp-rev", "working")
	if RetirePermissionIf("rp-rev", was) {
		t.Fatal("retired over a newer status write")
	}
	if st, _ := Read("rp-rev"); st.State != "working" {
		t.Fatalf("state %q", st.State)
	}

	// The next prompt's hook has persisted "permission" again but not yet written its payload:
	// the state reads the same, the Rev does not.
	was = permPrompt(t, "rp-rev2", "Bash · ls")
	Persist("rp-rev2", "permission")
	if RetirePermissionIf("rp-rev2", was) {
		t.Fatal("retired over the next prompt's state write")
	}

	// Two hooks interleaved: the earlier prompt's payload lands after the next prompt's state.
	first := PersistRev("rp-late", "permission")
	Persist("rp-late", "permission")
	PublishPermissionPrompt("rp-late", "Bash · ls", first)
	was, _ = ReadPermissionPrompt("rp-late")
	if RetirePermissionIf("rp-late", was) {
		t.Fatal("retired the next prompt's state on a late payload")
	}
	// The next prompt's payload in place of the judged one, both files with one time.
	was = permPrompt(t, "rp-swap", "Bash · ls")
	permPrompt(t, "rp-swap", "Bash · rm")
	if err := os.Chtimes(pendingPerms.Path("rp-swap"), was.At, was.At); err != nil {
		t.Fatal(err)
	}
	if RetirePermissionIf("rp-swap", was) {
		t.Fatal("retired the next prompt in place of the judged one")
	}
	// An older Agent's payload names no record.
	permPrompt(t, "rp-norev", "Bash · ls")
	WritePendingPermission("rp-norev", "Bash · ls")
	was, _ = ReadPermissionPrompt("rp-norev")
	if RetirePermissionIf("rp-norev", was) {
		t.Fatal("retired a payload that names no record")
	}

	// Neither does the record of an older Agent: two empty Revs are no match.
	if err := statusFiles.Write("rp-norev", SessionStatus{State: "permission"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := Read("rp-norev"); st.Rev != "" || st.State != "permission" {
		t.Fatalf("setup: %+v", st)
	}
	if RetirePermissionIf("rp-norev", was) {
		t.Fatal("retired on two empty Revs")
	}

	// A newer prompt's payload is not the one answered.
	was = permPrompt(t, "rp-at", "Bash · ls")
	time.Sleep(10 * time.Millisecond)
	WritePendingPermission("rp-at", "Bash · rm -rf build")
	if RetirePermissionIf("rp-at", was) {
		t.Fatal("retired a newer payload")
	}
	if _, ok := ReadPendingPermission("rp-at"); !ok {
		t.Fatal("newer payload removed")
	}
}

// The next prompt's hook arriving between the check and the writes waits for the lock, then
// writes its state and payload after the retirement: the new prompt survives whole (#3376 review).
func TestRetirePermissionIfNextPromptDuringRetire(t *testing.T) {
	isolate(t)
	defer func() { afterCheck = func() {} }()
	sid := "rp-race"
	was := permPrompt(t, sid, "Bash · ls")
	done := make(chan struct{})
	afterCheck = func() {
		go func() {
			time.Sleep(5 * time.Millisecond)
			Persist(sid, "permission") // the hook's order: state first, then payload
			WritePendingPermission(sid, "Bash · rm -rf build")
			close(done)
		}()
		time.Sleep(20 * time.Millisecond)
	}
	if !RetirePermissionIf(sid, was) {
		t.Fatal("not retired")
	}
	<-done
	if msg, ok := ReadPendingPermission(sid); !ok || msg != "Bash · rm -rf build" {
		t.Fatalf("next prompt's payload = %q,%v", msg, ok)
	}
	if st, _ := Read(sid); st.State != "permission" {
		t.Fatalf("next prompt's state overwritten: %q", st.State)
	}
}

// A prompt claude denied on its own is inside the turn: the queue's first turn is still the one
// its real end settles.
func TestRetirePermissionIfKeepsTheFirstTurn(t *testing.T) {
	const sid = "rp-first"
	armed(t, sid, false)
	PersistOpen(sid, "working", "p1")
	was := permPrompt(t, sid, "Bash · rm")
	if !RetirePermissionIf(sid, was) {
		t.Fatal("not retired")
	}
	if st, _ := Read(sid); st.PromptID != "p1" {
		t.Fatalf("the turn lost its prompt id: %+v", st)
	}
	PersistTurnEnd(sid, "idle")
	if got, ok := ReadFirstTurn(sid); !ok || got.Outcome != TurnOutcomeClean {
		t.Fatalf("first turn = %+v ok=%v", got, ok)
	}
}
