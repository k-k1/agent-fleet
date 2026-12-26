// Package assistfacts collects the Control Plane's half of what the renewed Assistant speaks from
// (ADR 0159 decision 3): work items of the member's saved queries, schedules and message queues that
// wait for a person. The Agent's half is workspace/agent/internal/assistfacts, whose words for
// sources, gaps, keys and versions are the same here.
//
// Everything is read from the database, so the answer is the same while the workspace is stopped, and
// nothing here starts it, asks it or counts as activity. No model takes part.
package assistfacts

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/memosrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Kinds of fact.
const (
	KindWorkItem = "work_item"
	KindSchedule = "schedule"
	KindQueue    = "queue"
)

// Sources, one per kind of read that can fail on its own.
const (
	SourceWorkItems = "work_items"
	SourceSchedules = "schedules"
	SourceQueues    = "queues"
)

// How a fact was seen.
const (
	SeenNow  = "now"  // read for this answer, or within the refresh of the cache it comes from
	SeenLast = "last" // the newest observation there is, which may no longer hold
)

// Why something is missing from the facts.
const (
	GapUnreadable = "unreadable"
	GapUnmeasured = "never_measured"
	GapStale      = "stale"
	GapPartial    = "partial" // the tracker had more matches than a query keeps
)

// Reasons of a schedule and a queue. A queue also has the lasting blocks memosrv names, and the
// reason of a work item is its state.
const (
	ReasonApproval    = "approval"
	ReasonFailed      = "failed"
	ReasonSkipped     = "skipped"
	ReasonPaused      = "paused"
	ReasonHeld        = "held"
	ReasonUnconfirmed = "unconfirmed"
)

// freshFor is how old a query's last fetch may be to count as seen now. The cache is refreshed every
// five minutes while a Console is open and the workspace runs; one missed refresh is not stale.
const freshFor = 15 * time.Minute

// Fact is one thing that waits for the member. Title and Repo hold text other people chose and were
// not scanned: they reach a model or a notification only through the Agent's assistfacts.Clean.
// The error text of a failed run is left out, because it can hold internals of the deployment.
type Fact struct {
	// Key names the subject, Version this occurrence of its state (ledger.go).
	Key     string   `json:"key"`
	Version string   `json:"version"`
	Kind    string   `json:"kind"`
	Reasons []string `json:"reasons"`
	Title   string   `json:"title,omitempty"`
	// Item is the tracker's key, the schedule's id or the queue's category id.
	Item     string `json:"item"`
	Provider string `json:"provider,omitempty"`
	// ItemKind is "issue" or "pr" for a work item.
	ItemKind string `json:"itemKind,omitempty"`
	URL      string `json:"url,omitempty"`
	// Repo is owner/name for a work item, and the folder (or spaces/<folder>) of a queue.
	Repo string `json:"repo,omitempty"`
	// Started are the sessions once started for a work item, newest first. Whether one still exists
	// is not known here.
	Started []Started `json:"started,omitempty"`
	// Detail is the scheduler's code of a skipped run.
	Detail string `json:"detail,omitempty"`
	// Messages counts the held and unconfirmed messages of a queue.
	Messages int `json:"messages,omitempty"`
	// Since is when a collection first saw this occurrence, which can be later than its start.
	Since      string `json:"since"`
	ObservedAt string `json:"observedAt"`
	Seen       string `json:"seen"`

	// tokens tell the occurrence: one that was not there before makes a new one. A fact without any,
	// and without reasons, is not told: it says that its subject was seen and nothing holds.
	tokens []string
	// scopes are the reads the subject can come from (ledger.go).
	scopes []string
}

// Started is a session started for a work item.
type Started struct {
	Session string `json:"session"`
	At      string `json:"at"`
}

// Gap is something that belongs in a source and could not be told.
type Gap struct {
	// Key names what the gap is about: "query:<id>" for a saved query.
	Key     string `json:"key"`
	Reason  string `json:"reason"`
	Subject string `json:"subject,omitempty"`
}

