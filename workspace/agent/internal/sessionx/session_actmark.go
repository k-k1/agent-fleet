package sessionx

// The act mark orders a session list against the acts of a person that follow it (ADR 0137 §6,
// note of 2026-11-15). The Control Plane retires a session from a list it read a moment before;
// a person who starts that session or types into it in between must not have their work stopped.
//
// One counter serves the whole Agent. Every answer to GET /sessions takes a new value (takeActMark)
// and carries it; an act reads the current value (the same lock) and records it in the session's
// meta (PersonActMark). So "the act came after that list" is exactly PersonActMark >= the value the
// list carried. Order is decided by this number alone: no clocks are compared across machines, and
// nothing is inferred from a session's state.
//
// The value is never reused and never lower after a restart. The disk holds a ceiling (reserved)
// that every value handed out stays below; a restart begins at the higher of that ceiling and the
// clock, so a value from before the restart is below every value after it, whatever the clock did.
// The ceiling is raised a block ahead, so a list answer costs a disk write once per block.
//
// The guarantee holds while the state file survives. Restoring an older copy is not enough to break
// it by itself, because a restart begins at the higher of the restored ceiling and the clock. A
// number handed out before the restore can be reused only when it is above both: the clock is
// behind it (the clock stepped back, or the counter had run ahead of it) or the restore falls
// inside the block reserved ahead of the clock. A retire carrying a number above the counter is
// never read as "no act since" (retireOne releases the tree instead), but a number at or below it
// cannot be told from a reused one. That case is closed by an incarnation: a random value made each
// time the counter is loaded (every Agent start) and kept only in memory. It is NOT made when the
// state file is created: an older copy of the file would carry the same identity and the restore
// would go unseen, while a value that lives only in the process cannot be restored.
//
// The list carries it (actIncarnation), the Control Plane echoes it with the retire, and an act
// records it beside its mark (Meta.PersonActIncarnation). A list of an earlier run was taken before
// this process started, so an act recorded in THIS run is after it whatever the numbers say
// (actAfterList). Nothing is refused on a mismatch: each session is judged with what its meta knows.
// The one gap left: an act recorded under a third incarnation (or none) is compared by number, so
// it needs two restarts with the retire still pending and a rolled-back counter.
//
// A key typed into a terminal pane is recorded in memory first and reaches the meta from a
// goroutine (notePaneAct): the meta write is an fsync under the lock every session's meta shares,
// and a key that waited for it stalled for as long as the disk was busy (#7069). A retire judges
// the higher of the two (actAfterList), so in this process the order is as exact as with the meta
// alone. What is lost is an act whose write had not finished when the Agent died: a retire decided
// before that act and carried out after the restart does not see it, and stops the session (the
// ordinary, resumable stop).

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const actMarkBlock = 1 << 16

type actMarkState struct {
	Reserved int64 `json:"reserved"`
}

var actMarkStore = fstore.JSON[actMarkState](paths.AgentStateDir, "act-mark", ".json")

const actMarkKey = "mark"

type actClock struct {
	mu       sync.Mutex
	loaded   bool
	cur      int64
	reserved int64
	// incarnation names this load of the counter (see the file header); never persisted.
	incarnation string
	// recorded is the mark each session's meta already holds from an act, so a keystroke at an
	// unchanged mark costs a map lookup and no write.
	recorded map[string]int64
	// acted is the mark of each session's last pane key in this run, set before the key goes on.
	// It is at or above what the meta holds while the write is on its way.
	acted map[string]int64
	// flushing marks the sessions whose act a goroutine is writing to the meta now.
	flushing map[string]bool
}

var actMarks actClock

func (c *actClock) loadLocked() {
	if c.loaded {
		return
	}
	st, _ := actMarkStore.Read(actMarkKey)
	c.cur = max(st.Reserved, time.Now().UnixMilli())
	c.reserved = max(st.Reserved, c.cur)
	c.recorded, c.acted, c.flushing = map[string]int64{}, map[string]int64{}, map[string]bool{}
	var b [16]byte
	_, _ = rand.Read(b[:])
	c.incarnation = hex.EncodeToString(b[:])
	c.loaded = true
}

