package mcpreg

// The tool-call counter of the relay (ADR 0149 decisions 2 and 3).
//
// One record per date, in the deployment's metering time zone, holds every definition used that
// day. A tool call is counted when it is sent, not by how it ends: the relay takes a reservation
// once it holds a usable token and persists it as writing before the first attempt goes out. It
// is settled as sent once an answer arrives, released only when no connection was had (so no byte
// of it was written), and closed as assumed sent whenever its fate is unknown (an error after the
// connection was had, still writing when the Agent restarted). Counts may be too high, never too
// low (meter_call.go is the relay's side).
//
// Invariants:
//
//   - The open date never moves back: it is persisted (state.json, and the newest record), and a
//     clock moved backwards, a restart or a new time zone admit under it rather than an earlier
//     date. A call keeps the date it was admitted under, however late it settles.
//   - Every change to a record happens under meterStore.mu and writes the record back whole, so two
//     definitions' updates cannot overwrite each other. The lock is never held while a token is
//     prepared or a call is forwarded.
//   - A record whose write failed stays in memory (dirty), with that definition, or the whole date,
//     marked partial; it is written again before anything else is metered and is never dropped
//     from memory while dirty.
//   - A record that was read and is corrupt is moved aside and its date is partial. One that
//     cannot be read (or cannot be moved) is never overwritten: the date's new counts wait in
//     memory until the original can be read and they are added to it.
//   - state.json lists every date metered within the retention window, so a record lost for any of
//     them comes back partial, never complete.
//   - Each Agent run writes a run entry into every date it admits under, and marks it ended at a
//     clean stop. An entry found without its end at the next start marks the date partial for
//     every definition the run metered best-effort: all but those its entry names as metered
//     write-ahead under a daily limit (meter_limit.go).
//   - One store per relay, opened and closed one at a time. A closed store is sealed: it writes
//     nothing more and takes no reservation, so a handler still finishing on it cannot overwrite
//     what the next store recovered (the next store closes that handler's reservation as assumed).

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// MeterTZEnv names the deployment's metering time zone (an IANA name). The default assumes
// Google's Workspace MCP quota resets at midnight Pacific time (ADR 0149 open question 1).
const (
	MeterTZEnv     = "AF_MCP_METER_TZ"
	meterDefaultTZ = "America/Los_Angeles"
)

var (
	// meterRetention is how long a closed date's record is kept, in days. The open date's record
	// and any record with an open reservation are kept regardless.
	meterRetention = 90
	// meterWriteDeadline bounds a reservation from the moment it is taken until its request has
	// been handed to the connection. The answer that follows has no deadline. A var so a test can
	// shorten it.
	meterWriteDeadline = 60 * time.Second
	// meterNow is the meter's clock; a test moves it.
	meterNow = time.Now
)

// Reservation states. A reserved one was never written and is released at the next start; an
// unclassifiable one counts as unclassifiable; a writing one, or one in a state this meter does
// not know, is assumed sent.
const (
	resvReserved = "reserved"
	resvWriting  = "writing"
	// resvUnclassifiable is a POST the relay could not sort, about to be sent; left open, it
	// counts as unclassifiable.
	resvUnclassifiable = "unclassifiable"
)

// meterDay is one date's record.
type meterDay struct {
	Date string `json:"date"`
	// PartialAll says every definition on this date is partial, including one absent from Defs,
	// except those in Exact: a run that did not end cleanly, metering that began after the date
	// opened, a record that was lost or unreadable, or a write of it that failed.
	PartialAll bool `json:"partialAll,omitempty"`
	// Exact are the definitions PartialAll leaves out: every run that left the date unclean metered
	// them write-ahead. Empty whenever PartialAll has another cause (markAll).
	Exact []string             `json:"exact,omitempty"`
	Defs  map[string]*meterDef `json:"defs,omitempty"`
	Runs  []meterRun           `json:"runs,omitempty"`
	// Unlogged: the record held counts before it held any run entry, so no run vouches for
	// their rows (meterRun.Logged); kept once a run's entry is added.
	Unlogged bool `json:"unlogged,omitempty"`
	// Owed marks a date before the retention window whose final state the CP may not have stored
	// (meterOwed). It is written with the record, in the same write as what changed that state,
	// so a restart owes the date again with no second file to keep in step.
	Owed *meterOwedMark `json:"owed,omitempty"`
}

// meterOwedMark is meterOwed as a record keeps it.
type meterOwedMark struct {
	Closed    string `json:"closed,omitempty"`
	Confirmed bool   `json:"confirmed,omitempty"`
}

// meterDef is one definition's counters on one date.
type meterDef struct {
	Origin string `json:"origin,omitempty"`
	// Sent counts tool calls sent, Assumed among them; Assumed is never more than Sent.
	Sent    int64 `json:"sent"`
	Assumed int64 `json:"assumed,omitempty"`
	// Unclassifiable counts POSTs the relay could not sort and sent on a connection; any one makes
	// the day partial, since it may have carried a tool call.
	Unclassifiable int64 `json:"unclassifiable,omitempty"`
	// Limited counts calls refused by the daily limit (ADR 0149 decision 5, #5631).
	Limited int64 `json:"limited,omitempty"`
	// LogOmitted counts counted calls the detail log has no row for (meter_log.go).
	LogOmitted int64 `json:"logOmitted,omitempty"`
	Partial    bool  `json:"partial,omitempty"`
	// Open holds the unsettled reservations by id.
	Open map[string]string `json:"open,omitempty"`
}

// meterRun is one Agent run that admitted under a date.
type meterRun struct {
	ID      string    `json:"id"`
	Started time.Time `json:"started"`
	Ended   bool      `json:"ended,omitempty"`
	// Unclean: a later start found this entry without its end.
	Unclean bool `json:"unclean,omitempty"`
	// Exact are the definitions this run metered write-ahead on the date: limited ones whose
	// coverage was written before they were (meter_limit.go). An entry without it metered every
	// definition best-effort.
	Exact []string `json:"exact,omitempty"`
	// Logged: when it ended, this run had made the detail log's row, or counted it in LogOmitted,
	// for every call it counted on the date (meter_log.go). Only an end mark sets it, and anything
	// that undoes the end clears it, so a run that died, or an older version that wrote the entry
	// (or rewrote the record) without knowing it, reads as a run whose rows may fall short.
	Logged bool `json:"logged,omitempty"`
}

// validate refuses a record that decodes but cannot be one this meter wrote.
func (d *meterDay) validate(date string) error {
	if d.Date != date {
		return errors.New("the record names another date")
	}
	for id, dd := range d.Defs {
		if id == "" || dd == nil {
			return fmt.Errorf("definition %q has no counters", id)
		}
		if dd.Sent < 0 || dd.Assumed < 0 || dd.Assumed > dd.Sent || dd.Unclassifiable < 0 || dd.Limited < 0 || dd.LogOmitted < 0 {
			return fmt.Errorf("definition %q has impossible counters", id)
		}
	}
	for _, r := range d.Runs {
		if r.ID == "" {
			return errors.New("a run entry has no id")
		}
	}
	return nil
}

