package mcpreg

// The detail log of the tool-call counter (ADR 0149 decision 3): one JSONL row per counted tool
// call, beside the token ledger, saying when it ended, the date it was admitted under, its
// definition, a bounded tool name, who called it and how it ended. Arguments, results and bodies
// are never written.
//
// The counter is the authority; the log only explains it. For a date and definition counted only
// by this version and only by runs that stopped cleanly, Sent is the rows plus LogOmitted. A date
// an older version counted on, or a run that died between writing a count and its row, can fall
// short of that by what was lost: the counter itself is whole either way. A run's end mark says
// which it was (meterRun.Logged), and the member's view marks a date whose runs do not all say
// so (MeterViewDay.LogInexact). A file changed after that stop shows only when the date is read
// and its rows are compared with the counts (rowsDiffer).
//
//   - A call gets a row only once its count is written (settle). A count held only in memory
//     counts its row as left out instead, on the same record.
//   - A row that is not written (the day's cap, a full queue, a file that cannot be used, a store
//     that is closing) is added to LogOmitted on its date's record. A failure to write that
//     addition never makes the date partial: Sent is not short. A row left out by a full queue is
//     handed over in memory and written by the worker or by close, never on the CLI's answer.
//   - Closing a store refuses new reservations first, makes the rows of calls already over, and
//     counts the rows of calls still under way as left out before it seals.
//   - A reservation the next start recovers as assumed sent is counted as left out too.
//
// The rows are made apart from the CLI's answer, by one worker per store behind a bounded queue.
// The day's file is capped in rows and bytes, and a definition keeps at most meterLogToolsPerDef
// distinct tool names a day, each at most meterLogToolMax bytes: a tool name comes from the
// client, and past those bounds the row carries no name (folded). Files are kept as long as the
// counter's records (meterRetention). The log's directory and files are opened without following
// a link, and only regular files are written.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// Outcomes of a logged call. limited (refused by the daily limit, #5631) is counted on the record
// and never logged row by row.
const (
	outcomeOK            = "ok"
	outcomeToolError     = "tool_error"     // a result with isError
	outcomeRPCError      = "rpc_error"      // a JSON-RPC error for the call
	outcomeUpstreamError = "upstream_error" // no usable answer: an HTTP error, a redirect, a stream that ended without the response, a message that does not belong to the call
	outcomeDeclined      = "declined"       // a person declined, the confirmation timed out, or it could not be asked
	outcomeUnknown       = "unknown"        // the relay could not read the end: compressed, oversized, broken or resumed, or the CLI left
)

// Callers. A call that names none of them is unattributed and still counted.
const (
	callerSessionKind = "session"
	callerAssistant   = "assistant"
	callerWatch       = "watch"
	callerSource      = "assistant-source"
)

// RelayViaParam marks, in the relay URL the Agent writes into a config, which of its own
// consumers the config is for: the assistant chat or the watch engine. A session's config has
// none, and its calls are attributed by the caller's process instead. Like a session's
// AF_SESSION_NAME it is a claim any process of the member can make; it labels the member's own
// detail view and decides nothing else.
const RelayViaParam = "via"

var (
	// meterLogMaxRows and meterLogMaxBytes cap one date's file; vars so a test can lower them.
	meterLogMaxRows  = 20000
	meterLogMaxBytes = int64(8 << 20)
	// meterLogToolMax bounds a logged tool name in bytes, meterLogToolsPerDef the distinct names
	// a definition keeps a day.
	meterLogToolMax     = 128
	meterLogToolsPerDef = 100
	// meterLogQueue bounds the rows waiting for the worker; past it a row is left out.
	meterLogQueue = 256
	// meterAttribSlots bounds the attribution lookups the log runs, apart from the held calls'
	// own (attribSlots), so a burst of logged calls never takes a held call's name from the
	// Console. Past the bound a call is logged unattributed.
	meterAttribSlots = make(chan struct{}, 4)
)

