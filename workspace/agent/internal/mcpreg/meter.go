package mcpreg

// The tool-call counter of the relay (ADR 0149 decisions 2 and 3).
//
// One record per date, in the deployment's metering time zone, holds every definition used that
// day. A tool call is counted when it is sent, not by how it ends: the relay takes a reservation
// once it holds a usable token, persists it as writing before the first attempt goes out, and
// settles it as sent once any attempt may have been written. It is released only when the relay
// knows no attempt reached the connection. A reservation whose fate is unknown (still writing when
// the Agent restarted, a write that failed after the connection was open) is closed as assumed
// sent. Counts may be too high, never too low.
//
// Invariants:
//
//   - The open date never moves back: it is persisted as the newest record, and a clock moved
//     backwards, a restart or a new time zone admit under it rather than an earlier date.
//   - A call keeps the date it was admitted under, however late it settles.
//   - Every change to a record happens under meterStore.mu and writes the record back whole, so two
//     definitions' updates cannot overwrite each other. The lock is never held while a token is
//     prepared or a call is forwarded.
//   - A record whose write failed keeps the change in memory and marks that definition partial on
//     that date; the next write of the record persists both.
//   - Each Agent run writes a run entry into every date it admits under, and marks it ended at a
//     clean stop. An entry found without its end at the next start marks the date partial for
//     every definition metered best-effort (all of them until limits exist, #5631).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptrace"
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
	// meterRetention is how long a closed date's record is kept. The open date's record and any
	// record with an open reservation are kept regardless.
	meterRetention = 90
	// meterWriteDeadline bounds a reservation from the moment it is taken until its first attempt
	// has been written. The answer that follows has no deadline. A var so a test can shorten it.
	meterWriteDeadline = 60 * time.Second
	// meterNow is the meter's clock; a test moves it.
	meterNow = time.Now
)

const (
	resvReserved = "reserved"
	resvWriting  = "writing"
)

// meterDay is one date's record.
type meterDay struct {
	Date string `json:"date"`
	// PartialAll says every definition metered best-effort on this date is partial, including
	// one absent from Defs: a run that did not end cleanly, metering that began after the date
	// opened, or a record that was lost or unreadable.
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
	// Unclassifiable counts forwarded POSTs the relay could not sort; any one makes the day
	// partial, since it may have carried a tool call.
	Unclassifiable int64 `json:"unclassifiable,omitempty"`
	// Limited counts calls refused by the daily limit (ADR 0149 decision 5, #5631).
	Limited int64 `json:"limited,omitempty"`
	Partial bool  `json:"partial,omitempty"`
	// Open holds the unsettled reservations by id, each reserved or writing.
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

type meterStore struct {
	mu  sync.Mutex
	dir string
	loc *time.Location
	run string
	// open is the open date; days holds its record and every record with an open reservation.
	open    string
	days    map[string]*meterDay
	touched map[string]bool // dates this run wrote its entry into
	seq     uint64
	stopped bool
	stopCh  chan struct{}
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
		days: map[string]*meterDay{}, touched: map[string]bool{}, failedLogged: map[string]bool{},
		stopCh: make(chan struct{}),
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		log.Printf("mcp meter: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	persisted, lastUnclean := m.recoverLocked()
	today := m.today()
	m.open = persisted
	if m.open < today {
		m.open = today
	}
	d := m.dayLocked(m.open)
	switch {
	case persisted == "":
		// Metering begins after the date opened (a first start, an upgrade).
		d.PartialAll = true
	case lastUnclean && m.open > persisted:
		// The last run may have forwarded calls on dates after its last record.
		for _, date := range datesBetween(persisted, m.open, meterRetention) {
			m.writeLocked(&meterDay{Date: date, PartialAll: true}, "")
		}
		d.PartialAll = true
	}
	m.enterLocked(d)
	m.pruneLocked()
	return m
}

// recoverLocked reads every record on disk once: an entry of a run that did not end marks its date
// partial, and an open reservation is closed (writing as assumed sent, reserved as released). It
// returns the newest date found and whether that date had a run without its end.
func (m *meterStore) recoverLocked() (newest string, newestUnclean bool) {
	ents, err := os.ReadDir(m.dir)
	if err != nil {
		return "", false
	}
	for _, e := range ents {
		date, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !meterDateRe.MatchString(date) || e.IsDir() {
			continue
		}
		d, rerr := m.readDay(date)
		changed := false
		if rerr != nil {
			log.Printf("mcp meter: the record for %s is unreadable (%v); the date is partial", date, rerr)
			d, changed = &meterDay{Date: date, PartialAll: true}, true
		}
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
			m.writeLocked(d, "")
		}
		if date > newest {
			newest, newestUnclean = date, unclean
		}
	}
	return newest, newestUnclean
}

func (m *meterStore) path(date string) string { return filepath.Join(m.dir, date+".json") }

func (m *meterStore) readDay(date string) (*meterDay, error) {
	b, err := os.ReadFile(m.path(date))
	if err != nil {
		return nil, err
	}
	var d meterDay
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	if d.Date != date {
		return nil, errors.New("the record names another date")
	}
	return &d, nil
}

func (m *meterStore) today() string { return meterNow().In(m.loc).Format(time.DateOnly) }

// dayLocked is date's record: in memory, else read back, else a new one.
func (m *meterStore) dayLocked(date string) *meterDay {
	if d := m.days[date]; d != nil {
		return d
	}
	d, err := m.readDay(date)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("mcp meter: the record for %s is unreadable (%v); the date is partial", date, err)
		}
		d = &meterDay{Date: date, PartialAll: !errors.Is(err, os.ErrNotExist)}
	}
	m.days[date] = d
	return d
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
	if today <= m.open {
		return
	}
	prev := m.days[m.open]
	m.open = today
	m.enterLocked(m.dayLocked(today))
	if prev != nil && !prev.hasOpen() {
		delete(m.days, prev.Date)
	}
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

