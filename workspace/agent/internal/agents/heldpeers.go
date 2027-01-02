package agents

// Held input (#1255, #1257): a peer message, an operator prompt (send_to_session with
// report_to) or a scheduled prompt waiting in a Managed driver's queue survives what drops the
// queue — halt, the execution-method switch's stop, Agent shutdown, a daemon drain, and a crash —
// and becomes the session's first turn(s) on its next start. These are the origins nobody at the
// session's keyboard can resend: the member's own queued input is the member's to resend, and is
// not held.
//
// The queue writes a held entry through to disk when it accepts it, not at teardown: a crash
// or an OOM kill runs no teardown, and those are the restarts nobody is told about. The file
// goes when the entry is handed to the runtime (Commit), when a stop discards it and when it is
// removed by id; teardown (DropAll) leaves it. An interrupted handoff can write the file back
// with its runtime command identity so a restart has the evidence needed to reconcile it.
// Archive and trash drop the session's files (DropHeld).
//
// An operator or scheduled prompt that goes without running is reported through
// OnHeldDropped: the operator's instruction ledger still owes a report for it, and the
// scheduler recorded the run as fired. A peer message's drop is only logged (ADR 0041 keeps
// peers off the ledger).
//
// One file per message, written by temp file + rename and removed by name, so no writer ever
// reads, modifies and writes back a shared file (fstore has no lock and no rename, and a
// read-modify-write there measurably loses writes). Order is the queue time, then a
// process-wide sequence for entries queued in the same instant, one FIFO across origins.
//
// The directory keeps its held-peer name: files an earlier Agent wrote there carry no origin
// and are peer messages.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// heldBase is the state root the held files live under; a variable so tests keep them out of
// the real HOME.
var heldBase = paths.AgentStateDir

const heldSubdir = "held-peer"

// An older Agent scans JSON files for ordinary delivery. The distinct extension keeps an
// interrupted handoff out of that scan if an Agent rolls back during reconciliation.
const unconfirmedStartExt = ".unconfirmed"
const unconfirmedSteerExt = ".steering"

var heldSeq atomic.Uint64

// holdChanges and holdEpoch tell a driver whether what HeldBack answered still stands, where it may read
// no file: the changes under way, and the number of those that are through.
var (
	holdChanges atomic.Int32
	holdEpoch   atomic.Uint64
)

// ChangeHold is called before a change that HeldBack can answer differently after, and done once the
// change is stored.
func ChangeHold() (done func()) {
	holdChanges.Add(1)
	return func() {
		holdEpoch.Add(1) // first, so that nobody sees neither
		holdChanges.Add(-1)
		sendgen.Notify()
		sendgen.Notify()
	}
}

// HoldMark is taken before HeldBack is asked.
type HoldMark uint64

func MarkHold() HoldMark { return HoldMark(holdEpoch.Load()) }

// Stands says whether no change is under way and none came since the mark.
func (m HoldMark) Stands() bool { return holdChanges.Load() == 0 && holdEpoch.Load() == uint64(m) }

// HeldBack, when set, says that an input held for the session since then waits on: a pause of its
// project holds it until the member takes it up (ADR 0158 decision 15). The member's own input is
// not asked about. It runs under a driver's handle lock, so it must not block. Set once at boot.
var HeldBack = func(session string, queuedAt time.Time) bool { return false }

// RunOver, when set, says that a scheduled run that began then does not go on: its project was paused
// since. No take-up brings it back. It is asked where HeldBack is; a prompt waits while this cannot
// be found out.
var RunOver = func(session string, began time.Time) (over bool, err error) { return false, nil }

// runBegan is when the run of a prompt began, as far as is known.
func runBegan(runAt, queuedAt time.Time) time.Time {
	if runAt.IsZero() {
		return queuedAt
	}
	return runAt
}

func isRun(kind string) bool { return kind == OriginSchedule || kind == OriginScheduleManual }

// heldBack says that hp must not be sent now. A scheduled prompt whose run is over is dropped, and one
// of which that cannot be found out waits.
func heldBack(name string, hp heldPeer) bool {
	held := hp.held() && HeldBack(name, hp.QueuedAt)
	over, err := dropOverRun(name, hp) // asked last, as in TurnQueue.heldBack
	return held || over || err != nil
}