// Source says how far one read got. Read false means that the absence of its facts says nothing.
type Source struct {
	Name       string `json:"name"`
	Read       bool   `json:"read"`
	ObservedAt string `json:"observedAt"`
	Gaps       []Gap  `json:"gaps,omitempty"`
}

// Snapshot is one collection.
type Snapshot struct {
	CollectedAt string   `json:"collectedAt"`
	Facts       []Fact   `json:"facts"`
	Sources     []Source `json:"sources"`
}

// Reads are the collector's inputs. The two rules about schedules belong to the scheduler.
type Reads struct {
	Store store.Store
	// Notable reports whether an outcome of a run deserves the member's attention. A run skipped
	// because the member chose not to wake the workspace does not.
	Notable func(status string) bool
	// Hidden reports a row that is not a schedule of the member's (a watch's booking).
	Hidden func(store.Schedule) bool
	// Now is time.Now unless a test sets it.
	Now func() time.Time
}

// Collector answers a member's facts.
type Collector struct{ r Reads }

func New(r Reads) *Collector {
	if r.Now == nil {
		r.Now = time.Now
	}
	return &Collector{r}
}

// errContended: other collections of the member kept writing the ledger first.
var errContended = errors.New("the ledger of facts kept changing")

// Collect reads every source. A source that fails is named in the answer; an error means that the
// ledger could not be read or written, and versions made up without it would bring back everything
// the member put aside.
//
// The ledger is read before the facts and written only if nobody wrote it since, so facts read
// earlier never replace what a later collection recorded.
func (c *Collector) Collect(ctx context.Context, mv store.MembershipView) (Snapshot, error) {
	for range 5 {
		body, rev, err := c.r.Store.AssistantFactLedger(ctx, mv.MembershipID)
		if err != nil {
			return Snapshot{}, err
		}
		now := c.r.Now()
		snap, open := c.read(ctx, mv, now)
		if err := ctx.Err(); err != nil {
			return Snapshot{}, err // what a cancelled read missed must not reach the ledger
		}
		next, changed, err := version(body, snap.Facts, open, now)
		if err != nil {
			return Snapshot{}, err
		}
		snap.Facts = slices.DeleteFunc(snap.Facts, func(f Fact) bool { return len(f.Reasons) == 0 })
		if !changed {
			return snap, nil
		}
		ok, err := c.r.Store.SaveAssistantFactLedger(ctx, mv.MembershipID, next, rev)
		if err != nil {
			return Snapshot{}, err
		}
		if ok {
			return snap, nil
		}
	}
	return Snapshot{}, errContended
}

// read collects the facts, and the scopes whose silence about a subject does not mean that it ended.
func (c *Collector) read(ctx context.Context, mv store.MembershipView, now time.Time) (Snapshot, map[string]bool) {
	at := stamp(now)
	snap := Snapshot{CollectedAt: at, Facts: []Fact{}}
	open := map[string]bool{}
	for _, s := range []struct {
		name string
		read func(context.Context, store.MembershipView, time.Time, map[string]bool) ([]Fact, []Gap, error)
	}{{SourceSchedules, c.schedules}, {SourceQueues, c.queues}, {SourceWorkItems, c.workItems}} {
		facts, gaps, err := s.read(ctx, mv, now, open)
		src := Source{Name: s.name, Read: err == nil, ObservedAt: at, Gaps: gaps}
		if err != nil {
			log.Printf("assistant facts: %s of membership %s: %v", s.name, mv.MembershipID, err)
			open[s.name], src.Gaps, facts = true, nil, nil
		}
		for i := range facts {
			facts[i].scopes = append(facts[i].scopes, s.name)
		}
		snap.Facts = append(snap.Facts, facts...)
		snap.Sources = append(snap.Sources, src)
	}
	return snap, open
}

