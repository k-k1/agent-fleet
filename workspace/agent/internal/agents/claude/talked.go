package claude

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// ErrTranscriptLost is BuildLaunch's refusal to resume a slot that held a conversation whose
// jsonl is gone (claude's own retention sweep, a hand delete). Launching anyway would run
// `claude --session-id <sid>` — a blank conversation under the old session, which reads as the
// old one losing its memory with no word said. The user starts fresh explicitly
// (StartFresh, then relaunch) instead.
var ErrTranscriptLost = errors.New("the conversation log (jsonl) was deleted, so it cannot be resumed; a new conversation can be started")

// ErrTranscriptRestore: the backup copy of a deleted log exists to be restored but restoring it
// failed on I/O. It is not evidence that there is no backup, so it is not ErrTranscriptLost.
var ErrTranscriptRestore = errors.New("could not restore the conversation log from the backup")

// talked remembers, per slot, the id of the log claude last wrote the slot's conversation
// under. Without it a missing jsonl cannot be told from "never talked" (the safe reading,
// start fresh, then silently discards a deleted conversation), and recording the id rather
// than a flag stops LiveSID's fall-back to the slot id from hiding a deleted live log behind
// an older slot log. Lives in the agent state dir, so it survives a stop.
var talked = agents.NewSidStore("claude-talked")

// pointForkPending marks a slot whose point-fork transcript is written but whose first launch
// has not finished building.
var pointForkPending = agents.NewSidStore("claude-pointfork")

// NoteTalked records the log id of slot's conversation after a finished turn (Stop hook).
// Rewritten only when the id changes, so the steady-state cost is one small read per turn.
func NoteTalked(slot string) {
	if slot == "" {
		return
	}
	if id := LiveSID(slot); talked.Read(slot) != id {
		talked.Write(slot, id)
	}
}

// talkedID is the log id a slot's conversation should be resumable under. ok=false: the slot
// never talked as far as we can tell. A slot with a finished turn on record (the status
// file's TurnEnd or a completion key — both written long before the marker existed) counts
// as talked under its slot id; a slot with neither is indistinguishable from one that never
// talked and starts new.
func talkedID(slot string) (string, bool) {
	if id := talked.Read(slot); id != "" && ownsConversation(slot, id) {
		return id, true
	}
	// The ledger's id is taken at face value, not through LiveSID: that falls back to the slot
	// when the live log is missing, which is exactly the deletion being looked for.
	recorded := func() string { return recordedID(slot) }
	if st, _ := status.Read(slot); st.TurnEnd {
		return recorded(), true
	}
	if _, ok := status.ReadCompletionKey(slot); ok {
		return recorded(), true
	}
	return "", false
}

// HadConversation reports whether slot is known to have held a conversation.
func HadConversation(slot string) bool { _, ok := talkedID(slot); return ok }

// StartFresh is the user's explicit choice to begin a new conversation in this slot. The
// conversation ledger moves the slot to a new id, and that alone decides what the next launch
// resumes: no log is moved or removed, and what a reset left stays above.
//
// The Agent's backup of the log is the one thing set aside, after the ledger is written: the next
// backup would replace it, and it may be the only copy. A failure there does not stop the start;
// BackupTranscript tries again before it writes.
//
// The whole fresh start holds the slot's backup lock, the one RestoreTranscript takes: a restore
// slipping in between would resume the old conversation on the next launch.
func StartFresh(slot string) error {
	defer lockBackup(slot)()
	return startFreshLocked(slot)
}

// StartFreshIfLost is StartFresh that re-checks, inside the lock, that the conversation is still
// lost: a restore that ran since the caller looked has made it resumable again, and a stale
// request must not discard it. It reports whether it started fresh.
func StartFreshIfLost(slot string) (bool, error) {
	defer lockBackup(slot)()
	if !lostTranscript(slot) {
		return false, nil
	}
	return true, startFreshLocked(slot)
}

