package mcpreg

// The member's own view of the tool-call counter and its detail log (ADR 0149 decision 3): every
// definition, user-registered and tenant alike, by date, and for one date by tool, caller and
// outcome with the rows themselves, last written first. The Control Plane relays it verbatim to the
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
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"time"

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
	// Unreadable: the record exists and the view could not read it (the meter marks such a date
	// partial once it writes it again); nothing else is known of the date here.
	Unreadable bool `json:"unreadable,omitempty"`
	// Closed: the open date has passed it and none of its reservations is open.
	Closed bool `json:"closed"`
	// Partial: a definition absent from Defs is partial on this date too, unless Exact names it.
	Partial bool     `json:"partial,omitempty"`
	Exact   []string `json:"exact,omitempty"`
	// LogInexact: for a definition on this date, the detail log's rows plus LogOmitted may not add
	// up to Sent. A run counted on it without ending with every row made or counted as left out (it
	// died, stopped with rows still queued, or was an older version), the record held counts before
	// any run entry, the date is Partial (its record may have been lost while its log was not), or
	// it is past the retention window (its log is deleted). Rows the running Agent is still writing
	// do not make a date inexact. The date view also reads the log and sets it when the rows no
	// longer add up (a log deleted or replaced after the stop that vouched for it); the overview
	// reads no log and cannot.
	LogInexact bool           `json:"logInexact,omitempty"`
	Defs       []MeterViewDef `json:"defs"`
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
// grouped by definition, tool, caller and outcome, and one page of its rows. Rows come in the
// reverse of the order the log holds them, the last written first; that is close to, and not
// always the same as, the reverse of their end times, since a row is written apart from the call.
type MeterViewDate struct {
	Date     string `json:"date"`
	Open     string `json:"open"`
	TimeZone string `json:"timeZone"`
	// Day is nil when the counter holds no record for the date.
	Day       *MeterViewDay    `json:"day"`
	Breakdown []MeterViewGroup `json:"breakdown"`
	// BreakdownOmitted counts the rows of groups left out past meterViewGroupsMax.
	BreakdownOmitted int `json:"breakdownOmitted,omitempty"`
	// LogRows is how many lines of the date's log were read; a row's place among them is what
	// Next and the before parameter count. LogIncomplete: the log is larger than any writer makes,
	// and only its beginning was read.
	LogRows       int           `json:"logRows"`
	LogIncomplete bool          `json:"logIncomplete,omitempty"`
	Rows          []meterLogRow `json:"rows"`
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
	// meterViewRecordMax bounds a record the view reads; a larger one is shown as unreadable.
	meterViewRecordMax = int64(8 << 20)
	// meterViewSlots bounds the views reading at once, so a member's open tabs cannot pile reads
	// of up to meterLogMaxBytes each on the home volume. A slot is held until its reads end;
	// meterViewWait bounds how long a view waits for one, so a volume that stopped answering
	// does not pile waiting requests up behind it.
	meterViewSlots = make(chan struct{}, 2)
	meterViewWait  = 5 * time.Second
)

// errMeterViewBusy is a view asked while every slot is still reading.
var errMeterViewBusy = errors.New("other MCP call views are still being read")