// schedules tells the ones that wait for approval and the ones whose last run did not deliver.
func (c *Collector) schedules(ctx context.Context, mv store.MembershipView, now time.Time, _ map[string]bool) ([]Fact, []Gap, error) {
	rows, err := c.r.Store.ListSchedules(ctx, mv.MembershipID)
	if err != nil {
		return nil, nil, err
	}
	var out []Fact
	for _, s := range rows {
		if c.r.Hidden(s) {
			continue
		}
		f := Fact{Key: "schedule:" + s.ID, Kind: KindSchedule, Item: s.ID, Title: s.SpecLabel, ObservedAt: stamp(now), Seen: SeenNow}
		if s.ApprovalPending {
			f.Reasons = append(f.Reasons, ReasonApproval)
			f.tokens = append(f.tokens, "approval:"+strconv.Itoa(s.Generation))
		}
		status, err := c.lastOutcome(ctx, s)
		if err != nil {
			return nil, nil, err
		}
		if c.r.Notable(status) {
			reason := ReasonFailed
			if strings.HasPrefix(status, "skipped") {
				reason, f.Detail = ReasonSkipped, status
			}
			f.Reasons = append(f.Reasons, reason)
			// Each run is an occurrence of its own, as checks that fail again after a push are.
			f.tokens = append(f.tokens, reason+":"+s.LastRun)
		}
		if len(f.Reasons) > 0 {
			out = append(out, f)
		}
	}
	return out, nil, nil
}

// lastOutcome is the status of the last run while it still says how the schedule stands, else "".
func (c *Collector) lastOutcome(ctx context.Context, s store.Schedule) (string, error) {
	// Armed again since, or paused or edited while it was off: a person has dealt with that run.
	// The scheduler stamps updated_at with the time of the run.
	if s.LastRun == "" || s.RearmedAfterRun || (!s.Enabled && !s.ApprovalPending && after(s.UpdatedAt, s.LastRun)) {
		return "", nil
	}
	if !strings.HasPrefix(s.LastStatus, "fired") {
		return s.LastStatus, nil
	}
	// A prompt that was delivered and then dropped before it ran is corrected in the history only.
	runs, err := c.r.Store.ListScheduleRuns(ctx, s.ID, s.MembershipID, 1)
	if err != nil || len(runs) == 0 || runs[0].FiredAt != s.LastRun {
		return s.LastStatus, err
	}
	return runs[0].Status, nil
}

// queues tells the message queues that need a person.
func (c *Collector) queues(ctx context.Context, mv store.MembershipView, now time.Time, _ map[string]bool) ([]Fact, []Gap, error) {
	rows, err := memosrv.ReadQueueFacts(ctx, c.r.Store, mv)
	if err != nil {
		return nil, nil, err
	}
	var out []Fact
	for _, q := range rows {
		id := q.Queue.CategoryID
		f := Fact{Key: "queue:" + id, Kind: KindQueue, Item: id, Title: q.Category.Name, Repo: q.Category.Repo,
			Messages: len(q.Held) + len(q.Unconfirmed), ObservedAt: stamp(now), Seen: SeenNow}
		if q.Queue.Enabled && q.Queue.Paused {
			f.Reasons = append(f.Reasons, ReasonPaused)
			f.tokens = append(f.tokens, ReasonPaused+":"+q.Queue.PausedAt)
		}
		for _, w := range []struct {
			reason string
			memos  []memosrv.DTO
		}{{ReasonUnconfirmed, q.Unconfirmed}, {ReasonHeld, q.Held}} {
			if len(w.memos) == 0 {
				continue
			}
			f.Reasons = append(f.Reasons, w.reason)
			for _, m := range w.memos {
				// With its content: a session can rewrite a message the member put aside.
				f.tokens = append(f.tokens, w.reason+":"+m.ID+":"+m.ContentHash[:12])
			}
		}
		f.Reasons = append(f.Reasons, q.Blocked...)
		f.tokens = append(f.tokens, q.Blocked...)
		if len(f.Reasons) > 0 {
			out = append(out, f)
		}
	}
	return out, nil, nil
}

