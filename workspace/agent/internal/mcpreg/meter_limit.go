package mcpreg

// The per-member daily call limit of a tenant definition (ADR 0149 decision 5).
//
// A limited definition is metered write-ahead: its reservation is on disk before the call is sent,
// and a call whose reservation cannot be written is refused, so its count can be too high (assumed
// calls) but never too low. An unlimited definition stays best-effort. Each run's entry in a date's
// record names the definitions it metered write-ahead there (meterRun.Exact); a run that did not end
// cleanly leaves every other definition partial on that date, and a limited definition refuses calls
// on a partial day until the next open date.
//
// Invariants:
//
//   - Limits are adopted under the meter's lock, at admission, so a call is judged against the set
//     adopted then, not the one the relay read when the request arrived.
//   - A definition leaves write-ahead only once this run's entry without it is written; until then
//     it stays limited. It enters write-ahead only once its coverage so far (the open date's record,
//     with any failed write already marked partial) is written; when that fails it refuses every
//     call until the next open date, since calls it sent best-effort may be missing from the disk.
//   - The run entry of the open date never names a definition outside exact as exact.

import (
	"fmt"
	"log"
	"slices"
	"sort"
	"sync/atomic"
	"time"
)

// limitSet is one adopted set of daily limits by definition id; a definition absent has none.
type limitSet struct {
	limits map[string]int64
}

// tenantLimits is the newest set the tenant cache holds; nil until first read.
var tenantLimits atomic.Pointer[limitSet]

// limitsOf is the limits servers carry. Only an OAuth remote definition goes through the relay;
// acceptTenant has already dropped one whose limit does not validate.
func limitsOf(servers []ServerDef) *limitSet {
	s := &limitSet{limits: map[string]int64{}}
	for _, d := range servers {
		if d.DailyCallLimit > 0 && d.Auth == AuthOAuth && d.Transport == TransportHTTP {
			s.limits[d.ID] = d.DailyCallLimit
		}
	}
	return s
}

// publishLimits makes servers' limits the newest set, once they are in the tenant cache. While the
// CP cannot be reached nothing is published, so the cached limits stay in force.
func publishLimits(servers []ServerDef) { tenantLimits.Store(limitsOf(servers)) }

// currentLimits is the newest set, read from the tenant cache the first time.
func currentLimits() *limitSet {
	if s := tenantLimits.Load(); s != nil {
		return s
	}
	tenantLimits.CompareAndSwap(nil, limitsOf(loadTenantCache().Servers))
	return tenantLimits.Load()
}

// meterVerdict is what admission decided for one POST.
type meterVerdict int

const (
	meterAdmitted meterVerdict = iota
	// meterSealed: the store is closed; the relay is stopping.
	meterSealed
	// meterAtLimit: the definition's sent and unsettled calls reached its limit today.
	meterAtLimit
	// meterPartialDay: today's count of a limited definition is incomplete.
	meterPartialDay
	// meterUnrecorded: a limited definition's reservation could not be written, or its limit was
	// adopted without its coverage written.
	meterUnrecorded
	// meterUnsortable: a POST the relay could not sort, on a limited definition.
	meterUnsortable
)

// meterAdmission is one admission: the reservation taken, or why none was.
type meterAdmission struct {
	resv    meterResv
	taken   time.Time
	verdict meterVerdict
	// limit is the definition's daily limit, 0 when it has none; resets is when the open date ends.
	limit  int64
	resets time.Time
}

// limitLocked is def's adopted limit, 0 when it has none. A member's own definition never has one.
func (m *meterStore) limitLocked(def, origin string) int64 {
	if origin != OriginTenant {
		return 0
	}
	return m.limits[def]
}

// limitVerdictLocked decides a POST of a limited definition before its reservation is taken. A
// refusal by the limit is counted on the record, best-effort: a failed write of that count leaves
// the record dirty, never the definition partial, since no call was sent.
func (m *meterStore) limitVerdictLocked(d *meterDay, def, origin, state string, limit int64) meterVerdict {
	if state == resvUnclassifiable {
		return meterUnsortable
	}
	if !m.exact[def] {
		return meterUnrecorded
	}
	v := meterAdmitted
	dd := d.def(def, origin)
	switch {
	case d.partialFor(def):
		v = meterPartialDay
	case dd.Sent+int64(len(dd.Open)) >= limit:
		// Unsettled reservations hold their slot: concurrent calls cannot both take the last one.
		v = meterAtLimit
	default:
		return meterAdmitted
	}
	dd.Limited++
	m.unendLocked(d)
	m.persistLocked(d)
	return v
}

// resetLocked is when the open date ends in the metering time zone: when a limit's count starts
// again.
func (m *meterStore) resetLocked() time.Time {
	t, err := time.ParseInLocation(time.DateOnly, m.open, m.loc)
	if err != nil {
		return time.Time{}
	}
	return nextDayStart(t.Add(12 * time.Hour))
}

