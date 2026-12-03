package mcpreg

// What the Control Plane collects from the counter (ADR 0149 decision 4): per date and tenant
// definition, the sent tool calls (assumed ones among them) and the calls refused by the limit,
// with each date's closure and coverage. Nothing about user-registered definitions, tool names,
// callers or outcomes leaves the workspace, and open reservations are never reported.
//
// The CP pulls with a cursor this run hands out: the earliest date it may still change. Every
// date before it is closed and stays as reported until the next run starts, which may mark an
// older date partial while recovering what the last run left. So a cursor is only honoured by the
// run that gave it; a pull naming another run gets the whole retention window again. Closure and
// the cursor follow tenant definitions' reservations only.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"sort"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// MeterReport is the answer to the CP's collection pull.
type MeterReport struct {
	// Run names this Agent run; the CP hands it back with the cursor.
	Run string `json:"run"`
	// Open is the open date: the earliest date a new tool call may be admitted under.
	Open string `json:"open"`
	// Cursor is the earliest date this run may still change; the next pull starts there.
	Cursor string           `json:"cursor"`
	Days   []MeterReportDay `json:"days"`
	// Adopted are the CP revisions of the tenant definitions in the set the meter has adopted
	// (ADR 0149 decision 5): a limit applies from the revision that carries it. Absent while the
	// meter has adopted no set (the tenant cache could not be read since it started).
	Adopted []MeterAdopted `json:"adopted,omitempty"`
}

// MeterAdopted is one tenant definition's revision in the adopted set.
type MeterAdopted struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

// MeterReportDay is one date the counter holds a record for. A date it holds no record for is
// left out, so the CP can tell "not collected" from zero.
type MeterReportDay struct {
	Date string `json:"date"`
	// Closed: the open date has passed it and none of its reservations is open. Only moves from
	// false to true.
	Closed bool `json:"closed"`
	// Partial: every tenant definition is partial on this date, those absent from Defs included,
	// except those in Exact. Only moves from false to true.
	Partial bool `json:"partial"`
	// Exact are the definitions Partial leaves out: every run that left the date unclean metered
	// them write-ahead under a daily limit, so their counts are complete. Only shrinks; empty
	// whenever Partial is false. A CP that predates it reads every definition as partial.
	Exact []string         `json:"exact,omitempty"`
	Defs  []MeterReportDef `json:"defs"`
}

// MeterReportDef is one tenant definition's totals on one date. Sent includes Assumed, and both
// only grow.
type MeterReportDef struct {
	ID      string `json:"id"`
	Sent    int64  `json:"sent"`
	Assumed int64  `json:"assumed"`
	Limited int64  `json:"limited"`
	Partial bool   `json:"partial"`
}

// errMeterOff is a report asked of an Agent whose relay is not metering (not started yet, or
// stopping): the CP tries again later.
var errMeterOff = errors.New("the MCP call counter is not running")

// ReportTenantTotals reports the tenant definitions' totals for the dates from since to the open
// date. since "" or given by another run than this one means the whole retention window.
func ReportTenantTotals(ctx context.Context, run, since string) (MeterReport, error) {
	m := meterCur.Load()
	if m == nil {
		return MeterReport{}, errMeterOff
	}
	return m.report(ctx, run, since)
}

// meterReportRead reads a closed date's record for a report, outside the meter's lock. A var so a
// test can hold it.
var meterReportRead = func(m *meterStore, date string) (*meterDay, error) { return m.readDay(date) }

// meterReportSlot lets one report run at a time: a read stuck on the home volume must not have
// every later pull start another one behind it.
var meterReportSlot = make(chan struct{}, 1)

// errMeterBusy is a report asked while another is still reading.
var errMeterBusy = errors.New("another MCP call report is still being read")

// meterOwedMax bounds the owed dates one report carries, so with the window's 91 dates a report
// stays within what the CP accepts (200 dates) however many dates are owed.
const meterOwedMax = 64