// workItems tells the cached items of the enabled saved queries that are not done. An item that
// several queries found is one fact, by its newest observation.
func (c *Collector) workItems(ctx context.Context, mv store.MembershipView, now time.Time, open map[string]bool) ([]Fact, []Gap, error) {
	queries, err := c.r.Store.ListWorkItemQueries(ctx, mv.MembershipID)
	if err != nil {
		return nil, nil, err
	}
	rows, err := c.r.Store.ListWorkItems(ctx, mv.MembershipID)
	if err != nil {
		return nil, nil, err
	}
	sessions, err := c.r.Store.ListWorkItemSessions(ctx, mv.MembershipID)
	if err != nil {
		return nil, nil, err
	}
	var gaps []Gap
	seen := map[string]string{} // enabled query id -> how its rows were seen
	for _, q := range queries {
		if !q.Enabled {
			continue
		}
		seen[q.ID] = SeenNow
		reason, scope := "", "query:"+q.ID
		fetched, err := time.Parse(time.RFC3339, q.FetchedAt)
		switch {
		case q.LastError != "":
			reason = GapUnreadable
		case err != nil:
			reason = GapUnmeasured
		case now.Sub(fetched) > freshFor:
			reason = GapStale
		case q.MatchTotal != 0:
			reason = GapPartial
		}
		if reason != "" {
			subject := q.Label
			if subject == "" {
				subject = q.Provider
			}
			gaps = append(gaps, Gap{Key: scope, Reason: reason, Subject: subject})
		}
		if reason != "" && reason != GapPartial {
			seen[q.ID] = SeenLast
		}
		// An item beyond the rows a query keeps has not ended, whatever else is wrong with the query.
		open[scope] = q.MatchTotal != 0 || q.LastError != "" || err != nil
	}
	started := map[string][]Started{}
	for _, s := range sessions {
		k := itemKey(s.Provider, s.ItemKey, s.ItemURL)
		started[k] = append(started[k], Started{Session: s.SessionName, At: s.CreatedAt})
	}
	type found struct {
		fact Fact
		at   time.Time
	}
	items, order := map[string]*found{}, []string{}
	for _, w := range rows {
		how, ok := seen[w.QueryID]
		if !ok {
			continue
		}
		k := itemKey(w.Provider, w.Key, w.URL)
		it := items[k]
		if it == nil {
			it = &found{}
			items[k] = it
			order = append(order, k)
		}
		scopes := append(it.fact.scopes, "query:"+w.QueryID)
		at := observed(w)
		if len(scopes) == 1 || at.After(it.at) || (at.Equal(it.at) && how == SeenNow) {
			state := w.State
			if state == "" {
				state = "other"
			}
			it.at = at
			it.fact = Fact{Key: k, Kind: KindWorkItem, Reasons: []string{state}, Title: w.Title, Item: w.Key, Provider: w.Provider,
				ItemKind: w.Kind, URL: w.URL, Repo: w.Repo, ObservedAt: stamp(at), Seen: how, tokens: []string{state}}
			if state == "done" {
				it.fact.Reasons, it.fact.tokens = nil, nil
			}
		}
		it.fact.scopes = scopes
	}
	var out []Fact
	for _, k := range order {
		f := items[k].fact
		f.Started = started[k]
		sort.SliceStable(f.Started, func(i, j int) bool { return f.Started[i].At > f.Started[j].At })
		out = append(out, f)
	}
	return out, gaps, nil
}

// itemKey names an item. The key of a self-hosted forge names its server by host only, so there the
// page is part of it, as in the store.
func itemKey(provider, key, url string) string {
	k := KindWorkItem + ":" + provider + ":" + key
	if (provider == "gitlab" || provider == "gitea") && url != "" {
		k += ":" + url
	}
	return k
}

// observed is when the tracker was asked for the row; a row from before that was kept has the time
// of its fetch.
func observed(w store.WorkItem) time.Time {
	for _, s := range []string{w.ObservedAt, w.FetchedAt} {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func after(a, b string) bool {
	ta, err := time.Parse(time.RFC3339, a)
	tb, err2 := time.Parse(time.RFC3339, b)
	return err == nil && err2 == nil && ta.After(tb)
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// Handle is GET /api/assistant/facts.
func (c *Collector) Handle(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	snap, err := c.Collect(r.Context(), mv)
	if err != nil {
		writeErr(w, errref.Message(errref.Log(err)))
		return
	}
	writeJSON(w, http.StatusOK, snap)
}
