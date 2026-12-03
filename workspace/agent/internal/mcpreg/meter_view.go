package mcpreg

// The member's own view of the tool-call counter and its detail log (ADR 0149 decision 3): every
// definition, user-registered and tenant alike, by date, and for one date by tool, caller and
// outcome with the rows themselves, newest first. The Control Plane relays it verbatim to the
// member who owns the workspace; it never stores it, logs its body or shows it to an admin, which
// is why tool names and session names may appear here and never in ReportTenantTotals.
//
// The view only reads. It holds the meter's lock only to copy the records still in memory (the
// open date, dates with open reservations, dates whose write failed), never across file I/O, so
// the relay never waits on a member reading their history.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// MeterView is the answer to GET /usage/mcp-calls: every date the counter holds a record for,
// newest first.
type MeterView struct {
	// Open is the open date; TimeZone the metering time zone its dates are in.
	Open     string         `json:"open"`
	TimeZone string         `json:"timeZone"`
	Days     []MeterViewDay `json:"days"`
}

// MeterViewDay is one date's record as the member sees it. A date the counter holds no record for
// is left out: it was not metered, or its record is gone, and the view never shows it as zero.
type MeterViewDay struct {
	Date string `json:"date"`
	// Closed: the open date has passed it and none of its reservations is open.
	Closed bool `json:"closed"`
	// Partial: a definition absent from Defs is partial on this date too, unless Exact names it.
	Partial bool           `json:"partial,omitempty"`
	Exact   []string       `json:"exact,omitempty"`
	Defs    []MeterViewDef `json:"defs"`
}

// MeterViewDef is one definition's counters on one date. Sent includes Assumed. LogOmitted counts
// counted calls the detail log has no row for. Unsettled counts the reservations still open
// (calls under way, or POSTs being sent that the relay could not sort).
type MeterViewDef struct {
	ID             string `json:"id"`
	Origin         string `json:"origin,omitempty"`
	Sent           int64  `json:"sent"`
	Assumed        int64  `json:"assumed,omitempty"`
	Unclassifiable int64  `json:"unclassifiable,omitempty"`
	Limited        int64  `json:"limited,omitempty"`
	LogOmitted     int64  `json:"logOmitted,omitempty"`
	Unsettled      int    `json:"unsettled,omitempty"`
	// Partial: the count may fall short for this definition on this date.
	Partial bool `json:"partial,omitempty"`
}

// MeterViewDate is the answer to GET /usage/mcp-calls/{date}: the date's record, its detail log
// grouped by definition, tool, caller and outcome, and one page of its rows, newest first.
type MeterViewDate struct {
	Date     string `json:"date"`
	Open     string `json:"open"`
	TimeZone string `json:"timeZone"`
	// Day is nil when the counter holds no record for the date.
	Day       *MeterViewDay    `json:"day"`
	Breakdown []MeterViewGroup `json:"breakdown"`
	// BreakdownOmitted counts the rows of groups left out past meterViewGroupsMax.
	BreakdownOmitted int `json:"breakdownOmitted,omitempty"`
	// LogRows is how many lines the date's log holds; a row's place among them is what Next and
	// the before parameter count.
	LogRows int           `json:"logRows"`
	Rows    []meterLogRow `json:"rows"`
	// Next is the before parameter of the next, older page; absent when there is none.
	Next *int `json:"next,omitempty"`
}