func startFreshLocked(slot string) error {
	unlock, err := fstore.Lock(chains.Path(slot) + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	next := newConversationID()
	if err := freshConversation(slot, recordedID(slot), next); err != nil {
		return err
	}
	saveSID(slot, next)
	// The member left the conversation behind, an unsaved change included.
	unsaved.Remove(slot)
	held.Lock()
	delete(held.chains, slot)
	held.Unlock()
	forgetClaims()
	talked.Remove(slot)
	status.Remove(slot)
	status.RemoveCompletionKey(slot)
	// The notes describe the conversation left behind; they must not label the new one.
	status.RemoveRestoreNotes(slot)
	backupOwed.Write(slot, next)
	if err := settleBackup(slot); err != nil {
		log.Printf("claude: set aside the backup of %s, tried again before the next one: %v", slot, err)
	}
	return nil
}

// backupOwed marks a slot whose backup a fresh start has still to set aside.
var backupOwed = agents.NewSidStore("claude-backup-owed")

// settleBackup does it. The caller holds the slot's backup lock.
func settleBackup(slot string) error {
	if backupOwed.Read(slot) == "" {
		return nil
	}
	if err := supersedeBackup(slot); err != nil {
		return err
	}
	backupOwed.Remove(slot)
	return nil
}

// newConversationID is a random version 4 UUID, the only shape --session-id takes.
func newConversationID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// setAside renames p to a name that does not exist yet.
func setAside(p string) error {
	for i := 0; i < 5; i++ {
		dst := fmt.Sprintf("%s.superseded.%d", p, time.Now().UnixNano())
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		return os.Rename(p, dst)
	}
	return fmt.Errorf("no free name to set aside %s", p)
}

// lostTranscript reports whether slot's conversation is known to have existed but its log
// (under the id it was last written under) is gone or holds nothing resumable.
func lostTranscript(slot string) bool {
	// A conversation the slot was just moved to that never finished a turn has nothing to lose.
	if chain, found := readChain(slot); found && chain.Current != "" && talked.Read(slot) != chain.Current &&
		!resumableAt(chain.Current, session.CWDForUUID(slot)) {
		return false
	}
	id, ok := talkedID(slot)
	return ok && !resumableAt(id, session.CWDForUUID(slot))
}

// exactLogs lists <id>.jsonl in every project directory. Unlike filepath.Glob it returns I/O
// errors: an unreadable projects tree must not read as "no logs", or the evidence gets dropped
// and a log that is merely hidden is resumed once it is readable again. A missing projects
// directory is the ordinary no-log case.
func exactLogs(id string) ([]string, error) {
	root := filepath.Join(ConfigDir(), "projects")
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		p := filepath.Join(root, e.Name(), id+".jsonl")
		_, err := os.Lstat(p)
		switch {
		case err == nil:
			out = append(out, p)
		case errors.Is(err, os.ErrNotExist):
		default:
			return nil, err
		}
	}
	return out, nil
}

// clearPointForkMarker removes the marker and reports a failure other than "already gone".
// SidStore.Remove and Read both swallow errors, so one permission fault would look like success.
func clearPointForkMarker(sid string) error {
	if err := os.Remove(pointForkPending.Path(sid)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// DiscardForkLaunch removes what the first launch of a POINT fork wrote under m's slot: the
// truncated transcript and the first-launch marker. The fork handler calls it when the fork
// fails before its meta is saved; the retry runs under a new slug, so these would otherwise stay
// behind for good (a transcript of the user's conversation with nothing that lists it).
// A whole-conversation fork writes nothing of its own before its pane starts.
func (agentImpl) DiscardForkLaunch(m session.Meta) error {
	if m.ForkAt == "" || m.ForkFrom == "" {
		return nil
	}
	sid := session.UUID(m.Dir, m.Name)
	// Exactly <sid>.jsonl, the file MaterializeForkAt wrote: no ledger lookup that could lead
	// to another conversation, and an unreadable projects tree is an error, not "nothing there".
	logs, err := exactLogs(sid)
	errs := []error{err}
	for _, p := range logs {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	// Last, and reported on its own: with the transcript gone a surviving marker is the
	// only trace left, and SidStore.Remove would swallow the error.
	return errors.Join(append(errs, clearPointForkMarker(sid))...)
}
