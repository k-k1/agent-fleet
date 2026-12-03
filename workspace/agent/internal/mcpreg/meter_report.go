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
}

// MeterReportDay is one date the counter holds a record for. A date it holds no record for is
// left out, so the CP can tell "not collected" from zero.
type MeterReportDay struct {
	Date string `json:"date"`
	// Closed: the open date has passed it and none of its reservations is open. Only moves from
	// false to true.
	Closed bool `json:"closed"`
	// Partial: every tenant definition is partial on this date, those absent from Defs included.
	// Only moves from false to true.
	Partial bool             `json:"partial"`
	Defs    []MeterReportDef `json:"defs"`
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
// date. since "" or given by another run than this one means the whole retention window. A since
// this run handed out is honoured even when it has fallen behind the window: that date waited for
// a reservation, and its final state is still owed.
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

// report answers in two steps so the relay never waits on it: under the lock it takes what can
// still change (the records held in memory: the open date, dates with open reservations, dates
// whose write failed) and the list of dates to read; the records only on disk are closed dates no
// write of this run touches again, and are read after the lock is released.
func (m *meterStore) report(ctx context.Context, run, since string) (MeterReport, error) {
	m.mu.Lock()
	if m.sealed {
		m.mu.Unlock()
		return MeterReport{}, errMeterOff
	}
	if !m.stopped {
		// As the ticker does: the closure of yesterday must not wait for its next wake.
		m.flushDirtyLocked()
		m.advanceLocked()
	}
	window := dateAdd(m.open, -meterRetention)
	from := window
	if run == m.run && validDate(since) && (since >= window || (m.floor != "" && since >= m.floor)) {
		from = since
	}
	rep := MeterReport{Run: m.run, Open: m.open, Cursor: m.open, Days: []MeterReportDay{}}
	if m.needRecover {
		// The last run's records are not all recovered yet: any date may still turn partial.
		rep.Cursor = min(rep.Cursor, window)
	}
	// A date before from with an open reservation of a tenant definition (one older than the
	// window) is still reported, so it is never dropped while it can change.
	for date, d := range m.days {
		if date < from && d.tenantOpen() {
			rep.Days = append(rep.Days, d.reportTenant(false))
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
	sort.Slice(rep.Days, func(i, j int) bool { return rep.Days[i].Date < rep.Days[j].Date })

	m.mu.Lock()
	// Records from the cursor on are kept past the retention window until a later report moves
	// it, so a final state the CP has not collected yet is not pruned first.
	m.floor = rep.Cursor
	m.mu.Unlock()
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
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}
