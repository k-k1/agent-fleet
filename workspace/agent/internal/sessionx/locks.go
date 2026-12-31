package sessionx

// The working-copy side of the deletion-lock registry (docs/log/45).
//
// Sessions (session.Meta.Locked) and conversations (chatConversation.Locked) have their own
// JSON to carry the flag, but a working copy (clone / worktree) has no AF-owned metadata
// file — the directory itself is the object, a marker inside it would dirty git status, and
// one under .git would go away with the worktree. So the lock lives in a small ledger next
// to them (~/.config/agent-fleet/locks.json), keyed by the working copy's absolute path.
//
// The key is the path because the automatic prune (maybePruneWorktree) knows only dir, not
// name. Entries whose working copy is gone are dropped on read: a stale one is harmless in
// itself, but a re-clone reviving the same path must not inherit a ghost lock.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// lockLedger is the on-disk shape of locks.json. Only working copies live here;
// sessions and conversations carry their own Locked flag.
type lockLedger struct {
	// Worktrees maps a working copy's absolute path → locked. Absent = unlocked.
	Worktrees map[string]bool `json:"worktrees,omitempty"`
}

// lockMu serializes the read-modify-write of the ledger (two concurrent toggles
// must not lose one another's entry).
var lockMu sync.Mutex

// sessionLockMu covers the handful of metadata updates that may race a lock
// toggle. In particular GET /sessions stamps StoppedAt as a side effect; without
// this mutex, a list request that read the old meta could write it back just
// after POST /sessions/{name}/lock and silently clear Locked again.
var sessionLockMu sync.Mutex

func lockLedgerPath() string {
	return filepath.Join(homeDir(), ".config", "agent-fleet", "locks.json")
}

// readLockLedger loads the ledger, dropping entries whose directory is gone. A missing file is
// an empty ledger. One that exists but cannot be read is an error, never "nothing is locked":
// a deletion would go through, and the next toggle would save the loss.
func readLockLedger() (lockLedger, error) {
	var l lockLedger
	b, err := os.ReadFile(lockLedgerPath())
	if errors.Is(err, fs.ErrNotExist) {
		if afterLedgerMissing != nil {
			afterLedgerMissing()
		}
		if !behindBrokenLink(lockLedgerPath()) {
			// Read again: the storage may have come back since the first read.
			if b, err = os.ReadFile(lockLedgerPath()); errors.Is(err, fs.ErrNotExist) {
				return lockLedger{Worktrees: map[string]bool{}}, nil
			}
		}
	}
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	if err == nil && string(bytes.TrimSpace(b)) == "null" {
		err = errors.New("the file holds no ledger")
	}
	if err != nil {
		return lockLedger{}, fmt.Errorf("the deletion locks in %s cannot be read, so every working copy counts as locked; repair the file, or remove it to clear all locks: %w", lockLedgerPath(), err)
	}
	if l.Worktrees == nil {
		l.Worktrees = map[string]bool{}
	}
	for dir, locked := range l.Worktrees {
		if !locked || !session.DirExists(dir) {
			delete(l.Worktrees, dir)
		}
	}
	return l, nil
}

// afterLedgerMissing is a test seam: it runs after a read found no ledger.
var afterLedgerMissing func()

// behindBrokenLink reports whether the missing file p, or the nearest directory above it that has
// a name on disk, is a link whose target is away. ~/.config can be a link to shared storage, and
// while that is gone the ledger in it reads as "no such file".
func behindBrokenLink(p string) bool {
	for {
		if _, err := os.Lstat(p); err == nil {
			_, err = os.Stat(p)
			return err != nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return true
		}
		up := filepath.Dir(p)
		if up == p {
			return false
		}
		p = up
	}
}

func writeLockLedger(l lockLedger) error {
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return fstore.WriteFileAtomic(lockLedgerPath(), append(b, '\n'), 0o600)
}

// RepoLocked reports whether the working copy at dir is pinned against deletion. With an
// unreadable ledger every copy is.
func RepoLocked(dir string) bool {
	if dir == "" {
		return false
	}
	lockMu.Lock()
	defer lockMu.Unlock()
	l, err := readLockLedger()
	if err != nil {
		log.Printf("locks: %v", err)
		return true
	}
	return l.Worktrees[AbsPath(dir)]
}