// recoverFrom closes what runs other than run left in d: their open reservations (reserved
// released, unclassifiable counted as such, anything else assumed sent; a state this meter does
// not know also makes the date partial) and their entries without an end (what they metered
// best-effort is partial). It reports whether d changed.
func (d *meterDay) recoverFrom(run string) bool {
	changed := false
	for i := range d.Runs {
		if r := &d.Runs[i]; r.ID != run && !r.Ended && !r.Unclean {
			r.Unclean, changed = true, true
			d.markUnclean(r.Exact)
		}
	}
	for _, dd := range d.Defs {
		for id, st := range dd.Open {
			if strings.HasPrefix(id, run+"-") {
				continue
			}
			switch st {
			case resvReserved:
			case resvUnclassifiable:
				dd.Unclassifiable++
				dd.Partial = true
			default:
				// Assumed sent: no run made a row for it.
				dd.Sent++
				dd.Assumed++
				dd.LogOmitted++
				if st != resvWriting {
					d.markAll()
				}
			}
			delete(dd.Open, id)
			changed = true
		}
		if len(dd.Open) == 0 {
			dd.Open = nil
		}
	}
	return changed
}

// unlogged reports whether no run vouches for d's rows by its nature: d says so, or holds counts
// and no run entry.
func (d *meterDay) unlogged() bool {
	if d.Unlogged || len(d.Runs) > 0 {
		return d.Unlogged
	}
	for _, dd := range d.Defs {
		if dd.Sent > 0 {
			return true
		}
	}
	return false
}

// noteUnlogged keeps unlogged on d before a run entry is added, which would otherwise hide it.
func (d *meterDay) noteUnlogged() { d.Unlogged = d.unlogged() }

// absorb adds mem, what this run metered on d's date while the original could not be read, to d.
func (d *meterDay) absorb(mem *meterDay) {
	if mem.Owed != nil {
		d.Owed = mem.Owed // this run's mark, made since: the newer word on the date
	}
	d.noteUnlogged()
	d.Unlogged = d.Unlogged || mem.Unlogged
	if mem.PartialAll {
		d.markUnclean(mem.Exact)
	}
	for id, m := range mem.Defs {
		dd := d.def(id, m.Origin)
		dd.Sent += m.Sent
		dd.Assumed += m.Assumed
		dd.Unclassifiable += m.Unclassifiable
		dd.Limited += m.Limited
		dd.LogOmitted += m.LogOmitted
		dd.Partial = dd.Partial || m.Partial
		for rid, st := range m.Open {
			if dd.Open == nil {
				dd.Open = map[string]string{}
			}
			dd.Open[rid] = st
		}
	}
	for _, r := range mem.Runs {
		known := false
		for _, o := range d.Runs {
			known = known || o.ID == r.ID
		}
		if !known {
			d.Runs = append(d.Runs, r)
		}
	}
}

type meterStore struct {
	mu  sync.Mutex
	dir string
	loc *time.Location
	run string
	// open is the open date. days holds its record, every record with an open reservation and
	// every record whose last write failed (dirty).
	open  string
	days  map[string]*meterDay
	dirty map[string]bool
	// unread are dates whose record exists but could not be read (or, being corrupt, not be moved aside): the record
	// in days holds only what this run added, and is written once the original can be read.
	unread map[string]bool
	// needRecover: the directory could not be listed at start, so the last run's records were not
	// recovered yet.
	needRecover bool
	// stateDirty: state.json could not be written; it is written again with the next record.
	stateDirty bool
	// logUnclaimed are the dates whose detail log this run never claims whole: it failed to sync at a
	// stop, or an append found rows this run had written gone (the file replaced, cut or rewritten).
	logUnclaimed map[string]bool
	// linked is the directory at dir whose parents are synced (syncParents), nil until they are; no
	// write of the counter is durable without it. It is held open so that its inode cannot go to a
	// directory put in its place (linkedLocked). madeTop is what existed when this run made dir, while
	// those new entries are not synced yet. logMadeTop is the same for logDir, and logMadeGen counts
	// the times logDir was made, both under logCommitMu.
	linked     *os.File
	madeTop    string
	logMadeTop string
	logMadeGen uint64
	touched    map[string]bool // dates this run wrote its entry into
	// resend are dates the CP's hand-back changed (applyCollected): the next report moves its cursor
	// back to the oldest, which the CP may already be past. A report whose range covers one clears
	// it: the CP's cursor is then at or before it until it stores the date again.
	resend map[string]bool
	// entered are the dates whose record on disk holds this run's entry: a call of any definition
	// is forwarded only under an open date in it (reserve).
	entered map[string]bool
	// known are the metered dates state.json listed at start: kept so a state.json written again
	// (after the directory was lost) still names them.
	known   map[string]bool
	seq     uint64
	stopped bool
	sealed  bool
	stopCh  chan struct{}
	// tickDone is closed when tick returns; nil when no tick runs.
	tickDone chan struct{}
	// failedLogged keeps a failing disk from logging every call.
	failedLogged map[string]bool
	// limits are the adopted daily limits by definition (adopted is the set they came from), and
	// exact the limited definitions metered write-ahead on the open date; a limited one outside it
	// refuses every call until the next open date (meter_limit.go).
	limits  map[string]int64
	adopted *limitSet
	exact   map[string]bool
	// limitsUnread: the tenant cache could not be read at this admission (limitLocked).
	limitsUnread bool
	// owed are the dates that left the retention window with an open tenant reservation
	// (oweLocked). They stay in memory, so their record is not pruned, are marked in their record
	// (meterDay.Owed), and are reported apart from the window (meter_report.go) until
	// meterOwedDays after their last one settled and the CP confirmed it.
	owed map[string]*meterOwed

	// The detail log (meter_log.go), under its own lock: an append never holds mu. logMu may be
	// held while mu is taken, never the other way round. logPrunedTo is the window's first date
	// the log was last pruned to.
	logDir        string
	logMu         sync.Mutex
	logDays       map[string]*meterLogDay
	logTakeBack   map[string]logTakeBack // per date, a line a failed append could not take back (under logMu)
	logFailLogged bool
	logPrunedTo   string
	// logCommitted is, per date this run appends to, the state of the append to its file
	// (logCommit); logGen counts every change to it. Guarded by logCommitMu alone, held across no
	// I/O, so the member's view reads it without waiting on an append (meter_view.go).
	logCommitMu  sync.Mutex
	logCommitted map[string]logCommit
	logGen       uint64
	// pending are the calls whose count is written and whose row is not made yet. pendMu guards
	// pending and leftOut only and is held across no I/O; it may be taken under mu. closing
	// (under mu) refuses new reservations while a store closes. rowsMu guards the worker's queue
	// (meter_log.go).
	pendMu      sync.Mutex
	pending     map[pendingKey]*pendingRows
	leftOut     map[pendingKey]*pendingRows // left out by a full queue, still to be written
	closing     bool
	rowsMu      sync.Mutex
	rowsClosing bool
	rowQ        chan rowJob
	rowWorker   chan struct{}
	rowKick     chan struct{}
	lookups     sync.WaitGroup
}

