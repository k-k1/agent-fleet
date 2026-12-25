package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/watchingress"
)

// Work item inbox (docs/log/80 / ADR 0061) — external tickets (GitHub Issue / PR; Jira in
// P1) listed in the left rail so a session can be started from one.
//
// The split that makes this work: the CP owns the saved queries and a cache of
// NON-SECRET metadata, the Workspace Agent owns the provider tokens and does the
// fetching. The CP hands the queries down to the Agent and gets rows back — the token
// never leaves the container, and the CP never learns a ticket's description.
//
// Why the cache exists at all: picking a ticket happens BEFORE a session is started,
// which is when the Workspace is usually stopped. Without the cache the rail is empty
// exactly when it matters, and the alternative — waking the Workspace to render a list —
// re-opens the "Workspace never stops" hole docs/log/75 closed. So a stopped Workspace shows
// the cache with its "last fetched" stamp, and only the Start button starts anything.
const (
	// workItemsRefreshEvery rate-limits provider calls. The SSE tick is 4s; without this
	// every tick of every open tab would hit the GitHub API.
	workItemsRefreshEvery = 5 * time.Minute
	// workItemsMaxQueries caps saved queries per membership. Not a UI nicety: the rail
	// stays readable and the provider budget stays bounded (docs/log/80 §80.12).
	workItemsMaxQueries = 10
	// workItemsFetchTimeout bounds one Agent round trip (which fans out to the provider).
	workItemsFetchTimeout = 30 * time.Second
)

// workItemProviders is the set a saved query may name. The Agent holds the adapters
// (workspace/agent/internal/workitems); this is only the gate that stops a query being stored
// which nothing could ever resolve.
var workItemProviders = map[string]bool{"github": true, "jira": true, "bitbucket": true, "gitlab": true, "gitea": true}

// workItemFetchInFlight guards against stacking refreshes: every open tab's SSE tick
// asks whether a refresh is due, and without this each of them would spawn one.
// Package level (not a field) because the REST face and the events face construct
// separate workItemsAPI values but share the same memberships.
var workItemFetchInFlight sync.Map // membershipID -> struct{}

// resetWorkItemCommentCapability withdraws every cached row's posting capability for a membership
// whose Bitbucket connection just changed or went away, and starts a new generation so a fetch that
// began under the old connection cannot write its flags back (ReplaceWorkItemsAt). The generation
// lives in the database, so it holds across Control Plane processes. The rows stay (the rail keeps
// listing them); the next successful fetch under the new connection says what it may post.
//
// Not tied to the request: a client that hangs up must not leave the old capability in place.
func resetWorkItemCommentCapability(ctx context.Context, st store.WorkItemStore, mid string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := st.BumpWorkItemCommentGen(ctx, mid); err != nil {
		log.Printf("work items: withdrawing the comment capability of membership %s failed: %v", mid, err)
	}
}

type workItemsAPI struct {
	memberAuth
	store store.WorkItemStore
}

func newWorkItemsAPI(m *manager) workItemsAPI { return workItemsAPI{memberAuth{m}, m.store} }

// workItemDTO is the wire shape of one cached row. Note what is absent: body, comments,
// attachments. Those are read inside the session with `gh` / the `jira` CLI.
type workItemDTO struct {
	ID       string   `json:"id"`
	QueryID  string   `json:"queryId"`
	Provider string   `json:"provider"`
	Kind     string   `json:"kind"`
	Key      string   `json:"key"`
	Title    string   `json:"title"`
	State    string   `json:"state"`
	URL      string   `json:"url"`
	Assignee string   `json:"assignee"`
	Labels   []string `json:"labels"`
	// LabelColors maps a label name to its tracker colour ("rrggbb"). Never nil: the Console
	// reads it as an object.
	LabelColors map[string]string `json:"labelColors"`
	Repo        string            `json:"repo"`
	UpdatedAt   string            `json:"updatedAt"`
	// FetchedAt is when the list refresh that wrote the row finished. ObservedAt, ChecksAt and
	// MergeableAt are when the provider was asked for State, Checks and Mergeable; a row from before
	// those stamps, or a tracker search result, has none. The work-item board dates a card by them
	// and orders them against a session link's own observation (ADR 0143 decisions 1 and 6).
	FetchedAt   string `json:"fetchedAt,omitempty"`
	ObservedAt  string `json:"observedAt,omitempty"`
	ChecksAt    string `json:"checksAt,omitempty"`
	MergeableAt string `json:"mergeableAt,omitempty"`
	// Comments is the comment count from the provider's list response (GitHub, Bitbucket); null when
	// the provider does not say (Jira) or the Agent predates the field. Never 0 for "unknown".
	CommentCount *int `json:"commentCount"`
	// Checks and Mergeable are a pull request's CI and merge-conflict status (#1113). A row the
	// Agent did not read them for (an issue, a closed PR, Jira, Bitbucket, an older Agent) carries
	// the zero values: an empty checks state and "".
	Checks    workItemChecksDTO `json:"checks"`
	Mergeable string            `json:"mergeable"`
	// Type is the tracker's issue type, which the branch-name resolver maps to a kind (ADR 0103
	// decision 4). "" for a tracker without types, a pull request, or an older Agent.
	Type string `json:"type"`
	// CanComment is the Agent's word that the connection may post the report-back comment. Only
	// Bitbucket rows depend on it; false for an older Agent or a scope never recorded, and the
	// Console keeps such a row read-only.
	CanComment bool `json:"canComment"`
}

// workItemChecksDTO is the head commit's checks folded into counts. State is "success" /
// "failure" / "pending", or "" when there were none or they were not read — never green by
// default.
type workItemChecksDTO struct {
	State   string `json:"state"`
	Total   int    `json:"total"`
	Failed  int    `json:"failed"`
	Pending int    `json:"pending"`
	// AwaitingApproval is how many of Pending are workflow runs held for a maintainer's approval.
	// Only a panel's live read sets it; dropping it here would word the rail row as running.
	AwaitingApproval int `json:"awaitingApproval,omitempty"`
}

