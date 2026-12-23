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
//   - What a limited definition's admission rests on (its reservation, the entry that makes it
//     write-ahead) is synced to the disk before the call is sent, not only renamed into place.
//   - The limits are read from the tenant cache file itself, the file the relay resolves the
//     definition from; a read that fails (a missing file included) keeps what was adopted, is
//     tried again, and meanwhile the limit of the definition the relay resolved refuses.
//   - A limited definition admits no call while a POST the relay could not sort, admitted before
//     the limit was, is still open on the date: it may carry tool calls.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// limitSet is one adopted set of daily limits by definition id; a definition absent has none.
// revisions are the CP's revisions of every tenant definition the set came with.
type limitSet struct {
	limits    map[string]int64
	revisions map[string]int64
}

// limitsOf is the limits servers carry. Only an OAuth remote definition goes through the relay;
// acceptTenant has already dropped one whose limit does not validate.
func limitsOf(servers []ServerDef) *limitSet {
	s := &limitSet{limits: map[string]int64{}, revisions: map[string]int64{}}
	for _, d := range servers {
		s.revisions[d.ID] = d.Revision
		if d.DailyCallLimit > 0 && d.Auth == AuthOAuth && d.Transport == TransportHTTP {
			s.limits[d.ID] = d.DailyCallLimit
		}
	}
	return s
}

// limitsRead is the tenant cache file the limits were last read from: the cache is read again
// only once that file was replaced. The file itself is the one source, the relay's included: a
// copy published beside it could be published out of order by two writers. FetchTenant writes
// the file one answer at a time and never an older answer over a newer one.
var limitsRead struct {
	mu  sync.Mutex
	fi  os.FileInfo
	set *limitSet
}

