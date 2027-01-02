package status

import (
	"os"
	"path/filepath"
	"time"
)

// lockWait bounds how long a session-status writer waits for the per-sid lock. The Stop hook
// is on claude's critical path (its latency delays the TUI's turn end), and the lock is held
// for one temp+rename write, so the wait is normally microseconds; this is the ceiling for a
// pathological holder. Raising it buys probability, not correctness (see PersistIf), and every
// persist on the hook's critical path pays it behind a stalled holder.
var lockWait = 300 * time.Millisecond

const lockPoll = 2 * time.Millisecond

// lockDir sits next to the status files. It is a subdirectory, like fstore.StagingSubdir, so
// walkers that list the store never see a lock file.
func lockDir() string { return filepath.Join(statusFiles.Dir(), ".locks") }

func lockPath(sid string) string { return filepath.Join(lockDir(), sid+".lock") }

// lockSid takes the inter-process lock that serialises the writers of sid's status record
// (the hook's persist and the pane reverse-heal's conditional write). It returns an unlock
// func and whether the lock was obtained within lockWait. Callers that hold the authoritative
// record (the hook) write anyway on false; the heal skips.
//
// One lock file per sid, removed with the record (Remove), which unlinks it only while
// holding the lock. A waiter that opened the old inode re-checks, after locking, that the path
// still names the file it holds and retries otherwise. Every retry path honours the deadline.
// The file's content is no part of the lock (absenceID).
func lockSid(sid string) (unlock func(), ok bool) {
	deadline := time.Now().Add(lockWait)
	if err := os.MkdirAll(lockDir(), 0o700); err != nil {
		return func() {}, false
	}
	for {
		f, err := os.OpenFile(lockPath(sid), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return func() {}, false
		}
		if tryFlock(f) {
			same, err := sameFile(f, lockPath(sid))
			if err != nil {
				_ = f.Close() // a persistent Stat error is not retried: give up within the bound
				return func() {}, false
			}
			if same {
				return func() { _ = f.Close() }, true // closing releases the flock
			}
			// Unlinked by Remove while we waited: lock the new file, within the deadline.
		}
		_ = f.Close()
		if time.Now().After(deadline) {
			return func() {}, false
		}
		time.Sleep(lockPoll)
	}
}

// sameFile reports whether path still names the file f holds. A missing path is "not the
// same" (Remove unlinked it); any other Stat error is returned.
func sameFile(f *os.File, path string) (bool, error) {
	a, err := f.Stat()
	if err != nil {
		return false, err
	}
	b, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(a, b), nil
}

// The lock file also carries the id of the current absence of sid's record: what a turn start saved
// over no record is compared with (retriedStart), as Rev is for one saved over a record. It lives
// here because Remove unlinks this file with the record, an older Agent's Remove included, so
// every deletion ends the absence without a second file to keep in step. An id is made only when a
// start needs one; an empty or missing file is an absence nobody has named.

// absenceID returns the id of the current absence, "" when it has none.
func absenceID(sid string) string {
	b, err := os.ReadFile(lockPath(sid))
	if err != nil {
		return ""
	}
	return string(b)
}

// nameAbsence returns the id of the current absence, giving it one first if it has none, "" when
// that fails. A writer that timed out on the lock may race another here: the last id stands whole
// (O_TRUNC), and a start saved over the other one is counted again, never ruled out.
func nameAbsence(sid string) string {
	if id := absenceID(sid); id != "" {
		return id
	}
	f, err := os.OpenFile(lockPath(sid), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return ""
	}
	id := newRev()
	_, err = f.WriteString(id)
	if cerr := f.Close(); err != nil || cerr != nil {
		return ""
	}
	return id
}

// endAbsence takes the id away, so that no start saved before it matches what follows. Truncating
// leaves a lock another holder has on the file alone.
func endAbsence(sid string) { _ = os.Truncate(lockPath(sid), 0) }

// afterCheck runs inside PersistIf between its check and its write; tests stall it.
var afterCheck = func() {}