// writeLocked writes d whole. A failure keeps the change in memory and marks def (when named)
// partial on that date, which the next successful write persists with it.
func (m *meterStore) writeLocked(d *meterDay, def string) bool {
	b, err := json.Marshal(d)
	if err == nil {
		err = writeFileAtomic(m.path(d.Date), b, 0o600)
	}
	if err == nil {
		delete(m.failedLogged, d.Date)
		return true
	}
	if def != "" {
		d.def(def, "").Partial = true
	} else {
		d.PartialAll = true
	}
	if !m.failedLogged[d.Date] {
		m.failedLogged[d.Date] = true
		log.Printf("mcp meter: the counter for %s could not be written (%v); the date is partial", d.Date, err)
	}
	return false
}

// pruneLocked deletes the records of closed dates past the retention window.
func (m *meterStore) pruneLocked() {
	cut := dateAdd(m.open, -meterRetention)
	ents, err := os.ReadDir(m.dir)
	if err != nil || cut == "" {
		return
	}
	for _, e := range ents {
		date, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !meterDateRe.MatchString(date) || date >= cut || m.days[date] != nil {
			continue
		}
		_ = os.Remove(m.path(date))
		delete(m.touched, date)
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
// caller is about to write the first attempt.
func (m *meterStore) reserveWriting(def, origin string) meterResv {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	return r
}

// settle closes r: sent counts it, assumed counts it as assumed sent, neither releases it.
// Closing a reservation that is already closed changes nothing.
func (m *meterStore) settle(r meterResv, sent, assumed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	if r.date != m.open && !d.hasOpen() {
		delete(m.days, r.date)
	}
}

// unclassifiable counts a POST the relay forwards without knowing what it carries.
func (m *meterStore) unclassifiable(def, origin string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.advanceLocked()
	d := m.dayLocked(m.open)
	dd := d.def(def, origin)
	dd.Unclassifiable++
	dd.Partial = true
	m.unendLocked(d)
	m.writeLocked(d, def)
}

// unendLocked undoes this run's end mark on d when something is metered after a stop, so a later
// start sees the date as written by a run that did not end.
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
	if m.stopped {
		return
	}
	m.stopped = true
	close(m.stopCh)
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
				continue // pruned, or lost: a lost record is partial anyway
			}
		}
		for i := range d.Runs {
			if d.Runs[i].ID == m.run {
				d.Runs[i].Ended = true
			}
		}
		m.writeLocked(d, "")
	}
}

// tick advances the open date at local midnight whether or not a call was made, so a date's
// record carries this run's entry before any call is admitted under it. It wakes at least every
// quarter hour so a clock or zone change is noticed.
func (m *meterStore) tick() {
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
		m.advanceLocked()
		m.mu.Unlock()
	}
}

// StopMeter marks this run ended in its records. The Agent's graceful shutdown calls it; a run
// that never gets here leaves its dates partial.
func StopMeter() {
	if m := meterCur.Load(); m != nil {
		m.stop()
	}
}

func openMeter() {
	m := startMeter()
	if old := meterCur.Swap(m); old != nil {
		old.stop()
	}
	go m.tick()
}

// meterCall is one tools/call on its way upstream. Every attempt of the call (the relay's own
// retry after a 401, the confirmation loop's retries) shares the reservation of the first.
type meterCall struct {
	def, origin, tool string
	begun             bool
	resv              meterResv
	m                 *meterStore
	gotConn, wrote    atomic.Bool
	deadlineHit       atomic.Bool
}

func newMeterCall(def ServerDef, tool string) *meterCall {
	return &meterCall{def: def.ID, origin: def.Origin, tool: tool}
}

// firstAttempt takes the reservation, records it as writing, and returns the context the first
// attempt is sent with (one the write deadline can cancel) and what to call with its outcome. ok
// is false for any attempt after the first, which is not metered again.
func (c *meterCall) firstAttempt(ctx context.Context) (context.Context, func(*http.Response, error), bool) {
	if c == nil || c.begun {
		return ctx, nil, false
	}
	c.begun = true
	c.m = meterCur.Load()
	if c.m == nil {
		return ctx, nil, false
	}
	c.resv = c.m.reserveWriting(c.def, c.origin)
	cctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(meterWriteDeadline, func() {
		if !c.wrote.Load() {
			c.deadlineHit.Store(true)
			cancel()
		}
	})
	trace := &httptrace.ClientTrace{
		// No byte of the request reaches the wire before a connection is had, through a proxy too.
		GotConn: func(httptrace.GotConnInfo) { c.gotConn.Store(true) },
		WroteRequest: func(httptrace.WroteRequestInfo) {
			c.wrote.Store(true)
			timer.Stop()
		},
	}
	done := func(resp *http.Response, err error) {
		timer.Stop()
		switch {
		case err == nil:
			c.m.settle(c.resv, true, false)
		case !c.gotConn.Load():
			c.m.settle(c.resv, false, false)
		default:
			c.m.settle(c.resv, false, true)
		}
		if err != nil {
			cancel()
		}
	}
	return httptrace.WithClientTrace(cctx, trace), done, true
}

// meterUnclassifiable counts a forwarded POST of def the relay could not sort.
func meterUnclassifiable(def ServerDef) {
	if m := meterCur.Load(); m != nil {
		m.unclassifiable(def.ID, def.Origin)
	}
}