// SetRepoLock pins/unpins a working copy. Unlocking removes the entry rather than
// storing false, so the ledger stays a plain set of locked paths. An unreadable ledger is left
// as it is and the toggle fails.
func SetRepoLock(dir string, locked bool) error {
	lockMu.Lock()
	defer lockMu.Unlock()
	l, err := readLockLedger()
	if err != nil {
		return err
	}
	p := AbsPath(dir)
	if locked {
		l.Worktrees[p] = true
	} else {
		delete(l.Worktrees, p)
	}
	return writeLockLedger(l)
}

// LockedRepoDirs returns the locked working copies as a set, for callers that
// annotate a whole list (GET /repos) without one ledger read per row. It is display only: an
// unreadable ledger names no copy here, while RepoLocked refuses their deletion.
func LockedRepoDirs() map[string]bool {
	lockMu.Lock()
	defer lockMu.Unlock()
	out := map[string]bool{}
	l, err := readLockLedger()
	if err != nil {
		log.Printf("locks: %v", err)
	}
	for dir := range l.Worktrees {
		out[dir] = true
	}
	return out
}

// --- handlers ---

// lockReq is the body every lock toggle takes: {"locked": true|false}.
type lockReq struct {
	Locked bool `json:"locked"`
}

// HandleSessionLock (POST /sessions/{name}/lock) pins/unpins a session against
// deletion. Locking a live session is fine — the lock only refuses removal, not
// stopping it (/halt) nor archiving it (reversible).
func HandleSessionLock(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	var req lockReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	// Not while a working-copy delete decides: see deletionGate.
	deletionGate.Lock()
	defer deletionGate.Unlock()
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	m, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	if gitx.UnderDeletion(m.Dir) || gitx.SessionUnderDeletion(name, m.Dir) {
		httpx.WriteErr(w, http.StatusConflict, gitx.ErrCodeDeleteInProgress(),
			"the working copy of this session is being deleted, so it cannot be locked now")
		return
	}
	m.Locked = req.Locked
	session.WriteMeta(m)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"name": name, "locked": m.Locked})
}

// UpdateSessionMeta is a read-modify-write of one meta under the same lock: fn edits the meta
// as it is on disk NOW, and returns false to write nothing. Reports whether it wrote (false also
// when the meta is gone — deleted, so there is nothing to write back).
//
// Every write that starts from a meta read earlier goes through here, and fn sets only the
// fields its caller owns (issue #950). Writing the earlier snapshot back instead — even with a
// few fields re-merged from disk, which is what WriteSessionMetaKeepingLock used to do — rolls
// back whatever another writer changed in between: a deletion lock set meanwhile (and the next
// delete goes through), an archive, a rename, a keep-awake pin, a stop-after-turn arm. The
// handlers that hold a snapshot are the slow ones (a kill, a relaunch, a driver RPC), so the
// window is seconds, and the list polls every few. session.WriteMeta itself is left to the
// first write of a new name; meta_write_sites_test.go freezes that.
func UpdateSessionMeta(name string, fn func(m *session.Meta) bool) (session.Meta, bool) {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	m, ok := session.ReadMeta(name)
	if !ok || !fn(&m) {
		return m, false
	}
	session.WriteMeta(m)
	return m, true
}

// updateSessionMetaChecked is UpdateSessionMeta for a write that must be on disk before its
// caller goes on (a move's transitions): the error of the write is returned, and the write is
// atomic (session.WriteMetaChecked). wrote is false when fn declined or the meta is gone. A meta
// that exists but cannot be read is neither: it is errMetaUnreadable, so "nothing to write" is
// never taken for "already in the state fn wants" (fn is not called).
func updateSessionMetaChecked(name string, fn func(m *session.Meta) bool) (m session.Meta, wrote bool, err error) {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	m, st := session.ReadMetaState(name)
	switch {
	case st == session.MetaUnreadable:
		return m, false, errMetaUnreadable
	case st == session.MetaAbsent || !fn(&m):
		return m, false, nil
	}
	if err := session.WriteMetaChecked(m); err != nil {
		return m, false, err
	}
	return m, true, nil
}

// deletionGate serialises the decision of a working-copy delete (gitx.HandleDeleteRepo: its
// guards and the "being deleted" mark, gitx.BeginDelete) against the lock endpoints. A lock
// request either lands before the guards read it, and the delete is refused, or meets the mark
// and is refused itself (409), so a lock is never answered "locked" for a folder that then goes
// (ADR 0101). The delete's slow work runs after the gate is released, which is what lets deletes
// of different copies overlap. Launches do not take it: they reserve their folder under
// gitx's launch gate, which a delete takes inside this one for its decision (reserveLaunch).
// Order: the gate is always taken first, never while holding sessionLockMu or lockMu.
var deletionGate sync.Mutex