// meterLogRow is one line of the detail log.
type meterLogRow struct {
	// Time is when the call ended (UTC); Date the date it was admitted under and counted on.
	Time   time.Time `json:"time"`
	Date   string    `json:"date"`
	Def    string    `json:"def"`
	Origin string    `json:"origin,omitempty"`
	Tool   string    `json:"tool,omitempty"`
	// Folded: the definition had its day's share of distinct names, so the name is left out.
	Folded bool `json:"folded,omitempty"`
	// Caller is session, assistant or watch; empty when unattributed. Session names the
	// session, Unverified when the Agent could not tie the caller's process to it.
	Caller     string `json:"caller,omitempty"`
	Session    string `json:"session,omitempty"`
	Unverified bool   `json:"unverified,omitempty"`
	Outcome    string `json:"outcome"`
	// Assumed: the call was counted as assumed sent (its fate is unknown).
	Assumed bool `json:"assumed,omitempty"`
}

// callerLookup is one attribution lookup under way; done is closed when it has ended. It holds the
// CLI's request only until then.
type callerLookup struct {
	done     chan struct{}
	name     string
	verified bool
}

// startCallerLookup starts a lookup that close waits for; a store that is closing starts none (the
// call is logged unattributed, or not at all).
func (m *meterStore) startCallerLookup(r *http.Request, openCodeID string) *callerLookup {
	m.rowsMu.Lock()
	defer m.rowsMu.Unlock()
	if m.rowsClosing {
		return nil
	}
	l := &callerLookup{done: make(chan struct{})}
	m.lookups.Add(1)
	go func() {
		defer m.lookups.Done()
		defer close(l.done)
		l.name, l.verified = callerSessionIn(r, openCodeID, meterAttribSlots)
	}()
	return l
}

// rowJob is a row waiting for the worker: everything but a caller still being looked up.
type rowJob struct {
	row    meterLogRow
	lookup *callerLookup
}

// pendingKey names the calls of one definition on one date whose count is written and whose row
// is not made yet.
type pendingKey struct{ date, def string }

type pendingRows struct {
	origin string
	n      int64
}

// rowPendingLocked notes a settled call whose row is still to be made. mu is held.
func (m *meterStore) rowPendingLocked(date, def, origin string) {
	m.pendMu.Lock()
	defer m.pendMu.Unlock()
	k := pendingKey{date, def}
	p := m.pending[k]
	if p == nil {
		p = &pendingRows{origin: origin}
		m.pending[k] = p
	}
	p.n++
}

// rowDoneLocked takes a call off the pending ones, and counts its row as left out unless it was
// written. mu is held.
func (m *meterStore) rowDoneLocked(date, def, origin string, written bool) {
	k := pendingKey{date, def}
	m.pendMu.Lock()
	if p := m.pending[k]; p != nil {
		if p.n--; p.n <= 0 {
			delete(m.pending, k)
		}
	}
	m.pendMu.Unlock()
	if !written {
		m.leaveOutLocked(date, def, origin, 1)
	}
}

// leaveOutLocked adds n to the rows def left out on date. A failed write keeps the record dirty
// and retried; it does not make the date partial, since the count itself is whole. mu is held.
func (m *meterStore) leaveOutLocked(date, def, origin string, n int64) {
	if m.sealed || date < dateAdd(m.open, -meterRetention) {
		return
	}
	m.flushDirtyLocked()
	d := m.dayLocked(date)
	d.def(def, origin).LogOmitted += n
	if m.persistLocked(d) {
		m.evictLocked(date)
	}
}

// enqueueRow hands a row to the worker, starting it on the first row. A store that is closing
// takes no row (close counts it as left out), and a full queue leaves it out at once.
func (m *meterStore) enqueueRow(j rowJob) {
	m.rowsMu.Lock()
	if m.rowsClosing {
		m.rowsMu.Unlock()
		return
	}
	if m.rowQ == nil {
		m.rowQ, m.rowWorker, m.rowKick = make(chan rowJob, meterLogQueue), make(chan struct{}), make(chan struct{}, 1)
		go m.writeRows(m.rowQ, m.rowKick, m.rowWorker)
	}
	select {
	case m.rowQ <- j:
		m.rowsMu.Unlock()
		return
	default:
	}
	kick := m.rowKick
	m.rowsMu.Unlock()
	// Full: the row is left out in memory only, on the handler's way out; the worker or close
	// writes it. It moves from pending to leftOut, so a close that counted pending already finds
	// nothing to move, and the call is counted once either way. Only pendMu is taken: mu is held
	// across the counter's writes, and the CLI's answer ends only once this returns.
	m.pendMu.Lock()
	k := pendingKey{j.row.Date, j.row.Def}
	if p := m.pending[k]; p != nil {
		if p.n--; p.n <= 0 {
			delete(m.pending, k)
		}
		lo := m.leftOut[k]
		if lo == nil {
			lo = &pendingRows{origin: j.row.Origin}
			m.leftOut[k] = lo
		}
		lo.n++
	}
	m.pendMu.Unlock()
	if kick != nil {
		select {
		case kick <- struct{}{}:
		default:
		}
	}
}