var (
	meterCur atomic.Pointer[meterStore]
	// meterLife puts opening and closing stores in one line: two stores never recover or write
	// the same directory at once. A relay publishes and withdraws its endpoint under it too, so
	// the endpoint configs are written with is always the relay whose store is current.
	meterLife sync.Mutex
)

// validDate reports a real calendar date spelled YYYY-MM-DD: a corrupt name or state must not pass
// for a date after today, or the open date would move to it and never come back.
func validDate(s string) bool {
	t, err := time.Parse(time.DateOnly, s)
	return err == nil && t.Format(time.DateOnly) == s
}

// meterDir is where the counters live, beside the token ledger (usagex).
func meterDir() string {
	return filepath.Join(paths.AgentDataDir(), "usage", "mcp-calls")
}

func meterLocation() *time.Location {
	name := strings.TrimSpace(os.Getenv(MeterTZEnv))
	if name == "" {
		name = meterDefaultTZ
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		log.Printf("mcp meter: time zone %q is not usable (%v); metering in %s", name, err, meterDefaultTZ)
		if loc, err = time.LoadLocation(meterDefaultTZ); err != nil {
			return time.UTC
		}
	}
	return loc
}

// startMeter opens this run's meter: it settles what the last run left open, advances the open
// date and writes this run's entry. A store it cannot read or write still meters in memory; the
// dates it could not write are partial.
func startMeter() *meterStore {
	var rb [8]byte
	_, _ = rand.Read(rb[:])
	m := &meterStore{
		dir: meterDir(), loc: meterLocation(), run: hex.EncodeToString(rb[:]),
		days: map[string]*meterDay{}, dirty: map[string]bool{}, unread: map[string]bool{},
		touched: map[string]bool{}, entered: map[string]bool{}, resend: map[string]bool{}, failedLogged: map[string]bool{}, owed: map[string]*meterOwed{}, stopCh: make(chan struct{}),
		logDir: meterLogDir(), logDays: map[string]*meterLogDay{}, logTakeBack: map[string]logTakeBack{}, pending: map[pendingKey]*pendingRows{},
		leftOut: map[pendingKey]*pendingRows{}, logCommitted: map[string]logCommit{}, logUnclaimed: map[string]bool{},
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.makeDirLocked(); err != nil {
		log.Printf("mcp meter: %v", err)
	}
	// Unread (nil), no limit is adopted yet; each admission tries again (limitLocked).
	if m.adopted = currentLimits(); m.adopted != nil {
		m.limits = m.adopted.limits
	}
	m.limitsUnread = m.adopted == nil
	m.exactAllLocked()
	st, _ := m.readState()
	m.known = map[string]bool{}
	for _, date := range st.Dates {
		m.known[date] = true
	}
	// The open date is not known before the recovery has read the newest record; this is the
	// earliest it can be, so a date before its window is before the real one too.
	// The clock is read once: a start that crosses midnight must not judge the recovery's marks
	// by one date and the open date by the next.
	today := m.today()
	owedBefore := dateAdd(max(st.Open, today), -meterRetention)
	found, newest, last, recovered := m.recoverLocked(append(st.Dates, st.Open), owedBefore)
	persisted := max(newest, st.Open)
	m.open = max(persisted, today)
	m.restoreOwedLocked(recovered)
	// A date that expired while the Agent was stopped goes before the state and the prune below.
	m.oweLocked()
	for date := range m.days {
		m.evictLocked(date)
	}
	// A metered date whose record is gone: what it held, and whether its run ended, is unknown.
	lost := false
	for _, date := range st.Dates {
		if !found[date] && date >= dateAdd(m.open, -meterRetention) {
			m.markLostLocked(date)
			lost = lost || date == st.Open
		}
	}
	switch {
	case persisted == "":
		// Metering begins after the date opened (a first start, an upgrade), or the directory
		// could not be read.
		m.dayLocked(m.open).markAll()
	case lost:
		// The last run may have forwarded calls on dates after its last record.
		for _, date := range datesBetween(persisted, m.open, meterRetention) {
			m.markLostLocked(date)
		}
		if m.open > persisted {
			m.dayLocked(m.open).markAll()
		}
	case last != nil:
		// The last run did not end, and may have forwarded calls best-effort on dates after its
		// last record. A definition it metered write-ahead had to write a date's record before
		// sending on it, so on these dates it sent nothing.
		for _, date := range datesBetween(persisted, m.open, meterRetention) {
			d := m.dayLocked(date)
			d.markUnclean(last.Exact)
			m.writeLocked(d, "")
			m.evictLocked(date)
		}
		if m.open > persisted {
			m.dayLocked(m.open).markUnclean(last.Exact)
		}
	}
	m.enterLocked(m.dayLocked(m.open))
	m.writeStateLocked()
	m.pruneLocked()
	return m
}

// markLostLocked records date as partial: its record was lost, or calls may have gone unrecorded.
func (m *meterStore) markLostLocked(date string) {
	d := m.dayLocked(date)
	d.markAll()
	m.writeLocked(d, "")
	m.evictLocked(date)
}

// recoverLocked reads every record once, those listed in the directory and those known (from
// state.json), and closes what the last runs left in them. It returns the dates whose record
// exists, the newest, the newest one's last run when it has no end, and what it found for the owed
// dates (meterRecovered). A record at or before owedBefore that the recovery changes is marked
// owed in the same write, so a stop right after cannot lose why it is owed. A known date is looked
// up by its path, so a directory that cannot be listed still tells a record that is gone from one
// it merely could not list. A date already held in memory is skipped: it is reconciled when
// written.
func (m *meterStore) recoverLocked(known []string, owedBefore string) (found map[string]bool, newest string, unclean *meterRun, rec meterRecovered) {
	found = map[string]bool{}
	rec = meterRecovered{marked: map[string]meterOwedMark{}, changed: map[string]bool{}, records: map[string]*meterDay{}}
	dates := map[string]bool{}
	for _, date := range known {
		if validDate(date) {
			dates[date] = true
		}
	}
	ents, err := os.ReadDir(m.dir)
	switch {
	case err == nil:
		m.needRecover = false
		for _, e := range ents {
			if date, ok := strings.CutSuffix(e.Name(), ".json"); ok && validDate(date) && !e.IsDir() {
				dates[date] = true
			}
		}
	case errors.Is(err, os.ErrNotExist):
		m.needRecover = false
	default:
		m.needRecover = true
		if !m.failedLogged["list"] {
			m.failedLogged["list"] = true
			log.Printf("mcp meter: the counters cannot be listed (%v); recovery of unknown dates waits until they can", err)
		}
	}
	for date := range dates {
		if m.days[date] != nil {
			found[date] = true
			if date > newest {
				newest, unclean = date, nil
			}
			continue
		}
		d, rerr := m.readDay(date)
		if errors.Is(rerr, os.ErrNotExist) {
			continue
		}
		found[date] = true
		if rerr != nil {
			// What it held is unknown: before the window, it is owed as partial.
			d := m.unusableLocked(date, rerr)
			if date <= owedBefore {
				d.Owed = &meterOwedMark{}
				rec.marked[date] = *d.Owed
			}
			m.writeLocked(d, "")
			rec.changed[date] = true
			rec.records[date] = d
			if m.unread[date] && date > newest {
				// Its last run is read with the original (reconcileLocked closes what it left
				// open); until then the date is the newest one, not a lost one.
				newest, unclean = date, nil
			}
			continue
		}
		var last *meterRun
		if n := len(d.Runs); n > 0 && !d.Runs[n-1].Ended {
			r := d.Runs[n-1]
			last = &r
		}
		if d.recoverFrom(m.run) {
			if date <= owedBefore && d.hasTenant() {
				d.Owed = &meterOwedMark{} // a changed final state, not yet stored by the CP
			}
			// A failure keeps the recovered record in memory (dirty) for the writes that follow.
			m.writeLocked(d, "")
			rec.changed[date] = true
		}
		if d.Owed != nil {
			rec.marked[date] = *d.Owed
		}
		if d.Owed != nil || rec.changed[date] {
			rec.records[date] = d
		}
		if date > newest {
			newest, unclean = date, last
		}
	}
	return found, newest, unclean, rec
}

// meterRecovered is what a recovery found for the owed dates: the records marked owed, those it
// changed, and the records of both as it read them, so the restore does not read them again.
type meterRecovered struct {
	marked  map[string]meterOwedMark
	changed map[string]bool
	records map[string]*meterDay
}

func (m *meterStore) path(date string) string { return filepath.Join(m.dir, date+".json") }

func (m *meterStore) statePath() string { return filepath.Join(m.dir, "state.json") }

// readDay reads date's record; an error that is not os.ErrNotExist means it exists and cannot be
// used as it is.
func (m *meterStore) readDay(date string) (*meterDay, error) {
	b, err := os.ReadFile(m.path(date))
	if err != nil {
		return nil, err
	}
	var d meterDay
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("%w: %v", errMeterCorrupt, err)
	}
	if err := d.validate(date); err != nil {
		return nil, fmt.Errorf("%w: %v", errMeterCorrupt, err)
	}
	return &d, nil
}