// report answers without any file I/O under the meter's lock, so the relay never waits on it: under
// the lock it takes what can still change (the records held in memory: the open date, dates with
// open reservations, dates whose write failed) and the list of dates to read. The records only on
// disk are closed dates no write of this run touches again, and are read after the lock is
// released. It neither flushes, recovers nor advances the open date: the ticker does that.
//
// A date that left the window with a tenant reservation still open (its upstream has not answered
// for longer than the window) is owed (oweLocked): it is reported apart from the window, at most
// meterOwedMax of them per report, and does not hold the cursor, so the window's dates keep being
// collected however long it stays open and however many there are. It stays owed, across restarts
// too (meterDay.Owed), until the CP confirms it stored the final state (applyCollected).
func (m *meterStore) report(ctx context.Context, run, since string) (MeterReport, error) {
	if err := ctx.Err(); err != nil {
		return MeterReport{}, err
	}
	select {
	case meterReportSlot <- struct{}{}:
		defer func() { <-meterReportSlot }()
	default:
		return MeterReport{}, errMeterBusy
	}
	m.mu.Lock()
	if m.sealed {
		m.mu.Unlock()
		return MeterReport{}, errMeterOff
	}
	window := dateAdd(m.open, -meterRetention)
	from := window
	if run == m.run && validDate(since) && since > window {
		from = since
	}
	rep := MeterReport{Run: m.run, Open: m.open, Cursor: m.open, Days: []MeterReportDay{}, Adopted: m.adoptedLocked()}
	if m.needRecover {
		// The last run's records are not all recovered yet: any date may still turn partial.
		rep.Cursor = min(rep.Cursor, window)
	}
	rep.Days = append(rep.Days, m.owedReportLocked()...)
	for date := range m.resend {
		switch {
		case date < window:
			delete(m.resend, date)
		case date >= from:
			delete(m.resend, date) // this report carries it
		default:
			rep.Cursor = min(rep.Cursor, date)
		}
	}
	var onDisk []string
	for date := from; date != "" && date <= m.open; date = dateAdd(date, 1) {
		if m.unread[date] {
			// Its record holds only what this run added; the date waits for the original.
			rep.Cursor = min(rep.Cursor, date)
			continue
		}
		if d := m.days[date]; d != nil {
			rd := d.reportTenant(date < m.open)
			if !rd.Closed {
				rep.Cursor = min(rep.Cursor, date)
			}
			rep.Days = append(rep.Days, rd)
			continue
		}
		onDisk = append(onDisk, date)
	}
	m.mu.Unlock()

	for _, date := range onDisk {
		if err := ctx.Err(); err != nil {
			return MeterReport{}, err
		}
		d, err := meterReportRead(m, date)
		if err != nil {
			// Missing: never metered, or lost and marked partial at start. Unreadable: the next
			// write moves it aside and marks it partial; the cursor holds it until then.
			if !errors.Is(err, os.ErrNotExist) {
				rep.Cursor = min(rep.Cursor, date)
			}
			continue
		}
		rd := d.reportTenant(date < rep.Open)
		if !rd.Closed {
			rep.Cursor = min(rep.Cursor, date)
		}
		rep.Days = append(rep.Days, rd)
	}
	if err := ctx.Err(); err != nil {
		return MeterReport{}, err
	}
	sort.Slice(rep.Days, func(i, j int) bool { return rep.Days[i].Date < rep.Days[j].Date })
	return rep, nil
}

// tenantOpen reports an open reservation of a tenant definition. Only those keep a date open in a
// report: a user-registered definition's call must not show through the closure (ADR 0149
// decision 4).
func (d *meterDay) tenantOpen() bool {
	for _, dd := range d.Defs {
		if dd.Origin == OriginTenant && len(dd.Open) > 0 {
			return true
		}
	}
	return false
}

// reportTenant is d as reported: its tenant definitions only. passed says the open date is after d.
func (d *meterDay) reportTenant(passed bool) MeterReportDay {
	rd := MeterReportDay{Date: d.Date, Closed: passed && !d.tenantOpen(), Partial: d.PartialAll, Defs: []MeterReportDef{}}
	if d.PartialAll && len(d.Exact) > 0 {
		rd.Exact = slices.Clone(d.Exact)
	}
	for id, dd := range d.Defs {
		if dd.Origin != OriginTenant {
			continue
		}
		rd.Defs = append(rd.Defs, MeterReportDef{ID: id, Sent: dd.Sent, Assumed: dd.Assumed, Limited: dd.Limited, Partial: dd.Partial})
	}
	sort.Slice(rd.Defs, func(i, j int) bool { return rd.Defs[i].ID < rd.Defs[j].ID })
	return rd
}

// HandleMeterReport (GET /workspace/mcp-calls?run=&since=) serves ReportTenantTotals to the CP's
// collection job. CP-only, like /workspace/usage-windows: it needs no entry in the Console's REST
// proxy allowlist.
func HandleMeterReport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	since := q.Get("since")
	if since != "" && !validDate(since) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "since must be a date (YYYY-MM-DD)")
		return
	}
	rep, err := ReportTenantTotals(r.Context(), q.Get("run"), since)
	if err != nil {
		// The CP tries again on its next pull: the counter is not running, another report is
		// still reading, or the caller went away.
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

// adoptedLocked is the revisions of the adopted set, by id; nil while none is adopted.
func (m *meterStore) adoptedLocked() []MeterAdopted {
	if m.adopted == nil {
		return nil
	}
	out := make([]MeterAdopted, 0, len(m.adopted.revisions))
	for id, rev := range m.adopted.revisions {
		out = append(out, MeterAdopted{ID: id, Revision: rev})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// owedReportLocked is the owed dates one report carries: the closed ones first, those the CP has
// not confirmed before those it has, then least reported first, so each final state goes out in
// turn however many are owed and one whose pulls failed keeps its place; then the open ones,
// oldest first.
func (m *meterStore) owedReportLocked() []MeterReportDay {
	window := dateAdd(m.open, -meterRetention)
	dates := make([]string, 0, len(m.owed))
	for date := range m.owed {
		// Still in the window: reported there, once, until the tick moves it out. One whose
		// original record is not read yet waits for it, as in the window (m.unread).
		if date < window && m.days[date] != nil && !m.unread[date] {
			dates = append(dates, date)
		}
	}
	sort.Slice(dates, func(i, j int) bool {
		a, b := m.owed[dates[i]], m.owed[dates[j]]
		if (a.closed != "") != (b.closed != "") {
			return a.closed != ""
		}
		if a.confirmed != b.confirmed {
			return !a.confirmed
		}
		if a.reported != b.reported {
			return a.reported < b.reported
		}
		return dates[i] < dates[j]
	})
	dates = dates[:min(len(dates), meterOwedMax)]
	out := make([]MeterReportDay, 0, len(dates))
	for _, date := range dates {
		rd := m.days[date].reportTenant(true)
		if rd.Closed {
			m.owed[date].reported++
		}
		out = append(out, rd)
	}
	return out
}