// takeRows takes, once, the calls a full queue left out and, with all, those still pending too.
func (m *meterStore) takeRows(all bool) []pendingCount {
	m.pendMu.Lock()
	defer m.pendMu.Unlock()
	var out []pendingCount
	for k, p := range m.leftOut {
		out = append(out, pendingCount{k, *p})
		delete(m.leftOut, k)
	}
	if all {
		for k, p := range m.pending {
			out = append(out, pendingCount{k, *p})
			delete(m.pending, k)
		}
	}
	return out
}

// rowsOwed reports whether a call counted on date still has neither its row nor its LogOmitted:
// pending, or left out by a full queue and not yet added to the record.
func (m *meterStore) rowsOwed(date string) bool {
	m.pendMu.Lock()
	defer m.pendMu.Unlock()
	for k := range m.pending {
		if k.date == date {
			return true
		}
	}
	for k := range m.leftOut {
		if k.date == date {
			return true
		}
	}
	return false
}

type pendingCount struct {
	key pendingKey
	pendingRows
}

// writeLeftOutLocked writes the rows a full queue left out. mu is held.
func (m *meterStore) writeLeftOutLocked() {
	for _, c := range m.takeRows(false) {
		m.leaveOutLocked(c.key.date, c.key.def, c.origin, c.n)
	}
}

// writeRows is the worker: it writes each row once its caller is known, and the rows a full queue
// left out.
func (m *meterStore) writeRows(q <-chan rowJob, kick <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case j, ok := <-q:
			if !ok {
				return // close writes what is left out
			}
			if l := j.lookup; l != nil {
				<-l.done
				if l.name != "" {
					j.row.Caller, j.row.Session, j.row.Unverified = callerSessionKind, l.name, !l.verified
				}
			}
			m.logCall(j.row)
		case <-kick:
		}
		m.mu.Lock()
		m.writeLeftOutLocked()
		m.mu.Unlock()
	}
}

// stopRowsAndDrain refuses new rows and lookups, and waits for the worker to write the rows queued
// and for every lookup, those of calls that get no row included.
func (m *meterStore) stopRowsAndDrain() {
	m.rowsMu.Lock()
	m.rowsClosing = true
	q, done := m.rowQ, m.rowWorker
	if q != nil {
		close(q) // once: a store may be closed twice (a superseded relay's own stop)
		m.rowQ = nil
	}
	m.rowsMu.Unlock()
	if done != nil {
		<-done
	}
	m.lookups.Wait()
}

// leaveOutPendingLocked counts the rows of calls still under way as left out: a store that closes
// does not wait for a stream. mu is held.
func (m *meterStore) leaveOutPendingLocked() {
	for _, c := range m.takeRows(true) {
		m.leaveOutLocked(c.key.date, c.key.def, c.origin, c.n)
	}
}

// meterLogDay is what the log knows about one date's file, as long as it is that file (dev, ino)
// with that size; anything else is read again.
type meterLogDay struct {
	rows int
	size int64
	// sum is the running hash of those size bytes, as read and then as appended, never read back:
	// a rewrite in place shows against it (logCommit.holds).
	sum      hash.Hash
	full     bool // past the byte cap when it was read: takes no more rows
	dev, ino uint64
	tools    map[string]map[string]bool
}

func meterLogDir() string {
	return filepath.Join(paths.AgentDataDir(), "usage", "mcp-call-log")
}

// logCall appends row to its date's file, within the caps; a row left out is counted on the
// date's record instead. Both happen under logMu, which close takes before sealing.
func (m *meterStore) logCall(row meterLogRow) {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	cut, sealed := m.pruneLogLocked()
	if sealed {
		return
	}
	written := validDate(row.Date) && row.Date >= cut && m.appendLogLocked(row)
	m.mu.Lock()
	m.rowDoneLocked(row.Date, row.Def, row.Origin, written)
	m.mu.Unlock()
}