// errMeterCorrupt marks a record that was read and cannot be used. Any other readDay error
// (EIO, EACCES) says nothing about the record, so it is never moved aside for one.
var errMeterCorrupt = errors.New("record is corrupt")

// unusableLocked handles a record that exists and cannot be used: when it is corrupt it is moved
// aside, and its date starts again as partial. When it could only not be read (a transient error),
// or cannot be moved, the original stays in place and the date is unread: what this run meters
// on it waits in memory until the original can be read and the two are added up.
func (m *meterStore) unusableLocked(date string, why error) *meterDay {
	d := &meterDay{Date: date}
	m.days[date] = d
	delete(m.entered, date)
	if !errors.Is(why, errMeterCorrupt) {
		// Nothing is lost yet: the date turns partial only if the original proves gone
		// (reconcileLocked) or a write of this record fails.
		log.Printf("mcp meter: the record for %s cannot be read now (%v); its counts wait until it can be read", date, why)
		m.unread[date] = true
		m.dirty[date] = true
		return d
	}
	d.markAll()
	aside := m.path(date) + ".bad-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := os.Rename(m.path(date), aside); err != nil {
		log.Printf("mcp meter: the record for %s is unusable (%v) and could not be moved aside (%v); its counts wait until it can be read", date, why, err)
		m.unread[date] = true
		m.dirty[date] = true
		return d
	}
	log.Printf("mcp meter: the record for %s is unusable (%v); kept as %s, the date is partial", date, why, filepath.Base(aside))
	m.dirty[date] = true
	return d
}

// meterState is what is persisted besides the records: the open date, and every date metered
// within the retention window, so a record lost for any of them is told from a date never metered.
type meterState struct {
	Open  string   `json:"open"`
	Dates []string `json:"dates,omitempty"`
}

// errMeterState is a state.json that was read and cannot be used; it is written anew.
var errMeterState = errors.New("state.json is not usable")

// readState reads state.json; an error other than os.ErrNotExist means it exists and cannot be
// read now.
func (m *meterStore) readState() (meterState, error) {
	var st meterState
	b, err := os.ReadFile(m.statePath())
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil || !validDate(st.Open) {
		return meterState{}, errMeterState
	}
	dates := st.Dates[:0]
	for _, d := range st.Dates {
		if validDate(d) {
			dates = append(dates, d)
		}
	}
	st.Dates = dates
	return st, nil
}

// writeStateLocked adds the open date and the dates this run touched to what state.json holds.
// A state.json that exists but cannot be read is left alone, so its list is not lost.
func (m *meterStore) writeStateLocked() {
	if m.sealed {
		return
	}
	st, err := m.readState()
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errMeterState) {
		if !m.stateDirty {
			log.Printf("mcp meter: the open date cannot be recorded now: %v", err)
		}
		m.stateDirty = true
		return
	}
	set := map[string]bool{}
	cut := dateAdd(m.open, -meterRetention)
	for _, d := range st.Dates {
		set[d] = true
	}
	for d := range m.touched {
		set[d] = true
	}
	for d := range m.known {
		set[d] = true
	}
	set[m.open] = true
	st.Open = max(st.Open, m.open)
	st.Dates = st.Dates[:0]
	for d := range set {
		if d >= cut {
			st.Dates = append(st.Dates, d)
		}
	}
	sort.Strings(st.Dates)
	b, _ := json.Marshal(st)
	err = m.ensureDirLocked()
	if err == nil {
		// Synced: an open date taken back by a host reset could reopen a closed date, and a date
		// missing from the list loses the mark that its record was lost.
		if err = m.writeDurableLocked(m.statePath(), b); dirSyncUnsupported(err) {
			err = nil
		}
	}
	if err != nil {
		if !m.stateDirty {
			log.Printf("mcp meter: the open date could not be written: %v", err)
		}
		m.stateDirty = true
		return
	}
	m.stateDirty = false
}

func (m *meterStore) today() string { return meterNow().In(m.loc).Format(time.DateOnly) }

// dayLocked is date's record: in memory, else read back, else a new one.
func (m *meterStore) dayLocked(date string) *meterDay {
	if d := m.days[date]; d != nil {
		return d
	}
	d, err := m.readDay(date)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		d = &meterDay{Date: date}
	default:
		return m.unusableLocked(date, err)
	}
	m.days[date] = d
	return d
}

// evictLocked drops date's record from memory once nothing needs it there.
func (m *meterStore) evictLocked(date string) {
	d := m.days[date]
	if m.owed[date] != nil || date == m.open || m.dirty[date] || (d != nil && d.hasOpen()) {
		return
	}
	delete(m.days, date)
}