// incarnationID is the identity of this load of the counter.
func (c *actClock) incarnationID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	return c.incarnation
}

// take hands out a new mark. ok is false when the ceiling could not be made durable: a value that
// a restart might hand out again must not be sent.
func (c *actClock) take() (n int64, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	c.cur++
	if c.cur >= c.reserved {
		next := c.cur + actMarkBlock
		if err := actMarkStore.Write(actMarkKey, actMarkState{Reserved: next}); err != nil {
			log.Printf("act mark: ceiling not written, the list carries no mark: %v", err)
			return 0, false
		}
		c.reserved = next
	}
	return c.cur, true
}

// now is the highest mark handed out or read by this Agent so far.
func (c *actClock) now() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	return c.cur
}

// current is the mark an act made now carries, and whether name's meta already holds it.
func (c *actClock) current(name string) (mark int64, recorded bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	return c.cur, c.recorded[name] >= c.cur
}

func (c *actClock) noteRecorded(name string, mark int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	if c.recorded[name] < mark {
		c.recorded[name] = mark
	}
}

// paneActed reports whether a pane key of name is already recorded, in memory at least, at the
// current mark, and nothing is left to write for it.
func (c *actClock) paneActed(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	return c.acted[name] >= c.cur && (c.recorded[name] >= c.cur || c.flushing[name])
}

// notePane records a pane key at the current mark in memory. flush is true when the caller must
// start the write to the meta: one runs per session at a time, and it takes up a later mark itself
// (nextFlush).
func (c *actClock) notePane(name string) (flush bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	c.acted[name] = c.cur
	if c.recorded[name] >= c.cur || c.flushing[name] {
		return false
	}
	c.flushing[name] = true
	return true
}

// nextFlush is the act of name the meta does not hold yet. It ends the flush (ok false) when there
// is none, or when the last write did not reach a meta: the next key starts another.
func (c *actClock) nextFlush(name string, failed bool) (mark int64, inc string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	if failed || c.acted[name] <= c.recorded[name] {
		delete(c.flushing, name)
		return 0, "", false
	}
	return c.acted[name], c.incarnation, true
}

// lastActed is the mark of name's last pane key in this run, 0 when there is none.
func (c *actClock) lastActed(name string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	return c.acted[name]
}

// resetActMarks forgets the in-memory state so the next use reads the disk again: a restart, for a
// test. Acts on their way to the disk land first.
func resetActMarks() {
	WaitPaneActs()
	actMarks.mu.Lock()
	defer actMarks.mu.Unlock()
	actMarks.loaded = false
}

// takeActMark is the mark for one answer to GET /sessions. It is taken before the sessions are
// read: an act that lands between the two carries a value at or above it and is reported as after
// the list, which only ever errs towards leaving a session alone.
func takeActMark() (int64, bool) { return actMarks.take() }

// recordPersonAct writes the current mark into name's meta. The caller holds name's retire gate
// (either side), so the retire's check, release and mark are ordered against it: an act is seen by
// the check or lands on a session that is already marked, never in between. It writes nothing
// when the meta already holds the current mark.
func recordPersonAct(name string) error {
	mark, done := actMarks.current(name)
	if done {
		return nil
	}
	_, err := writePersonAct(name, mark, actMarks.incarnationID())
	return err
}