// openLogDir opens the log's directory, making it when it is missing, without following a link
// in its last element: every file operation of the log is made relative to it.
func (m *meterStore) openLogDir() (int, error) {
	fd, err := unix.Open(m.logDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		m.noteLogDir()
		if err = os.MkdirAll(filepath.Dir(m.logDir), 0o700); err == nil {
			if err = unix.Mkdir(m.logDir, 0o700); err == nil || errors.Is(err, unix.EEXIST) {
				fd, err = unix.Open(m.logDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			}
		}
	}
	return fd, err
}

// logDirMadeFrom is madeFrom for the log's directory; a test runs a stop during the walk.
var logDirMadeFrom = madeFrom

// noteLogDir records, before the log's directory is made, what existed already.
func (m *meterStore) noteLogDir() {
	found := logDirMadeFrom(m.logDir, "") // outside the lock, which is held across no I/O
	m.logCommitMu.Lock()
	defer m.logCommitMu.Unlock()
	// Merged with the mark as it is now: a stop may have dropped it during the walk, and a value
	// read before would bring it back.
	if found != "" && (m.logMadeTop == "" || len(found) < len(m.logMadeTop)) {
		m.logMadeTop = found
	}
	m.logMadeGen++
}

func (m *meterStore) logMade() (top string, gen uint64) {
	m.logCommitMu.Lock()
	defer m.logCommitMu.Unlock()
	return m.logMadeTop, m.logMadeGen
}

// logLinked drops the mark of new entries once the parents are synced, unless the directory was
// made again since gen was taken: that one's entry may not be what was synced.
func (m *meterStore) logLinked(gen uint64) {
	m.logCommitMu.Lock()
	defer m.logCommitMu.Unlock()
	if m.logMadeGen == gen {
		m.logMadeTop = ""
	}
}

// syncLogDay syncs date's detail log and the directory entries that lead to it. A log or a file that
// does not exist has nothing to sync, unless this run appended rows to it; a file that is not the
// one this run left, is shorter or no longer begins with what it held fails too. It takes no lock of
// the log: a row being appended is still owed (rowsOwed) until its append is over, and stop syncs
// only a date that owes none.
func (m *meterStore) syncLogDay(date string) error {
	c, wrote := m.logCommitOf(date)
	wrote = wrote && c.size > 0
	missing := func() error {
		if wrote {
			return errors.New("the log this run wrote is gone")
		}
		return nil
	}
	// Taken before the directory is opened: one made after this is not taken as synced (logLinked).
	made, gen := m.logMade()
	dfd, err := unix.Open(m.logDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return missing()
	}
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	fd, err := unix.Openat(dfd, date+".jsonl", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return missing()
	}
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), filepath.Join(m.logDir, date+".jsonl"))
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err == nil && wrote {
		if c.rowsGone(&st) {
			err = errors.New("the log is not the file this run wrote")
		} else if held, herr := c.holds(f); herr != nil {
			err = herr
		} else if !held {
			err = errors.New("the log no longer holds what this run wrote")
		}
	}
	if err == nil {
		err = meterFileSync(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := meterDirSync(m.logDir); err != nil {
		return err
	}
	if err := syncParents(m.logDir, made); err != nil {
		return err
	}
	m.logLinked(gen)
	return nil
}

// pruneLogLocked deletes the detail log of dates past the retention window, once each time the
// window moves; it runs under logMu, so no append can make a file again behind it. It returns the
// window's first date and whether the store is sealed.
func (m *meterStore) pruneLogLocked() (cut string, sealed bool) {
	m.mu.Lock()
	cut, sealed = dateAdd(m.open, -meterRetention), m.sealed
	m.mu.Unlock()
	if sealed || cut == "" || cut <= m.logPrunedTo {
		return cut, sealed
	}
	for date := range m.logDays {
		if date < cut {
			delete(m.logDays, date)
		}
	}
	for date := range m.logTakeBack {
		if date < cut {
			delete(m.logTakeBack, date) // a failed append deleted its logDays entry
		}
	}
	m.logCommitMu.Lock()
	for date := range m.logCommitted {
		if date < cut {
			delete(m.logCommitted, date)
		}
	}
	m.logCommitMu.Unlock()
	fd, err := m.openLogDir()
	if err != nil {
		return cut, false // tried again next time
	}
	dir := os.NewFile(uintptr(fd), m.logDir)
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return cut, false
	}
	for _, name := range names {
		if date, ok := strings.CutSuffix(name, ".jsonl"); ok && validDate(date) && date < cut {
			_ = unix.Unlinkat(fd, name, 0)
		}
	}
	m.logPrunedTo = cut
	return cut, false
}

