package mcpreg

// The tool-call counter of the relay (ADR 0149 decisions 2 and 3).
//
// One record per date, in the deployment's metering time zone, holds every definition used that
// day. A tool call is counted when it is sent, not by how it ends: the relay takes a reservation
// once it holds a usable token, persists it as writing before the first attempt goes out, and
// settles it as sent as soon as the transport has written the request. It is released only when
// no connection was had, so no byte of it was written. A reservation whose fate is unknown (still
// writing when the Agent restarted, an error after the connection was open) is closed as assumed
// sent. Counts may be too high, never too low (meter_call.go is the relay's side).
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
//   - A record that cannot be read is moved aside, never overwritten, and its date is partial.
//   - Each Agent run writes a run entry into every date it admits under, and marks it ended at a
//     clean stop. An entry found without its end at the next start marks the date partial for
//     every definition metered best-effort (all of them until limits exist, #5631); so does a
//     record missing for the open date the last run persisted.
//   - A store whose relay stopped is sealed: it writes nothing more, so a handler still finishing
//     on it cannot overwrite what the next store recovered (the next store closes that handler's
//     reservation as assumed sent).

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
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
	// been written. The answer that follows has no deadline. A var so a test can shorten it.
	meterWriteDeadline = 60 * time.Second
	// meterNow is the meter's clock; a test moves it.
	meterNow = time.Now
)

// resvWriting is a reservation whose first attempt may be on its way. Any other state found at a
// start (a "reserved" one, ADR 0149 decision 5) was never written and is released.
const resvWriting = "writing"

// meterDay is one date's record.
type meterDay struct {
	Date string `json:"date"`
	// PartialAll says every definition metered best-effort on this date is partial, including
	// one absent from Defs: a run that did not end cleanly, metering that began after the date
	// opened, a record that was lost or unreadable, or a write of it that failed.
	PartialAll bool                 `json:"partialAll,omitempty"`
	Defs       map[string]*meterDef `json:"defs,omitempty"`
	Runs       []meterRun           `json:"runs,omitempty"`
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
	Partial bool  `json:"partial,omitempty"`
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
		if dd.Sent < 0 || dd.Assumed < 0 || dd.Assumed > dd.Sent || dd.Unclassifiable < 0 || dd.Limited < 0 {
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

type meterStore struct {
	mu  sync.Mutex
	dir string
	loc *time.Location
	run string
	// open is the open date. days holds its record, every record with an open reservation and
	// every record whose last write failed (dirty).
	open    string
	days    map[string]*meterDay
	dirty   map[string]bool
	touched map[string]bool // dates this run wrote its entry into
	seq     uint64
	stopped bool
	sealed  bool
	stopCh  chan struct{}
	// tickDone is closed when tick returns; nil when no tick runs.
	tickDone chan struct{}
	// failedLogged keeps a failing disk from logging every call.
	failedLogged map[string]bool
}

var meterCur atomic.Pointer[meterStore]

var meterDateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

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
		days: map[string]*meterDay{}, dirty: map[string]bool{}, touched: map[string]bool{},
		failedLogged: map[string]bool{}, stopCh: make(chan struct{}),
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		log.Printf("mcp meter: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	found, newest, lastUnclean := m.recoverLocked()
	st := m.readState()
	persisted := max(newest, st)
	m.open = max(persisted, m.today())
	// The record of the open date the last run persisted is gone: what it held, and whether that
	// run ended, is unknown.
	lostOpen := st != "" && !found[st]
	switch {
	case persisted == "":
		// Metering begins after the date opened (a first start, an upgrade).
		m.dayLocked(m.open).PartialAll = true
	case lostOpen || lastUnclean:
		if lostOpen {
			d := m.dayLocked(st)
			d.PartialAll = true
			if st != m.open {
				m.writeLocked(d, "")
				m.evictLocked(st)
			}
		}
		// The last run may have forwarded calls on dates after its last record.
		for _, date := range datesBetween(persisted, m.open, meterRetention) {
			m.writeLocked(&meterDay{Date: date, PartialAll: true}, "")
		}
		if m.open > persisted {
			m.dayLocked(m.open).PartialAll = true
		}
	}
	m.enterLocked(m.dayLocked(m.open))
	m.writeState()
	m.pruneLocked()
	return m
}

// recoverLocked reads every record on disk once: an entry of a run that did not end marks its date
// partial, and an open reservation is closed (writing as assumed sent, anything else released). It
// returns the dates found, the newest, and whether the newest one's last run has no end.
func (m *meterStore) recoverLocked() (found map[string]bool, newest string, newestUnclean bool) {
	found = map[string]bool{}
	ents, err := os.ReadDir(m.dir)
	if err != nil {
		return found, "", false
	}
	for _, e := range ents {
		date, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !meterDateRe.MatchString(date) || e.IsDir() {
			continue
		}
		d, rerr := m.readDay(date)
		if errors.Is(rerr, os.ErrNotExist) {
			continue
		}
		changed := false
		if rerr != nil {
			m.quarantineLocked(date, rerr)
			d, changed = &meterDay{Date: date, PartialAll: true}, true
		}
		found[date] = true
		// Entries are appended in order, so the last one is the last run that admitted here.
		unclean := len(d.Runs) > 0 && !d.Runs[len(d.Runs)-1].Ended
		for i := range d.Runs {
			if !d.Runs[i].Ended && !d.Runs[i].Unclean {
				d.Runs[i].Unclean, d.PartialAll, changed = true, true, true
			}
		}
		for _, dd := range d.Defs {
			for _, st := range dd.Open {
				if st == resvWriting {
					dd.Sent++
					dd.Assumed++
				}
				changed = true
			}
			dd.Open = nil
		}
		if changed {
			// A failure keeps the recovered record in memory (dirty) for the writes that follow.
			m.writeLocked(d, "")
		}
		if date > newest {
			newest, newestUnclean = date, unclean
		}
	}
	return found, newest, newestUnclean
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
		return nil, err
	}
	if err := d.validate(date); err != nil {
		return nil, err
	}
	return &d, nil
}

// quarantineLocked moves an unusable record aside, so a write of the date's new record cannot
// destroy what may still be read later (a file that was only unreadable for a while).
func (m *meterStore) quarantineLocked(date string, why error) {
	aside := m.path(date) + ".bad-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := os.Rename(m.path(date), aside); err != nil {
		log.Printf("mcp meter: the record for %s is unusable (%v) and could not be moved aside (%v); the date is partial", date, why, err)
		return
	}
	log.Printf("mcp meter: the record for %s is unusable (%v); kept as %s, the date is partial", date, why, filepath.Base(aside))
}