// dropOverRun says whether hp's run is over, and drops it then. An error means that it may still be there.
func dropOverRun(name string, hp heldPeer) (over bool, err error) {
	if hp.Unconfirmed != nil || hp.steering || !isRun(hp.origin()) {
		return false, nil
	}
	if over, err := RunOver(name, runBegan(hp.RunAt, hp.QueuedAt)); err != nil || !over {
		return false, err
	}
	claimed, err := claimQueued(name, hp.ID)
	if claimed {
		Withdrawn.Add(name, hp.ID)
		reportDropped(heldDropOf(name, hp, DropPaused))
	}
	return true, err
}

// claimQueued claims an input that no driver has begun to hand over. From then on the driver settles
// what became of it, which the caller may have read too early to know.
func claimQueued(name, id string) (bool, error) {
	heldClaimMu.Lock()
	defer heldClaimMu.Unlock()
	current, _, err := readHeldStart(name, id)
	if os.IsNotExist(err) || err == nil && current.Unconfirmed != nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return claimHeldLocked(name, id)
}

// DropOverRuns drops the scheduled prompts held for the session whose runs are over. An error means
// that some may be left.
func DropOverRuns(name string) error {
	held, err := readSpool(heldSubdir, name, "")
	errs := []error{err}
	for _, hp := range held {
		_, err := dropOverRun(name, hp)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// HeldBackWaiting reports whether the session has an input that HeldBack holds. A scheduled one does not
// count: the pause that holds it has ended its run.
func HeldBackWaiting(name string) bool {
	for _, hp := range loadHeld(name) {
		if waitsForMember(hp) && heldBack(name, hp) {
			return true
		}
	}
	return false
}

// OldestHoldable is when the oldest input came that HeldBackWaiting would ask HeldBack about, ok false
// for none. It leaves the asking to a caller that knows the pauses already.
func OldestHoldable(name string) (since time.Time, ok bool) {
	for _, hp := range loadHeld(name) { // oldest first
		if waitsForMember(hp) && hp.held() {
			return hp.QueuedAt, true
		}
	}
	return time.Time{}, false
}

func waitsForMember(hp heldPeer) bool {
	return hp.Unconfirmed == nil && !hp.steering && !isRun(hp.origin())
}

// heldClaimMu serializes claims against in-place durable state changes.
var heldClaimMu sync.Mutex

// heldPeer is one held message on disk. The prompt is stored as JSON, so any text survives.
// The pending-peer spool (pendingpeers.go) shares the format and adds Intent and BlockedOn.
type heldPeer struct {
	ID          string    `json:"id"`
	Prompt      string    `json:"prompt"`
	Attachments []string  `json:"attachments,omitempty"`
	From        string    `json:"from,omitempty"`
	Intent      string    `json:"intent,omitempty"`
	BlockedOn   string    `json:"blockedOn,omitempty"`
	QueuedAt    time.Time `json:"queuedAt"`
	Seq         uint64    `json:"seq"`
	// Origin is the input's Origin.Kind; empty is a peer message.
	Origin   string      `json:"origin,omitempty"`
	Schedule ScheduleRef `json:"schedule,omitempty"`
	RunAt    time.Time   `json:"runAt,omitzero"` // TurnInput.RunAt
	Instr    string      `json:"instr,omitempty"`
	// Auto: see PendingPeer.Auto.
	Auto bool `json:"auto,omitempty"`
	// Unconfirmed is an interrupted runtime handoff. The driver must reconcile it before
	// delivery, even after the Agent has restarted.
	Unconfirmed *UnconfirmedStart `json:"unconfirmed,omitempty"`
	steering    bool
	declined    bool
	Kept        bool      `json:"kept,omitempty"`
	Draft       *DraftRef `json:"draft,omitempty"`
}

func (hp heldPeer) origin() string {
	if hp.Origin == "" && hp.Unconfirmed == nil {
		return OriginPeer
	}
	return hp.Origin
}

func heldDir(name string) string { return spoolDir(heldSubdir, name) }

func spoolDir(sub, name string) string { return filepath.Join(heldBase(), sub, name) }

// heldName reports whether name may be a held directory: a valid session name is one path
// segment. ReadMeta does not check the name inside a meta file, and DropHeld removes a whole
// directory, so a name such as ".." would otherwise reach the state root.
func heldName(name string) bool { return session.ValidName(name) }

// heldFile names the file after a hash of the id: the id comes off the wire and is not a safe
// file name, and the same id always maps to the same file.
func heldFile(name, id string) string { return spoolFile(heldSubdir, name, id) }

func spoolFile(sub, name, id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(spoolDir(sub, name), hex.EncodeToString(sum[:16])+".json")
}

// isHeldOrigin reports whether input of origin kind is held: the origins nobody at the
// session's keyboard can resend. A queue's first prompt is one: the Control Plane counts the
// delivery as sent once the create answered, so an input lost to a restart is never fired again.
func isHeldOrigin(kind string) bool {
	switch kind {
	case OriginPeer, OriginOperator, OriginSchedule, OriginScheduleManual, OriginQueue:
		return true
	}
	return false
}

func isHeld(in TurnInput) bool { return in.kept || isHeldOrigin(in.Origin.Kind) }

func (hp heldPeer) held() bool { return hp.Kept || isHeldOrigin(hp.origin()) }

// Reasons a held input goes without running (HeldDrop.Reason).
const (
	DropArchived  = "archived"
	DropTrashed   = "trashed"
	DropRecreated = "recreated"
	DropTerminal  = "switched-to-terminal"
	DropGone      = "session-gone"
	DropDiscarded = "discarded"      // a second stop or the discard-queue stop
	DropStopped   = "stopped"        // a first stop caught it before it started
	DropRemoved   = "removed"        // the member removed it from the queue
	DropPaused    = "project_paused" // the project was paused before a scheduled prompt started
	DropWithdrawn = "withdrawn"      // the operator's stop_session withdrew its instructions
	// DropDeliveryUnconfirmed abandons a retry whose original delivery is still unknown.
	DropDeliveryUnconfirmed = "delivery_unconfirmed"
)

// HeldDrop is one held operator or scheduled input that went without running.
type HeldDrop struct {
	Session  string
	ID       string // the input's ClientMessageID
	Instr    string // TurnInput.Instr
	Origin   string
	Schedule ScheduleRef
	RunAt    time.Time // TurnInput.RunAt
	QueuedAt time.Time
	Reason   string
}

// OnHeldDropped accounts for held operator or scheduled input the queue will no longer
// deliver. The reason distinguishes proven non-delivery from an abandoned uncertain retry.
// Set once at boot. It may run under a driver's handle lock, so it must not block on the
// network or call back into a driver.
var OnHeldDropped func(HeldDrop)

func reportDropped(d HeldDrop) {
	forgetRun(d.Session, d.RunAt)
	if d.Origin == OriginPeer || d.Origin == "" {
		return
	}
	log.Printf("held input: %s: dropped %s %s queued %s (%s)",
		d.Session, d.Origin, d.ID, d.QueuedAt.Format(time.RFC3339), d.Reason)
	if f := OnHeldDropped; f != nil {
		f(d)
	}
}

// dropQueued reports in, a held input a stop or a removal took out of the queue.
func dropQueued(name string, in TurnInput, reason string) {
	if !isHeld(in) {
		return
	}
	reportDropped(HeldDrop{Session: name, ID: in.ClientMessageID, Instr: in.Instr, Origin: in.Origin.Kind,
		Schedule: in.Schedule, RunAt: in.RunAt, QueuedAt: in.queuedAt, Reason: reason})
}

// putHeld writes in's file and reports whether it did. Caller holds the driver's handle lock.
func putHeld(name string, in TurnInput) bool {
	return putHeldStart(name, in, nil)
}

func replaceHeldStart(name string, in TurnInput, start *UnconfirmedStart) bool {
	if !heldName(name) {
		return false
	}
	heldClaimMu.Lock()
	defer heldClaimMu.Unlock()
	hp, path, err := readHeldStart(name, in.ClientMessageID)
	if err != nil || path != heldFile(name, in.ClientMessageID) || hp.cancelPending() {
		return false
	}
	// Preserve the position in the spool across a pre-write deferral.
	hp.Prompt, hp.Origin, hp.Unconfirmed = in.Prompt, in.Origin.Kind, start
	if start == nil {
		hp.Origin = heldOriginField(hp.Origin)
	}
	if err := saveHeldPeer(path, hp); err != nil {
		log.Printf("held input: %s: update %s: %v", name, in.ClientMessageID, err)
		return false
	}
	return true
}

func (hp heldPeer) cancelPending() bool {
	return hp.Unconfirmed != nil && hp.Unconfirmed.CancelReason != ""
}

func readHeldStart(name, id string) (heldPeer, string, error) {
	path := heldFile(name, id)
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		path += unconfirmedStartExt
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return heldPeer{}, path, err
	}
	var hp heldPeer
	if err := json.Unmarshal(b, &hp); err != nil {
		return heldPeer{}, path, err
	}
	if hp.ID != id {
		return heldPeer{}, path, errors.New("held input ID does not match its file")
	}
	return hp, path, nil
}

func heldCancelPending(name, id string) bool {
	if !heldName(name) || id == "" {
		return false
	}
	hp, _, _ := readHeldStart(name, id)
	return hp.cancelPending()
}

// putDurableInput never replaces a saved receipt or cancellation with a resend.
func putDurableInput(name string, in TurnInput) bool {
	if !heldName(name) || in.ClientMessageID == "" {
		return false
	}
	heldClaimMu.Lock()
	defer heldClaimMu.Unlock()
	if _, _, err := readHeldStart(name, in.ClientMessageID); !os.IsNotExist(err) {
		return false
	}
	return putHeld(name, in)
}

func putHeldStart(name string, in TurnInput, start *UnconfirmedStart) bool {
	if !heldName(name) || in.ClientMessageID == "" {
		return false
	}
	origin := in.Origin.Kind
	if start == nil {
		origin = heldOriginField(origin)
	}
	hp := heldPeer{
		ID: in.ClientMessageID, Prompt: in.Prompt, Attachments: in.Attachments,
		From: in.Origin.From, QueuedAt: in.queuedAt, Seq: heldSeq.Add(1),
		Origin: origin, Schedule: in.Schedule, RunAt: in.RunAt, Instr: in.Instr, Unconfirmed: start, Kept: in.kept, Draft: in.Draft,
	}
	path := heldFile(name, in.ClientMessageID)
	if start != nil {
		path += unconfirmedStartExt
	}
	if err := saveHeldPeer(path, hp); err != nil {
		// The message still runs from memory; only a restart before it starts would lose it.
		log.Printf("held peer message: %s: write %s: %v", name, in.ClientMessageID, err)
		return false
	}
	return true
}

func saveHeldPeer(path string, hp heldPeer) error {
	b, err := json.Marshal(hp)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, b)
}