// pruneLog is pruneLogLocked for the ticker, as the open date moves.
func (m *meterStore) pruneLog() {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	m.pruneLogLocked()
}

func (m *meterStore) appendLogLocked(row meterLogRow) bool {
	f, st, err := m.openLogFile(row.Date + ".jsonl")
	if err != nil {
		m.logFailed(err)
		return false
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()
	if c, ok := m.logCommitOf(row.Date); ok && c.rowsGone(st) {
		// Reading the file again moves the committed state past the loss, so the stop could no
		// longer tell: remember it now, before this row is marked done.
		m.mu.Lock()
		m.logUnclaimed[row.Date] = true
		m.mu.Unlock()
	}
	if !m.retakeLogLocked(row.Date, f, st) {
		return false
	}
	ld := m.logDays[row.Date]
	reloaded := false
	if ld == nil || ld.dev != uint64(st.Dev) || ld.ino != st.Ino || ld.size != st.Size {
		reloaded = true
		// Read again whenever it is not the file as this run left it (replaced, grown or cut
		// meanwhile); cached only once read whole, so a file that cannot be read now is read
		// again next time, and nothing is appended to it meanwhile.
		delete(m.logDays, row.Date)
		// The hash starts over from what the file holds now, so a rewrite shows here or never.
		if c, ok := m.logCommitOf(row.Date); ok {
			if held, herr := c.holds(f); herr != nil || !held {
				m.mu.Lock()
				m.logUnclaimed[row.Date] = true
				m.mu.Unlock()
			}
		}
		if ld, err = loadLogDay(f); err != nil {
			m.logFailed(err)
			return false
		}
		ld.dev, ld.ino = uint64(st.Dev), st.Ino
		m.logDays[row.Date] = ld
	}
	row.Tool = boundToolName(row.Tool)
	newName := false
	if row.Tool != "" && !ld.tools[row.Def][row.Tool] {
		if len(ld.tools[row.Def]) >= meterLogToolsPerDef {
			row.Tool, row.Folded = "", true
		} else {
			newName = true
		}
	}
	line, err := json.Marshal(row)
	if err != nil {
		return false
	}
	line = append(line, '\n')
	if ld.full || ld.rows >= meterLogMaxRows || ld.size+int64(len(line)) > meterLogMaxBytes {
		return false
	}
	// Published before the write, so a view never shows a row a failed close takes back.
	m.commitLog(row.Date, ld, true, reloaded)
	_, werr := f.Write(line)
	closed = true
	if cerr := logFileClose(f); werr == nil {
		werr = cerr // a write-back error reported only at close
	}
	if werr != nil {
		// Whatever reached the file is taken back, so a row counted as left out never reads as
		// a row; the file is read again before the next row either way.
		back, retry := m.truncateLog(row.Date+".jsonl", ld.size, st)
		delete(m.logDays, row.Date)
		if retry {
			// Read again as it is, the line left behind would be a row the call's count already
			// says was left out: the next append takes it back first (retakeLogLocked).
			m.logTakeBack[row.Date] = logTakeBack{dev: ld.dev, ino: ld.ino, size: ld.size, line: line}
		}
		// A line that could not be taken back stays hidden from the view until it is.
		m.commitLog(row.Date, ld, !back, false)
		m.logFailed(werr)
		return false
	}
	ld.size += int64(len(line))
	ld.sum.Write(line)
	ld.rows++
	m.commitLog(row.Date, ld, false, false)
	if newName {
		if ld.tools[row.Def] == nil {
			ld.tools[row.Def] = map[string]bool{}
		}
		ld.tools[row.Def][row.Tool] = true
	}
	return true
}

// logTakeBack is a line a failed append left in a date's file because taking it back failed too:
// the file (dev, ino) holds a complete line from size on that no row stands for.
type logTakeBack struct {
	dev, ino uint64
	size     int64
	line     []byte // what the failed append wrote: the file may hold all of it or a prefix
}

// retakeLogLocked takes back a line an earlier failed append left in date's file, before the file
// is read again: read as it is, the line would be counted as a row and shown by the view, though its
// call was counted as left out. It reports whether the append may go on; while the line cannot be
// taken back it may not, and the row is left out. A file put in the place of the one written holds
// nothing of ours to take back.
func (m *meterStore) retakeLogLocked(date string, f *os.File, st *unix.Stat_t) bool {
	tb, ok := m.logTakeBack[date]
	if !ok {
		return true
	}
	if st.Dev == tb.dev && st.Ino == tb.ino && st.Size > tb.size {
		// Cut only what is the failed line: a file restored over this one (same dev and ino) or
		// grown by someone else is not ours to cut.
		held, err := tb.holds(f, st.Size)
		if err != nil {
			m.logFailed(err)
			return false
		}
		if held {
			if err := logTruncate(f, tb.size); err != nil {
				m.logFailed(err)
				return false
			}
		}
	}
	delete(m.logTakeBack, date)
	return true
}

// holds reports whether the file, size bytes long, ends in exactly what the failed append wrote
// from tb.size on, all of it or a prefix.
func (tb logTakeBack) holds(f *os.File, size int64) (bool, error) {
	n := size - tb.size
	if n <= 0 || n > int64(len(tb.line)) {
		return false, nil
	}
	got := make([]byte, n)
	if _, err := f.ReadAt(got, tb.size); err != nil {
		return false, err
	}
	return bytes.Equal(got, tb.line[:n]), nil
}

// logCommit is the state of this run's appends to one date's file, for the member's view. While
// epoch stays the same, every byte of that file (dev, ino) before size is a row written for good,
// and stays: only a line past it is ever taken back. epoch moves whenever the writer read the
// file again (it was not as this run left it: replaced, grown, cut short in place, or after a
// failed append), since what it had published may no longer hold. cut: what lies past size is not
// written for good (an append in flight, or a line a failed close could not take back). gen is
// logGen when it was published.
type logCommit struct {
	gen, epoch uint64
	dev, ino   uint64
	size       int64
	cut        bool
	digest     [sha256.Size]byte // of the size bytes
}

// holds reports whether the file still begins with the bytes c vouched for.
func (c logCommit) holds(f io.ReaderAt) (bool, error) {
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(f, 0, c.size))
	if err != nil {
		return false, err
	}
	return n == c.size && [sha256.Size]byte(h.Sum(nil)) == c.digest, nil
}