// MeterViewGroup is the rows of one definition, tool, caller and outcome on the date.
type MeterViewGroup struct {
	Def     string `json:"def"`
	Origin  string `json:"origin,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Folded  bool   `json:"folded,omitempty"`
	Caller  string `json:"caller,omitempty"`
	Session string `json:"session,omitempty"`
	Outcome string `json:"outcome"`
	Calls   int    `json:"calls"`
	Assumed int    `json:"assumed,omitempty"`
}

var (
	// meterViewRowsDefault and meterViewRowsMax bound one page of rows.
	meterViewRowsDefault = 100
	meterViewRowsMax     = 500
	// meterViewGroupsMax bounds the breakdown: the largest groups are kept.
	meterViewGroupsMax = 2000
	// meterViewSlots bounds the views reading at once, so a member's open tabs cannot pile reads
	// of up to meterLogMaxBytes each on the home volume.
	meterViewSlots = make(chan struct{}, 2)
)

// viewSlot takes a slot, or gives up when ctx ends first.
func viewSlot(ctx context.Context) (func(), error) {
	select {
	case meterViewSlots <- struct{}{}:
		return func() { <-meterViewSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// viewDay is d as the member sees it. passed says the open date is after d.
func (d *meterDay) viewDay(passed bool) MeterViewDay {
	vd := MeterViewDay{Date: d.Date, Closed: passed && !d.hasOpen(), Partial: d.PartialAll, Defs: []MeterViewDef{}}
	if d.PartialAll {
		vd.Exact = slices.Clone(d.Exact)
		slices.Sort(vd.Exact)
	}
	for id, dd := range d.Defs {
		vd.Defs = append(vd.Defs, MeterViewDef{
			ID: id, Origin: dd.Origin, Sent: dd.Sent, Assumed: dd.Assumed, Unclassifiable: dd.Unclassifiable,
			Limited: dd.Limited, LogOmitted: dd.LogOmitted, Unsettled: len(dd.Open),
			Partial: dd.Partial || (d.PartialAll && !slices.Contains(d.Exact, id)),
		})
	}
	sort.Slice(vd.Defs, func(i, j int) bool { return vd.Defs[i].ID < vd.Defs[j].ID })
	return vd
}

// viewSnapshot copies, under the lock, what the view needs from memory: the open date, the time
// zone and the records held there, as viewed. It reports false for a store that is not metering.
func (m *meterStore) viewSnapshot() (open, tz string, held map[string]MeterViewDay, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed {
		return "", "", nil, false
	}
	held = make(map[string]MeterViewDay, len(m.days))
	for date, d := range m.days {
		held[date] = d.viewDay(date < m.open)
	}
	return m.open, m.loc.String(), held, true
}

// viewRecord is date's record as viewed: the copy held in memory, else the file. A date whose
// record exists and cannot be read is shown from what this run holds of it, which the meter has
// marked partial; with nothing held it is left out (nil), like a date never metered.
func (m *meterStore) viewRecord(date, open string, held map[string]MeterViewDay) *MeterViewDay {
	if vd, ok := held[date]; ok {
		return &vd
	}
	d, err := meterReportRead(m, date)
	if err != nil {
		return nil
	}
	vd := d.viewDay(date < open)
	return &vd
}

// view is the member's overview: every date the counter holds a record for, newest first.
func (m *meterStore) view(ctx context.Context) (MeterView, error) {
	release, err := viewSlot(ctx)
	if err != nil {
		return MeterView{}, err
	}
	defer release()
	open, tz, held, ok := m.viewSnapshot()
	if !ok {
		return MeterView{}, errMeterOff
	}
	v := MeterView{Open: open, TimeZone: tz, Days: []MeterViewDay{}}
	window := dateAdd(open, -meterRetention)
	seen := map[string]bool{}
	for date := open; date != "" && date >= window; date = dateAdd(date, -1) {
		if err := ctx.Err(); err != nil {
			return MeterView{}, err
		}
		seen[date] = true
		if vd := m.viewRecord(date, open, held); vd != nil {
			v.Days = append(v.Days, *vd)
		}
	}
	// Dates kept in memory from before the window: owed ones, still waiting for a reservation.
	for date, vd := range held {
		if !seen[date] {
			v.Days = append(v.Days, vd)
		}
	}
	sort.Slice(v.Days, func(i, j int) bool { return v.Days[i].Date > v.Days[j].Date })
	return v, nil
}

// viewDate is one date in detail: its record, its detail log grouped, and up to limit of its rows
// before the line before (all of them when before < 0), newest first.
func (m *meterStore) viewDate(ctx context.Context, date string, limit, before int) (MeterViewDate, error) {
	release, err := viewSlot(ctx)
	if err != nil {
		return MeterViewDate{}, err
	}
	defer release()
	open, tz, held, ok := m.viewSnapshot()
	if !ok {
		return MeterViewDate{}, errMeterOff
	}
	v := MeterViewDate{Date: date, Open: open, TimeZone: tz, Breakdown: []MeterViewGroup{}, Rows: []meterLogRow{}}
	v.Day = m.viewRecord(date, open, held)
	lines, err := m.readLogLines(date)
	if err != nil {
		return MeterViewDate{}, err
	}
	if err := ctx.Err(); err != nil {
		return MeterViewDate{}, err
	}
	v.LogRows = len(lines)
	rows := make([]meterLogRow, len(lines))
	valid := make([]bool, len(lines))
	for i, line := range lines {
		rows[i], valid[i] = viewRow(line, date)
	}
	v.Breakdown, v.BreakdownOmitted = groupRows(rows, valid)
	end := len(lines)
	if before >= 0 && before < end {
		end = before
	}
	i := end - 1
	for ; i >= 0 && len(v.Rows) < limit; i-- {
		if valid[i] {
			v.Rows = append(v.Rows, rows[i])
		}
	}
	// Skip what is left that is not a row, so a last page says so rather than pointing at nothing.
	for i >= 0 && !valid[i] {
		i--
	}
	if i >= 0 {
		next := i + 1
		v.Next = &next
	}
	return v, nil
}

// viewRow decodes one line of date's log as a row the view may show: a line that is not a row of
// that date is skipped. Names are bounded again, since the file is the member's own to edit.
func viewRow(line []byte, date string) (meterLogRow, bool) {
	var r meterLogRow
	if json.Unmarshal(line, &r) != nil || r.Date != date || r.Def == "" || r.Outcome == "" {
		return meterLogRow{}, false
	}
	r.Def = boundToolName(r.Def)
	r.Tool = boundToolName(r.Tool)
	r.Session = boundToolName(r.Session)
	r.Outcome = boundToolName(r.Outcome)
	r.Caller = boundToolName(r.Caller)
	r.Origin = boundToolName(r.Origin)
	return r, true
}

// groupRows counts the valid rows by definition, tool, caller and outcome, largest group first,
// and keeps at most meterViewGroupsMax groups; it reports how many rows the groups left out held.
func groupRows(rows []meterLogRow, valid []bool) ([]MeterViewGroup, int) {
	type key struct {
		def, origin, tool, caller, session, outcome string
		folded                                      bool
	}
	idx := map[key]int{}
	groups := []MeterViewGroup{}
	for i, r := range rows {
		if !valid[i] {
			continue
		}
		k := key{r.Def, r.Origin, r.Tool, r.Caller, r.Session, r.Outcome, r.Folded}
		n, ok := idx[k]
		if !ok {
			n = len(groups)
			idx[k] = n
			groups = append(groups, MeterViewGroup{Def: r.Def, Origin: r.Origin, Tool: r.Tool, Folded: r.Folded, Caller: r.Caller, Session: r.Session, Outcome: r.Outcome})
		}
		groups[n].Calls++
		if r.Assumed {
			groups[n].Assumed++
		}
	}
	sort.SliceStable(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if a.Calls != b.Calls {
			return a.Calls > b.Calls
		}
		return groupLess(a, b)
	})
	omitted := 0
	if len(groups) > meterViewGroupsMax {
		for _, g := range groups[meterViewGroupsMax:] {
			omitted += g.Calls
		}
		groups = groups[:meterViewGroupsMax]
	}
	return groups, omitted
}

func groupLess(a, b MeterViewGroup) bool {
	for _, p := range [][2]string{{a.Def, b.Def}, {a.Tool, b.Tool}, {a.Caller, b.Caller}, {a.Session, b.Session}, {a.Outcome, b.Outcome}, {a.Origin, b.Origin}} {
		if p[0] != p[1] {
			return p[0] < p[1]
		}
	}
	return !a.Folded && b.Folded
}

// readLogLines reads date's detail log, up to meterLogMaxBytes, as its complete lines: a last line
// without its line break is a row still being written. A date with no log has no lines. Like the
// writer, it follows no link and opens nothing but a regular file, without blocking on a FIFO; it
// never makes the directory or the file.
func (m *meterStore) readLogLines(date string) ([][]byte, error) {
	dfd, err := unix.Open(m.logDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer unix.Close(dfd)
	name := date + ".jsonl"
	fd, err := unix.Openat(dfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), filepath.Join(m.logDir, name))
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, errors.New(name + " is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, meterLogMaxBytes))
	if err != nil {
		return nil, err
	}
	var lines [][]byte
	for {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return lines, nil
		}
		lines = append(lines, b[:i])
		b = b[i+1:]
	}
}

// HandleMeterView (GET /usage/mcp-calls) serves the member's overview. Relayed verbatim by the CP
// as GET /api/usage/mcp-calls.
func HandleMeterView(w http.ResponseWriter, r *http.Request) {
	m := meterCur.Load()
	if m == nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", errMeterOff.Error())
		return
	}
	v, err := m.view(r.Context())
	if err != nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

// HandleMeterViewDate (GET /usage/mcp-calls/{date}?limit=&before=) serves one date in detail.
// Relayed verbatim by the CP as GET /api/usage/mcp-calls/{date}.
func HandleMeterViewDate(w http.ResponseWriter, r *http.Request) {
	date := r.PathValue("date")
	if !validDate(date) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "the date must be YYYY-MM-DD")
		return
	}
	q := r.URL.Query()
	limit := meterViewRowsDefault
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "limit must be a positive number")
			return
		}
		limit = min(n, meterViewRowsMax)
	}
	before := -1
	if s := q.Get("before"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "before must be a line number from next")
			return
		}
		before = n
	}
	m := meterCur.Load()
	if m == nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", errMeterOff.Error())
		return
	}
	v, err := m.viewDate(r.Context(), date, limit, before)
	if err != nil {
		if errors.Is(err, errMeterOff) || r.Context().Err() != nil {
			httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", err.Error())
			return
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "log_unreadable", "the detail log of "+date+" could not be read")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}