// claimHeld removes id's file and reports whether this caller removed it. The file is the
// token for a held input: Commit and the drops each claim it before acting, so an input that
// a drop has reported as not run cannot also be handed to the runtime by a queue that adopted
// it meanwhile (a Resume racing an archive), and one already handed over is not reported.
//
// Only a removal that succeeded is a claim. One that fails for another reason (EACCES, EIO)
// leaves the token in place, and treating it as a claim would let both sides act on it: the
// input then neither runs nor is reported, and stays on disk for the next start to deliver.
func claimHeld(name, id string) bool {
	claimed, _ := takeHeld(name, id)
	return claimed
}

// claimHeldIf is claimHeld for a caller whose own condition must hold after the wait for the other
// claims, right before the file goes.
func claimHeldIf(name, id string, judge func() bool) (claimed, gone bool) {
	heldClaimMu.Lock()
	defer heldClaimMu.Unlock()
	if judge != nil && !judge() {
		return false, false
	}
	claimed, _ = claimHeldLocked(name, id)
	return claimed, !claimed
}

func takeHeld(name, id string) (bool, error) {
	heldClaimMu.Lock()
	defer heldClaimMu.Unlock()
	return claimHeldLocked(name, id)
}

func claimHeldLocked(name, id string) (bool, error) {
	if !heldName(name) || id == "" {
		return true, nil
	}
	path := heldFile(name, id)
	err := os.Remove(path)
	if os.IsNotExist(err) {
		err = os.Remove(path + unconfirmedStartExt)
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		log.Printf("held peer message: %s: remove %s: %v (left for the next start)", name, id, err)
	}
	return err == nil, err
}