// rowsGone reports whether the file as opened, st, no longer holds what c vouched for: it is another
// file, or a shorter one.
func (c logCommit) rowsGone(st *unix.Stat_t) bool {
	return c.size > 0 && (uint64(st.Dev) != c.dev || st.Ino != c.ino || st.Size < c.size)
}

// commitLog publishes the state of date's file, ld, as an append moves on; reloaded says the
// writer has just read the file again.
func (m *meterStore) commitLog(date string, ld *meterLogDay, cut, reloaded bool) {
	m.logCommitMu.Lock()
	m.logGen++
	epoch := m.logCommitted[date].epoch
	if reloaded {
		epoch++
	}
	m.logCommitted[date] = logCommit{gen: m.logGen, epoch: epoch, dev: ld.dev, ino: ld.ino, size: ld.size, cut: cut, digest: [sha256.Size]byte(ld.sum.Sum(nil))}
	m.logCommitMu.Unlock()
}

// logCommitOf is the state of date's file this run published, if any.
func (m *meterStore) logCommitOf(date string) (logCommit, bool) {
	m.logCommitMu.Lock()
	defer m.logCommitMu.Unlock()
	c, ok := m.logCommitted[date]
	return c, ok
}

// logFileClose closes a day's file after a row, logTruncate cuts it back; a test makes either fail.
var (
	logFileClose = (*os.File).Close
	logTruncate  = (*os.File).Truncate
)

func (m *meterStore) logFailed(err error) {
	if !m.logFailLogged {
		m.logFailLogged = true
		log.Printf("mcp meter: a detail log row could not be written (%v); it is counted as left out", err)
	}
}

// openLogFile opens a date's file in the log's directory to read and append. It follows no link
// and refuses anything but a regular file without blocking on it (a FIFO).
func (m *meterStore) openLogFile(name string) (*os.File, *unix.Stat_t, error) {
	dfd, err := m.openLogDir()
	if err != nil {
		return nil, nil, err
	}
	defer unix.Close(dfd)
	fd, err := unix.Openat(dfd, name, unix.O_RDWR|unix.O_APPEND|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd)
		if err == nil {
			err = errors.New(name + " is not a regular file")
		}
		return nil, nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(m.logDir, name)), &st, nil
}