// currentLimits is the set the tenant cache holds now, or nil when it cannot be read: the caller
// keeps what it adopted, and a read that failed is tried again at the next admission. A missing
// file is such a read: a tenant that stops distributing writes an empty set, so a cache that is
// gone says nothing about the limits.
func currentLimits() *limitSet {
	limitsRead.mu.Lock()
	defer limitsRead.mu.Unlock()
	f, err := os.Open(tenantCachePath())
	if err != nil {
		return nil
	}
	defer f.Close()
	// The identity is the open file's, so what is read below is exactly that version.
	fi, err := f.Stat()
	if err != nil {
		return nil
	}
	if p := limitsRead.fi; p != nil && os.SameFile(p, fi) && p.ModTime().Equal(fi.ModTime()) && p.Size() == fi.Size() {
		return limitsRead.set
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil
	}
	var c tenantCache
	if err := json.Unmarshal(b, &c); err != nil {
		return nil
	}
	limitsRead.fi, limitsRead.set = fi, limitsOf(c.Servers)
	return limitsRead.set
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
	// meterNoEntry: this run's entry is not on disk in the open date's record yet, so no call of
	// any definition is forwarded.
	meterNoEntry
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
// hint is the limit of the definition the relay resolved: it counts for a definition the adopted
// set does not limit while this admission could not read the tenant cache, and such a limit
// refuses, since nothing adopted makes it write-ahead.
func (m *meterStore) limitLocked(def, origin string, hint int64) int64 {
	if origin != OriginTenant {
		return 0
	}
	if n := m.limits[def]; n > 0 || !m.limitsUnread {
		return n
	}
	return max(hint, 0)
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
	if old := d.Defs[def]; old != nil && slices.Contains(slices.Collect(maps.Values(old.Open)), resvUnclassifiable) {
		// A POST the relay could not sort, admitted before the limit was, is still on its way:
		// it may carry tool calls, and once sent it makes the day partial.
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
// date's record. A definition whose entry could not be written is already in m.limits, refusing
// every call until the next open date (ADR 0149 decision 5), so a later adoption of the same set
// takes the fast path and reports it adopted: the limit is in force, the stricter way.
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
	if m.persistDurableLocked(d) {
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
	d.noteUnlogged()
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
	if a.verdict == meterNoEntry {
		return fmt.Sprintf("Agent Fleet cannot record tool calls on the MCP server %q right now (its call counter cannot be written), so metering is unavailable and the call was not sent. Try again later.", name)
	}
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

// meterFileSync and meterDirSync flush a written record and the directory entry that names it; vars
// so a test can make them fail.
var (
	meterFileSync = func(f *os.File) error { return f.Sync() }
	meterDirSync  = func(dir string) error {
		f, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer f.Close()
		return f.Sync()
	}
)

// dirSyncError is a writeFileDurable whose file was synced and renamed into place, and whose
// directory could not be synced.
type dirSyncError struct{ err error }

func (e dirSyncError) Error() string { return "syncing the directory: " + e.err.Error() }
func (e dirSyncError) Unwrap() error { return e.err }

// dirSyncUnsupported reports whether err is a writeFileDurable whose only failure is a file system
// that cannot sync a directory at all (some network and FUSE ones answer EINVAL): the content is
// on disk and renamed, and nothing stronger can be had there. A limited definition's reservation
// still counts it as a failure; the run entry and state.json, which main wrote without any sync,
// take it as written.
func dirSyncUnsupported(err error) bool {
	var d dirSyncError
	return errors.As(err, &d) && (errors.Is(d.err, syscall.EINVAL) || errors.Is(d.err, syscall.ENOTSUP))
}

// madeFrom is called before dir is made: the first directory on the way to it that exists, or
// before when that one is higher or dir is not missing.
func madeFrom(dir, before string) string {
	p := dir
	// The root of the path ("/", or "." for a relative one) is looked at too.
	for ; p != filepath.Dir(p); p = filepath.Dir(p) {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	if p == dir || (before != "" && len(before) <= len(p)) {
		return before
	}
	return p
}

// syncParents syncs the directories above dir, up to the Agent's data directory or to madeTop when
// that is higher. Syncing a file and its directory does not keep a directory just made: on some
// file systems a host reset loses it, contents included, until its parent is synced.
//
// madeTop is what existed when dir was made ("" when nothing was, or once synced): each directory
// from dir's parent up to it holds a new entry, and a failure there is returned. One the Agent may
// not open reads as a file system that cannot sync a directory (dirSyncUnsupported), so only a
// limited reservation is refused for it, as for one that cannot.
//
// The directories above hold entries that were there before. Their sync only covers what an earlier
// run or another writer of usage/ may have left, so it is best-effort: a failure there refuses
// nothing that was not refused before.
//
// Accepted limit (#6883): madeTop is held in memory only. A run that could not sync the parent of a
// directory it made is followed by one that sees an existing directory, so a sync that keeps
// failing there is then ignored. Remembering it would take a mark written before the directory is
// made, somewhere that may not exist yet either, for a failure that has to outlast a restart.
func syncParents(dir, madeTop string) error {
	top := paths.AgentDataDir()
	if madeTop != "" && len(madeTop) < len(top) {
		top = madeTop
	}
	made := madeTop != ""
	for p := filepath.Dir(dir); ; p = filepath.Dir(p) {
		if err := meterDirSync(p); err != nil && made {
			if errors.Is(err, os.ErrPermission) {
				return fmt.Errorf("%w: %v", syscall.ENOTSUP, err)
			}
			return err
		}
		if p == madeTop {
			made = false
		}
		if p == top || p == filepath.Dir(p) {
			return nil
		}
	}
}

// writeFileDurable is writeFileAtomic with the content synced before the rename and the directory
// after it, so a host reset cannot take back a write it reported.
func writeFileDurable(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".af-tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Chmod(mode)
	}
	if werr == nil {
		werr = meterFileSync(f)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := meterDirSync(filepath.Dir(path)); err != nil {
		return dirSyncError{err}
	}
	return nil
}