func claimHeldDrop(name string, hp *heldPeer, purge bool) bool {
	heldClaimMu.Lock()
	defer heldClaimMu.Unlock()
	// An input may have crossed into dispatch since the folder was listed.
	current, _, err := readHeldStart(name, hp.ID)
	if err == nil {
		*hp = current
	} else if !os.IsNotExist(err) {
		return false
	}
	if hp.cancelPending() && !purge {
		return false
	}
	claimed, _ := claimHeldLocked(name, hp.ID)
	return claimed
}

// heldOriginField is the origin as stored: empty for a peer message, the spelling every
// earlier Agent's files have.
func heldOriginField(kind string) string {
	if kind == OriginPeer {
		return ""
	}
	return kind
}

func writeFileAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func releaseHeld(name, id string) {
	if !heldName(name) || id == "" {
		return
	}
	if err := os.Remove(heldFile(name, id)); err != nil && !os.IsNotExist(err) {
		log.Printf("held peer message: %s: remove %s: %v", name, id, err)
	}
}

// HeldWaiting reports whether input id of session name still has a spool copy awaiting
// delivery or reconciliation. The report reconciler keeps its instruction pending.
func HeldWaiting(name, id string) bool { return id != "" && heldExists(name, id) }

// HeldInstrs is the set of instruction rows (TurnInput.Instr) whose input session name still
// holds. The report reconciler keeps those rows pending.
func HeldInstrs(name string) map[string]bool {
	out := map[string]bool{}
	for _, hp := range loadHeld(name) {
		if hp.Instr != "" {
			out[hp.Instr] = true
		}
	}
	return out
}