// meterState is what is persisted besides the records: the open date, so a record lost for it is
// told from a date never metered.
type meterState struct {
	Open string `json:"open"`
}

func (m *meterStore) readState() string {
	b, err := os.ReadFile(m.statePath())
	if err != nil {
		return ""
	}
	var st meterState
	if json.Unmarshal(b, &st) != nil || !meterDateRe.MatchString(st.Open) {
		return ""
	}
	return st.Open
}

func (m *meterStore) writeState() {
	if m.sealed {
		return
	}
	b, _ := json.Marshal(meterState{Open: m.open})
	if err := writeFileAtomic(m.statePath(), b, 0o600); err != nil {
		log.Printf("mcp meter: the open date could not be written: %v", err)
	}
}

func (m *meterStore) today() string { return meterNow().In(m.loc).Format(time.DateOnly) }

// dayLocked is date's record: in memory, else read back, else a new one.
func (m *meterStore) dayLocked(date string) *meterDay {
	if d := m.days[date]; d != nil {
		return d
	}
	d, err := m.readDay(date)
	if err != nil {
		d = &meterDay{Date: date}
		if !errors.Is(err, os.ErrNotExist) {
			m.quarantineLocked(date, err)
			d.PartialAll = true
		}
	}
	m.days[date] = d
	return d
}

// evictLocked drops date's record from memory once nothing needs it there.
func (m *meterStore) evictLocked(date string) {
	d := m.days[date]
	if date == m.open || m.dirty[date] || (d != nil && d.hasOpen()) {
		return
	}
	delete(m.days, date)
}

// enterLocked writes this run's entry into d, the record of a date it admits under.
func (m *meterStore) enterLocked(d *meterDay) {
	m.touched[d.Date] = true
	for _, r := range d.Runs {
		if r.ID == m.run {
			return
		}
	}
	d.Runs = append(d.Runs, meterRun{ID: m.run, Started: meterNow().UTC()})
	m.writeLocked(d, "")
}