// enterLocked writes this run's entry into d, the record of a date it admits under.
func (m *meterStore) enterLocked(d *meterDay) {
	for _, r := range d.Runs {
		if r.ID == m.run {
			m.touched[d.Date] = true
			return
		}
	}
	m.ownEntryLocked(d)
	// A failure keeps d dirty and marks nothing: no call is let through on d's date until the
	// entry is written (enteredLocked), so none was sent that the record could miss.
	m.persistEntryLocked(d)
}

// advanceLocked moves the open date forward to the clock's date, never back.
func (m *meterStore) advanceLocked() {
	today := m.today()
	if m.sealed || today <= m.open {
		return
	}
	prev := m.open
	m.open = today
	// A definition whose limit was adopted without its coverage written refused every call on the
	// date just closed: nothing was sent best-effort under this run on the new one.
	m.exactAllLocked()
	m.enterLocked(m.dayLocked(today))
	m.writeStateLocked()
	m.evictLocked(prev)
	m.oweLocked()
	m.pruneLocked()
}

// meterOwedDays is how long a date older than the retention window is still reported after its
// last tenant reservation settled and the CP confirmed it stored that final state, so a pull whose
// answer was lost gets it again. meterOwedUnconfirmedDays bounds one the CP never confirms (a CP
// that predates the confirmation): it is dropped then all the same.
const (
	meterOwedDays            = 7
	meterOwedUnconfirmedDays = 90
)

// meterOwed is a date older than the retention window whose final state the CP may not have yet.
type meterOwed struct {
	// closed is the open date at which its last tenant reservation settled; "" while one is open.
	closed string
	// reported counts the reports that carried it closed, so a report too small for every owed
	// date takes the least reported first.
	reported int
	// confirmed: a hand-back from the CP named it, sent after the CP stored a report that carried
	// it closed (applyCollected). Only a confirmed date expires after meterOwedDays.
	confirmed bool
}

// oweLocked runs as the open date moves, before the prune: a date that leaves the window with an
// open tenant reservation is kept as owed, whether or not a report saw it, and an owed date is
// dropped meterOwedDays after it closed once the CP confirmed it, or meterOwedUnconfirmedDays after
// it closed if the CP never did.
func (m *meterStore) oweLocked() {
	window := dateAdd(m.open, -meterRetention)
	for date, d := range m.days {
		if date < window && m.owed[date] == nil && d.tenantOpen() {
			m.owed[date] = &meterOwed{}
			m.syncOwedLocked(date)
		}
	}
	for date, o := range m.owed {
		if o.closed == "" {
			continue
		}
		if (o.confirmed && m.open > dateAdd(o.closed, meterOwedDays)) || m.open > dateAdd(o.closed, meterOwedUnconfirmedDays) {
			delete(m.owed, date)
			m.evictLocked(date)
		}
	}
}

// restoreOwedLocked keeps as owed, after a recovery, every date at or before the window's first
// whose final state the CP may not have stored: those whose record is marked owed, and those the
// recovery changed that hold a tenant definition (marked now). Every restored one is closed: the
// recovery closed every reservation of an earlier run. A mark on a date the window still holds is
// dropped: the window reports it. Without this a restart drops owed dates: their records are read
// and pruned before any pull collects them.
func (m *meterStore) restoreOwedLocked(rec meterRecovered) {
	window := dateAdd(m.open, -meterRetention)
	held := func(date string) *meterDay {
		if d := m.days[date]; d != nil {
			return d
		}
		d := rec.records[date]
		if d != nil {
			m.days[date] = d
		}
		return d
	}
	touched := map[string]bool{}
	for date, mk := range rec.marked {
		d := held(date)
		switch {
		case d == nil || m.owed[date] != nil:
		case date > window:
			d.Owed = nil
			m.persistLocked(d)
			m.evictLocked(date)
		default:
			m.owed[date] = &meterOwed{closed: mk.Closed, confirmed: mk.Confirmed}
		}
	}
	for date := range rec.changed {
		if date > window || m.owed[date] != nil {
			continue
		}
		if d := held(date); d != nil && d.hasTenant() {
			m.owed[date] = &meterOwed{}
			touched[date] = true
		} else {
			m.evictLocked(date)
		}
	}
	for date, o := range m.owed {
		// One whose original record is not read yet closes when it is (reconcileLocked): the
		// expiry must not run while what it would report is unknown.
		if d := m.days[date]; o.closed == "" && d != nil && !d.tenantOpen() && !m.unread[date] {
			o.closed = m.open
			touched[date] = true
		}
	}
	for date := range touched {
		m.syncOwedLocked(date)
	}
}

// oweReconciledLocked treats a date whose original record was just read (reconcileLocked) as the
// start treats a recovered one: changed by the recovery, before the window and holding a tenant
// definition, it is owed; owed, it closes once no tenant reservation is open. The mark goes out
// in the write the reconciliation is part of.
func (m *meterStore) oweReconciledLocked(d *meterDay, changed bool) {
	if changed && d.Date <= dateAdd(m.open, -meterRetention) && d.hasTenant() && m.owed[d.Date] == nil {
		m.owed[d.Date] = &meterOwed{}
	}
	o := m.owed[d.Date]
	if o == nil {
		return
	}
	if o.closed == "" && !d.tenantOpen() {
		o.closed = m.open
	}
	m.markOwedLocked(d)
}

// markOwedLocked sets d's owed mark to what m.owed holds for its date, for the next write of d.
func (m *meterStore) markOwedLocked(d *meterDay) {
	if o := m.owed[d.Date]; o != nil {
		d.Owed = &meterOwedMark{Closed: o.closed, Confirmed: o.confirmed}
	} else {
		d.Owed = nil
	}
}

// syncOwedLocked writes date's owed state into its record. A failed write keeps the record dirty,
// and it is written again with the dirty records.
func (m *meterStore) syncOwedLocked(date string) {
	if d := m.days[date]; d != nil {
		m.markOwedLocked(d)
		m.persistLocked(d)
	}
}

// hasRun reports whether d holds run's entry.
func (d *meterDay) hasRun(run string) bool {
	for _, r := range d.Runs {
		if r.ID == run {
			return true
		}
	}
	return false
}

// hasTenant reports whether d holds a tenant definition, the only ones a report carries.
func (d *meterDay) hasTenant() bool {
	for _, dd := range d.Defs {
		if dd.Origin == OriginTenant {
			return true
		}
	}
	return false
}

func (d *meterDay) hasOpen() bool {
	for _, dd := range d.Defs {
		if len(dd.Open) > 0 {
			return true
		}
	}
	return false
}

func (d *meterDay) def(id, origin string) *meterDef {
	if d.Defs == nil {
		d.Defs = map[string]*meterDef{}
	}
	dd := d.Defs[id]
	if dd == nil {
		dd = &meterDef{}
		d.Defs[id] = dd
	}
	if origin != "" {
		dd.Origin = origin
	}
	return dd
}