// truncateLog cuts a date's file back to size, when it is still the file written (was) and at
// least that long: a file put in its place meanwhile is not cut. back says the file written holds
// nothing past size now; retry says it may still hold a line (the file could not be opened or cut),
// so it is worth cutting again later.
func (m *meterStore) truncateLog(name string, size int64, was *unix.Stat_t) (back, retry bool) {
	f, st, err := m.openLogFile(name)
	if err != nil {
		return false, true
	}
	defer f.Close()
	if st.Dev != was.Dev || st.Ino != was.Ino {
		return false, false // the file written is out of reach: what it holds is not known
	}
	if st.Size > size {
		if logTruncate(f, size) != nil {
			return false, true
		}
	}
	return true, false
}

// loadLogDay reads what a date's file holds, so a run that starts mid-day goes on from its rows,
// bytes and names. A last line without its line break (a write cut short) is not a row: it is cut
// off, so the next row cannot complete it. A file past the byte cap is not read further and takes
// no more rows.
func loadLogDay(f *os.File) (*meterLogDay, error) {
	ld := &meterLogDay{tools: map[string]map[string]bool{}, sum: sha256.New()}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	rd := bufio.NewReader(io.LimitReader(f, meterLogMaxBytes+1))
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(line) > 0 && line[len(line)-1] == '\n' {
			ld.size += int64(len(line))
			ld.sum.Write(line)
			ld.rows++
			var r struct {
				Def  string `json:"def"`
				Tool string `json:"tool"`
			}
			if json.Unmarshal(bytes.TrimSpace(line), &r) == nil && r.Def != "" && r.Tool != "" {
				names := ld.tools[r.Def]
				if names == nil {
					names = map[string]bool{}
					ld.tools[r.Def] = names
				}
				names[r.Tool] = true
			}
		} else if len(line) > 0 {
			if ld.size+int64(len(line)) > meterLogMaxBytes {
				st, serr := f.Stat()
				if serr != nil {
					return nil, serr
				}
				ld.size, ld.full = st.Size(), true
				return ld, nil
			}
			if err := f.Truncate(ld.size); err != nil {
				return nil, err
			}
		}
		if err != nil {
			return ld, nil
		}
	}
}

// boundToolName cuts a client's tool name to meterLogToolMax bytes on a rune boundary.
func boundToolName(s string) string {
	if len(s) <= meterLogToolMax {
		return s
	}
	s = s[:meterLogToolMax]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// answerOutcome is the outcome a JSON-RPC response for the call says: an error, a result with
// isError, or a complete result. A result asking for input (MRTR) ends in a later call the relay
// cannot tie to this one: unknown. A response that is not well formed (both members, an error that
// is not a JSON-RPC error object, a result that is not an object) is the server's failure.
func answerOutcome(result, rpcErr json.RawMessage) string {
	if len(rpcErr) > 0 {
		if len(result) == 0 && rpcErrorShape(rpcErr) {
			return outcomeRPCError
		}
		return outcomeUpstreamError
	}
	keys, vals, ok := objectMembers(result)
	if !ok || vals == nil || foldDuplicate(keys) {
		return outcomeUpstreamError
	}
	if raw, has := vals["resultType"]; has {
		if t, isStr := jsonString(raw); !isStr || (t != "complete" && t != "") {
			return outcomeUnknown
		}
	}
	if raw, has := vals["isError"]; has {
		// Only true or false: Unmarshal takes null as false.
		switch string(bytes.TrimSpace(raw)) {
		case "true":
			return outcomeToolError
		case "false":
		default:
			return outcomeUpstreamError
		}
	}
	return outcomeOK
}

// relayVia is the consumer a relay URL's via parameter names, "" for any other value.
func relayVia(r *http.Request) string {
	switch v := r.URL.Query().Get(RelayViaParam); v {
	case callerAssistant, callerWatch, callerSource:
		return v
	}
	return ""
}

// openCodeIDOf is the OpenCode native session id in a tools/call's params._meta, for attribution
// only: a body it cannot read plainly gives none.
func openCodeIDOf(body []byte) string {
	_, top, ok := objectMembers(body)
	if !ok || top == nil {
		return ""
	}
	_, params, ok := objectMembers(top["params"])
	if !ok || params == nil {
		return ""
	}
	_, meta, ok := objectMembers(params["_meta"])
	if !ok || meta == nil {
		return ""
	}
	id, _ := jsonString(meta[OpenCodeSessionIDMetaKey])
	return id
}