// writePersonAct puts the act (mark, inc) on name's meta, durably. held is whether the meta holds
// it now, written here or before; false without an error is a session that has no meta.
func writePersonAct(name string, mark int64, inc string) (held bool, err error) {
	_, wrote, err := updateSessionMetaChecked(name, func(m *session.Meta) bool {
		held = true
		// An act of another run is rewritten even when its number is higher: numbers of different
		// runs are not ordered (the counter may have been restored), the incarnation is what says
		// the act is this run's.
		if m.PersonActMark >= mark && m.PersonActIncarnation == inc {
			return false
		}
		// The number is kept at the higher of the two: an act of an earlier run may hold a number
		// above this run's (a restored counter restarts low), and a caller that compares numbers only
		// (a Control Plane that sends no identity) must still see that act as after its list.
		m.PersonActMark, m.PersonActIncarnation = max(m.PersonActMark, mark), inc
		return true
	})
	if err != nil {
		return false, err
	}
	if wrote {
		actMarks.noteRecorded(name, mark)
	}
	return held, nil
}

// paneActFlushes counts the pane acts on their way to the disk.
var paneActFlushes sync.WaitGroup

// WaitPaneActs blocks until every pane act noted so far has been written (test-only): a write that
// outlives a test would resolve its path under the next one's home.
func WaitPaneActs() { paneActFlushes.Wait() }

// notePaneAct records a pane key without waiting for the disk. The caller holds the read side of
// name's retire gate, which orders the in-memory record against a retire's check. The write itself
// needs no gate: it only repeats on the meta what actAfterList already sees.
func notePaneAct(name string) {
	if !actMarks.notePane(name) {
		return
	}
	paneActFlushes.Add(1)
	go func() {
		defer paneActFlushes.Done()
		failed := false
		for {
			mark, inc, ok := actMarks.nextFlush(name, failed)
			if !ok {
				return
			}
			held, err := writePersonAct(name, mark, inc)
			if err != nil {
				log.Printf("act mark: %s: the act could not be recorded: %v", name, err)
			}
			if failed = err != nil || !held; !failed {
				actMarks.noteRecorded(name, mark)
			}
		}
	}()
}

// notePersonAct records an act under the read side of name's retire gate. A failure is logged and
// the act goes on: the input is the person's and is not refused for want of a meta write. For a
// caller that already holds the gate, recordPersonAct.
func notePersonAct(name string) {
	g := retireGate(name)
	g.RLock()
	defer g.RUnlock()
	if err := recordPersonAct(name); err != nil {
		log.Printf("act mark: %s: the act could not be recorded: %v", name, err)
	}
}

// holdPersonRelaunch is for a person's relaunch of an existing session that does not go through
// /start or a Managed resume (a driver switch, a route switch): it takes the
// read side of the retire gate, refuses a session a retire has marked (errSessionRetired: resume it
// first, which clears the mark), records the act and returns the release. Held across the launch,
// so a retire cannot mark the session between the check and the launch and leave it marked and
// running. Call it with the lifecycle gate already held, never with the gate's read side.
func holdPersonRelaunch(name string) (release func(), err error) {
	g := retireGate(name)
	g.RLock()
	cur, ok := readMetaStable(name)
	if (ok && isRetired(cur)) || (!ok && metaFileExists(name)) { // unreadable is in doubt: not launched
		g.RUnlock()
		return nil, errSessionRetired
	}
	if err := recordPersonAct(name); err != nil {
		log.Printf("act mark: %s: the act could not be recorded: %v", name, err)
	}
	return g.RUnlock, nil
}

// paneActHold bounds how long a key waits for the read side: one that still cannot be recorded by
// then is dropped. A var for the tests.
var paneActHold = 30 * time.Second