// reconcileLocked makes an unread date writable: the original, once readable, is recovered and
// takes what this run added; once it is gone or moved aside, this run's record replaces it. It
// reports whether d may be written now.
func (m *meterStore) reconcileLocked(d *meterDay) bool {
	if !m.unread[d.Date] {
		return true
	}
	orig, err := m.readDay(d.Date)
	changed := false
	switch {
	case err == nil:
		if orig.Owed != nil {
			// The stored Closed/Confirmed state outranks the placeholder owed while unread.
			m.owed[d.Date] = &meterOwed{closed: orig.Owed.Closed, confirmed: orig.Owed.Confirmed}
		}
		changed = orig.recoverFrom(m.run)
		orig.absorb(d)
		*d = *orig
	case errors.Is(err, os.ErrNotExist):
		d.markAll() // the original is gone: what it held is unknown
	case !errors.Is(err, errMeterCorrupt):
		return false // unreadable for now: the original stays where it is
	default:
		aside := m.path(d.Date) + ".bad-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if os.Rename(m.path(d.Date), aside) != nil {
			return false
		}
		d.markAll()
	}
	delete(m.unread, d.Date)
	m.oweReconciledLocked(d, changed)
	return true
}

// How saveLocked writes a record.
type saveMode int

const (
	saveAtomic saveMode = iota // renamed into place
	saveSynced                 // synced to the disk, directory included
	// saveEntry is saveSynced for this run's entry, which every call waits for: on a file system
	// that cannot sync a directory it takes the rename as written, as main did for every call.
	saveEntry
)

// persistLocked writes d whole. A failure keeps d in memory as dirty.
func (m *meterStore) persistLocked(d *meterDay) bool { return m.saveLocked(d, saveAtomic) }

// persistDurableLocked writes d whole and syncs it to the disk before it reports success: what a
// limited definition's admission rests on must survive a host reset, not only the Agent's exit.
func (m *meterStore) persistDurableLocked(d *meterDay) bool { return m.saveLocked(d, saveSynced) }

// persistEntryLocked writes d, which holds this run's entry, synced: the entry lets calls through
// (enteredLocked) only once a host reset cannot take it back. On a file system that cannot sync a
// directory at all, the rename is taken as written (saveEntry), as before the sync, so calls are not
// refused there; a limited definition's reservation stays strict.
func (m *meterStore) persistEntryLocked(d *meterDay) bool { return m.saveLocked(d, saveEntry) }

func (m *meterStore) saveLocked(d *meterDay, mode saveMode) bool {
	if m.sealed {
		return false
	}
	var err error
	if !m.reconcileLocked(d) {
		err = errors.New("the record on disk cannot be read yet")
	} else if err = m.ensureDirLocked(); err == nil {
		var b []byte
		if b, err = json.Marshal(d); err == nil {
			switch mode {
			case saveAtomic:
				err = writeFileAtomic(m.path(d.Date), b, 0o600)
			case saveEntry:
				if err = m.writeDurableLocked(m.path(d.Date), b); dirSyncUnsupported(err) {
					err = nil
				}
			default:
				err = m.writeDurableLocked(m.path(d.Date), b)
			}
		}
	}
	if err == nil {
		delete(m.dirty, d.Date)
		delete(m.failedLogged, d.Date)
		// Only a synced entry lets calls through (reserve): one a host reset can take back would
		// leave what they forwarded behind a record that reads as never metered by this run.
		if mode != saveAtomic && d.hasRun(m.run) {
			m.entered[d.Date] = true
		}
		if m.stateDirty {
			m.writeStateLocked()
		}
		return true
	}
	m.days[d.Date] = d
	m.dirty[d.Date] = true
	if !m.failedLogged[d.Date] {
		m.failedLogged[d.Date] = true
		log.Printf("mcp meter: the counter for %s could not be written (%v); it is kept in memory and written again", d.Date, err)
	}
	return false
}

// ensureDirLocked makes the directory when it is missing: it could not be made at start, or it was
// removed. A directory made again has lost state.json, which is written again with every date it
// knew, so the next start finds their records gone and marks them partial.
func (m *meterStore) ensureDirLocked() error {
	if _, err := os.Stat(m.dir); !errors.Is(err, os.ErrNotExist) {
		return nil // a directory that exists, or cannot be looked at: the write reports it
	}
	if err := m.makeDirLocked(); err != nil {
		return err
	}
	m.stateDirty = true
	return nil
}

// makeDirLocked makes the counter's directory when it is missing, noting what existed already: the
// entries above that are new.
func (m *meterStore) makeDirLocked() error {
	m.unlinkLocked()
	m.madeTop = madeFrom(m.dir, m.madeTop)
	return os.MkdirAll(m.dir, 0o700)
}

// writeDurableLocked is writeFileDurable of a file of the counter, the entries leading to its
// directory included. A parent that cannot be synced reads as the directory that cannot
// (dirSyncError).
func (m *meterStore) writeDurableLocked(path string, b []byte) error {
	if err := writeFileDurable(path, b, 0o600); err != nil || m.linkedLocked() {
		return err
	}
	// Opened before the sync: a directory swapped in while it runs is then not the one remembered.
	dir, err := os.Open(m.dir)
	if err != nil {
		return dirSyncError{err}
	}
	if err := syncParents(m.dir, m.madeTop); err != nil {
		_ = dir.Close()
		return dirSyncError{err}
	}
	m.linked, m.madeTop = dir, ""
	return nil
}

// linkedLocked reports whether the directory at m.dir is still the one whose parents were synced.
// Another one there (a restore) has an entry nobody synced, and so may its parent's: it is as new
// as one this run made under the data directory, and state.json is written into it again.
func (m *meterStore) linkedLocked() bool {
	if m.linked == nil {
		return false
	}
	held, herr := m.linked.Stat()
	now, nerr := os.Stat(m.dir)
	if herr == nil && nerr == nil && os.SameFile(held, now) {
		return true
	}
	m.unlinkLocked()
	m.madeTop, m.stateDirty = paths.AgentDataDir(), true
	return false
}

// unlinkLocked forgets the synced directory.
func (m *meterStore) unlinkLocked() {
	if m.linked != nil {
		_ = m.linked.Close()
		m.linked = nil
	}
}

// writeLocked writes d whole; on a failure def (when named), else the whole date, is partial.
func (m *meterStore) writeLocked(d *meterDay, def string) bool {
	if m.persistLocked(d) {
		return true
	}
	if m.sealed || m.unread[d.Date] {
		return false // an unread date waits for its original; the wait is not a loss
	}
	if def != "" {
		d.def(def, "").Partial = true
	} else {
		d.markAll()
	}
	return false
}

// flushDirtyLocked writes again every record whose last write failed, and finishes a recovery the
// start could not do.
func (m *meterStore) flushDirtyLocked() {
	if m.needRecover {
		_, _, _, rec := m.recoverLocked(nil, dateAdd(m.open, -meterRetention))
		m.restoreOwedLocked(rec)
		m.oweLocked()
	}
	if m.stateDirty {
		m.writeStateLocked()
	}
	for date := range m.dirty {
		if d := m.days[date]; d != nil && m.persistLocked(d) {
			m.evictLocked(date)
		}
	}
}

