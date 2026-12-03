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
package mcpcalls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// maxDays / maxDefs bound what one report may carry: the Agent keeps 90 days, and a tenant
	// distributes a handful of definitions.
	maxDays = 200
	maxDefs = 500
	// maxBytes bounds the body read from an Agent, which the member controls. It is above the
	// largest report the two bounds above allow (measured: 92 days of 500 definitions with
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
		if len(d.Defs) > maxDefs {
			return errors.New("too many definitions")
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

// Store is what a pull reads and writes.
type Store interface {
	MCPCallCursor(ctx context.Context, membershipID string) (since, run string, err error)
	FoldMCPCalls(ctx context.Context, membershipID, tenantID string, days []store.MCPCallDay, counts []store.MCPCallCount, fromSince, fromRun, since, run string) error
	ListMCPServers(ctx context.Context, tenantID string) ([]store.MCPServerRow, error)
	RecordMCPAdoption(ctx context.Context, membershipID, tenantID string, adopted []store.MCPAdoption) error
}

// Pull collects the membership's tenant totals from its Agent and stores them. An Agent that
// cannot be reached, or whose report is refused, leaves the store and the cursor as they were:
// the next pull asks again from the same place.
func Pull(ctx context.Context, st Store, a Agent, membershipID, tenantID string) error {
	since, run, err := st.MCPCallCursor(ctx, membershipID)
	if err != nil {
		return err
	}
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
			counts = append(counts, store.MCPCallCount{Day: date, ServerID: def.ID, Partial: true})
		}
	}
	if err := st.FoldMCPCalls(ctx, membershipID, tenantID, days, counts, since, run, rep.Cursor, rep.Run); err != nil {
		return err
	}
	var adopted []store.MCPAdoption
	for _, a := range rep.Adopted {
		if known[a.ID] {
			adopted = append(adopted, store.MCPAdoption{ServerID: a.ID, Revision: a.Revision})
		}
	}
	return st.RecordMCPAdoption(ctx, membershipID, tenantID, dedupeAdoption(adopted))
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

// createdAfter reports a definition created after date ended in every metering zone: at or after
// noon UTC of the following day, when the date has ended even at UTC-12.
func createdAfter(def store.MCPServerRow, date string) bool {
	created, err := time.Parse(time.RFC3339, def.CreatedAt)
	end, derr := time.Parse(dayFmt, dateAfter(date))
	if err != nil || derr != nil {
		return len(def.CreatedAt) >= 10 && def.CreatedAt[:10] > dateAfter(date)
	}
	return !created.Before(end.Add(12 * time.Hour))
}

// dateAfter is the date following date, a valid YYYY-MM-DD.
func dateAfter(date string) string {
	t, err := time.Parse(dayFmt, date)
	if err != nil {
		return date
	}
	return t.AddDate(0, 0, 1).Format(dayFmt)
}

// dedupeAdoption keeps each definition once, at its highest revision: one INSERT must not name a
// key twice (Postgres refuses).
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
}

// CountWire is one definition's totals on one day. Sent includes Assumed.
type CountWire struct {
	ServerID string `json:"server_id"`
	Sent     int64  `json:"sent"`
	Assumed  int64  `json:"assumed"`
	Limited  int64  `json:"limited"`
	Partial  bool   `json:"partial"`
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
		resp.Servers = append(resp.Servers, ServerWire{ID: d.ID, Name: d.Name, Label: d.Label})
	}
	type dayKey struct{ membership, day string }
	byDay := map[dayKey][]CountWire{}
	for _, c := range counts {
		k := dayKey{c.MembershipID, c.Day}
		byDay[k] = append(byDay[k], CountWire{ServerID: c.ServerID, Sent: c.Sent, Assumed: c.Assumed, Limited: c.Limited, Partial: c.Partial})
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
