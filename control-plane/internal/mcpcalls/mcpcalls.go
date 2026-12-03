// Package mcpcalls is the Control Plane's collection of MCP tool-call totals (ADR 0149
// decision 4, issue #5630): what it accepts from an Agent's counter, how a pull folds it into
// the store, and the shape it serves to a tenant administrator. The parts that need the manager
// (the sampler, the pulls around Stop and Start, the HTTP handler) are in package main's
// usage_history.go.
//
// Each member's Agent counts the tool calls its relay sends, per metering date and definition.
// The CP collects, for tenant definitions only, the sent calls (assumed ones among them) and the
// calls refused by the limit, with each date's closure and coverage. User-registered definitions,
// tool names, sessions and outcomes never leave the workspace.
//
// When: on the usage sampler's tick for every running workspace, on any runtime; once before a
// stop the CP issues (bounded, best effort); and after the next Start, once the new Agent
// answers. The cursor is the earliest date the Agent run said it may still change, with that
// run's id: a new run (which may have marked older dates partial while recovering) is pulled over
// its whole window again.
//
// Totals only grow and flags only move one way, so the store keeps the higher count and the set
// flag: a repeated, concurrent or out-of-order pull is harmless, and a date the Agent no longer
// holds keeps what was collected. A date never collected has no row, never a zero.
//
// After a pull the CP hands back every stored total the Agent's report came in below (Collected):
// sent counts only grow, so the Agent's counter below what was already collected means an older
// copy of its store was restored, and the Agent marks that date partial (ADR 0149 decision 5,
// issue #5631).
package mcpcalls

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// maxDays bounds the dates one report may carry: the Agent keeps 90 days and reports at most
	// 64 owed dates. maxDefs is the most write-ahead exceptions a date may name and be trusted: a
	// tenant distributes at most store.MaxTenantMCPServers definitions. A date's definitions are
	// not refused past it: a date can name deleted definitions, and a tenant from before the bound
	// can have more, and refusing the report would stop the collection of every other date. The
	// body's size bounds them, and only the tenant's current definitions are stored.
	maxDays = 200
	maxDefs = store.MaxTenantMCPServers
	// maxBytes bounds the body read from an Agent, which the member controls. It is above the
	// largest report of a tenant within its bound (measured: 92 days of 500 definitions with
	// 32-character ids and 10-digit counts is about 5.4 MB), so a legitimate full window is never
	// cut short and refused on every pull.
	maxBytes = 12 << 20
	// RetentionDays is how long the CP keeps what it collected, whatever the Agent keeps.
	RetentionDays = 400
	// futureSlack is how far ahead of the CP's UTC date a reported date may be: metering zones
	// run up to 14 hours ahead of UTC. A report with a later date is from an Agent whose clock is
	// wrong, and is refused whole, so a wrong clock cannot plant dates nobody reaches.
	futureSlack = 1
	runMax      = 64
	// AfterStartBudget / AfterStartEvery: the pull after a Start retries until the new Agent
	// answers.
	AfterStartBudget = 6 * time.Minute
	AfterStartEvery  = 15 * time.Second
	dayFmt           = "2006-01-02"
	// agentWindowDays is how far back from its open date an Agent reports when it is asked for
	// its whole window (the Agent's meterRetention). The CP compares its stored totals with a
	// report over that range only: an older stored date is outside what the Agent holds.
	agentWindowDays = 90
)

// ErrUnsupported is an Agent without the route (older than #5630): nothing to collect.
var ErrUnsupported = errors.New("agent /workspace/mcp-calls: not served")

// Report is the Agent's answer (mcpreg.MeterReport).
type Report struct {
	Run    string `json:"run"`
	Open   string `json:"open"`
	Cursor string `json:"cursor"`
	Days   []struct {
		Date    string `json:"date"`
		Closed  bool   `json:"closed"`
		Partial bool   `json:"partial"`
		// Exact are the definitions a partial date leaves out (write-ahead under a daily limit);
		// an Agent that predates them sends none, and the whole date reads partial.
		Exact []string `json:"exact"`
		Defs  []struct {
			ID      string `json:"id"`
			Sent    int64  `json:"sent"`
			Assumed int64  `json:"assumed"`
			Limited int64  `json:"limited"`
			Partial bool   `json:"partial"`
		} `json:"defs"`
	} `json:"days"`
	// Adopted are the CP revisions of the definitions the Agent's meter adopted; absent from an
	// Agent that predates them, or that has adopted no set yet.
	Adopted []struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	} `json:"adopted"`
}