type workItemQueryDTO struct {
	ID        string `json:"id"`
	Provider  string `json:"provider"`
	Label     string `json:"label"`
	Query     string `json:"query"`
	RepoHint  string `json:"repoHint"`
	Enabled   bool   `json:"enabled"`
	Position  int    `json:"position"`
	FetchedAt string `json:"fetchedAt"`
	LastError string `json:"lastError"`
	// MatchTotal: 0 = the rail has every match, >0 = the tracker's count when the page left
	// rows out, -1 = rows were left out and the tracker gave no count (#1095).
	MatchTotal int `json:"matchTotal"`
}

type workItemSessionDTO struct {
	ID          string `json:"id"`
	Provider    string `json:"provider"`
	ItemKey     string `json:"itemKey"`
	SessionName string `json:"sessionName"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	CreatedAt   string `json:"createdAt"`
	// ItemURL is the page of a GitLab or Gitea / Forgejo item, absent for any other provider: their
	// keys name the server by host only, and the page is what tells two servers of one host apart.
	ItemURL string `json:"itemUrl,omitempty"`
}

// store.WorkItem.Comments is -1 when the count is unknown; the wire carries null.
func commentCountOut(n int) *int {
	if n < 0 {
		return nil
	}
	return &n
}

func commentCountIn(p *int) int {
	if p == nil || *p < 0 {
		return -1
	}
	return *p
}

func workItemToDTO(w store.WorkItem) workItemDTO {
	return workItemDTO{ID: w.ID, QueryID: w.QueryID, Provider: w.Provider, Kind: w.Kind,
		Key: w.Key, Title: w.Title, State: w.State, URL: w.URL, Assignee: w.Assignee,
		Labels: splitLabels(w.Labels), LabelColors: decodeLabelColors(w.LabelColors),
		Repo: w.Repo, UpdatedAt: w.UpdatedAt, CommentCount: commentCountOut(w.Comments),
		Checks: decodeWorkItemChecks(w.Checks), Mergeable: w.Mergeable, Type: w.ItemType, CanComment: w.CanComment,
		FetchedAt: w.FetchedAt, ObservedAt: w.ObservedAt, ChecksAt: w.ChecksAt, MergeableAt: w.MergeableAt}
}

func workItemQueryToDTO(q store.WorkItemQuery) workItemQueryDTO {
	return workItemQueryDTO{ID: q.ID, Provider: q.Provider, Label: q.Label, Query: q.Query,
		RepoHint: q.RepoHint, Enabled: q.Enabled, Position: q.Position,
		FetchedAt: q.FetchedAt, LastError: q.LastError, MatchTotal: q.MatchTotal}
}

func workItemSessionToDTO(s store.WorkItemSession) workItemSessionDTO {
	return workItemSessionDTO{ID: s.ID, Provider: s.Provider, ItemKey: s.ItemKey,
		SessionName: s.SessionName, Repo: s.Repo, Branch: s.Branch, CreatedAt: s.CreatedAt, ItemURL: s.ItemURL}
}

// ledgerItemURL is the page a ledger row keeps for a launch from a GitLab or Gitea / Forgejo item, ""
// for any other provider or a URL that cannot be such a page. Whether it is the key's own page is
// for the Console to judge when it reads the row, as it does for every URL it draws. A page too long
// to store is dropped whole, since cut off it would name another item.
func ledgerItemURL(provider, raw string) string {
	raw = strings.TrimSpace(raw)
	if (provider != "gitlab" && provider != "gitea") || len(raw) > 1024 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return "https://" + u.Host + u.EscapedPath()
}

// encodeLabelColors is the stored form of a row's label colours: "" when there are none, so a
// Jira row costs nothing and reads the same as a row cached before the column existed.
func encodeLabelColors(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeLabelColors is the inverse. It returns an empty map, never nil, and a column it cannot
// read costs the colours only — the row still renders, with colours derived from the names.
func decodeLabelColors(s string) map[string]string {
	out := map[string]string{}
	if s != "" {
		_ = json.Unmarshal([]byte(s), &out)
		if out == nil {
			out = map[string]string{}
		}
	}
	return out
}

// encodeWorkItemChecks is the stored form of a row's checks: "" when nothing was reported, so
// most rows cost nothing and read the same as a row cached before the column existed.
func encodeWorkItemChecks(c workItemChecksDTO) string {
	if c == (workItemChecksDTO{}) {
		return ""
	}
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeWorkItemChecks is the inverse; a column it cannot read costs the CI marker only.
func decodeWorkItemChecks(s string) workItemChecksDTO {
	var c workItemChecksDTO
	if s != "" && json.Unmarshal([]byte(s), &c) != nil {
		return workItemChecksDTO{}
	}
	return c
}

// splitLabels turns the stored comma-separated column into a slice.
//
// It returns an EMPTY slice, never nil. A nil slice marshals to JSON `null`, and the
// Console then does `item.labels.slice(...)` on it — which took the whole Console to a
// white screen the first time a ticket without labels reached the rail (there is no
// error boundary, so one null field kills the app, not just the section).
func splitLabels(s string) []string {
	if strings.TrimSpace(s) == "" {
		return []string{}
	}
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// workItemsPayloadWire is the response of GET /api/workitems and of the Refresh button's
// POST (the Console's `WorkItemPayload`, console/src/features/workitems/read.ts).
//
// was: map[string]any{"items":…, "queries":…, "sessions":…, "fetchedAt":…, "running":…}
//
// All five keys are unconditional, so none of them takes omitempty. The three slices are
// built with make(…, 0, n) by the caller and are therefore never nil, so they marshal to
// `[]` — a nil slice would be `null`, which is a different thing to the Console. Three
// call sites (list once, refresh twice) share this shape.
type workItemsPayloadWire struct {
	Items     []workItemDTO        `json:"items"`
	Queries   []workItemQueryDTO   `json:"queries"`
	Sessions  []workItemSessionDTO `json:"sessions"`
	FetchedAt string               `json:"fetchedAt"`
	Running   bool                 `json:"running"`
}

// workItemsPayload composes the GET /api/work-items body, shared by the REST handler and
// the /api/events push channel so both emit the identical shape.
//
// state is passed in because the events tick already resolved it — on ecs-ec2 State() is
// live AWS calls, and pulling it twice per tick doubles them (same reasoning as
// statsPayload).
func (a workItemsAPI) workItemsPayload(ctx context.Context, res *resolved, state string) (workItemsPayloadWire, *apiError) {
	mid := res.mv.MembershipID
	if state == "running" {
		// Fire-and-forget: the tick must never block on a provider round trip. The
		// result lands in the DB and the next tick emits it as a diff.
		a.refreshAsync(res, false)
	}
	queries, err := a.store.ListWorkItemQueries(ctx, mid)
	if err != nil {
		return workItemsPayloadWire{}, internalErr(err)
	}
	items, err := a.store.ListWorkItems(ctx, mid)
	if err != nil {
		return workItemsPayloadWire{}, internalErr(err)
	}
	sessions, err := a.store.ListWorkItemSessions(ctx, mid)
	if err != nil {
		return workItemsPayloadWire{}, internalErr(err)
	}
	qOut := make([]workItemQueryDTO, 0, len(queries))
	fetchedAt := ""
	for _, q := range queries {
		qOut = append(qOut, workItemQueryToDTO(q))
		// "Last fetched" is the OLDEST time among the enabled queries. Showing the
		// newest would claim that rows left stale by half the queries failing were
		// fetched just now.
		if q.Enabled && (fetchedAt == "" || (q.FetchedAt != "" && q.FetchedAt < fetchedAt)) {
			fetchedAt = q.FetchedAt
		}
	}
	iOut := make([]workItemDTO, 0, len(items))
	for _, w := range items {
		iOut = append(iOut, workItemToDTO(w))
	}
	sOut := make([]workItemSessionDTO, 0, len(sessions))
	for _, s := range sessions {
		sOut = append(sOut, workItemSessionToDTO(s))
	}
	return workItemsPayloadWire{
		Items: iOut, Queries: qOut, Sessions: sOut,
		FetchedAt: fetchedAt, Running: state == "running",
	}, nil
}

func (a workItemsAPI) list(w http.ResponseWriter, r *http.Request, res *resolved) {
	out, aerr := a.workItemsPayload(r.Context(), res, res.rt.State(r.Context()))
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// refresh is the Refresh button: forced (ignores the interval) and SYNCHRONOUS, because a
// button that returns the same stale list reads as broken. The list face stays async.
func (a workItemsAPI) refresh(w http.ResponseWriter, r *http.Request, res *resolved) {
	ctx := r.Context()
	state := res.rt.State(ctx)
	if state != "running" {
		// Never wake a Workspace just to render (ADR 0061 decision 1). When it is
		// stopped, return the cache as-is and let running=false explain why it is old.
		out, aerr := a.workItemsPayload(ctx, res, state)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	a.refreshNow(ctx, res, true)
	out, aerr := a.workItemsPayload(ctx, res, state)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// refreshAsync runs refreshNow in the background, at most one per membership.
func (a workItemsAPI) refreshAsync(res *resolved, force bool) {
	mid := res.mv.MembershipID
	if _, busy := workItemFetchInFlight.LoadOrStore(mid, struct{}{}); busy {
		return
	}
	go func() {
		defer workItemFetchInFlight.Delete(mid)
		// Not the caller's request ctx: it is cancelled as soon as the tick ends.
		ctx, cancel := context.WithTimeout(context.Background(), workItemsFetchTimeout)
		defer cancel()
		a.refreshNow(ctx, res, force)
	}()
}

// refreshNow fetches the due queries through the Agent and swaps their cached rows.
// Best effort: every failure is recorded on the query row (last_error) and shown in the
// rail rather than failing the request — a broken query must not hide the working ones.
func (a workItemsAPI) refreshNow(ctx context.Context, res *resolved, force bool) {
	mid := res.mv.MembershipID
	queries, err := a.store.ListWorkItemQueries(ctx, mid)
	if err != nil {
		return
	}
	cutoff := time.Now().UTC().Add(-workItemsRefreshEvery).Format(time.RFC3339)
	due := make([]store.WorkItemQuery, 0, len(queries))
	for _, q := range queries {
		if !q.Enabled {
			continue
		}
		if force || q.FetchedAt == "" || q.FetchedAt < cutoff {
			due = append(due, q)
		}
		if len(due) >= workItemsMaxQueries {
			break
		}
	}
	if len(due) == 0 {
		return
	}
	gen, gerr := a.store.WorkItemCommentGen(ctx, mid)
	// Taken before the Agent is asked, and stored as each row's observed_at. The Agent reads the
	// queries one after another, so this is when the batch began, not when each row was read: a
	// panel read made while the batch runs is kept over the batch's rows of that pull request even
	// when a later query saw a newer state. Erring that way costs one refresh interval at most; the
	// next refresh began after the panel read and replaces it.
	readAt := time.Now()
	rows, errs, truncs, err := fetchWorkItemsFromAgent(ctx, res.rt, due)
	now := store.NowTS()
	if err != nil {
		// The Agent was unreachable (just stopped, or restarting). Do not advance
		// fetched_at: doing so would pass the failure off as a fetch and stay quiet
		// about it for the next five minutes.
		fails := make([]store.WorkItemFetchFailure, 0, len(due))
		for _, q := range due {
			fails = append(fails, store.WorkItemFetchFailure{QueryID: q.ID, Message: err.Error()})
		}
		_ = a.store.RecordWorkItemFetchFailures(ctx, mid, readAt, fails)
		return
	}
	ok := make([]string, 0, len(due))
	items := make([]store.WorkItem, 0, 64)
	var fails []store.WorkItemFetchFailure
	fetch := make(map[string]store.WorkItemFetch, len(due))
	for _, q := range due {
		if msg := errs[q.ID]; msg != "" {
			// Keep a failed query's cached rows. Dropping them empties the rail on a
			// single 401. The kept rows no longer say what the current connection may post: a
			// failed read can mean the connection changed or lost access.
			fails = append(fails, store.WorkItemFetchFailure{QueryID: q.ID, FetchedAt: now, Message: msg, WithdrawCanComment: true})
			continue
		}
		ok = append(ok, q.ID)
		for _, it := range rows[q.ID] {
			it.ID = store.NewID()
			it.MembershipID = mid
			it.QueryID = q.ID
			it.FetchedAt = now
			it.ReadAt = readAt
			items = append(items, it)
		}
		fetch[q.ID] = store.WorkItemFetch{FetchedAt: now, MatchTotal: truncs[q.ID]}
	}
	// Every write below is conditioned, under the membership lock, on no later refresh having
	// written the query: a slow older refresh must not put its rows, count, stamp or error over
	// a newer one's (#5511).
	if len(ok) > 0 {
		genp := &gen
		if gerr != nil {
			// Without the generation there is no telling whether the connection changed.
			genp = nil
			for i := range items {
				items[i].CanComment = false
			}
		}
		if _, rerr := a.store.ReplaceWorkItemBatch(ctx, mid, ok, items, store.WorkItemBatch{At: readAt, Fetch: fetch}, genp); rerr != nil {
			// The stamp still advances (the rate limiter), with the failure shown on the query.
			for _, id := range ok {
				fails = append(fails, store.WorkItemFetchFailure{QueryID: id, FetchedAt: now, Message: rerr.Error()})
			}
		}
	}
	_ = a.store.RecordWorkItemFetchFailures(ctx, mid, readAt, fails)
}

// agentWorkItemsReq/Resp is the CP -> Agent contract. The CP sends the queries it owns
// and gets non-secret rows back; no token crosses in either direction.
type agentWorkItemsReq struct {
	Queries []agentWorkItemQuery `json:"queries"`
}

type agentWorkItemQuery struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Query    string `json:"query"`
}

type agentWorkItemsResp struct {
	Items []struct {
		QueryID      string            `json:"queryId"`
		Provider     string            `json:"provider"`
		Kind         string            `json:"kind"`
		Key          string            `json:"key"`
		Title        string            `json:"title"`
		State        string            `json:"state"`
		URL          string            `json:"url"`
		Assignee     string            `json:"assignee"`
		Labels       []string          `json:"labels"`
		LabelColors  map[string]string `json:"labelColors"`
		Repo         string            `json:"repo"`
		UpdatedAt    string            `json:"updatedAt"`
		CommentCount *int              `json:"commentCount"`
		Checks       workItemChecksDTO `json:"checks"`
		Mergeable    string            `json:"mergeable"`
		// CIHead is the head commit Checks and Mergeable were read for; "" from an Agent that does
		// not send it (the rows are then stamped without a head, as before #5514).
		CIHead     string `json:"ciHead"`
		Type       string `json:"type"`
		CanComment bool   `json:"canComment"`
	} `json:"items"`
	Errors []struct {
		QueryID string `json:"queryId"`
		Message string `json:"message"`
	} `json:"errors"`
	// Truncated lists the queries whose page left matches out; Total is 0 when the tracker gave
	// no count. An Agent from before #1095 sends none, which reads as "nothing left out".
	Truncated []struct {
		QueryID string `json:"queryId"`
		Total   int    `json:"total"`
	} `json:"truncated"`
}

// fetchWorkItemsFromAgent asks the running Agent to resolve the queries. Returns the rows
// per query id, the per-query error messages and the per-query match totals (in
// WorkItemQuery.MatchTotal's encoding, absent = 0); a transport-level failure comes back as
// the error (the caller then keeps the previous fetched_at, see refreshNow).
func fetchWorkItemsFromAgent(ctx context.Context, rt runtime.Runtime, queries []store.WorkItemQuery) (map[string][]store.WorkItem, map[string]string, map[string]int, error) {
	in := agentWorkItemsReq{Queries: make([]agentWorkItemQuery, 0, len(queries))}
	for _, q := range queries {
		in.Queries = append(in.Queries, agentWorkItemQuery{ID: q.ID, Provider: q.Provider, Query: q.Query})
	}
	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rt.Endpoint()+"/work-items/fetch", bytes.NewReader(body))
	if err != nil {
		return nil, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := rt.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := agentHTTPClient.Do(req)
	if err != nil {
		return nil, nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// A 404 means an Agent from before the fleet was rebuilt; say "unsupported"
		// rather than letting it read as a failure.
		if resp.StatusCode == http.StatusNotFound {
			return nil, nil, nil, &httpStatusError{resp.StatusCode, "this workspace agent does not support work items yet"}
		}
		return nil, nil, nil, &httpStatusError{resp.StatusCode, "agent refused the work item fetch"}
	}
	var out agentWorkItemsResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, nil, nil, err
	}
	rows := map[string][]store.WorkItem{}
	for _, it := range out.Items {
		rows[it.QueryID] = append(rows[it.QueryID], store.WorkItem{
			Provider: it.Provider, Kind: it.Kind, Key: it.Key, Title: it.Title,
			State: it.State, URL: it.URL, Assignee: it.Assignee,
			Labels: strings.Join(it.Labels, ","), LabelColors: encodeLabelColors(it.LabelColors),
			Repo: it.Repo, UpdatedAt: it.UpdatedAt, Comments: commentCountIn(it.CommentCount),
			Checks: encodeWorkItemChecks(it.Checks), Mergeable: it.Mergeable, ItemType: it.Type, CanComment: it.CanComment,
			CIHead: it.CIHead,
		})
	}
	errs := map[string]string{}
	for _, e := range out.Errors {
		errs[e.QueryID] = e.Message
	}
	truncs := map[string]int{}
	for _, t := range out.Truncated {
		truncs[t.QueryID] = -1
		if t.Total > 0 {
			truncs[t.QueryID] = t.Total
		}
	}
	return rows, errs, truncs, nil
}

type httpStatusError struct {
	code int
	msg  string
}

func (e *httpStatusError) Error() string { return e.msg }

// --- comment back to the ticket ----------------------------------------------

// workItemCommentMaxIn bounds the raw request the Console sends. The Agent accepts twice the
// worst-case escaped growth of this (6 bytes per byte), so a body read here always fits there.
const workItemCommentMaxIn = 256 << 10

// comment relays a human-approved draft to the Agent, which holds the tokens.
//
// Requires a running Workspace and does NOT start one. Everywhere else in this file
// that rule protects the idle clock; here it also keeps the meaning of the button
// honest — posting is a write against someone else's tracker, so it happens when the
// user is present and their workspace is up, not as a side effect of pressing a button
// on a stopped one.
//
// Held to the merge route's standard (ADR 0061, ADR 0113): the request must be the Console's own
// JSON request (the session cookie is SameSite=Lax, so a same-site page could otherwise send a
// text/plain no-cors POST), and the Agent is told it is a member's press by a member-origin mark
// signed over the exact body, because every session holds AGENT_TOKEN.
func (a workItemsAPI) comment(w http.ResponseWriter, r *http.Request, res *resolved) {
	if aerr := memberOriginRequestCheck(r); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	var in struct {
		Provider string `json:"provider"`
		Key      string `json:"key"`
		Body     string `json:"body"`
		// URL is the item's page as the panel showed it: the Agent posts to a GitLab or Gitea /
		// Forgejo item only while its connection still serves that page (#6297).
		URL string `json:"url,omitempty"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, workItemCommentMaxIn)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	if strings.TrimSpace(in.Key) == "" || strings.TrimSpace(in.Body) == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "key and body are required"})
		return
	}
	// The mark speaks for the workspace's own member.
	if res.ws.MembershipID == "" || res.ws.MembershipID != res.mv.MembershipID {
		writeAPIErr(w, &apiError{http.StatusForbidden, "forbidden", "only the workspace's own member can post from it"})
		return
	}
	ctx := r.Context()
	if res.rt.State(ctx) != "running" {
		writeAPIErr(w, &apiError{http.StatusConflict, "workspace_stopped",
			"start the workspace to post the comment (the tracker credentials live in it)"})
		return
	}
	// What is signed is what is sent: the normalised body, not the browser's bytes.
	// HTML escaping is off: it would turn every "<" into six bytes and push a body the provider
	// accepts past the Agent's cap.
	var pb bytes.Buffer
	enc := json.NewEncoder(&pb)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(in)
	payload := bytes.TrimRight(pb.Bytes(), "\n")
	const agentPath = "/work-items/comment"
	mark, aerr := a.mgr.memberOriginSign(res, http.MethodPost, agentPath, "", payload, time.Now())
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, res.rt.Endpoint()+agentPath, bytes.NewReader(payload))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if mark != "" {
		req.Header.Set(memberOriginHeader, mark)
	}
	if tok := res.rt.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := agentHTTPClient.Do(req)
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_unreachable", err.Error()})
		return
	}
	defer resp.Body.Close()
	// Pass the Agent's response through verbatim, success or failure. The provider's own
	// refusal is the most informative thing here; rephrasing it in the CP erases whether
	// the problem was permission or a missing issue.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	// A comment is a write against someone else's tracker: record who pressed Post, where, and how
	// it came out. The detail names the provider only: no token, no comment text.
	if a.mgr != nil && a.mgr.store != nil {
		_ = a.mgr.store.InsertAudit(context.Background(), store.AuditLog{ID: store.NewID(), TenantID: res.mv.TenantID,
			ActorKind: "user", ActorID: res.ident.ID, Action: "work_item.comment", Target: in.Key,
			Detail: "provider=" + in.Provider, HTTPStatus: resp.StatusCode, At: store.NowTS()})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// detail relays "read this pull request again, right now" to the Agent (docs/log/80 §80.24).
//
//   - A stopped Workspace answers 409 and is NOT started. Waking a workspace to render a panel is
//     the same hole as waking one to render the list (decision 1), and the Console falls back to
//     the cached row with a note.
//   - The Agent's response passes through verbatim. A pull request's answer is also written into
//     its cached rows (recordLiveDetail, ADR 0061 decision 24 as amended for #5501), so the rail
//     on every tab shows what the panel just read instead of a read up to five minutes older.
func (a workItemsAPI) detail(w http.ResponseWriter, r *http.Request, res *resolved) {
	var in struct {
		Provider string `json:"provider"`
		Key      string `json:"key"`
		// Kind is relayed untouched: "pr" for a cached row, empty for a reference that is not in
		// the inbox, which the Agent resolves (#1697). Dropping it here turns every lookup into a
		// pull request read.
		Kind string `json:"kind"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	if strings.TrimSpace(in.Key) == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "key is required"})
		return
	}
	// The wire contract: empty, "pr" or "issue". The Agent applies the same check; a typo must not
	// be read as "unknown reference" and answered as a success.
	switch in.Kind {
	case "", "pr", "issue":
	default:
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "kind must be empty, pr or issue"})
		return
	}
	ctx := r.Context()
	if res.rt.State(ctx) != "running" {
		writeAPIErr(w, &apiError{http.StatusConflict, "workspace_stopped",
			"start the workspace to read the pull request (the tracker credentials live in it)"})
		return
	}
	payload, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, res.rt.Endpoint()+"/work-items/detail", bytes.NewReader(payload))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := res.rt.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	readAt := time.Now()
	resp, err := agentHTTPClient.Do(req)
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_unreachable", err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// An Agent from before this feature. Say so, rather than letting a 404 read as a
		// deleted pull request (same treatment as the fetch route).
		writeAPIErr(w, &apiError{http.StatusConflict, "agent_outdated",
			"this workspace agent cannot read pull request details yet — restart the workspace"})
		return
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusOK {
		a.recordLiveDetail(ctx, res.mv.MembershipID, in.Provider, in.Key, body, readAt)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// liveDetailIn is the part of the Agent's /work-items/detail answer that the cached row also
// holds. Everything else the panel shows (reviews, diffstat, head SHA, merge gate) stays out of
// the cache, and the answer never carries a body.
type liveDetailIn struct {
	Provider    string            `json:"provider"`
	Key         string            `json:"key"`
	Kind        string            `json:"kind"`
	URL         string            `json:"url"`
	Title       string            `json:"title"`
	State       string            `json:"state"`
	Labels      []string          `json:"labels"`
	LabelColors map[string]string `json:"labelColors"`
	Checks      workItemChecksDTO `json:"checks"`
	Mergeable   string            `json:"mergeable"`
	// ChecksRead and MergeableRead say the Agent really read those two, every source of them in
	// full: an empty line or "unknown" is otherwise also what a failed, truncated or partial read
	// looks like. An Agent from before them sends neither, and its CI and mergeability are then
	// kept.
	ChecksRead    bool `json:"checksRead"`
	MergeableRead bool `json:"mergeableRead"`
	// HeadSHA is the commit the panel was drawn from, which CI and mergeability were read for.
	// The store keeps a value it could not re-read only while the head is the same (#5514).
	HeadSHA string `json:"headSha"`
}

// liveDetailWriteTimeout bounds the cache write: the panel's answer waits for it, and a slow or
// locked database must cost the rail its freshness, not the panel its answer.
const liveDetailWriteTimeout = 2 * time.Second

// recordLiveDetail writes the live read of a pull request, or of any GitLab or Gitea / Forgejo
// item, into its cached rows. readAt is when the
// Agent was asked: the store keeps it only where no later read, live or listed, is already there.
//
// Only an answer that is the item asked for, from the provider asked, is written, and of it only
// what the Agent says it read; a body it cannot read, a GitHub issue, a reference with no cached
// row, or a store error writes nothing and never fails the panel.
func (a workItemsAPI) recordLiveDetail(ctx context.Context, mid, provider, key string, body []byte, readAt time.Time) {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "github"
	}
	key = strings.TrimSpace(key)
	var d liveDetailIn
	if err := json.Unmarshal(body, &d); err != nil || d.Provider != provider ||
		d.Key != key || d.Title == "" || d.State == "" {
		return
	}
	forge := d.Provider == "gitlab" || d.Provider == "gitea"
	switch {
	case d.Kind == "pr" && (d.Provider == "github" || d.Provider == "bitbucket"):
	case forge && d.URL != "" && (d.Kind == "pr" || d.Kind == "issue"):
	default:
		return
	}
	live := store.WorkItemLive{
		Title: d.Title, State: d.State,
		Labels: strings.Join(d.Labels, ","), LabelColors: encodeLabelColors(d.LabelColors),
		Head: d.HeadSHA,
	}
	if forge {
		// The key names the server by host only, and a host can serve another forge by now: only the
		// rows of the page that was read are this item's.
		live.URL = d.URL
		// The list never reads a forge's CI, so a value written here would stay on the row after the
		// next push, with nothing to correct it.
		live.KeepChecks, live.KeepMergeable, live.Head = true, true, ""
	}
	// The list reads CI and mergeability for open pull requests only (closed ones have no
	// meaningful mergeability), so a closed one is written the way the list would write it.
	if !forge && (d.State == "open" || d.State == "in_progress") {
		live.Checks, live.Mergeable = encodeWorkItemChecks(d.Checks), d.Mergeable
		// GitHub's panel also counts held and queued workflow runs and unreported required
		// contexts, which the list and the watch do not read (ADR 0133 rule 6.2).
		live.PanelChecks = d.Provider == "github"
		// What the Agent could not read is kept rather than blanked; the rest is still written.
		live.KeepChecks, live.KeepMergeable = !d.ChecksRead, !d.MergeableRead
	}
	wctx, cancel := context.WithTimeout(ctx, liveDetailWriteTimeout)
	defer cancel()
	if _, err := a.store.UpdateWorkItemsLive(wctx, mid, d.Provider, key, live, readAt); err != nil {
		log.Printf("work items: live detail of %s not written to the cache: %v", key, err)
	}
}

// merge relays "merge this pull request" (a merge request on GitLab) to the Agent (ADR 0061,
// 2026-10-25 note on #2632, its Bitbucket note and the 2026-12-15 one on #6297).
//
// The second human-gated write, and it is held to a stricter standard than the report comment:
//   - It must be the Console's own JSON request. The session cookie is SameSite=Lax, so a page on
//     a same-site host (a preview app) can send a text/plain no-cors POST with it; the check below
//     runs before anything is read or signed (memberOriginRequestCheck, ADR 0113).
//   - The Agent is told it is a member's press, not a session's: every session holds AGENT_TOKEN,
//     so the Agent accepts this route only with a member-origin mark, signed here over the exact
//     body, for the workspace's own member.
//   - It requires a running Workspace and does NOT start one (the token lives there, and a merge
//     is made when the member is present).
//   - The Agent's answer passes through verbatim: GitHub's own refusal is what tells a moved head
//     from a protected branch.
//
// A Jira key (or anything else with nothing to merge) is refused here rather than at the Agent, so an
// old and a new Agent behave the same. `sha` is mandatory: it is the head commit the panel
// displayed, and without it the Agent would merge whatever the head is by now.
func (a workItemsAPI) merge(w http.ResponseWriter, r *http.Request, res *resolved) {
	if aerr := memberOriginRequestCheck(r); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	var in struct {
		Provider string `json:"provider"`
		Key      string `json:"key"`
		SHA      string `json:"sha"`
		Method   string `json:"method"`
		// CloseSourceBranch is Bitbucket's merge-time option; nil = the pull request's own setting.
		CloseSourceBranch *bool `json:"closeSourceBranch,omitempty"`
		// URL is the item's page as the panel showed it. A GitLab or Gitea / Forgejo key names its
		// server by host only, and the Agent refuses the merge when the connection no longer serves
		// that page.
		URL string `json:"url,omitempty"`
		// Base is the target branch the panel showed, for the same providers: it can change while
		// the head stays, and the Agent then refuses the merge.
		Base string `json:"base,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	switch in.Provider {
	case "":
		in.Provider = "github"
	case "github", "bitbucket", "gitlab", "gitea":
	default:
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_provider", "merging is available for GitHub, Bitbucket, GitLab and Gitea / Forgejo only"})
		return
	}
	if strings.TrimSpace(in.Key) == "" || strings.TrimSpace(in.SHA) == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "key and sha are required"})
		return
	}
	if in.Provider != "gitlab" && in.Provider != "gitea" {
		in.URL, in.Base = "", ""
	}
	switch in.Provider {
	case "bitbucket":
		switch in.Method {
		case "merge_commit", "squash", "fast_forward", "squash_fast_forward", "rebase_fast_forward", "rebase_merge":
		default:
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "method is not a Bitbucket merge strategy"})
			return
		}
	case "gitlab", "gitea":
		in.CloseSourceBranch = nil // the merge / pull request's own setting decides
		switch in.Method {
		case "merge", "squash", "rebase", "rebase_merge", "fast_forward", "squash_fast_forward":
		default:
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "method is not a GitLab or Gitea / Forgejo merge method"})
			return
		}
		if strings.TrimSpace(in.URL) == "" || in.Base == "" {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "url and base are required"})
			return
		}
	default:
		in.CloseSourceBranch = nil // a GitHub merge has no such option
		switch in.Method {
		case "merge", "squash", "rebase":
		default:
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "method must be merge, squash or rebase"})
			return
		}
	}
	// The mark speaks for the workspace's own member.
	if res.ws.MembershipID == "" || res.ws.MembershipID != res.mv.MembershipID {
		writeAPIErr(w, &apiError{http.StatusForbidden, "forbidden", "only the workspace's own member can merge from it"})
		return
	}
	ctx := r.Context()
	if res.rt.State(ctx) != "running" {
		writeAPIErr(w, &apiError{http.StatusConflict, "workspace_stopped",
			"start the workspace to merge the pull request (the " + in.Provider + " credentials live in it)"})
		return
	}
	// What is signed is what is sent: the normalised body, not the browser's bytes.
	payload, _ := json.Marshal(in)
	const agentPath = "/work-items/merge"
	mark, aerr := a.mgr.memberOriginSign(res, http.MethodPost, agentPath, "", payload, time.Now())
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, res.rt.Endpoint()+agentPath, bytes.NewReader(payload))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if mark != "" {
		req.Header.Set(memberOriginHeader, mark)
	}
	if tok := res.rt.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := agentHTTPClient.Do(req)
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_unreachable", err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// An Agent from before this feature has no such route. Say so instead of letting a bare
		// 404 read as a deleted pull request.
		writeAPIErr(w, &apiError{http.StatusConflict, "agent_outdated",
			"this workspace agent cannot merge pull requests yet — restart the workspace"})
		return
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	// A merge is a write against someone else's repository: leave a record of who pressed it,
	// on what, and how it came out. The detail names no token and no message text.
	if a.mgr != nil && a.mgr.store != nil {
		_ = a.mgr.store.InsertAudit(context.Background(), store.AuditLog{ID: store.NewID(), TenantID: res.mv.TenantID,
			ActorKind: "user", ActorID: res.ident.ID, Action: "work_item.merge", Target: in.Key,
			Detail: "provider=" + in.Provider + " method=" + in.Method + " sha=" + in.SHA, HTTPStatus: resp.StatusCode, At: store.NowTS()})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// --- saved queries -----------------------------------------------------------

func (a workItemsAPI) listQueries(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	rows, err := a.store.ListWorkItemQueries(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := make([]workItemQueryDTO, 0, len(rows))
	for _, q := range rows {
		out = append(out, workItemQueryToDTO(q))
	}
	writeJSON(w, http.StatusOK, out)
}

// validateWorkItemQuery normalizes an incoming query. An unknown provider is refused
// rather than saved as a row that can never fetch.
//
// This list is the ONLY place the Control Plane knows a provider exists. Everything
// else here is pass-through — the query text, the rows and the per-query error message
// all belong to the Agent, which is the only side holding a token (ADR 0061 decision 6.5).
// So adding Bitbucket cost one line here and nothing else in the CP.
func validateWorkItemQuery(mv store.MembershipView, in workItemQueryDTO) (store.WorkItemQuery, *apiError) {
	q := store.WorkItemQuery{
		MembershipID: mv.MembershipID,
		Provider:     strings.TrimSpace(in.Provider),
		Label:        strings.TrimSpace(in.Label),
		Query:        strings.TrimSpace(in.Query),
		RepoHint:     strings.TrimSpace(in.RepoHint),
		Enabled:      in.Enabled,
		Position:     in.Position,
	}
	if q.Provider == "" {
		q.Provider = "github"
	}
	if !workItemProviders[q.Provider] {
		return store.WorkItemQuery{}, &apiError{http.StatusBadRequest, "bad_provider", "provider must be github, jira, bitbucket, gitlab or gitea"}
	}
	if q.Query == "" {
		return store.WorkItemQuery{}, &apiError{http.StatusBadRequest, "bad_query", "query is required"}
	}
	if len(q.Query) > 400 {
		return store.WorkItemQuery{}, &apiError{http.StatusBadRequest, "bad_query", "query is too long"}
	}
	if q.Label == "" {
		q.Label = q.Query
	}
	return q, nil
}

func (a workItemsAPI) createQuery(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	var in workItemQueryDTO
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	q, aerr := validateWorkItemQuery(mv, in)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	rows, err := a.store.ListWorkItemQueries(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if len(rows) >= workItemsMaxQueries {
		writeAPIErr(w, &apiError{http.StatusConflict, "too_many_queries", "the saved query limit is reached"})
		return
	}
	for _, row := range rows {
		if row.Position >= q.Position {
			q.Position = row.Position + 1
		}
	}
	q.ID = store.NewID()
	q.CreatedAt = store.NowTS()
	if err := a.store.CreateWorkItemQuery(r.Context(), q); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, workItemQueryToDTO(q))
}

func (a workItemsAPI) updateQuery(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	cur, ok, err := a.store.GetWorkItemQuery(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok || cur.MembershipID != mv.MembershipID {
		writeAPIErr(w, &apiError{http.StatusNotFound, "not_found", "no such query"})
		return
	}
	in := workItemQueryToDTO(cur)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	q, aerr := validateWorkItemQuery(mv, in)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	q.ID = cur.ID
	q.CreatedAt = cur.CreatedAt
	if err := a.store.UpdateWorkItemQuery(r.Context(), q); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, workItemQueryToDTO(q))
}

func (a workItemsAPI) deleteQuery(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	if err := a.store.DeleteWorkItemQuery(r.Context(), r.PathValue("id"), mv.MembershipID); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- ledger ------------------------------------------------------------------

// createSession records "this ticket was started as that session". Idempotent per
// (item, session) so a retried launch does not double the row.
func (a workItemsAPI) createSession(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	var in workItemSessionDTO
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	rec := store.WorkItemSession{
		MembershipID: mv.MembershipID,
		Provider:     strings.TrimSpace(in.Provider),
		ItemKey:      strings.TrimSpace(in.ItemKey),
		SessionName:  strings.TrimSpace(in.SessionName),
		Repo:         strings.TrimSpace(in.Repo),
		Branch:       strings.TrimSpace(in.Branch),
	}
	if rec.ItemKey == "" || rec.SessionName == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "itemKey and sessionName are required"})
		return
	}
	if rec.Provider == "" {
		rec.Provider = "github"
	}
	rec.ItemURL = ledgerItemURL(rec.Provider, in.ItemURL)
	rows, err := a.store.ListWorkItemSessions(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	for _, row := range rows {
		if row.ItemKey == rec.ItemKey && row.SessionName == rec.SessionName {
			writeJSON(w, http.StatusOK, workItemSessionToDTO(row))
			return
		}
	}
	rec.ID = store.NewID()
	rec.CreatedAt = store.NowTS()
	if err := a.store.CreateWorkItemSession(r.Context(), rec); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, workItemSessionToDTO(rec))
}