func heldExists(name, id string) bool {
	if !heldName(name) {
		return false
	}
	path := heldFile(name, id)
	_, err := os.Stat(path)
	if os.IsNotExist(err) {
		_, err = os.Stat(path + unconfirmedStartExt)
	}
	if os.IsNotExist(err) {
		_, err = os.Stat(path + unconfirmedSteerExt)
	}
	return err == nil
}

// loadHeld returns name's held messages, oldest first. A file that does not decode is removed:
// it would otherwise be retried on every start and never deliver.
func loadHeld(name string) []heldPeer { return loadSpool(heldSubdir, name) }

func loadSpool(sub, name string) []heldPeer { return loadSpoolFiles(sub, name, "") }

func loadSpoolFiles(sub, name, suffix string) []heldPeer {
	held, _ := readSpool(sub, name, suffix)
	return held
}

// readSpool returns what could be read, and an error when that may not be all.
func readSpool(sub, name, suffix string) ([]heldPeer, error) {
	if !heldName(name) {
		return nil, nil
	}
	dir := spoolDir(sub, name)
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []heldPeer
	var unread error
	for _, e := range ents {
		n := e.Name()
		unconfirmed := sub == heldSubdir && strings.HasSuffix(n, unconfirmedStartExt)
		steering := sub == heldSubdir && strings.HasSuffix(n, unconfirmedSteerExt)
		if e.IsDir() || strings.HasPrefix(n, ".") || !strings.HasSuffix(n, suffix) ||
			!(strings.HasSuffix(n, ".json") || unconfirmed || steering) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			if !os.IsNotExist(err) {
				unread = err
			}
			continue
		}
		var hp heldPeer
		if json.Unmarshal(b, &hp) != nil || hp.ID == "" || (unconfirmed && hp.Unconfirmed == nil) {
			log.Printf("%s message: %s: dropping unreadable %s", sub, name, n)
			os.Remove(filepath.Join(dir, n))
			continue
		}
		hp.steering = steering
		hp.declined = steering && steerWasDeclined(b)
		out = append(out, hp)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].QueuedAt.Equal(out[j].QueuedAt) {
			return out[i].QueuedAt.Before(out[j].QueuedAt)
		}
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].ID < out[j].ID
	})
	return out, unread
}