func validDate(s string) bool {
	t, err := time.Parse(dayFmt, s)
	return err == nil && t.Format(dayFmt) == s
}

// Check refuses a report this collector cannot trust as a whole. now is the CP's clock.
func (rep *Report) Check(now time.Time) error {
	latest := now.UTC().AddDate(0, 0, futureSlack).Format(dayFmt)
	switch {
	case rep.Run == "" || len(rep.Run) > runMax:
		return errors.New("no usable run id")
	case !validDate(rep.Open) || !validDate(rep.Cursor) || rep.Cursor > rep.Open:
		return errors.New("no usable open date or cursor")
	case rep.Open > latest:
		return fmt.Errorf("open date %s is ahead of the CP's clock", rep.Open)
	case len(rep.Days) > maxDays:
		return errors.New("too many dates")
	}
	for _, a := range rep.Adopted {
		if a.Revision < 0 {
			return errors.New("impossible revision")
		}
	}
	for _, d := range rep.Days {
		if !validDate(d.Date) || d.Date > rep.Open {
			return fmt.Errorf("date %q is not usable", d.Date)
		}
		for _, c := range d.Defs {
			if c.Sent < 0 || c.Assumed < 0 || c.Assumed > c.Sent || c.Limited < 0 {
				return fmt.Errorf("impossible counts on %s", d.Date)
			}
		}
	}
	return nil
}

// Agent is how a pull reaches one workspace's Agent.
type Agent struct {
	Client          *http.Client
	Endpoint, Token string
}

// Fetch asks the Agent for its tenant totals from since, a cursor of run.
func (a Agent) Fetch(ctx context.Context, since, run string) (Report, error) {
	var rep Report
	if a.Endpoint == "" {
		return rep, errors.New("agent /workspace/mcp-calls: no endpoint")
	}
	q := url.Values{}
	if since != "" {
		q.Set("since", since)
		q.Set("run", run)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.Endpoint+"/workspace/mcp-calls?"+q.Encode(), nil)
	if err != nil {
		return rep, err
	}
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	resp, err := a.Client.Do(req)
	if err != nil {
		return rep, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return rep, ErrUnsupported
	}
	if resp.StatusCode >= 300 {
		return rep, fmt.Errorf("agent /workspace/mcp-calls: %s", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBytes)).Decode(&rep); err != nil {
		return Report{}, err
	}
	return rep, nil
}

// Collected is the body of PUT /workspace/mcp-calls/collected: the CP's stored totals that a
// report came in below, one entry per date and tenant definition. A definition the report left
// out of a date it covers counts as zero there. Sent includes assumed calls, as in the report.
type Collected struct {
	// Run is the Agent run whose report this answers.
	Run  string         `json:"run"`
	Days []CollectedDay `json:"days"`
	// Owed are the dates before the Agent's window that the report carried closed, sent once the
	// report is stored: the Agent keeps reporting an owed date until the CP names it here. An
	// Agent that predates it ignores it.
	Owed []string `json:"owed,omitempty"`
}

// CollectedDay is one date's stored totals above the report.
type CollectedDay struct {
	Date string         `json:"date"`
	Defs []CollectedDef `json:"defs"`
}

// CollectedDef is one tenant definition's stored sent count on one date.
type CollectedDef struct {
	ID   string `json:"id"`
	Sent int64  `json:"sent"`
}

// CollectedTaken is one date of a hand-back the Agent kept: the definitions it holds partial
// there, and All when the whole date is (its record was lost).
type CollectedTaken struct {
	Date string   `json:"date"`
	IDs  []string `json:"ids"`
	All  bool     `json:"all"`
}