// PersistIf writes {state} for sid only if the record is still the one the caller decided
// from: wasRev is its Rev and existed whether there was a record at all. Under the per-sid
// lock it re-reads the record, so a closed turn the Stop hook (another process) persisted
// since the caller's read is not overwritten, except for a holder stalled past lockWait
// (below). It reports whether it wrote; a lock timeout counts as not written.
func PersistIf(sid, state string, wasRev string, existed bool) bool {
	unlock, ok := lockSid(sid)
	defer unlock()
	if !ok {
		return false
	}
	acquired := time.Now()
	st, has := Read(sid)
	if has != existed || st.Rev != wasRev {
		return false
	}
	afterCheck()
	// The hook gives up waiting after lockWait and writes without the lock, so a holder that
	// has been stalled (descheduled, slow I/O) longer than half of that may no longer be
	// excluding it. Give way rather than commit on a check that old. What remains is a stall
	// of more than lockWait/2 inside the I/O between this test and the rename: temp+rename has no
	// atomic conditional commit, so this narrows the race and does not close it.
	if time.Since(acquired) > lockWait/2 {
		return false
	}
	// persistLocked, not Persist: the lock is not reentrant.
	persistLocked(sid, SessionStatus{State: state})
	if state == "working" {
		RemoveCompletionKey(sid)
	}
	return true
}

// SendBaseline is what a sender reads before its keys go in, for PersistWorkingSince.
type SendBaseline struct {
	Rev string
	// earlierTurn: the record showed a turn, running (working, or a dialog inside one) or ended.
	earlierTurn bool
	turnStart   string
}

// ReadSendBaseline reads sid's baseline.
func ReadSendBaseline(sid string) SendBaseline {
	st, _ := Read(sid)
	earlier := st.TurnEnd || (st.State != "" && st.State != "idle")
	return SendBaseline{Rev: st.Rev, earlierTurn: earlier, turnStart: LastTurnStart(sid)}
}

// PersistWorkingSince is PersistRev(sid, "working") for a sender that writes some time after
// its Enter, when the CLI's hooks may already have reported on the turn. A record written since
// the baseline stands when it is
//   - a "working": the hook's own;
//   - a question, plan or permission dialog: "working" would lift its free-text block;
//   - a turn end, which "working" would leave with nothing to end it. When the baseline already
//     showed a turn, only if a turn has started since: otherwise the end is that earlier turn's
//     (a poll of a hook-less kind, late or repeated), and the new one would run unrecorded.
//
// Anything else (the SessionStart reset) reports on no turn and is replaced. It returns the Rev
// of the working record the turn now stands under, this write's or a hook's, "" when the record
// says something else. input says a prompt was sent, as PersistInput, and not a command of the
// CLI's own, which starts no turn.
func PersistWorkingSince(sid string, before SendBaseline, input bool) (rev string) {
	unlock, _ := lockSid(sid) // a lock timeout still decides and writes: giving way would leave a hook-less kind with no "working" at all
	defer unlock()
	if st, ok := Read(sid); ok && st.Rev != before.Rev {
		switch {
		case st.State == "working":
			return st.Rev
		case ModalState(st.State):
			return ""
		case st.TurnEnd && (!before.earlierTurn || LastTurnStart(sid) != before.turnStart):
			return ""
		}
	}
	rev = persistLocked(sid, SessionStatus{State: "working", input: input})
	RemoveCompletionKey(sid)
	return rev
}

// RetirePermissionIf retires a permission prompt that closed without a hook: it removes the
// pending-permission payload and records working, but only while was is still the payload and the
// record is still the one was names.
//
// working, not idle: only the prompt is known to be over. The turn usually goes on after the
// denial, and an idle in between makes the next working count as a new turn (it voids the queue's
// first turn and moves the turn's start). A turn that did end is settled by the pane's idle heal,
// which looks for a failure or an interruption first.
//
// The hook persists the state (under the lock, minting a new Rev) before it writes the payload that
// names that Rev. So while the record is the one was names, no newer prompt's payload is there, and
// a hook that waits for the lock writes after the retirement. A working or a turn end also changes
// the Rev. Like PersistIf it gives way on a lock it could not take or held too long.
//
// Not covered: a hook that timed out on the lock writes without it, and one that lands between the
// check and the writes here loses its prompt (#7703).
func RetirePermissionIf(sid string, was PermissionPrompt) bool {
	unlock, ok := lockSid(sid)
	defer unlock()
	if !ok {
		return false
	}
	acquired := time.Now()
	st, has := Read(sid)
	if !has || was.Rev == "" || st.Rev != was.Rev || st.State != "permission" {
		return false
	}
	if now, ok := ReadPermissionPrompt(sid); !ok || now.Rev != was.Rev || now.ToolUseID != was.ToolUseID || !now.At.Equal(was.At) {
		return false
	}
	afterCheck()
	if time.Since(acquired) > lockWait/2 {
		return false
	}
	RemovePendingPermission(sid)
	persistLocked(sid, SessionStatus{State: "working"})
	return true
}