// viewSlot takes a slot, or gives up after meterViewWait or when ctx ends first.
func viewSlot(ctx context.Context) (func(), error) {
	t := time.NewTimer(meterViewWait)
	defer t.Stop()
	select {
	case meterViewSlots <- struct{}{}:
		return func() { <-meterViewSlots }, nil
	case <-t.C:
		return nil, errMeterViewBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// viewDay is d as the member sees it on the open date open; live is the run of the store viewing
// it.
func (d *meterDay) viewDay(open, live string) MeterViewDay {
	vd := MeterViewDay{Date: d.Date, Closed: d.Date < open && !d.hasOpen(), Partial: d.PartialAll, LogInexact: d.logInexact(open, live), Defs: []MeterViewDef{}}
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
// zone, the records held there, as viewed, and the calls on date still owed a row or a
// LogOmitted (owedRows). All under one lock, so a held record and owed name the same calls. It
// reports false for a store that is not metering.
func (m *meterStore) viewSnapshot(date string) (open, tz string, held map[string]MeterViewDay, owed map[string]int64, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sealed {
		return "", "", nil, nil, false
	}
	owed = m.owedRows(date)
	held = make(map[string]MeterViewDay, len(m.days))
	for date, d := range m.days {
		if m.unread[date] {
			// The held record is only what this run added; the original cannot be read now.
			held[date] = MeterViewDay{Date: date, Unreadable: true, Defs: []MeterViewDef{}}
			continue
		}
		held[date] = d.viewDay(m.open, m.run)
	}
	return m.open, m.loc.String(), held, owed, true
}

// owedRows counts, by definition as a row names it, the calls on date that are counted and have
// neither their row nor their LogOmitted yet: pending, or left out by a full queue.
func (m *meterStore) owedRows(date string) map[string]int64 {
	m.pendMu.Lock()
	defer m.pendMu.Unlock()
	owed := map[string]int64{}
	for _, calls := range []map[pendingKey]*pendingRows{m.pending, m.leftOut} {
		for k, p := range calls {
			if k.date == date {
				owed[boundToolName(k.def)] += p.n
			}
		}
	}
	return owed
}

// rowsDiffer reports whether rows, the rows read from day's log by definition, cannot add up to
// day's counts. day and owed must be no newer than the read, so that rows appended since only add
// to rows: a shortfall counts at any time, a surplus only once no row can be appended any more
// (the date closed with nothing owed).
func rowsDiffer(day *MeterViewDay, rows, owed map[string]int64) bool {
	want := map[string]int64{}
	for _, d := range day.Defs {
		want[boundToolName(d.ID)] += d.Sent - d.LogOmitted
	}
	for def, n := range want {
		if rows[def] < n-owed[def] {
			return true
		}
	}
	if !day.Closed || len(owed) > 0 {
		return false
	}
	for def, n := range rows {
		if n > want[def] {
			return true
		}
	}
	return false
}

// logInexact reports whether d's detail log may not add up to its counts (MeterViewDay.LogInexact)
// on the open date open. live is the run still metering: until its end mark it is taken at its
// word, since every row it owes is under way or counted as left out when it stops.
func (d *meterDay) logInexact(open, live string) bool {
	// A date past the retention window has its log deleted while a reservation still keeps its
	// record (an owed date).
	if d.PartialAll || d.Date < dateAdd(open, -meterRetention) {
		return true
	}
	if d.unlogged() {
		return true
	}
	for _, r := range d.Runs {
		if !r.Logged && (r.ID != live || r.Ended) {
			return true
		}
	}
	return false
}

// meterViewRead reads a record for the view, outside the meter's lock. A var so a test can hold
// it.
var meterViewRead = func(m *meterStore, date string) (*meterDay, error) { return m.readDayForView(date) }

// readDayForView reads date's record the way the log is read: through the counter's directory
// without following a link, a regular file only, never blocking on a FIFO, at most
// meterViewRecordMax bytes. A missing record is os.ErrNotExist.
func (m *meterStore) readDayForView(date string) (*meterDay, error) {
	b, _, err := readRegularAt(m.dir, date+".json", meterViewRecordMax)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > meterViewRecordMax {
		return nil, errors.New("the record is larger than the view reads")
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

// errViewDir is a directory the view could not open for another reason than its absence: no
// date in it can be told apart from a date never metered, so the view fails rather than guess.
var errViewDir = errors.New("the MCP call directory could not be opened")

// readRegularAt reads up to max+1 bytes of name in dir, following no link in either, refusing
// anything but a regular file and never blocking on a FIFO or making anything. A missing
// directory or file is os.ErrNotExist, a directory that cannot be opened otherwise errViewDir. It
// returns the file's stat as opened, too.
func readRegularAt(dir, name string, max int64) ([]byte, unix.Stat_t, error) {
	var st unix.Stat_t
	dfd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, st, err
	}
	if err != nil {
		return nil, st, fmt.Errorf("%w: %v", errViewDir, err)
	}
	defer unix.Close(dfd)
	fd, err := unix.Openat(dfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil && !errors.Is(err, unix.ENOENT) {
		// The file is unreadable only once it is known to be there: a directory whose names
		// cannot be looked up (no search permission) cannot tell a date from one never metered.
		var lst unix.Stat_t
		switch serr := unix.Fstatat(dfd, name, &lst, unix.AT_SYMLINK_NOFOLLOW); {
		case errors.Is(serr, unix.ENOENT):
			err = serr
		case serr != nil:
			err = fmt.Errorf("%w: %v", errViewDir, serr)
		}
	}
	if err != nil {
		return nil, st, err
	}
	f := os.NewFile(uintptr(fd), filepath.Join(dir, name))
	defer f.Close()
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, st, errors.New(name + " is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	return b, st, err
}

// viewRecord is date's record as viewed: the copy held in memory, else the file. A date with no
// record is nil, like a date never metered. A record that exists and cannot be read is shown as
// unreadable, never left out: the date was metered. A directory that cannot be opened fails the
// view (errViewDir): whether the date has a record is not known.
func (m *meterStore) viewRecord(date, open string, held map[string]MeterViewDay) (*MeterViewDay, error) {
	if vd, ok := held[date]; ok {
		return &vd, nil
	}
	d, err := meterViewRead(m, date)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case errors.Is(err, errViewDir):
		return nil, err
	case err != nil:
		return &MeterViewDay{Date: date, Unreadable: true, Defs: []MeterViewDef{}}, nil
	}
	vd := d.viewDay(open, m.run)
	return &vd, nil
}

// view is the member's overview: every date the counter holds a record for, newest first.
func (m *meterStore) view(ctx context.Context) (MeterView, error) {
	release, err := viewSlot(ctx)
	if err != nil {
		return MeterView{}, err
	}
	defer release()
	open, tz, held, _, ok := m.viewSnapshot("")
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
		vd, err := m.viewRecord(date, open, held)
		if err != nil {
			return MeterView{}, err
		}
		if vd != nil {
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
// on lines before the line before (every line when before < 0), last written first.
func (m *meterStore) viewDate(ctx context.Context, date string, limit, before int) (MeterViewDate, error) {
	release, err := viewSlot(ctx)
	if err != nil {
		return MeterViewDate{}, err
	}
	defer release()
	open, tz, held, owed, ok := m.viewSnapshot(date)
	if !ok {
		return MeterViewDate{}, errMeterOff
	}
	v := MeterViewDate{Date: date, Open: open, TimeZone: tz, Breakdown: []MeterViewGroup{}, Rows: []meterLogRow{}}
	if v.Day, err = m.viewRecord(date, open, held); err != nil {
		return MeterViewDate{}, err
	}
	b, size, err := m.readLogForView(date)
	if err != nil {
		return MeterViewDate{}, err
	}
	if err := ctx.Err(); err != nil {
		return MeterViewDate{}, err
	}
	if size > meterLogMaxBytes || int64(len(b)) > meterLogMaxBytes {
		v.LogIncomplete = true
		b = b[:min(int64(len(b)), meterLogMaxBytes)]
	}
	rows := scanLog(&v, b, date, limit, before)
	// A date past the snapshot's open one may have gained counts and rows since owed was taken.
	if v.Day != nil && !v.Day.Unreadable && date <= open && rowsDiffer(v.Day, rows, owed) {
		v.Day.LogInexact = true
	}
	return v, nil
}

// viewReadLog reads a log file for the view; a test holds it around the read.
var viewReadLog = readRegularAt

// meterViewLogTries bounds the reads of one log that appends keep overtaking. Each read is bounded
// by meterLogMaxBytes, so one view reads at most meterViewLogTries times that.
const meterViewLogTries = 3

// readLogForView reads date's log up to what is written for good, and its size as opened. The
// state this run published for the file (logCommit) is taken before the read and again after it:
//   - the same file in the same epoch, and an append in flight or a line not taken back (cut), or
//     any change during the read: only the bytes before the size taken first are rows for good,
//     and they are kept;
//   - unchanged and naming another file or none: no append of this run touched the file read, and
//     it is read whole (a file put in place of the day's log, or one the member wrote to);
//   - changed otherwise (another file, none, or a new epoch: the writer found the file not as it
//     left it, so the size taken first no longer bounds rows for good): read again,
//     meterViewLogTries times at most, then the view is busy.
func (m *meterStore) readLogForView(date string) ([]byte, int64, error) {
	for range meterViewLogTries {
		c1, ok1 := m.logCommitOf(date)
		b, st, err := viewReadLog(m.logDir, date+".jsonl", meterLogMaxBytes)
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
		c2, ok2 := m.logCommitOf(date)
		same := ok1 && ok2 && c1.dev == uint64(st.Dev) && c1.ino == st.Ino && c1.epoch == c2.epoch
		changed := ok1 != ok2 || c1 != c2
		if same && (c1.cut || changed) {
			return b[:min(int64(len(b)), c1.size)], st.Size, nil
		}
		if !changed {
			return b, st.Size, nil
		}
	}
	return nil, 0, errMeterViewBusy
}

// scanLog reads the complete lines of a date's log into v in one pass, holding no line and no row
// beyond the page and the groups: a line is a row of that date or skipped, a last line without
// its line break is a row still being written, and past meterLogMaxRows rows, more than any
// writer makes, the rest is not read (LogIncomplete). It returns the rows read by definition,
// whatever the page and the groups kept.
func scanLog(v *MeterViewDate, b []byte, date string, limit, before int) map[string]int64 {
	byDef := map[string]int64{}
	type key struct {
		def, origin, tool, caller, session, outcome string
		folded                                      bool
	}
	idx := map[key]int{}
	ring := make([]meterLogRow, limit)
	head, held := 0, 0
	evicted := -1 // the line of the last row pushed out of the page
	ringLine := make([]int, limit)
	rows, line := 0, 0
	for ; ; line++ {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			break
		}
		text := b[:i]
		b = b[i+1:]
		r, ok := viewRow(text, date)
		if !ok {
			continue
		}
		if rows++; rows > meterLogMaxRows {
			v.LogIncomplete = true
			break
		}
		byDef[r.Def]++
		k := key{r.Def, r.Origin, r.Tool, r.Caller, r.Session, r.Outcome, r.Folded}
		n, seen := idx[k]
		if !seen {
			n = len(v.Breakdown)
			idx[k] = n
			v.Breakdown = append(v.Breakdown, MeterViewGroup{Def: r.Def, Origin: r.Origin, Tool: r.Tool, Folded: r.Folded, Caller: r.Caller, Session: r.Session, Outcome: r.Outcome})
		}
		v.Breakdown[n].Calls++
		if r.Assumed {
			v.Breakdown[n].Assumed++
		}
		if before >= 0 && line >= before {
			continue
		}
		slot := (head + held) % limit
		if held == limit {
			evicted = ringLine[head]
			slot = head
			head = (head + 1) % limit
		} else {
			held++
		}
		ring[slot], ringLine[slot] = r, line
	}
	v.LogRows = line
	for j := held - 1; j >= 0; j-- {
		v.Rows = append(v.Rows, ring[(head+j)%limit])
	}
	if evicted >= 0 {
		next := evicted + 1
		v.Next = &next
	}
	v.Breakdown, v.BreakdownOmitted = largestGroups(v.Breakdown)
	return byDef
}

// viewRow decodes one line of date's log as a row the view may show: a line that is not a row of
// that date is skipped. Names are bounded again, since the file is the member's own to edit.
func viewRow(line []byte, date string) (meterLogRow, bool) {
	var r meterLogRow
	if len(line) == 0 || json.Unmarshal(line, &r) != nil || r.Date != date || r.Def == "" || r.Outcome == "" {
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

// largestGroups keeps the meterViewGroupsMax largest groups, largest first, and reports how many
// rows the groups left out held.
func largestGroups(groups []MeterViewGroup) ([]MeterViewGroup, int) {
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
		writeViewErr(w, err)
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
		writeViewErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

// writeViewErr answers a view that failed: the counter is not running, every slot is still
// reading, or the caller went away (503, tried again later), else the log could not be read.
func writeViewErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errMeterOff):
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meter_off", err.Error())
	case errors.Is(err, errMeterViewBusy), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		httpx.WriteErr(w, http.StatusServiceUnavailable, "busy", err.Error())
	default:
		httpx.WriteErr(w, http.StatusInternalServerError, "unreadable", "the MCP call records could not be read")
	}
}