// adoptLocked makes next the adopted set. A change of value alone takes effect at once; a
// definition entering or leaving write-ahead first has this run's entry rewritten in the open
// date's record.
func (m *meterStore) adoptLocked(next *limitSet) {
	if next == nil || next == m.adopted {
		return
	}
	var leaving, entering []string
	for id := range m.limits {
		if next.limits[id] == 0 {
			leaving = append(leaving, id)
		}
	}
	for id := range next.limits {
		if m.limits[id] == 0 {
			entering = append(entering, id)
		}
	}
	if len(leaving)+len(entering) == 0 {
		m.limits, m.adopted = next.limits, next
		return
	}
	exact := map[string]bool{}
	for id := range m.exact {
		if next.limits[id] > 0 {
			exact[id] = true
		}
	}
	for _, id := range entering {
		exact[id] = true
	}
	d := m.dayLocked(m.open)
	e := m.ownEntryLocked(d)
	e.Exact = sortedSet(exact)
	if m.persistLocked(d) {
		m.limits, m.exact, m.adopted = next.limits, exact, next
		return
	}
	// Not written. A definition leaving stays limited, and the change is tried again at the next
	// admission; one entering takes its limit as refusing every call until the next open date.
	e = m.ownEntryLocked(d)
	e.Exact = sortedSet(m.exact)
	limits := make(map[string]int64, len(next.limits)+len(leaving))
	for id, n := range next.limits {
		limits[id] = n
	}
	for _, id := range leaving {
		limits[id] = m.limits[id]
	}
	m.limits = limits
	if !m.failedLogged["limits"] {
		m.failedLogged["limits"] = true
		log.Printf("mcp meter: a change of daily limits could not be recorded; a newly limited MCP server refuses calls until the next date")
	}
}

// ownEntryLocked is this run's entry in d, added when d has none (its record was replaced).
func (m *meterStore) ownEntryLocked(d *meterDay) *meterRun {
	m.touched[d.Date] = true
	for i := range d.Runs {
		if d.Runs[i].ID == m.run {
			return &d.Runs[i]
		}
	}
	d.Runs = append(d.Runs, meterRun{ID: m.run, Started: meterNow().UTC(), Exact: sortedSet(m.exact)})
	return &d.Runs[len(d.Runs)-1]
}

// exactAllLocked makes every limited definition write-ahead: at the start of a run, and when the
// open date advances, where nothing has been sent best-effort yet under this run.
func (m *meterStore) exactAllLocked() {
	m.exact = make(map[string]bool, len(m.limits))
	for id := range m.limits {
		m.exact[id] = true
	}
}

func sortedSet(s map[string]bool) []string {
	if len(s) == 0 {
		return nil
	}
	out := make([]string, 0, len(s))
	for id := range s {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// markAll makes every definition partial on d, with no exception.
func (d *meterDay) markAll() { d.PartialAll, d.Exact = true, nil }

// markUnclean records a run on d that did not end cleanly: every definition it metered best-effort
// is partial, and those in exact, metered write-ahead throughout, keep their coverage. Several such
// runs leave only the definitions every one of them metered write-ahead.
func (d *meterDay) markUnclean(exact []string) {
	if !d.PartialAll {
		d.PartialAll, d.Exact = true, slices.Clone(exact)
		return
	}
	kept := d.Exact[:0:0]
	for _, id := range d.Exact {
		if slices.Contains(exact, id) {
			kept = append(kept, id)
		}
	}
	d.Exact = kept
	if len(d.Exact) == 0 {
		d.Exact = nil
	}
}

// partialFor reports whether def's count on d is incomplete.
func (d *meterDay) partialFor(def string) bool {
	if dd := d.Defs[def]; dd != nil && dd.Partial {
		return true
	}
	return d.PartialAll && !slices.Contains(d.Exact, def)
}

// limitText is what the agent is told when a limited definition refuses a tool call. It names the
// server, the limit and when it resets; the reason decides the rest.
func limitText(name string, a meterAdmission) string {
	resets := "the next date"
	if !a.resets.IsZero() {
		resets = a.resets.Format("2006-01-02 15:04 MST") + " (" + a.resets.Location().String() + ")"
	}
	switch a.verdict {
	case meterAtLimit:
		return fmt.Sprintf("the MCP server %q allows %d tool calls per member a day, and today's are used; the call was not sent. The count resets at %s.", name, a.limit, resets)
	case meterPartialDay:
		return fmt.Sprintf("today's count of tool calls on the MCP server %q is incomplete, so its daily limit of %d calls per member refuses calls until %s; the call was not sent.", name, a.limit, resets)
	default:
		return fmt.Sprintf("this tool call on the MCP server %q could not be counted against its daily limit of %d calls per member, so it was not sent. Try again later; the limit resets at %s.", name, a.limit, resets)
	}
}