// advanceLocked moves the open date forward to the clock's date, never back.
func (m *meterStore) advanceLocked() {
	today := m.today()
	if m.sealed || today <= m.open {
		return
	}
	prev := m.open
	m.open = today
	m.enterLocked(m.dayLocked(today))
	m.writeState()
	m.evictLocked(prev)
	m.pruneLocked()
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

// persistLocked writes d whole. A failure keeps d in memory as dirty.
func (m *meterStore) persistLocked(d *meterDay) bool {
	if m.sealed {
		return false
	}
	b, err := json.Marshal(d)
	if err == nil {
		err = writeFileAtomic(m.path(d.Date), b, 0o600)
	}
	if err == nil {
		delete(m.dirty, d.Date)
		delete(m.failedLogged, d.Date)
		return true
	}
	m.days[d.Date] = d
	m.dirty[d.Date] = true
	if !m.failedLogged[d.Date] {
		m.failedLogged[d.Date] = true
		log.Printf("mcp meter: the counter for %s could not be written (%v); the date is partial", d.Date, err)
	}
	return false
}

// writeLocked writes d whole; on a failure def (when named), else the whole date, is partial.
func (m *meterStore) writeLocked(d *meterDay, def string) bool {
	if m.persistLocked(d) {
		return true
	}
	if m.sealed {
		return false
	}
	if def != "" {
		d.def(def, "").Partial = true
	} else {
		d.PartialAll = true
	}
	return false
}

// flushDirtyLocked writes again every record whose last write failed.
func (m *meterStore) flushDirtyLocked() {
	for date := range m.dirty {
		if d := m.days[date]; d != nil && m.persistLocked(d) {
			m.evictLocked(date)
		}
	}
}

// pruneLocked deletes the records of closed dates past the retention window, and records moved
// aside as unusable past it.
func (m *meterStore) pruneLocked() {
	cut := dateAdd(m.open, -meterRetention)
	ents, err := os.ReadDir(m.dir)
	if err != nil || cut == "" || m.sealed {
		return
	}
	for _, e := range ents {
		name := e.Name()
		if len(name) < 10 || !meterDateRe.MatchString(name[:10]) || name[:10] >= cut || m.days[name[:10]] != nil {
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
// caller is about to write the first attempt. ok is false on a sealed store.
func (m *meterStore) reserveWriting(def, origin string) (meterResv, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed {
		return meterResv{}, false
	}
	m.flushDirtyLocked()
	m.advanceLocked()
	m.seq++
	r := meterResv{date: m.open, def: def, id: m.run + "-" + strconv.FormatUint(m.seq, 10)}
	d := m.dayLocked(r.date)
	dd := d.def(def, origin)
	if dd.Open == nil {
		dd.Open = map[string]string{}
	}
	dd.Open[r.id] = resvWriting
	m.unendLocked(d)
	m.writeLocked(d, def)
	return r, true
}

// settle closes r: sent counts it, assumed counts it as assumed sent, neither releases it.
// Closing a reservation that is already closed changes nothing.
func (m *meterStore) settle(r meterResv, sent, assumed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed {
		return
	}
	m.flushDirtyLocked()
	d := m.days[r.date]
	if d == nil {
		return
	}
	dd := d.Defs[r.def]
	if dd == nil {
		return
	}
	if _, open := dd.Open[r.id]; !open {
		return
	}
	delete(dd.Open, r.id)
	if len(dd.Open) == 0 {
		dd.Open = nil
	}
	if sent || assumed {
		dd.Sent++
		if assumed {
			dd.Assumed++
		}
	}
	m.unendLocked(d)
	m.writeLocked(d, r.def)
	m.evictLocked(r.date)
}

// unclassifiable counts a POST of def the relay could not sort and sent on a connection.
func (m *meterStore) unclassifiable(def, origin string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed {
		return
	}
	m.flushDirtyLocked()
	m.advanceLocked()
	d := m.dayLocked(m.open)
	dd := d.def(def, origin)
	dd.Unclassifiable++
	dd.Partial = true
	m.unendLocked(d)
	m.writeLocked(d, def)
}

// unendLocked undoes this run's end mark on d when something is metered after a graceful stop,
// so a later start sees the date as written by a run that did not end.
func (m *meterStore) unendLocked(d *meterDay) {
	if !m.stopped {
		return
	}
	for i := range d.Runs {
		if d.Runs[i].ID == m.run {
			d.Runs[i].Ended = false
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
		for i := range d.Runs {
			if d.Runs[i].ID == m.run {
				d.Runs[i].Ended = true
			}
		}
		// A failed write leaves the end unwritten, which reads as a run that did not end.
		m.persistLocked(d)
		m.evictLocked(date)
	}
}

// seal stops every later write of this store.
func (m *meterStore) seal() {
	m.mu.Lock()
	m.sealed = true
	m.mu.Unlock()
}

// tick advances the open date at local midnight whether or not a call was made, so a date's
// record carries this run's entry before any call is admitted under it, and retries a failed
// write. It wakes at least every quarter hour so a clock or zone change is noticed.
func (m *meterStore) tick() {
	defer close(m.tickDone)
	for {
		now := meterNow().In(m.loc)
		next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, m.loc)
		wait := min(next.Sub(now)+time.Second, 15*time.Minute)
		select {
		case <-m.stopCh:
			return
		case <-time.After(wait):
		}
		m.mu.Lock()
		if !m.stopped && !m.sealed {
			m.flushDirtyLocked()
			m.advanceLocked()
		}
		m.mu.Unlock()
	}
}

// StopMeter marks this run ended in its records. The Agent's graceful shutdown calls it; a run
// that never gets here leaves its dates partial. A call metered after it undoes the mark.
func StopMeter() {
	if m := meterCur.Load(); m != nil {
		m.stop()
	}
}

// openMeter opens the meter a relay meters into. A store left by a relay that was not closed is
// sealed first, so it cannot write over what the new one recovers.
func openMeter() *meterStore {
	if old := meterCur.Swap(nil); old != nil {
		old.stop()
		old.seal()
	}
	m := startMeter()
	m.tickDone = make(chan struct{})
	meterCur.Store(m)
	go m.tick()
	return m
}

// closeMeter ends m with its relay: marked ended, then sealed.
func closeMeter(m *meterStore) {
	m.stop()
	m.seal()
	meterCur.CompareAndSwap(m, nil)
	if m.tickDone != nil {
		<-m.tickDone
	}
}