// pruneLocked deletes the records of closed dates past the retention window, and records moved
// aside as unusable past it. The detail log is pruned under its own lock (pruneLogLocked).
func (m *meterStore) pruneLocked() {
	// While the last run's records are not all recovered, one may be owed and not known yet.
	if m.needRecover {
		return
	}
	cut := dateAdd(m.open, -meterRetention)
	ents, err := os.ReadDir(m.dir)
	if err != nil || cut == "" || m.sealed {
		return
	}
	for _, e := range ents {
		name := e.Name()
		if len(name) < 10 || !validDate(name[:10]) || name[:10] >= cut || m.days[name[:10]] != nil {
			continue
		}
		if rest := name[10:]; rest == ".json" || strings.HasPrefix(rest, ".json.bad-") {
			_ = os.Remove(filepath.Join(m.dir, name))
		}
	}
}

func dateAdd(date string, days int) string {
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, days).Format(time.DateOnly)
}

// datesBetween lists the dates strictly between from and to, at most limit of them (the latest).
func datesBetween(from, to string, limit int) []string {
	var out []string
	for d := dateAdd(from, 1); d != "" && d < to; d = dateAdd(d, 1) {
		out = append(out, d)
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// meterResv is one reservation: the date it was admitted under, its definition and its id.
type meterResv struct {
	date, def, id string
}

// reserveWriting takes a reservation for one tool call of def and records it as writing: the
// caller is about to write the first attempt. The admission's taken is when the reservation was
// taken, before it was persisted.
func (m *meterStore) reserveWriting(def, origin string) meterAdmission {
	return m.reserve(def, origin, resvWriting, 0)
}

// reserve takes a reservation of def in state and persists it, judged against the limits adopted
// now. A limited definition's reservation is written before it is admitted (write-ahead); an
// unlimited one's write that fails leaves the definition partial and admits the call. hint is the
// limit of the definition the relay resolved (limitLocked).
func (m *meterStore) reserve(def, origin, state string, hint int64) meterAdmission {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed || m.closing {
		return meterAdmission{verdict: meterSealed}
	}
	m.flushDirtyLocked()
	m.advanceLocked()
	next := currentLimits()
	m.limitsUnread = next == nil
	m.adoptLocked(next)
	a := meterAdmission{taken: time.Now()}
	d := m.dayLocked(m.open)
	a.limit = m.limitLocked(def, origin, hint)
	if !m.enteredLocked(d) {
		// Without this run's entry on disk, a crash would leave what it forwards behind a record
		// that reads as a clean run (ADR 0149 decision 5, runs): nothing is forwarded until it is.
		a.verdict = meterNoEntry
		return a
	}
	if a.limit > 0 {
		a.resets = m.resetLocked()
		if a.verdict = m.limitVerdictLocked(d, def, origin, state, a.limit); a.verdict != meterAdmitted {
			return a
		}
	}
	m.seq++
	r := meterResv{date: m.open, def: def, id: m.run + "-" + strconv.FormatUint(m.seq, 10)}
	dd := d.def(def, origin)
	if dd.Open == nil {
		dd.Open = map[string]string{}
	}
	dd.Open[r.id] = state
	m.unendLocked(d)
	if a.limit == 0 {
		if !m.writeLocked(d, def) && !m.entryOnDiskLocked(d.Date) {
			// The record that held this run's entry was lost since it was written: the gate above
			// no longer holds, so this call waits for the entry like the first one did.
			delete(dd.Open, r.id)
			if len(dd.Open) == 0 {
				dd.Open = nil
			}
			delete(m.entered, d.Date)
			a.verdict = meterNoEntry
			return a
		}
		a.resv = r
		return a
	}
	if !m.persistDurableLocked(d) {
		// Write-ahead: what is not on disk is not sent. The record stays dirty for its other
		// changes, without this reservation.
		delete(dd.Open, r.id)
		if len(dd.Open) == 0 {
			dd.Open = nil
		}
		a.verdict = meterUnrecorded
		return a
	}
	a.resv = r
	return a
}

// entryOnDiskLocked reads date's record from the disk and reports whether it holds this run's
// entry. Only a failed write asks: a write that fails atomically leaves the earlier record, entry
// included, in place, so only a record removed or replaced meanwhile answers false.
func (m *meterStore) entryOnDiskLocked(date string) bool {
	d, err := m.readDay(date)
	return err == nil && d.hasRun(m.run)
}

// enteredLocked reports whether the record of d's date on disk holds this run's entry, synced,
// writing it again when it does not yet.
func (m *meterStore) enteredLocked(d *meterDay) bool {
	if m.entered[d.Date] {
		return true
	}
	m.ownEntryLocked(d)
	m.persistEntryLocked(d)
	return m.entered[d.Date]
}

// settle closes r: sent counts it, assumed counts it as assumed sent, neither releases it.
// Closing a reservation that is already closed changes nothing. It reports whether r was counted
// and the record holding the count was written; a count held only in memory also counts its
// detail row as left out (LogOmitted), so a row is never written for a count that a restart can
// lose, and the record says why it has none once it is written.
func (m *meterStore) settle(r meterResv, sent, assumed bool) (logRow bool) {
	return m.closeResv(r, func(dd *meterDef) {
		if sent || assumed {
			dd.Sent++
			if assumed {
				dd.Assumed++
			}
		}
	}, sent || assumed)
}

// settleUnclassifiable closes an unclassifiable reservation: sent counts it and makes the
// definition partial, otherwise it is released.
func (m *meterStore) settleUnclassifiable(r meterResv, sent bool) {
	m.closeResv(r, func(dd *meterDef) {
		if sent {
			dd.Unclassifiable++
			dd.Partial = true
		}
	}, false)
}

// closeResv removes r from the open reservations and applies count; a closed r changes nothing.
// logged: the count is a tool call the detail log is to have a row for. It reports whether it
// may (see settle).
func (m *meterStore) closeResv(r meterResv, count func(*meterDef), logged bool) (logRow bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed {
		return false
	}
	m.flushDirtyLocked()
	d := m.days[r.date]
	if d == nil {
		return false
	}
	dd := d.Defs[r.def]
	if dd == nil {
		return false
	}
	if _, open := dd.Open[r.id]; !open {
		return false
	}
	delete(dd.Open, r.id)
	if len(dd.Open) == 0 {
		dd.Open = nil
	}
	count(dd)
	if logged && m.closing {
		// A store that is closing makes no more rows.
		dd.LogOmitted++
		logged = false
	}
	if !d.tenantOpen() {
		if o := m.owed[r.date]; o != nil && o.closed == "" {
			o.closed = m.open
		} else if o == nil && dd.Origin == OriginTenant && r.date <= dateAdd(m.open, -meterRetention) {
			// The window's oldest date: the next tick moves it out before any pull can collect
			// this final state, and a date that is no longer open is not owed by the tick.
			m.owed[r.date] = &meterOwed{closed: m.open}
		}
	}
	// The owed mark goes out in the write of the final state it is about.
	m.markOwedLocked(d)
	m.unendLocked(d)
	logRow = m.writeLocked(d, r.def) && logged
	switch {
	case logRow:
		m.rowPendingLocked(r.date, r.def, dd.Origin)
	case logged:
		// The count is held in memory only: no row, so a restart that loses it cannot leave a
		// row above it.
		dd.LogOmitted++
	}
	m.evictLocked(r.date)
	return logRow
}

// unendLocked undoes this run's end mark on d when something is metered after a graceful stop,
// so a later start sees the date as written by a run that did not end.
func (m *meterStore) unendLocked(d *meterDay) {
	if !m.stopped {
		return
	}
	for i := range d.Runs {
		if d.Runs[i].ID == m.run {
			d.Runs[i].Ended, d.Runs[i].Logged = false, false
		}
	}
}

// stop marks this run ended in every record it wrote its entry into. Open reservations stay open:
// the next start closes them.
func (m *meterStore) stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed {
		return
	}
	// A second stop (the relay's, after the graceful one) marks again what was metered between.
	if !m.stopped {
		m.stopped = true
		close(m.stopCh)
	}
	m.flushDirtyLocked()
	// Rows a full queue left out are counted now, so the end marks below can say the log is whole.
	m.writeLeftOutLocked()
	dates := make([]string, 0, len(m.touched))
	for date := range m.touched {
		dates = append(dates, date)
	}
	sort.Strings(dates)
	for _, date := range dates {
		d := m.days[date]
		if d == nil {
			var err error
			if d, err = m.readDay(date); err != nil {
				continue // pruned, lost or unreadable: its date is partial at the next start anyway
			}
		}
		// A row still waiting for the worker may be lost with the process, and a date past the
		// retention window has its log deleted: the date's log is claimed whole only when neither.
		logged := !m.rowsOwed(date) && date >= dateAdd(m.open, -meterRetention)
		if logged {
			// The claim must not outlive the rows it vouches for: the record and the log are
			// separate files, and a host reset may keep one without the other. A sync that failed
			// once is not taken back by a later one: the kernel reports a lost write-back once, and
			// a later sync of the same file can succeed without the rows.
			if m.logUnclaimed[date] {
				logged = false
			} else if err := m.syncLogDay(date); err != nil {
				log.Printf("mcp meter: the detail log for %s could not be synced (%v); it is not claimed whole", date, err)
				m.logUnclaimed[date] = true
				logged = false
			}
		}
		for i := range d.Runs {
			if d.Runs[i].ID == m.run {
				d.Runs[i].Ended, d.Runs[i].Logged = true, logged
			}
		}
		// A failed write leaves the end unwritten, which reads as a run that did not end.
		m.persistLocked(d)
		m.evictLocked(date)
	}
}

// seal stops every later write and reservation of this store.
func (m *meterStore) seal() {
	m.mu.Lock()
	m.sealed = true
	m.unlinkLocked()
	m.mu.Unlock()
}

// tick advances the open date at local midnight whether or not a call was made, so a date's
// record carries this run's entry before any call is admitted under it, and retries a failed
// write. It wakes at least every quarter hour so a clock or zone change is noticed, and adopts the
// tenant cache's limits, so an Agent that makes no call still adopts (and reports) a new set.
func (m *meterStore) tick() {
	defer close(m.tickDone)
	for {
		now := meterNow().In(m.loc)
		// At least a second: a wait computed as zero must not spin on the lock.
		wait := max(min(nextDayStart(now).Sub(now)+time.Second, 15*time.Minute), time.Second)
		select {
		case <-m.stopCh:
			return
		case <-time.After(wait):
		}
		m.mu.Lock()
		if !m.stopped && !m.sealed {
			m.flushDirtyLocked()
			m.advanceLocked()
			m.adoptLocked(currentLimits())
		}
		m.mu.Unlock()
		m.pruneLog()
	}
}

// nextDayStart is when the local date after now's begins. That is not always midnight: in a zone
// that enters summer time at midnight (America/Santiago) the day begins at 01:00, and time.Date
// resolves the missing 00:00 to 23:00 of the day before, which is in the past.
func nextDayStart(now time.Time) time.Time {
	loc := now.Location()
	y, mo, d := now.Date()
	want := time.Date(y, mo, d+1, 12, 0, 0, 0, loc).Format(time.DateOnly)
	for h := 0; h < 24; h++ {
		if t := time.Date(y, mo, d+1, h, 0, 0, 0, loc); t.After(now) && t.Format(time.DateOnly) == want {
			return t
		}
	}
	return now.Add(time.Hour)
}

// AdoptTenantLimits adopts the limits the tenant cache holds now, as an admission would: the tenant
// poll calls it once it wrote a new set, so the revision the meter reports follows the poll rather
// than the next call.
func AdoptTenantLimits() {
	if m := meterCur.Load(); m != nil {
		m.adoptNow()
	}
}

func (m *meterStore) adoptNow() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped || m.sealed {
		return
	}
	m.flushDirtyLocked()
	m.advanceLocked()
	m.adoptLocked(currentLimits())
}