// NotePersonActPane is notePersonAct for the terminal pane's writer, and reports whether the bytes
// may go on to the PTY. It takes no gate and writes nothing while the act is recorded at the current
// mark. Otherwise it waits for the read side, without holding anything meanwhile, and records under
// it in memory (notePaneAct): never make a key wait for the meta lock or a disk write here.
// Failing to take the read side proves nothing about the session (a pending retire also stops new
// readers while a long /start holds one) and a retired mark in the meta may be an older retire's, so
// no key goes on unrecorded because of either: once the retire that holds the write side is done
// the key records itself, on a session that is by then marked, which is the "act arrives at a
// retired session" state. The retire stops the session, which ends the pane, within seconds; a key
// that waits longer than paneActHold is dropped.
func NotePersonActPane(name string) (deliver bool) {
	if actMarks.paneActed(name) {
		return true
	}
	g := retireGate(name)
	start := time.Now()
	for !g.TryRLock() {
		if time.Since(start) > paneActHold {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer g.RUnlock()
	notePaneAct(name)
	return true
}

// inputCarriesOrigin reports whether a /input body carries any field an automatic sender sets: a
// source of any value (the /mcp stamp included, an unknown one too), a peer message, a report, or a
// schedule's fields. Only an input with none of them is read as the member's own. This is
// deliberately not typedByMember, which decides what the mirror draws as the user's turn and
// treats a source such as "operator" as the member's when no report_to rides with it.
func inputCarriesOrigin(source, peerFrom, peerIntent, reportTo, scheduleID, scheduleSlot string, scheduleDelivery bool) bool {
	return source != "" || peerFrom != "" || strings.TrimSpace(peerIntent) != "" || reportTo != "" ||
		scheduleID != "" || scheduleSlot != "" || scheduleDelivery
}

// NotePersonActInput is what the terminal pane's writer calls for each write from the browser: a
// write that consists only of focus reports is not a person's act and goes on unrecorded;
// everything else is one (NotePersonActPane). Reason: a member who watches a run finish and then
// switches the browser tab sends a focus report, and counting it would release a session nobody
// touched.
func NotePersonActInput(name string, b []byte) (deliver bool) {
	if focusReportsOnly(b) {
		return true
	}
	return NotePersonActPane(name)
}

// focusReportsOnly reports whether b is one or more focus reports (ESC [ I, ESC [ O) and nothing
// else. It is the only write that is not an act, and deliberately the only one: a byte grammar
// cannot tell a terminal's other replies from keys (xterm.js sends Shift+F3 as ESC [ 1 ; 2 R, which
// is a cursor position report by grammar, and an OSC or DCS payload is arbitrary). No xterm.js key
// produces ESC [ I or ESC [ O, so these two cannot be a person's key. A report followed by any
// byte, or cut across two writes, is not matched and is an act: when in doubt, an act. Known limit:
// a person who pastes the literal bytes ESC [ I or ESC [ O with bracketed paste off sends exactly
// a focus report (the Console's paste passes the clipboard through unchanged), and it is not
// counted.
func focusReportsOnly(b []byte) bool {
	if len(b) == 0 || len(b)%3 != 0 {
		return false
	}
	for i := 0; i < len(b); i += 3 {
		if b[i] != 0x1b || b[i+1] != '[' || (b[i+2] != 'I' && b[i+2] != 'O') {
			return false
		}
	}
	return true
}

// actAfterList reports whether a person's act on m came after the session list a retire was decided
// on, as far as this Agent can tell. in carries the list's mark and incarnation. A pane key of this
// run counts from memory, as its write to m may still be on its way.
//   - A mark above this run's counter was not handed out by it: read as an act (a restored older
//     state file).
//   - The list is of an earlier run and the act was recorded in this one: the list was taken before
//     this process started, so the act is after it.
//   - Otherwise the numbers decide: the same run (no incarnation sent, or the act carries the list's),
//     or an act of a third run or recorded before incarnations existed (the remaining gap).
func actAfterList(m session.Meta, in *retireIntent) bool {
	if in.IfNoActSince <= 0 {
		return false
	}
	if in.IfNoActSince > actMarks.now() {
		return true
	}
	cur := actMarks.incarnationID()
	if acted := actMarks.lastActed(m.Name); acted > 0 {
		m.PersonActMark, m.PersonActIncarnation = max(m.PersonActMark, acted), cur
	}
	if in.ActIncarnation != "" && in.ActIncarnation != cur && m.PersonActIncarnation == cur {
		return true
	}
	return m.PersonActMark >= in.IfNoActSince
}