// SendCollected hands the Agent the stored totals its report came in below, and returns what it
// took. An Agent without the route (it cannot act on them yet) is not an error: it took nothing.
// The caller names the route in the error.
func (a Agent) SendCollected(ctx context.Context, c Collected) ([]CollectedTaken, error) {
	if a.Endpoint == "" {
		return nil, errors.New("no endpoint")
	}
	body, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, a.Endpoint+"/workspace/mcp-calls/collected", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	resp, err := a.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return nil, nil
	}
	if resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return nil, errors.New(resp.Status)
	}
	var ans struct {
		Taken []CollectedTaken `json:"taken"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, collectedAnswerMax)).Decode(&ans); err != nil {
		return nil, fmt.Errorf("answer: %w", err)
	}
	return ans.Taken, nil
}

// collectedAnswerMax bounds the Agent's answer to a hand-back: it names at most what the body did.
const collectedAnswerMax = 16 << 20

// takenMarks are the marks the CP stores for what the Agent took of the bodies sent: only dates
// and definitions the body an answer is to named (the Agent is the member's, and may claim
// anything, so an answer is read against its own body, not the whole hand-back), each partial at
// the total that body sent, and a date the Agent lost whole partial for every definition. Each
// date and each date x definition is named once across the answers, since one fold may name a key
// only once (a date split across bodies is answered by each). answers[i] answers bodies[i].
func takenMarks(bodies []Collected, answers [][]CollectedTaken) ([]store.MCPCallDay, []store.MCPCallCount) {
	var days []store.MCPCallDay
	var counts []store.MCPCallCount
	seenDay := map[string]bool{}
	seen := map[[2]string]bool{}
	for i, c := range bodies {
		if i >= len(answers) {
			break
		}
		sent := map[string]map[string]int64{}
		for _, d := range c.Days {
			if sent[d.Date] == nil {
				sent[d.Date] = make(map[string]int64, len(d.Defs))
			}
			for _, def := range d.Defs {
				sent[d.Date][def.ID] = def.Sent
			}
		}
		for _, t := range answers[i] {
			defs, ok := sent[t.Date]
			if !ok {
				continue
			}
			if t.All && !seenDay[t.Date] {
				seenDay[t.Date] = true
				days = append(days, store.MCPCallDay{Day: t.Date, Partial: true})
			}
			for _, id := range t.IDs {
				n, ok := defs[id]
				if !ok || seen[[2]string{t.Date, id}] {
					continue
				}
				seen[[2]string{t.Date, id}] = true
				counts = append(counts, store.MCPCallCount{Day: t.Date, ServerID: id, Sent: n, Partial: true})
			}
		}
	}
	return days, counts
}

// compareBudget bounds the read of the stored totals made before the report is asked for: a slow
// read must leave the pull's deadline to the report and its fold, which a stop cannot wait for
// a second time.
func compareBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	d := 5 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		d = min(d, time.Until(dl)/4)
	}
	return context.WithTimeout(ctx, d)
}

// What one hand-back body may carry: the Agent's bounds (mcpreg meter_collected.go), and a total
// that keeps the body well under its 8 MiB.
const (
	collectedDaysMax  = 200
	collectedDefsMax  = 500
	collectedPairsMax = 20_000
)

// splitCollected cuts c into bodies the Agent takes. A date with more definitions than one body
// may name for it is split across bodies, since a body names a date once. The owed dates go in
// the first body, which is sent for them alone when nothing is above the report.
func splitCollected(c Collected) []Collected {
	var out []Collected
	cur, pairs := Collected{Run: c.Run, Days: []CollectedDay{}, Owed: c.Owed}, 0
	flush := func() {
		if len(cur.Days) > 0 || len(cur.Owed) > 0 {
			out = append(out, cur)
		}
		cur, pairs = Collected{Run: c.Run, Days: []CollectedDay{}}, 0
	}
	for _, d := range c.Days {
		defs := d.Defs
		for len(defs) > 0 {
			n := min(len(defs), collectedDefsMax, collectedPairsMax-pairs)
			if n == 0 || len(cur.Days) == collectedDaysMax {
				flush()
				continue
			}
			cur.Days = append(cur.Days, CollectedDay{Date: d.Date, Defs: defs[:n]})
			pairs += n
			if defs = defs[n:]; len(defs) > 0 {
				flush()
			}
		}
	}
	flush()
	return out
}

// Store is what a pull reads and writes.
type Store interface {
	MCPCallCursor(ctx context.Context, membershipID string) (since, run string, err error)
	FoldMCPCalls(ctx context.Context, membershipID, tenantID string, days []store.MCPCallDay, counts []store.MCPCallCount, fromSince, fromRun, since, run string) error
	ListMCPServers(ctx context.Context, tenantID string) ([]store.MCPServerRow, error)
	RecordMCPAdoption(ctx context.Context, membershipID, tenantID, run string, adopted []store.MCPAdoption) error
	ListMCPCalls(ctx context.Context, tenantID, membershipID, fromDay, toDay string) ([]store.MCPCallDayLabelled, []store.MCPCallCount, error)
}

// Pull collects the membership's tenant totals from its Agent and stores them. An Agent that
// cannot be reached, or whose report is refused, leaves the store and the cursor as they were:
// the next pull asks again from the same place.
func Pull(ctx context.Context, st Store, a Agent, membershipID, tenantID string) error {
	since, run, err := st.MCPCallCursor(ctx, membershipID)
	if err != nil {
		return err
	}
	// The stored totals the report is compared with are read before it is asked for: another pull
	// of the same membership (the sweep, a start, a stop) can store a later report in between, and
	// a count that grew as it should would then read as a store gone back, making the Agent mark
	// a sound date partial. A count stored before this read was reported before this report was
	// made, so it is never above it unless the store went back. A failed or slow read does not cost
	// the report: it has its own share of the deadline, the report is stored, and the cursor waits
	// for a pull that can compare. An owed date older than the read is not compared: the Agent keeps
	// nothing there to mark.
	now := time.Now().UTC()
	snapLo, snapHi := now.AddDate(0, 0, -agentWindowDays-2).Format(dayFmt), now.AddDate(0, 0, futureSlack).Format(dayFmt)
	sctx, cancel := compareBudget(ctx)
	_, before, snapErr := st.ListMCPCalls(sctx, tenantID, membershipID, snapLo, snapHi)
	cancel()
	rep, err := a.Fetch(ctx, since, run)
	if err != nil {
		return err
	}
	if err := rep.Check(time.Now()); err != nil {
		return fmt.Errorf("agent /workspace/mcp-calls: report refused: %w", err)
	}
	// Tenant definitions only: an id that is not one of this tenant's is not stored, whatever
	// the Agent (which the member controls) labels it.
	defs, err := st.ListMCPServers(ctx, tenantID)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(defs))
	for _, d := range defs {
		known[d.ID] = true
	}
	// A date past the CP's own retention is not stored: a prune would only race with it.
	// Each day, and each day x definition, is stored once, at its highest.
	keep := PruneBefore(time.Now())
	type key struct{ day, id string }
	dayAt := map[string]int{}
	countAt := map[key]int{}
	// exactOn are the write-ahead exceptions of a date partial with some (nil: none, or partial
	// for every definition): a date reported twice keeps only the definitions both left out.
	exactOn := map[string]map[string]bool{}
	var days []store.MCPCallDay
	var counts []store.MCPCallCount
	for _, d := range rep.Days {
		if d.Date < keep {
			continue
		}
		var exact map[string]bool
		// More exceptions than a report may name definitions are not trusted, not refused: the
		// date then reads partial for every definition, as from an Agent that sends none.
		if d.Partial && len(d.Exact) > 0 && len(d.Exact) <= maxDefs {
			exact = map[string]bool{}
			for _, id := range d.Exact {
				exact[id] = true
			}
		}
		if i, seen := dayAt[d.Date]; seen {
			days[i].Closed = days[i].Closed || d.Closed
			days[i].Partial = days[i].Partial || d.Partial
			if prev, had := exactOn[d.Date]; d.Partial || had {
				exactOn[d.Date] = intersect(prev, had, exact, d.Partial)
			}
		} else {
			dayAt[d.Date] = len(days)
			days = append(days, store.MCPCallDay{Day: d.Date, Closed: d.Closed, Partial: d.Partial})
			if d.Partial {
				exactOn[d.Date] = exact
			}
		}
		for _, c := range d.Defs {
			if !known[c.ID] {
				continue
			}
			k := key{d.Date, c.ID}
			if i, seen := countAt[k]; seen {
				cc := &counts[i]
				cc.Sent, cc.Assumed, cc.Limited = max(cc.Sent, c.Sent), max(cc.Assumed, c.Assumed), max(cc.Limited, c.Limited)
				cc.Partial = cc.Partial || c.Partial
				continue
			}
			countAt[k] = len(counts)
			counts = append(counts, store.MCPCallCount{Day: d.Date, ServerID: c.ID, Sent: c.Sent, Assumed: c.Assumed, Limited: c.Limited, Partial: c.Partial})
		}
	}
	// A date partial except for its write-ahead definitions is stored as complete with every
	// other definition partial, each in its own count row (a zero one where it had no calls), so
	// the exceptions read complete. Only the tenant's current definitions get a row, and not one
	// created after the date: it had no calls there to miss.
	for date, exact := range exactOn {
		if exact == nil {
			continue
		}
		days[dayAt[date]].Partial = false
		// The store marks the date's earlier rows outside the exceptions too: a definition deleted
		// since has a row from an earlier pull and none here.
		for id := range exact {
			days[dayAt[date]].Exact = append(days[dayAt[date]].Exact, id)
		}
		slices.Sort(days[dayAt[date]].Exact)
		for _, def := range defs {
			if exact[def.ID] || createdAfter(def, date) {
				continue
			}
			k := key{date, def.ID}
			if i, seen := countAt[k]; seen {
				counts[i].Partial = true
				continue
			}
			countAt[k] = len(counts)
			counts = append(counts, store.MCPCallCount{Day: date, ServerID: def.ID, Partial: true, Coverage: true})
		}
	}
	// The range the report covers, as the Agent chose it: from the cursor on a pull of the run
	// that gave it, but never before the Agent's window, which it reports from otherwise. An owed
	// date it reported before that range is compared too.
	from := dateAdd(rep.Open, -agentWindowDays)
	if since != "" && run == rep.Run {
		from = max(from, since)
	}
	// The report's totals are stored first, with the cursor left where it was, so nothing after
	// this (a slow read, a hand-back the Agent never answers, the pull's deadline before a stop)
	// can cost them. Stored totals keep the higher value, so one is still above the report after
	// the fold exactly when it was before.
	if err := st.FoldMCPCalls(ctx, membershipID, tenantID, days, counts, since, run, since, run); err != nil {
		return err
	}
	// The report's adoption is stored with its totals, before anything that can fail on the
	// comparison or the hand-back: it is of the run that reported it, and recorded for every
	// report, since one with none still ends what an earlier run adopted. A write that fails or
	// runs long does not stop the hand-back and the cursor, which the Agent waits on: it has its
	// own share of the deadline, and its error is returned after them.
	var adopted []store.MCPAdoption
	for _, a := range rep.Adopted {
		if known[a.ID] {
			adopted = append(adopted, store.MCPAdoption{ServerID: a.ID, Revision: a.Revision})
		}
	}
	actx, acancel := compareBudget(ctx)
	adoptErr := st.RecordMCPAdoption(actx, membershipID, tenantID, rep.Run, dedupeAdoption(adopted))
	acancel()
	if adoptErr != nil {
		adoptErr = fmt.Errorf("record the adopted revisions: %w", adoptErr)
	}
	if snapErr != nil {
		return errors.Join(fmt.Errorf("read the stored totals: %w", snapErr), adoptErr)
	}
	// The cursor moves only once the Agent took what is above its report: a failed hand-back
	// leaves the next pull asking from the same place, so the dates before the new cursor are
	// compared and sent again rather than never. What the Agent says it took is marked partial
	// here too, in the fold that moves the cursor: a date the Agent drops from its window before
	// its next report would otherwise never tell the CP.
	// Each answer is read against the body it answered, and the marks of all of them are made
	// together: a date split across bodies is lost whole in each answer, and one fold may name a
	// date once.
	hand := collectedAbove(rep, from, before)
	hand.Owed = storedOwed(rep, keep)
	bodies := splitCollected(hand)
	answers := make([][]CollectedTaken, 0, len(bodies))
	for _, c := range bodies {
		t, err := a.SendCollected(ctx, c)
		if err != nil {
			return errors.Join(fmt.Errorf("agent /workspace/mcp-calls/collected: %w", err), adoptErr)
		}
		answers = append(answers, t)
	}
	markDays, marks := takenMarks(bodies, answers)
	if err := st.FoldMCPCalls(ctx, membershipID, tenantID, markDays, marks, since, run, rep.Cursor, rep.Run); err != nil {
		return errors.Join(err, adoptErr)
	}
	return adoptErr
}

// intersect merges a date's write-ahead exceptions with another copy of it in the same report.
// prev/had are the merged so far (had: the date was partial in an earlier copy), next/partial the
// new copy's. A copy that is not partial adds nothing; one partial for every definition (nil)
// leaves none.
func intersect(prev map[string]bool, had bool, next map[string]bool, partial bool) map[string]bool {
	switch {
	case !partial:
		return prev
	case !had:
		return next
	case prev == nil || next == nil:
		return nil
	}
	out := map[string]bool{}
	for id := range prev {
		if next[id] {
			out[id] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// collectedAbove is what the CP stored above rep: each stored date x definition whose sent count
// is higher than the report's, on a date the report covers (from to rep.Open, or a date it
// reported outside that range). A covered date the report left out, or a definition it left out
// of a date, counts as zero. stored is ordered by date.
func collectedAbove(rep Report, from string, stored []store.MCPCallCount) Collected {
	type key struct{ day, id string }
	// Indexed by what the CP stored, not by the report: the report is the member's, and may name
	// any number of ids the store has never seen, which nothing here compares.
	reported := make(map[key]int64, len(stored))
	for _, c := range stored {
		reported[key{c.Day, c.ServerID}] = 0
	}
	reportedDay := map[string]bool{}
	for _, d := range rep.Days {
		reportedDay[d.Date] = true
		for _, c := range d.Defs {
			k := key{d.Date, c.ID}
			if n, ok := reported[k]; ok {
				reported[k] = max(n, c.Sent)
			}
		}
	}
	out := Collected{Run: rep.Run, Days: []CollectedDay{}}
	for _, c := range stored {
		if c.Day > rep.Open || (c.Day < from && !reportedDay[c.Day]) || c.Sent <= reported[key{c.Day, c.ServerID}] {
			continue
		}
		if n := len(out.Days); n == 0 || out.Days[n-1].Date != c.Day {
			out.Days = append(out.Days, CollectedDay{Date: c.Day, Defs: []CollectedDef{}})
		}
		last := &out.Days[len(out.Days)-1]
		last.Defs = append(last.Defs, CollectedDef{ID: c.ServerID, Sent: c.Sent})
	}
	return out
}

// storedOwed are the dates before the Agent's window (its owed dates) that rep carried closed and
// the fold stored: not one before keep, which it skipped. A date reported closed twice is named
// once.
func storedOwed(rep Report, keep string) []string {
	window := dateAdd(rep.Open, -agentWindowDays)
	var out []string
	seen := map[string]bool{}
	for _, d := range rep.Days {
		if d.Closed && d.Date < window && d.Date >= keep && !seen[d.Date] {
			seen[d.Date] = true
			out = append(out, d.Date)
		}
	}
	return out
}

// createdAfter reports a definition created after date ended in every metering zone: at or after
// noon UTC of the following day, when the date has ended even at UTC-12.
func createdAfter(def store.MCPServerRow, date string) bool {
	created, err := time.Parse(time.RFC3339, def.CreatedAt)
	end, derr := time.Parse(dayFmt, dateAdd(date, 1))
	if err != nil || derr != nil {
		return len(def.CreatedAt) >= 10 && def.CreatedAt[:10] > dateAdd(date, 1)
	}
	return !created.Before(end.Add(12 * time.Hour))
}

// dateAdd is date moved by days; date is a valid YYYY-MM-DD.
func dateAdd(date string, days int) string {
	t, err := time.Parse(dayFmt, date)
	if err != nil {
		return date
	}
	return t.AddDate(0, 0, days).Format(dayFmt)
}

// dedupeAdoption keeps each definition once, at its highest revision.
func dedupeAdoption(in []store.MCPAdoption) []store.MCPAdoption {
	at := map[string]int{}
	var out []store.MCPAdoption
	for _, a := range in {
		if i, seen := at[a.ServerID]; seen {
			out[i].Revision = max(out[i].Revision, a.Revision)
			continue
		}
		at[a.ServerID] = len(out)
		out = append(out, a)
	}
	return out
}

// PruneBefore is the first day kept on a prune at now.
func PruneBefore(now time.Time) string {
	return now.UTC().AddDate(0, 0, -RetentionDays).Format(dayFmt)
}

// ServerWire names one of the tenant's current definitions.
type ServerWire struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	// Google: the definition's server is one of Google's (a googleapis.com host), so the Console
	// links Google's own cost estimator and billing usage beside the counts (ADR 0149 decision 5).
	Google bool `json:"google,omitempty"`
	// DailyCallLimit is the per-member limit of an enabled OAuth definition (0 = none), and
	// LimitRevision the revision its limit last changed at, a removal included (0 = never
	// limited): a member's Agent that adopted an older revision has not taken the current limit
	// (ADR 0149 decision 5). A disabled definition is distributed to no one, so it carries neither.
	DailyCallLimit int64 `json:"daily_call_limit,omitempty"`
	LimitRevision  int64 `json:"limit_revision,omitempty"`
}

// IsGoogle reports a definition URL on one of Google's API hosts.
func IsGoogle(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "googleapis.com" || strings.HasSuffix(h, ".googleapis.com")
}

// CountWire is one definition's totals on one day. Sent includes Assumed.
type CountWire struct {
	ServerID string `json:"server_id"`
	Sent     int64  `json:"sent"`
	Assumed  int64  `json:"assumed"`
	Limited  int64  `json:"limited"`
	Partial  bool   `json:"partial"`
	// Coverage: no report named the row (store.MCPCallCount.Coverage). Not sent: ForMember uses it.
	Coverage bool `json:"-"`
}

// DayWire is one collected day of one member.
type DayWire struct {
	Day         string      `json:"day"`
	Closed      bool        `json:"closed"`
	Partial     bool        `json:"partial"`
	CollectedAt string      `json:"collected_at"`
	Counts      []CountWire `json:"counts"`
}

// MemberWire is one member's collected days.
type MemberWire struct {
	MembershipID string    `json:"membership_id"`
	UserKey      string    `json:"user_key"`
	Email        string    `json:"email"`
	Days         []DayWire `json:"days"`
	// Adopted are the definition revisions the member's Agent last reported adopting; absent
	// when it never reported one (an Agent older than the limit enforces none).
	Adopted []AdoptedWire `json:"adopted,omitempty"`
}

// AdoptedWire is one definition's revision a member's Agent adopted, and when it was first seen
// at that revision.
type AdoptedWire struct {
	ServerID   string `json:"server_id"`
	Revision   int64  `json:"revision"`
	ReportedAt string `json:"reported_at"`
}

// Response is GET /api/admin/tenants/{slug}/mcp-calls.
type Response struct {
	Tenant        string `json:"tenant"`
	From          string `json:"from"`
	To            string `json:"to"`
	RetentionDays int    `json:"retention_days"`
	// Servers are the tenant's current definitions, for names. A count may name a definition
	// deleted since it was collected.
	Servers []ServerWire `json:"servers"`
	// Members hold only the dates collected: a date absent from a member's list was never
	// collected, which is not zero.
	Members []MemberWire `json:"members"`
}

// Build is the tenant view: defs are the tenant's current definitions, days and counts what
// ListMCPCalls read for the range.
func Build(tenantSlug, from, to string, defs []store.MCPServerRow, days []store.MCPCallDayLabelled, counts []store.MCPCallCount) Response {
	resp := Response{Tenant: tenantSlug, From: from, To: to, RetentionDays: RetentionDays,
		Servers: make([]ServerWire, 0, len(defs)), Members: []MemberWire{}}
	for _, d := range defs {
		sw := ServerWire{ID: d.ID, Name: d.Name, Label: d.Label, Google: IsGoogle(d.URL)}
		if d.Enabled {
			sw.LimitRevision = d.LimitRevision
			if d.Auth == "oauth" {
				sw.DailyCallLimit = d.DailyCallLimit // only an OAuth definition is distributed with one
			}
		}
		resp.Servers = append(resp.Servers, sw)
	}
	type dayKey struct{ membership, day string }
	byDay := map[dayKey][]CountWire{}
	for _, c := range counts {
		k := dayKey{c.MembershipID, c.Day}
		byDay[k] = append(byDay[k], CountWire{ServerID: c.ServerID, Sent: c.Sent, Assumed: c.Assumed, Limited: c.Limited, Partial: c.Partial, Coverage: c.Coverage})
	}
	member := map[string]int{}
	for _, d := range days {
		i, seen := member[d.MembershipID]
		if !seen {
			i = len(resp.Members)
			member[d.MembershipID] = i
			resp.Members = append(resp.Members, MemberWire{MembershipID: d.MembershipID, UserKey: d.UserKey, Email: d.Email, Days: []DayWire{}})
		}
		cs := byDay[dayKey{d.MembershipID, d.Day}]
		if cs == nil {
			cs = []CountWire{}
		}
		resp.Members[i].Days = append(resp.Members[i].Days, DayWire{Day: d.Day, Closed: d.Closed, Partial: d.Partial, CollectedAt: d.CollectedAt, Counts: cs})
	}
	return resp
}

// WithAdoption gives each listed member the revisions their Agent reported adopting.
func (r *Response) WithAdoption(adopted []store.MCPAdoption) {
	at := make(map[string]int, len(r.Members))
	for i, m := range r.Members {
		at[m.MembershipID] = i
	}
	for _, a := range adopted {
		if i, ok := at[a.MembershipID]; ok {
			r.Members[i].Adopted = append(r.Members[i].Adopted, AdoptedWire{ServerID: a.ServerID, Revision: a.Revision, ReportedAt: a.ReportedAt})
		}
	}
}

// ForMember trims the view to what a member may see of their own counts: a row no report named
// is the CP's coverage of the tenant's definitions, which may name one never distributed to the
// member, so it is left out. The rows left keep their own coverage: a date reads partial for the
// hidden rows only when none is left to carry it, since the Console reads a partial date as
// partial for every definition. The servers are those the remaining counts name. Adoption is the
// administrator's.
func (r *Response) ForMember() {
	for mi := range r.Members {
		m := &r.Members[mi]
		m.Adopted = nil
		for di := range m.Days {
			d := &m.Days[di]
			kept, hidden := d.Counts[:0], false
			for _, c := range d.Counts {
				if c.Coverage {
					hidden = true
					continue
				}
				kept = append(kept, c)
			}
			d.Counts = kept
			if hidden && len(kept) == 0 {
				d.Partial = true
			}
		}
	}
	r.OnlyCounted()
}

// OnlyCounted drops the servers no count names: a member's own view names only the definitions
// they have counts for, not every definition of the tenant.
func (r *Response) OnlyCounted() {
	named := map[string]bool{}
	for _, m := range r.Members {
		for _, d := range m.Days {
			for _, c := range d.Counts {
				named[c.ServerID] = true
			}
		}
	}
	kept := r.Servers[:0]
	for _, s := range r.Servers {
		if named[s.ID] {
			kept = append(kept, s)
		}
	}
	r.Servers = kept
}