// StopMeter marks this run ended in its records. The Agent's graceful shutdown calls it; a run
// that never gets here leaves its dates partial. A call metered after it undoes the mark.
func StopMeter() {
	if m := meterCur.Load(); m != nil {
		m.stop()
	}
}

// openMeter opens the store a new relay meters into. A store whose relay was not closed is closed
// first, so it cannot write over what the new one recovers; that relay's handlers then refuse
// tool calls, since only one relay meters per Agent.
func openMeter() *meterStore {
	meterLife.Lock()
	defer meterLife.Unlock()
	return openMeterLocked()
}

// openMeterLocked is openMeter with meterLife held, so a relay can publish itself in the same step.
func openMeterLocked() *meterStore {
	if old := meterCur.Load(); old != nil {
		old.close()
	}
	m := startMeter()
	m.pruneLog()
	m.tickDone = make(chan struct{})
	meterCur.Store(m)
	go m.tick()
	return m
}

// closeMeter ends m with its relay.
func closeMeter(m *meterStore) {
	meterLife.Lock()
	defer meterLife.Unlock()
	m.close()
}

// close marks the run ended, seals the store and waits for its ticker. meterLife is held.
func (m *meterStore) close() {
	// New reservations are refused first, so nothing is admitted behind the end marks. The rows
	// of calls already over are written (the worker drains its bounded queue), and the rows of
	// calls still under way are counted as left out, before the end marks and the seal: a closed
	// store writes nothing more, and every count it wrote has its row or its LogOmitted.
	m.mu.Lock()
	m.closing = true
	m.mu.Unlock()
	m.stopRowsAndDrain()
	m.logMu.Lock()
	m.mu.Lock()
	m.leaveOutPendingLocked()
	m.mu.Unlock()
	m.stop()
	m.seal()
	m.logMu.Unlock()
	meterCur.CompareAndSwap(m, nil)
	if m.tickDone != nil {
		<-m.tickDone
	}
}