// WithDeletionGate runs fn inside the deletion gate (gitx takes it through its deps). Keep fn
// short: everything queued behind it, lock requests included, waits for it.
func WithDeletionGate(fn func()) {
	deletionGate.Lock()
	defer deletionGate.Unlock()
	fn()
}

// WithSessionMetaLock runs fn holding the lock every meta read-modify-write above takes. The
// trash forgets a meta inside it, after re-reading the lock, so a lock set while the archive
// was being written is honoured and no snapshot write can land between the check and the
// removal.
func WithSessionMetaLock(fn func()) {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	fn()
}

// keepAwakeMaxHours caps how far one pin can extend. Extending is just pressing again, and
// the cap makes "pinned forever, billed forever" structurally impossible (the same reason as
// principle 3 in docs/log/75 §75.5).
const keepAwakeMaxHours = 24

// HandleSessionKeepAwake (POST /sessions/{name}/keep-awake) pins a session against the
// idle-stop reaper for a bounded window. Body: {"hours": 4} — 0 or less clears the pin.
//
// This is the escape hatch for shell / ssm (docs/log/75): af has no way to tell a running
// job apart from an idle shell, so instead of guarding the container on a guess, the user
// declares it. It works the same for a claude session on a long unattended run.
func HandleSessionKeepAwake(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	var req struct {
		Hours float64 `json:"hours"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	m, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	if req.Hours <= 0 {
		m.KeepAwakeUntil = ""
	} else {
		h := req.Hours
		if h > keepAwakeMaxHours {
			h = keepAwakeMaxHours
		}
		m.KeepAwakeUntil = time.Now().Add(time.Duration(h * float64(time.Hour))).Format(time.RFC3339)
	}
	session.WriteMeta(m)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"name": name, "keepAwakeUntil": m.KeepAwakeUntil})
}

// HandleRepoLock (POST /repos/{name}/lock) pins/unpins a working copy (a clone or
// a linked worktree) against deletion — including the automatic prune that drops a
// clean worktree once its last session goes away.
func HandleRepoLock(w http.ResponseWriter, r *http.Request) {
	dir, ok := gitx.RepoAnyDirFromPath(w, r)
	if !ok {
		return
	}
	var req lockReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	deletionGate.Lock() // not while a delete decides: see deletionGate
	defer deletionGate.Unlock()
	if gitx.UnderDeletion(dir) {
		httpx.WriteErr(w, http.StatusConflict, gitx.ErrCodeDeleteInProgress(),
			"this working copy is being deleted, so it cannot be locked now")
		return
	}
	if err := SetRepoLock(dir, req.Locked); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "lock_save", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"name": r.PathValue("name"), "locked": req.Locked})
}

// HandleChatLock (POST /chat/conversations/{id}/lock) pins/unpins an assistant
// conversation against deletion.
func HandleChatLock(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !paths.ValidIDSegment(id) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid id")
		return
	}
	var req lockReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	unlock := chatx.LockConv(id) // serialize with an in-flight turn's load-modify-save
	defer unlock()
	c, err := chatx.LoadConv(id)
	if err != nil {
		httpx.WriteErr(w, http.StatusNotFound, errCodeChatConversationNotFnd, "conversation not found")
		return
	}
	c.Locked = req.Locked
	if err := chatx.SaveConv(c); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "chat_save", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "locked": c.Locked})
}

// AbsPath normalizes a working-copy path so the ledger key matches regardless of
// how the caller spelled it (relative path, trailing slash, symlinked ~).
func AbsPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// initialRaise identifies one raising of a session's initial prompt to pending: the create's, a
// when_ready that found none, or a move's resend. The delivery started for that raise carries it,
// and it alone settles the state or writes a reason: the input order is free while the kind's
// source is read, so another delivery to the session can end first, and its outcome says nothing
// about this prompt. 0 is a delivery that raised nothing (a follow-up while one was pending, a
// carried answer). In memory only: the deliveries die with the Agent too.
type initialRaise uint64

// initialRaises maps a session to the raise that its pending state belongs to; initialRaiseSeq is
// the last one handed out. Both are guarded by sessionLockMu.
var (
	initialRaises   = map[string]initialRaise{}
	initialRaiseSeq initialRaise
	// sentDuringInitial holds the sessions another sender typed into while the delivery of that
	// raise was in flight (noteSendDuringInitial). A note never outlives its raise.
	sentDuringInitial = map[string]initialRaise{}
)

// noteSendDuringInitial records that another sender is about to type into name while its initial
// prompt is being delivered. Nothing without a raise in flight: no delivery would read it.
func noteSendDuringInitial(name string) {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	if r, ok := initialRaises[name]; ok {
		sentDuringInitial[name] = r
	}
}

// sentWhileDelivering reports whether another sender typed while the delivery of raised was in
// flight.
func sentWhileDelivering(name string, raised initialRaise) bool {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	return sentDuringInitial[name] == raised
}

// raiseInitialPromptLocked is raiseInitialPrompt for a caller inside UpdateSessionMeta: the id has
// to change with the state, under the one lock.
func raiseInitialPromptLocked(name string) initialRaise {
	initialRaiseSeq++
	initialRaises[name] = initialRaiseSeq
	delete(sentDuringInitial, name)
	return initialRaiseSeq
}

// raiseInitialPrompt records a new raise for a session whose meta is being written pending.
func raiseInitialPrompt(name string) initialRaise {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	return raiseInitialPromptLocked(name)
}

// settleInitialPrompt records how the create's initial prompt ended (ADR 0100 decision 2).
// It moves the state only out of pending, and only for the delivery that holds the raise: the
// same delivery code also serves prompts that are not a create's initial one (a carried
// interaction, a stopped session's first input), and those must not invent or end a state.
func settleInitialPrompt(name string, by initialRaise, state string) {
	if state == session.InitialPromptFailed && holdsInitialRaise(name, by) {
		_ = unappoint(name)
		appointing.Delete(name)
	}
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	if by == 0 || initialRaises[name] != by {
		return
	}
	delete(initialRaises, name)
	delete(sentDuringInitial, name)
	m, ok := session.ReadMeta(name)
	if !ok || m.InitialPromptState != session.InitialPromptPending {
		return
	}
	m.InitialPromptState = state
	session.WriteMeta(m)
}

// promptState is m's InitialPromptState, with a "pending" that no delivery of this process will
// settle read as unknown: the delivery ended, and its outcome could not be saved.
func promptState(m session.Meta) string {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	return promptStateLocked(m)
}

func promptStateLocked(m session.Meta) string {
	if _, raised := initialRaises[m.Name]; m.InitialPromptState == session.InitialPromptPending && !raised {
		return session.InitialPromptUnknown
	}
	return m.InitialPromptState
}

// dropInitialRaise takes back a raise whose "pending" could not be saved.
func dropInitialRaise(name string, by initialRaise) {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	if initialRaises[name] == by {
		delete(initialRaises, name)
	}
}

func holdsInitialRaise(name string, by initialRaise) bool {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	return by != 0 && initialRaises[name] == by
}

// noteInitialPromptReason records why a pending initial prompt is about to settle failed. Like
// settleInitialPrompt it acts only for the holder of the raise while the state is pending, so a
// prompt that is not a create's initial one never grows a reason. detail narrows the reason, ""
// for none.
func noteInitialPromptReason(name string, by initialRaise, reason, detail string) {
	UpdateSessionMeta(name, func(m *session.Meta) bool {
		if by == 0 || initialRaises[name] != by || m.InitialPromptState != session.InitialPromptPending {
			return false
		}
		m.InitialPromptReason, m.InitialPromptDetail = reason, detail
		return true
	})
}

// RecoverPendingInitialPrompts turns every pending initial prompt into unknown. Called once at
// Agent start: the delivery goroutine died with the previous process, the meta did not, and a
// state nothing will ever settle would hold the studio pane on "sending" forever. A resend
// after this may deliver the persona twice; the persona is a statement of role, and reading
// it twice does no harm, where never being able to resend does.
func RecoverPendingInitialPrompts() int {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	n := 0
	for _, m := range session.ListMetas() {
		if m.InitialPromptState != session.InitialPromptPending {
			continue
		}
		m.InitialPromptState = session.InitialPromptUnknown
		m.InitialPromptReason, m.InitialPromptDetail = "", "" // a reason noted just before the crash belongs to no failure
		session.WriteMeta(m)
		n++
	}
	return n
}