// QueuedInput reports whether anything is saved for name that it has not been given: a held input
// or a peer message waiting for it. It reads the directories only, so that a file which cannot be
// read or decoded counts as input rather than being dropped, and an error when a directory cannot
// be listed.
func QueuedInput(name string) (bool, error) {
	if !heldName(name) {
		return false, nil
	}
	for _, sub := range []string{heldSubdir, pendingSubdir} {
		ents, err := os.ReadDir(spoolDir(sub, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		for _, e := range ents {
			n := e.Name()
			if !e.IsDir() && !strings.HasPrefix(n, ".") && (strings.HasSuffix(n, ".json") ||
				strings.HasSuffix(n, unconfirmedStartExt) || strings.HasSuffix(n, unconfirmedSteerExt)) {
				return true, nil
			}
		}
	}
	return false, nil
}

// HeldCount is the number of inputs held for session name.
func HeldCount(name string) int { return len(loadHeld(name)) }

// DurableQueueItems returns saved inputs even when their child is stopped.
func DurableQueueItems(name string) []QueueItem {
	var out []QueueItem
	for _, hp := range loadHeld(name) {
		if !hp.steering {
			out = append(out, heldQueueItem(hp))
		}
	}
	return out
}

func heldQueueItem(hp heldPeer) QueueItem {
	item := QueueItem{ID: hp.ID, Text: hp.Prompt, Attachments: hp.Attachments,
		Origin: Origin{Kind: hp.origin(), From: hp.From}, State: EntryQueued}
	if hp.cancelPending() {
		item.State, item.Reason = EntryCancelPending, "cancellation_pending"
	} else if hp.Unconfirmed != nil {
		item.State, item.Reason = EntryUnconfirmed, "delivery_unconfirmed"
		if hp.Unconfirmed.Refusal != "" {
			item.State, item.Reason = EntryDeclined, hp.Unconfirmed.Refusal
		}
	}
	return item
}

// RemoveDurableInput claims a cancelled item without starting the runtime.
func RemoveDurableInput(name, id string, ledger *MsgLedger) (QueueItem, error) {
	hp, claimed, err := cancelDurableHeld(name, id, DropRemoved, ledger, false)
	if err != nil {
		return QueueItem{}, err
	}
	if !claimed {
		return QueueItem{}, ErrNotQueued
	}
	item := heldQueueItem(hp)
	item.State, item.Reason = "", ""
	return item, nil
}

// cancelDurableHeld marks the input in place before touching the ID ledger.
// An interrupted cancellation can never become an ordinary queued item again.
func cancelDurableHeld(name, id, reason string, ledger *MsgLedger, unsent bool) (heldPeer, bool, error) {
	if !heldName(name) || id == "" {
		return heldPeer{}, false, nil
	}
	heldClaimMu.Lock()
	hp, path, err := readHeldStart(name, id)
	if os.IsNotExist(err) {
		heldClaimMu.Unlock()
		return heldPeer{}, false, nil
	}
	if err == nil {
		err = finishDurableCancellation(name, path, &hp, reason, ledger, unsent)
	}
	heldClaimMu.Unlock()
	if err != nil {
		log.Printf("held input: %s: cancel %s: %v", name, id, err)
		if hp.cancelPending() {
			Withdrawn.Add(name, id)
		}
		return hp, false, ErrQueueStorage
	}
	Withdrawn.Add(name, id)
	reportDropped(heldDropOf(name, hp, reason))
	return hp, true, nil
}

// removeCancelledHeldFile is a seam for testing an unlink failure after the
// queue file has already been marked and the ledger updated.
var removeCancelledHeldFile = os.Remove

func finishDurableCancellation(name, path string, hp *heldPeer, reason string, ledger *MsgLedger, unsent bool) error {
	if !hp.cancelPending() {
		if !unsent {
			reason = heldDropOf(name, *hp, reason).Reason
		}
		marked := *hp
		marked.Origin = hp.origin()
		// Older Agents already skip a held receipt carrying a refusal.
		marked.Unconfirmed = &UnconfirmedStart{Refusal: "cancellation_pending", CancelReason: reason}
		if err := saveHeldPeer(path, marked); err != nil {
			return err
		}
		*hp = marked
	}
	if ledger == nil {
		return errors.New("a durable cancellation requires an input ID ledger")
	}
	if err := ledger.Record(name, hp.ID); err != nil {
		return err
	}
	err := removeCancelledHeldFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// ResolveDurableStarts removes only uncertain inputs the runtime's transcript
// proves it received. A refused or unproven input stays visible for removal.
// received gets the attachments too: a runtime that names them in the text it sends compares
// that text, not the prompt alone.
func ResolveDurableStarts(name string, received func(prompt string, attachments []string, start UnconfirmedStart) bool) {
	for _, hp := range loadHeld(name) {
		if start := hp.Unconfirmed; start != nil && start.Refusal == "" && received(hp.Prompt, hp.Attachments, *start) {
			claimHeld(name, hp.ID)
		}
	}
}

// DropHeld discards session name's held inputs (archive, trash, a switch to Terminal), one of
// the Drop* reasons. A peer message's drop is logged; an operator or scheduled prompt's is
// reported (OnHeldDropped).
func DropHeld(name, reason string) {
	dropHeld(name, reason, false)
}

// PurgeHeld discards cancellation records once no session or trash archive can be restored.
func PurgeHeld(name string) {
	dropHeld(name, DropTrashed, true)
}

func dropHeld(name, reason string, purge bool) {
	if !heldName(name) {
		return
	}
	for _, hp := range loadHeld(name) {
		claimed := false
		if hp.steering {
			claimed = os.Remove(heldFile(name, hp.ID)+unconfirmedSteerExt) == nil
		} else {
			claimed = claimHeldDrop(name, &hp, purge)
		}
		if !claimed {
			continue // handed to the runtime meanwhile: it runs, and is not reported
		}
		Withdrawn.Add(name, hp.ID)
		if hp.origin() == OriginPeer {
			log.Printf("held peer message: %s: dropped %s from %s queued %s (%s)",
				name, hp.ID, hp.From, hp.QueuedAt.Format(time.RFC3339), reason)
		}
		reportDropped(heldDropOf(name, hp, reason))
	}
	// Not RemoveAll: a file written after the listing above is an input a live queue accepted
	// meanwhile, which nobody has claimed or reported. Removing it would make its Commit read
	// the missing token as "dropped and reported" and lose it silently. It stays, and runs or
	// is dropped by whoever claims it. Stale temp files go; the directory goes once empty.
	removeStaleTmp(heldDir(name))
	if err := os.Remove(heldDir(name)); err != nil && !os.IsNotExist(err) {
		log.Printf("held peer message: %s: directory kept: %v", name, err)
	}
}

// removeStaleTmp removes the temp files a crashed write left in dir, sparing young ones that may
// be a write in flight.
func removeStaleTmp(dir string) {
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if !strings.HasPrefix(f.Name(), ".tmp-") {
			continue
		}
		if fi, err := f.Info(); err == nil && time.Since(fi.ModTime()) > heldTmpGrace {
			os.Remove(filepath.Join(dir, f.Name()))
		}
	}
}

// DropHeldOrigin discards session name's held inputs of origin kind only, reporting each.
// The operator's stop_session uses it for its own prompts: it withdrew those instructions, so
// a later start must not run them, while peer messages and scheduled prompts stay.
func DropHeldOrigin(name, kind, reason string) {
	if !heldName(name) {
		return
	}
	for _, hp := range loadHeld(name) {
		if hp.origin() != kind || !claimHeldDrop(name, &hp, false) {
			continue
		}
		reportDropped(heldDropOf(name, hp, reason))
	}
}

func heldDropOf(name string, hp heldPeer, reason string) HeldDrop {
	if hp.cancelPending() {
		reason = hp.Unconfirmed.CancelReason
	} else if hp.Unconfirmed != nil && hp.Unconfirmed.Refusal == "" {
		reason = DropDeliveryUnconfirmed
	}
	return HeldDrop{Session: name, ID: hp.ID, Instr: hp.Instr, Origin: hp.origin(), Schedule: hp.Schedule, RunAt: hp.RunAt,
		QueuedAt: hp.QueuedAt, Reason: reason}
}

// DeliverHeld sends session name's held inputs to h, oldest first. Every Managed
// driver's Resume calls it once the handle is live, so they become the first turns of the next
// start and run ahead of whatever the caller of Resume sends next.
//
// Calling it on a handle that already holds them is harmless: the queue drops an entry it
// holds, and one whose file is gone (it was handed to the runtime meanwhile).
//
// A failed Send never writes a file back: only the queue, under the handle lock, knows whether
// the entry was refused before it was queued or was committed (it may have reached the runtime,
// or another Resume may have delivered it). So the file decides what follows. Still there: the
// send was refused before the queue took it (a question pending, the runtime gone), and the
// rest stay on disk; the next input the queue accepts adopts them ahead of itself
// (TurnQueue.adoptHeld), so they are not overtaken even if the guard lifts in between. Gone: the start failed after its commit, and is reported as a failed
// turn like any failed start; the rest carry on, ahead of the caller's input.
func DeliverHeld(name string, h ThreadHandle) {
	for _, hp := range loadHeld(name) {
		if hp.Unconfirmed != nil || hp.steering || heldBack(name, hp) {
			continue
		}
		if err := h.Send(restoredInput(hp)); err != nil {
			if heldExists(name, hp.ID) {
				log.Printf("held peer message: %s: deliver %s: %v (kept for the next start)", name, hp.ID, err)
				return
			}
			log.Printf("held peer message: %s: deliver %s: %v (its start failed)", name, hp.ID, err)
		}
	}
}

// restoredInput is the TurnInput a held message is sent again as. The prompt is the one
// accepted, so an operator prompt keeps its self-report line and a peer message its envelope;
// only the queue time is added.
func restoredInput(hp heldPeer) TurnInput {
	origin := hp.origin()
	prompt := hp.Prompt
	if hp.Unconfirmed == nil && isHeldOrigin(origin) {
		prompt = MarkHeldEnvelope(prompt, hp.QueuedAt)
		if origin != OriginPeer {
			prompt = MarkHeldInstruction(prompt, hp.QueuedAt)
		}
	}
	return TurnInput{
		Prompt:          prompt,
		Attachments:     hp.Attachments,
		ClientMessageID: hp.ID,
		Origin:          Origin{Kind: origin, From: hp.From},
		Schedule:        hp.Schedule,
		RunAt:           hp.RunAt,
		Instr:           hp.Instr,
		queuedAt:        hp.QueuedAt,
		restored:        true,
		kept:            hp.Kept,
		Draft:           hp.Draft,
		onDisk:          true,
	}
}

// heldMarkHead opens the line MarkHeldInstruction appends.
const heldMarkHead = "\n\n[agent-fleet:held queued="

// MarkHeldInstruction appends `[agent-fleet:held queued=<time>]` to an operator or scheduled
// prompt delivered after a restart, so the agent can judge an instruction that waited across a
// stop. It goes at the end: the prompt has no envelope to carry it, and the mirror matches the
// turn to its recorded origin by the text before the mark (StripHeldMark).
func MarkHeldInstruction(prompt string, at time.Time) string {
	if at.IsZero() || strings.Contains(prompt, heldMarkHead) {
		return prompt
	}
	return prompt + heldMarkHead + at.Local().Format(time.RFC3339) + "]"
}

// StripHeldMark returns text without the mark MarkHeldInstruction appended, and whether there
// was one.
func StripHeldMark(text string) (string, bool) {
	i := strings.LastIndex(text, strings.TrimLeft(heldMarkHead, "\n"))
	if i < 0 || !strings.HasSuffix(text, "]") || strings.Contains(text[i:], "\n") {
		return text, false
	}
	return strings.TrimRight(text[:i], "\n"), true
}

// MarkHeldEnvelope adds queued=<time> to a peer envelope (`[agent-fleet:peer from=… reply=…]`)
// so the receiving agent can judge a message delivered long after it was sent. A prompt that
// already carries the mark, or has no envelope, is returned as it is. The Console reads the
// envelope with a pattern that allows further attributes.
func MarkHeldEnvelope(prompt string, at time.Time) string {
	const head = "[agent-fleet:peer "
	if !strings.HasPrefix(prompt, head) || at.IsZero() {
		return prompt
	}
	end := strings.IndexByte(prompt, ']')
	if end < 0 || strings.Contains(prompt[:end], " queued=") {
		return prompt
	}
	return prompt[:end] + " queued=" + at.Local().Format(time.RFC3339) + prompt[end:]
}

// heldTmpGrace is how old a temp file must be before SweepHeld removes it: a younger one may be
// a write still in flight.
const heldTmpGrace = time.Minute

// SweepHeld removes held inputs nobody will deliver, at Agent boot: a crash can land between
// the trash removing a session's meta and DropHeld, and a send racing an archive can write after
// it. Boot reconciliation walks metas only, so without this such a directory stays forever. It
// drops the directories of sessions with no meta, archived ones and Terminal ones (only a Managed
// start delivers), and temp files a crash left behind. A directory whose name is not a session
// name is left alone: nothing here wrote it.
func SweepHeld() {
	root := filepath.Join(heldBase(), heldSubdir)
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range ents {
		name := e.Name()
		if !e.IsDir() || !heldName(name) {
			continue
		}
		m, ok := session.ReadMeta(name)
		switch {
		case !ok:
			DropHeld(name, DropGone)
			continue
		case m.Archived:
			DropHeld(name, DropArchived)
			continue
		case m.DriverKind() != session.DriverManaged:
			DropHeld(name, DropTerminal)
			continue
		}
		removeStaleTmp(filepath.Join(root, name))
	}
}