func (a workItemsAPI) deleteSession(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	if err := a.store.DeleteWorkItemSession(r.Context(), r.PathValue("id"), mv.MembershipID); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// liveOfWatchRead maps a watched pull request's read (the Agent's watch source, ADR 0133) onto the
// columns a panel's live read writes (recordLiveDetail), under the same rules: only what the read
// confirmed is written, a merged or closed pull request is written the way the list writes one
// (state "done", no CI or mergeability marker), and the head it saw rides with the value.
//
// What the watch's read does not see is kept, not blanked: labels (KeepLabels), and CI or
// mergeability when the read says it could not refresh them (Stale). A Partial or Unverified check
// view (checks left unread, or an answer that was not a whole list) confirms no CI line and is kept
// as stored, except a failure it did observe: a failed check stays failed whatever else is unread,
// as for the panel (#5514), written with the observed counts (not the unread ones) as a lower bound.
//
// Like the list rail's GraphQL rollup, and unlike the panel, the watch does not look up queued
// workflow runs or required contexts nobody has reported, so a line it calls passed can read higher
// than the panel's while such a run exists (ADR 0133 rule 6.2). Where a panel stored a line with
// more entries for the same head, the store keeps that one (keepsPanelChecks); otherwise the rail
// shows what the watch bar shows.
func liveOfWatchRead(r watchingress.PRRead) store.WorkItemLive {
	live := store.WorkItemLive{Title: r.Title, KeepLabels: true}
	switch r.State {
	case "open":
		live.State = "open"
	case "draft":
		live.State = "in_progress"
	default: // merged, closed
		live.State = "done"
		return live
	}
	live.Head = r.Head
	c := r.Checks
	// A failure outranks anything still running (as the panel's fold has it), though the watch bar
	// says "running" while it is still failing so far.
	partial := c.Partial || c.Unverified
	live.KeepChecks = r.Stale || (partial && c.Failed == 0)
	if !live.KeepChecks {
		total := c.Total
		if partial {
			// The counts are a lower bound: not the unread ones as well.
			total = max(c.Observed, c.Failed+c.Pending)
		}
		state := ""
		switch {
		case c.Failed > 0:
			state = "failure"
		case c.Pending > 0 || c.State == "running":
			state = "pending"
		case total > 0 && c.State == "passed":
			state = "success"
		}
		live.Checks = encodeWorkItemChecks(workItemChecksDTO{State: state, Total: total, Failed: c.Failed, Pending: c.Pending})
	}
	live.KeepMergeable = r.Stale || r.MergeUnread
	if !live.KeepMergeable {
		live.Mergeable = map[string]string{"mergeable": "clean", "conflict": "conflict"}[r.Merge]
		if live.Mergeable == "" {
			live.Mergeable = "unknown"
		}
	}
	return live
}

// recordWatchPRRead writes one watched pull request's read into the member's cached rows of it.
// It reports how many rows changed: none for a key with no cached row, or when every row holds
// something newer (UpdateWorkItemsLive).
func recordWatchPRRead(ctx context.Context, st store.WorkItemStore, membershipID, key string, r watchingress.PRRead, readAt time.Time) (int64, error) {
	wctx, cancel := context.WithTimeout(ctx, liveDetailWriteTimeout)
	defer cancel()
	return st.UpdateWorkItemsLive(wctx, membershipID, "github", key, liveOfWatchRead(r), readAt)
}
