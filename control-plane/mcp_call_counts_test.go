package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/egresssrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcalls"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// meterAgent plays the Agent's /workspace/mcp-calls: it answers the report it holds and records
// the cursor each pull sent.
type meterAgent struct {
	mu      sync.Mutex
	report  map[string]any
	status  int
	queries []string
	// takesCollected makes it serve PUT /workspace/mcp-calls/collected (an Agent from #5631 on);
	// collected holds what each PUT carried.
	takesCollected  bool
	collectedStatus int
	collected       []mcpcalls.Collected
	srv             *httptest.Server
}

func newMeterAgent(t *testing.T) *meterAgent {
	t.Helper()
	a := &meterAgent{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions":
			_, _ = w.Write([]byte(`{"sessions":[]}`))
		case "/workspace/mcp-calls":
			a.mu.Lock()
			defer a.mu.Unlock()
			a.queries = append(a.queries, r.URL.RawQuery)
			if a.status != 0 {
				w.WriteHeader(a.status)
				return
			}
			_ = json.NewEncoder(w).Encode(a.report)
		case "/workspace/mcp-calls/collected":
			a.mu.Lock()
			defer a.mu.Unlock()
			if !a.takesCollected || r.Method != http.MethodPut {
				http.NotFound(w, r)
				return
			}
			if a.collectedStatus != 0 {
				w.WriteHeader(a.collectedStatus)
				return
			}
			var c mcpcalls.Collected
			if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			a.collected = append(a.collected, c)
			// An Agent keeps every date and definition named.
			taken := []mcpcalls.CollectedTaken{}
			for _, d := range c.Days {
				t := mcpcalls.CollectedTaken{Date: d.Date}
				for _, def := range d.Defs {
					t.IDs = append(t.IDs, def.ID)
				}
				taken = append(taken, t)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"marked": len(taken), "taken": taken})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *meterAgent) set(rep map[string]any) {
	a.mu.Lock()
	a.report = rep
	a.mu.Unlock()
}

func (a *meterAgent) seen() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.queries...)
}

type meterDef map[string]any

func meterDay(date string, closed, partial bool, defs ...meterDef) map[string]any {
	if defs == nil {
		defs = []meterDef{}
	}
	return map[string]any{"date": date, "closed": closed, "partial": partial, "defs": defs}
}

func meterReport(run, open, cursor string, days ...map[string]any) map[string]any {
	return map[string]any{"run": run, "open": open, "cursor": cursor, "days": days}
}

// mcpCallsFixture is a member of "sales" with one tenant definition (gmail), and their Agent.
func mcpCallsFixture(t *testing.T) (*store.SQL, *manager, store.Workspace, *meterAgent, stubRuntime) {
	t.Helper()
	st, mgr, tn, _, ws := usageHourFixture(t)
	if err := st.CreateMCPServer(context.Background(), store.MCPServerRow{
		ID: "gmail", TenantID: tn.ID, Name: "gmail", Transport: "http", URL: "https://gmailmcp.example/mcp",
		Targets: "session", Enabled: true, Auth: "oauth", CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	ag := newMeterAgent(t)
	rt := stubRuntime{endpoint: ag.srv.URL, token: "tok"}
	mgr.rtFactory = stubFactory{rt: rt}
	return st, mgr, ws, ag, rt
}

func storedMCPCalls(t *testing.T, st *store.SQL, tenantID string) (map[string]store.MCPCallDayLabelled, map[string]store.MCPCallCount) {
	t.Helper()
	days, counts, err := st.ListMCPCalls(context.Background(), tenantID, "", "2000-01-01", "2100-01-01")
	if err != nil {
		t.Fatal(err)
	}
	dm := map[string]store.MCPCallDayLabelled{}
	for _, d := range days {
		dm[d.Day] = d
	}
	cm := map[string]store.MCPCallCount{}
	for _, c := range counts {
		cm[c.Day+"/"+c.ServerID] = c
	}
	return dm, cm
}

// Totals keep the higher value and the flags stay set, so an older or repeated report never
// moves anything back. Only the tenant's own definitions are stored, and the cursor goes back to
// the Agent with the run that gave it.
func TestMCPCallsPullKeepsTheHigherAndTenantDefinitionsOnly(t *testing.T) {
	ctx := context.Background()
	st, mgr, ws, ag, rt := mcpCallsFixture(t)
	today := time.Now().UTC().Format(usageDayFmt)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(usageDayFmt)

	ag.set(meterReport("run-1", today, yesterday,
		meterDay(yesterday, false, false,
			meterDef{"id": "gmail", "sent": 5, "assumed": 1, "limited": 0, "partial": false},
			meterDef{"id": "mine", "sent": 9, "assumed": 0, "limited": 0, "partial": false}),
		meterDay(today, false, true)))
	if err := mgr.pullMCPCalls(ctx, ws, rt); err != nil {
		t.Fatal(err)
	}
	days, counts := storedMCPCalls(t, st, ws.TenantID)
	if len(days) != 2 || days[yesterday].Closed || !days[today].Partial || days[today].UserKey != "w-acme-co-jp" {
		t.Fatalf("days %+v", days)
	}
	if len(counts) != 1 || counts[yesterday+"/gmail"].Sent != 5 || counts[yesterday+"/gmail"].Assumed != 1 {
		t.Fatalf("only the tenant's definition is stored: %+v", counts)
	}
	if since, run, _ := st.MCPCallCursor(ctx, ws.MembershipID); since != yesterday || run != "run-1" {
		t.Fatalf("cursor %q %q", since, run)
	}

	// An older copy of the Agent's store answers lower counts and no flags: nothing moves back.
	ag.set(meterReport("run-2", today, today,
		meterDay(yesterday, true, false, meterDef{"id": "gmail", "sent": 3, "assumed": 0, "limited": 2, "partial": true}),
		meterDay(today, false, false)))
	if err := mgr.pullMCPCalls(ctx, ws, rt); err != nil {
		t.Fatal(err)
	}
	days, counts = storedMCPCalls(t, st, ws.TenantID)
	c := counts[yesterday+"/gmail"]
	if c.Sent != 5 || c.Assumed != 1 || c.Limited != 2 || !c.Partial {
		t.Fatalf("each count keeps its highest, partial stays: %+v", c)
	}
	if !days[yesterday].Closed || !days[today].Partial {
		t.Fatalf("closed and partial only move one way: %+v", days)
	}
	if q := ag.seen(); len(q) != 2 || q[0] != "" || q[1] != "run=run-1&since="+yesterday {
		t.Fatalf("the first pull asks for everything, the next one from the cursor of its run: %q", q)
	}
}

// A report below what the CP already stored (an older copy of the Agent's store came back) gets
// the stored totals handed back, so the Agent can mark those dates partial. A report that is not
// below sends nothing, and an Agent without the route is not a failed pull.
func TestMCPCallsHandsBackTheTotalsAReportCameInBelow(t *testing.T) {
	ctx := context.Background()
	st, mgr, ws, ag, rt := mcpCallsFixture(t)
	today := time.Now().UTC().Format(usageDayFmt)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(usageDayFmt)
	ag.mu.Lock()
	ag.takesCollected = true
	ag.mu.Unlock()
	sent := func() []mcpcalls.Collected {
		ag.mu.Lock()
		defer ag.mu.Unlock()
		return append([]mcpcalls.Collected(nil), ag.collected...)
	}

	ag.set(meterReport("run-1", today, today,
		meterDay(yesterday, true, false, meterDef{"id": "gmail", "sent": 5, "assumed": 0, "limited": 0, "partial": false}),
		meterDay(today, false, false, meterDef{"id": "gmail", "sent": 2, "assumed": 0, "limited": 0, "partial": false})))
	if err := mgr.pullMCPCalls(ctx, ws, rt); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 0 {
		t.Fatalf("nothing is below what was stored: %+v", got)
	}

	// The restored store has yesterday lower and today not at all.
	ag.set(meterReport("run-2", today, today,
		meterDay(yesterday, true, false, meterDef{"id": "gmail", "sent": 3, "assumed": 0, "limited": 0, "partial": false})))
	if err := mgr.pullMCPCalls(ctx, ws, rt); err != nil {
		t.Fatal(err)
	}
	got := sent()
	if len(got) != 1 || got[0].Run != "run-2" || len(got[0].Days) != 2 ||
		got[0].Days[0].Date != yesterday || got[0].Days[0].Defs[0] != (mcpcalls.CollectedDef{ID: "gmail", Sent: 5}) ||
		got[0].Days[1].Date != today || got[0].Days[1].Defs[0] != (mcpcalls.CollectedDef{ID: "gmail", Sent: 2}) {
		t.Fatalf("the stored totals above the report go back: %+v", got)
	}

	// An Agent that does not serve the route yet: the pull still succeeds.
	ag.mu.Lock()
	ag.takesCollected = false
	ag.mu.Unlock()
	if err := mgr.pullMCPCalls(ctx, ws, rt); err != nil {
		t.Fatalf("an Agent without the route: %v", err)
	}
	// One that fails it: the pull reports it and the cursor stays, so the next pull asks from the
	// same place and hands the dates before the new cursor back again rather than never.
	ag.set(meterReport("run-3", today, today,
		meterDay(yesterday, true, false, meterDef{"id": "gmail", "sent": 1, "assumed": 0, "limited": 0, "partial": false})))
	ag.mu.Lock()
	ag.takesCollected, ag.collectedStatus = true, http.StatusInternalServerError
	ag.mu.Unlock()
	before, beforeRun, _ := st.MCPCallCursor(ctx, ws.MembershipID)
	if err := mgr.pullMCPCalls(ctx, ws, rt); err == nil {
		t.Fatal("a failed hand-back is reported")
	}
	if since, run, _ := st.MCPCallCursor(ctx, ws.MembershipID); since != before || run != beforeRun {
		t.Fatalf("a failed hand-back moved the cursor: %q %q, was %q %q", since, run, before, beforeRun)
	}
	ag.mu.Lock()
	ag.collectedStatus = 0
	ag.mu.Unlock()
	if err := mgr.pullMCPCalls(ctx, ws, rt); err != nil {
		t.Fatal(err)
	}
	if q := ag.seen(); q[len(q)-1] != "run="+beforeRun+"&since="+before {
		t.Fatalf("the retry asks from the old cursor: %q", q[len(q)-1])
	}
	got = sent()
	if last := got[len(got)-1]; last.Run != "run-3" || last.Days[0].Date != yesterday || last.Days[0].Defs[0].Sent != 5 {
		t.Fatalf("the retry hands yesterday back: %+v", last)
	}
	if since, run, _ := st.MCPCallCursor(ctx, ws.MembershipID); since != today || run != "run-3" {
		t.Fatalf("the cursor moves once the hand-back is taken: %q %q", since, run)
	}
}

func TestMCPCallsPullRefusesAReportItCannotTrust(t *testing.T) {
	ctx := context.Background()
	today := time.Now().UTC().Format(usageDayFmt)
	future := time.Now().UTC().AddDate(0, 0, 3).Format(usageDayFmt)
	for name, rep := range map[string]map[string]any{
		"open date ahead of the clock": meterReport("r", future, future, meterDay(future, false, false)),
		"assumed above sent":           meterReport("r", today, today, meterDay(today, false, false, meterDef{"id": "gmail", "sent": 1, "assumed": 2})),
		"negative count":               meterReport("r", today, today, meterDay(today, false, false, meterDef{"id": "gmail", "sent": -1})),
		"date after the open date":     meterReport("r", today, today, meterDay(future, false, false)),
		"no run":                       meterReport("", today, today, meterDay(today, false, false)),
		"cursor after the open date":   meterReport("r", today, future),
		"malformed date":               meterReport("r", today, today, meterDay("2027-1-1", false, false)),
	} {
		t.Run(name, func(t *testing.T) {
			st, mgr, ws, ag, rt := mcpCallsFixture(t)
			ag.set(rep)
			if err := mgr.pullMCPCalls(ctx, ws, rt); err == nil {
				t.Fatal("the report was accepted")
			}
			if days, _ := storedMCPCalls(t, st, ws.TenantID); len(days) != 0 {
				t.Fatalf("stored %+v", days)
			}
			if since, run, _ := st.MCPCallCursor(ctx, ws.MembershipID); since != "" || run != "" {
				t.Fatalf("the cursor moved: %q %q", since, run)
			}
		})
	}
}

func TestMCPCallsAnOlderAgentIsNotAnError(t *testing.T) {
	_, mgr, ws, ag, rt := mcpCallsFixture(t)
	ag.status = http.StatusNotFound
	if err := mgr.pullMCPCalls(context.Background(), ws, rt); !errors.Is(err, mcpcalls.ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

// The Stop the CP issues collects first on any runtime (stubRuntime names no box, so the usage
// history does not pull here); a Stop that must not call the Agent does not.
func TestMCPCallsPulledBeforeAStopOnEveryRuntime(t *testing.T) {
	ctx := context.Background()
	st, mgr, ws, ag, rt := mcpCallsFixture(t)
	today := time.Now().UTC().Format(usageDayFmt)
	ag.set(meterReport("r", today, today, meterDay(today, false, false, meterDef{"id": "gmail", "sent": 2})))
	if err := mgr.stopRecorded(ctx, ws, rt, false); err != nil {
		t.Fatal(err)
	}
	if q := ag.seen(); len(q) != 0 {
		t.Fatalf("a Stop without a pull called the Agent: %q", q)
	}
	if err := mgr.stopRecorded(ctx, ws, rt, true); err != nil {
		t.Fatal(err)
	}
	if _, counts := storedMCPCalls(t, st, ws.TenantID); counts[today+"/gmail"].Sent != 2 {
		t.Fatalf("counts %+v", counts)
	}
}

func TestMCPCallsCollectedOnTheSweep(t *testing.T) {
	st, mgr, ws, ag, _ := mcpCallsFixture(t)
	today := time.Now().UTC().Format(usageDayFmt)
	ag.set(meterReport("r", today, today, meterDay(today, false, false, meterDef{"id": "gmail", "sent": 4})))
	u := newUsageSampler(mgr, 5*time.Minute)
	u.sample(context.Background())
	u.mcpWG.Wait()
	if _, counts := storedMCPCalls(t, st, ws.TenantID); counts[today+"/gmail"].Sent != 4 {
		t.Fatalf("counts %+v", counts)
	}
}

func TestAdminMCPCallsScopeAndShape(t *testing.T) {
	ctx := context.Background()
	st, mgr, tn, wmem := cloudCostFixture(t)
	other, _ := st.CreateTenant(ctx, "ops", "運用")
	oi, _ := st.UpsertIdentity(ctx, "o@x.co.jp", "o-x-co-jp", "")
	om, _ := st.EnsureMembership(ctx, oi.ID, other.ID, "member")
	if err := st.CreateMCPServer(ctx, store.MCPServerRow{
		ID: "gmail", TenantID: tn.ID, Name: "gmail", Label: "Gmail", Transport: "http", URL: "https://gmailmcp.example/mcp",
		Targets: "session", Enabled: true, Auth: "oauth", DailyCallLimit: 5, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPAdoption(ctx, wmem.ID, tn.ID, "r", []store.MCPAdoption{{ServerID: "gmail", Revision: 1}}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().AddDate(0, 0, -1).Format(usageDayFmt)
	quiet := time.Now().UTC().Format(usageDayFmt)
	if err := st.FoldMCPCalls(ctx, wmem.ID, tn.ID,
		[]store.MCPCallDay{{Day: day, Closed: true}, {Day: quiet, Partial: true}},
		[]store.MCPCallCount{{Day: day, ServerID: "gmail", Sent: 7, Assumed: 2}}, "", "", quiet, "r"); err != nil {
		t.Fatal(err)
	}
	if err := st.FoldMCPCalls(ctx, om.ID, other.ID, []store.MCPCallDay{{Day: day}},
		[]store.MCPCallCount{{Day: day, ServerID: "x", Sent: 1}}, "", "", day, "r"); err != nil {
		t.Fatal(err)
	}
	api := newAdminAPI(mgr)
	get := func(slug, email, query string) (int, mcpcalls.Response) {
		r := httptest.NewRequest(http.MethodGet, "/api/admin/tenants/"+slug+"/mcp-calls"+query, nil)
		r.SetPathValue("slug", slug)
		r.Header.Set("X-Forwarded-Email", email)
		w := httptest.NewRecorder()
		api.adminMCPCalls(w, r)
		var body mcpcalls.Response
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	code, body := get("sales", "boss@acme.co.jp", "")
	if code != 200 || len(body.Servers) != 1 || body.Servers[0].Label != "Gmail" || len(body.Members) != 1 {
		t.Fatalf("tenant admin: %d %+v", code, body)
	}
	m := body.Members[0]
	if m.UserKey != "w-acme-co-jp" || len(m.Days) != 2 {
		t.Fatalf("member %+v", m)
	}
	// The limit, the revision, and what the member's Agent adopted of it.
	if s := body.Servers[0]; s.DailyCallLimit != 5 || s.LimitRevision != 1 || len(m.Adopted) != 1 ||
		m.Adopted[0].ServerID != "gmail" || m.Adopted[0].Revision != 1 || m.Adopted[0].ReportedAt == "" {
		t.Fatalf("server %+v adopted %+v", s, m.Adopted)
	}
	if d := m.Days[0]; d.Day != day || !d.Closed || len(d.Counts) != 1 || d.Counts[0] != (mcpcalls.CountWire{ServerID: "gmail", Sent: 7, Assumed: 2}) {
		t.Fatalf("day %+v", d)
	}
	if d := m.Days[1]; d.Day != quiet || !d.Partial || d.Counts == nil || len(d.Counts) != 0 {
		t.Fatalf("a collected date without calls is an empty list, not missing: %+v", d)
	}
	if code, _ := get("ops", "boss@acme.co.jp", ""); code != 403 {
		t.Fatalf("another tenant: %d", code)
	}
	if code, _ := get("sales", "w@acme.co.jp", ""); code != 403 {
		t.Fatalf("a member on the admin view: %d", code)
	}
	if code, _ := get("sales", "boss@acme.co.jp", "?from="+quiet+"&to="+day); code != 400 {
		t.Fatalf("an inverted range: %d", code)
	}
	if code, body := get("sales", "boss@acme.co.jp", "?from="+quiet+"&to="+quiet); code != 200 || len(body.Members) != 1 || len(body.Members[0].Days) != 1 {
		t.Fatalf("the range bounds the days: %d %+v", code, body)
	}

	// A Google definition is marked, and a second member's counts show on the tenant view only.
	if err := st.CreateMCPServer(ctx, store.MCPServerRow{
		ID: "drive", TenantID: tn.ID, Name: "drive", Transport: "http", URL: "https://drivemcp.googleapis.com/mcp/v1",
		Targets: "session", Enabled: true, Auth: "oauth", CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	vi, _ := st.UpsertIdentity(ctx, "v@acme.co.jp", "v-acme-co-jp", "")
	vm, _ := st.EnsureMembership(ctx, vi.ID, tn.ID, "member")
	if err := st.FoldMCPCalls(ctx, vm.ID, tn.ID, []store.MCPCallDay{{Day: day}},
		[]store.MCPCallCount{{Day: day, ServerID: "drive", Sent: 4}}, "", "", day, "r"); err != nil {
		t.Fatal(err)
	}
	_, body = get("sales", "boss@acme.co.jp", "")
	google := map[string]bool{}
	for _, s := range body.Servers {
		google[s.ID] = s.Google
	}
	if len(body.Members) != 2 || len(google) != 2 || !google["drive"] || google["gmail"] {
		t.Fatalf("tenant view: %+v", body)
	}
	for _, mw := range body.Members {
		if mw.MembershipID == vm.ID && mw.Adopted != nil {
			t.Fatalf("a member whose Agent reported nothing has no adoption: %+v", mw)
		}
	}
	mine := func(mv store.MembershipView, query string) (int, mcpcalls.Response) {
		r := httptest.NewRequest(http.MethodGet, "/api/usage/me/mcp-calls"+query, nil)
		w := httptest.NewRecorder()
		api.myMCPCalls(w, r, store.Identity{}, mv)
		var body mcpcalls.Response
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	// A disabled definition never distributed gets a coverage row (zero, partial) from a date
	// stored complete except for its write-ahead definitions: the member's own view does not show
	// it, and the date reads partial there instead. A row a report named stays, even once its
	// definition is disabled.
	for _, d := range []store.MCPServerRow{
		{ID: "draft", Name: "draft", Label: "Not yet", URL: "https://draft.example/mcp", Auth: "oauth", DailyCallLimit: 3},
		{ID: "wiki", Name: "wiki", URL: "https://wiki.example/mcp"},
	} {
		d.TenantID, d.Transport, d.Targets, d.CreatedAt, d.UpdatedAt = tn.ID, "http", "session", store.NowTS(), store.NowTS()
		if err := st.CreateMCPServer(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	early := time.Now().UTC().AddDate(0, 0, -2).Format(usageDayFmt)
	if err := st.FoldMCPCalls(ctx, wmem.ID, tn.ID, []store.MCPCallDay{{Day: day, Closed: true}, {Day: early, Closed: true}},
		[]store.MCPCallCount{{Day: day, ServerID: "draft", Partial: true, Coverage: true}, {Day: day, ServerID: "wiki", Partial: true},
			{Day: early, ServerID: "draft", Partial: true, Coverage: true}}, "", "", day, "r"); err != nil {
		t.Fatal(err)
	}
	code, body = mine(store.MembershipView{MembershipID: wmem.ID, TenantID: tn.ID, TenantSlug: "sales"}, "")
	if code != 200 || len(body.Members) != 1 || body.Members[0].MembershipID != wmem.ID || len(body.Members[0].Days) != 3 ||
		len(body.Servers) != 2 || body.Servers[0].ID != "gmail" || body.Servers[1].ID != "wiki" || body.Members[0].Adopted != nil {
		t.Fatalf("own view: one member, the definitions they have counts for, no adoption: %d %+v", code, body)
	}
	for _, d := range body.Members[0].Days {
		wiki, gmail := false, false
		for _, c := range d.Counts {
			if c.ServerID == "draft" {
				t.Fatalf("a definition never distributed shows on the member's own view: %+v", d)
			}
			wiki = wiki || (c.ServerID == "wiki" && c.Partial && c.Sent == 0)
			gmail = gmail || (c.ServerID == "gmail" && !c.Partial && c.Sent == 7)
		}
		if d.Day == day && (d.Partial || !wiki || !gmail) {
			t.Fatalf("a hidden row leaves the others as they are (gmail complete), and the reported zero row of a disabled definition stays: %+v", d)
		}
		if d.Day == early && (!d.Partial || len(d.Counts) != 0) {
			t.Fatalf("a date with only hidden rows reads partial: %+v", d)
		}
	}
	_, body = get("sales", "boss@acme.co.jp", "")
	for _, s := range body.Servers {
		if s.ID == "draft" && (s.DailyCallLimit != 0 || s.LimitRevision != 0) {
			t.Fatalf("a disabled definition carries no limit to compare: %+v", s)
		}
	}
	if code, body := mine(store.MembershipView{MembershipID: om.ID, TenantID: other.ID, TenantSlug: "ops"}, ""); code != 200 ||
		len(body.Members) != 1 || len(body.Servers) != 0 || body.Members[0].Days[0].Counts[0].ServerID != "x" {
		t.Fatalf("another tenant's member sees their own only: %d %+v", code, body)
	}
	if code, _ := mine(store.MembershipView{MembershipID: wmem.ID, TenantID: tn.ID, TenantSlug: "sales"}, "?from="+quiet+"&to="+day); code != 400 {
		t.Fatalf("own view, an inverted range: %d", code)
	}
}

// The member route goes through the registered mux and its membership gate: no identity is 401,
// a tenant the caller is not a member of is 403, and a member gets their own counts only.
func TestMyMCPCallsThroughTheRoute(t *testing.T) {
	ctx := context.Background()
	st, mgr, tn, wmem := cloudCostFixture(t)
	other, _ := st.CreateTenant(ctx, "ops", "ops")
	if err := st.CreateMCPServer(ctx, store.MCPServerRow{
		ID: "gmail", TenantID: tn.ID, Name: "gmail", Transport: "http", URL: "https://gmailmcp.googleapis.com/mcp/v1",
		Targets: "session", Enabled: true, Auth: "oauth", CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().AddDate(0, 0, -1).Format(usageDayFmt)
	vi, _ := st.UpsertIdentity(ctx, "v@acme.co.jp", "v-acme-co-jp", "")
	vm, _ := st.EnsureMembership(ctx, vi.ID, tn.ID, "member")
	for _, f := range []struct {
		mem  string
		sent int64
	}{{wmem.ID, 7}, {vm.ID, 3}} {
		if err := st.FoldMCPCalls(ctx, f.mem, tn.ID, []store.MCPCallDay{{Day: day}},
			[]store.MCPCallCount{{Day: day, ServerID: "gmail", Sent: f.sent}}, "", "", day, "r"); err != nil {
			t.Fatal(err)
		}
	}
	mux := buildMux(config{consoleDir: t.TempDir(), mgr: mgr, egressDedup: &egresssrv.AuditDedup{}})
	get := func(email, tenant string) (int, mcpcalls.Response) {
		r := httptest.NewRequest(http.MethodGet, "/api/usage/me/mcp-calls", nil)
		if email != "" {
			r.Header.Set("X-Forwarded-Email", email)
		}
		if tenant != "" {
			r.Header.Set("X-AF-Tenant", tenant)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var body mcpcalls.Response
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	if code, _ := get("", ""); code != http.StatusUnauthorized {
		t.Fatalf("no identity: %d", code)
	}
	if code, _ := get("w@acme.co.jp", other.Slug); code != http.StatusForbidden {
		t.Fatalf("a tenant the caller is not a member of: %d", code)
	}
	code, body := get("w@acme.co.jp", "sales")
	if code != http.StatusOK || len(body.Members) != 1 || body.Members[0].MembershipID != wmem.ID ||
		len(body.Members[0].Days) != 1 || body.Members[0].Days[0].Counts[0].Sent != 7 ||
		len(body.Servers) != 1 || !body.Servers[0].Google {
		t.Fatalf("own counts only: %d %+v", code, body)
	}
}

// The pull after a Start retries while the new Agent is not up, and stores the report once it is.
func TestMCPCallsPulledAfterStartOnceTheAgentAnswers(t *testing.T) {
	old := mcpCallsAfterStartEvery
	mcpCallsAfterStartEvery = 20 * time.Millisecond
	t.Cleanup(func() { mcpCallsAfterStartEvery = old })
	st, mgr, ws, ag, rt := mcpCallsFixture(t)
	today := time.Now().UTC().Format(usageDayFmt)
	ag.mu.Lock()
	ag.status = http.StatusServiceUnavailable
	ag.mu.Unlock()
	done := make(chan struct{})
	go func() {
		mgr.pullMCPCallsAfterStart(ws, rt)
		close(done)
	}()
	for deadline := time.Now().Add(5 * time.Second); len(ag.seen()) < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the pull after Start did not retry")
		}
	}
	ag.mu.Lock()
	ag.status = 0
	ag.report = meterReport("new-run", today, today, meterDay(today, false, false, meterDef{"id": "gmail", "sent": 3}))
	ag.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the pull after Start did not end once the Agent answered")
	}
	if _, counts := storedMCPCalls(t, st, ws.TenantID); counts[today+"/gmail"].Sent != 3 {
		t.Fatalf("counts %+v", counts)
	}
	if _, run, _ := st.MCPCallCursor(context.Background(), ws.MembershipID); run != "new-run" {
		t.Fatalf("run %q", run)
	}
}

// The largest report the CP accepts (92 days of 500 definitions) is read whole, not cut short.
func TestMCPCallsAcceptsTheLargestLegitimateReport(t *testing.T) {
	st, mgr, ws, ag, rt := mcpCallsFixture(t)
	open := time.Now().UTC()
	days := []map[string]any{}
	for i := 91; i >= 0; i-- {
		defs := []meterDef{}
		for j := 0; j < 500; j++ {
			id := fmt.Sprintf("%032d", j)
			if j == 0 {
				id = "gmail"
			}
			defs = append(defs, meterDef{"id": id, "sent": 9999999999, "assumed": 9999999999, "limited": 9999999999, "partial": false})
		}
		days = append(days, meterDay(open.AddDate(0, 0, -i).Format(usageDayFmt), i > 0, false, defs...))
	}
	rep := meterReport("r", open.Format(usageDayFmt), open.Format(usageDayFmt), days...)
	b, _ := json.Marshal(rep)
	if len(b) < 4<<20 {
		t.Fatalf("the report is only %d bytes: not the size this test is about", len(b))
	}
	ag.set(rep)
	if err := mgr.pullMCPCalls(context.Background(), ws, rt); err != nil {
		t.Fatalf("a %d-byte report: %v", len(b), err)
	}
	if d, _ := storedMCPCalls(t, st, ws.TenantID); len(d) != 92 {
		t.Fatalf("days stored: %d", len(d))
	}
}

// ctxStopRT records the context its Stop was handed.
type ctxStopRT struct {
	stubRuntime
	stopErr *error
}

func (r ctxStopRT) Stop(ctx context.Context) error { *r.stopErr = ctx.Err(); return nil }

// The pulls before a Stop leave the Stop a live context, however slow the Agent, and none is
// made when the caller's deadline is too close.
func TestMCPCallsPullBeforeStopLeavesTheStopItsTime(t *testing.T) {
	_, mgr, ws, ag, rt := mcpCallsFixture(t)
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	var stopErr error
	srt := ctxStopRT{stubRuntime: stubRuntime{endpoint: slow.URL, token: "tok"}, stopErr: &stopErr}
	ctx, cancel := context.WithTimeout(context.Background(), usageStopMinRemaining+500*time.Millisecond)
	defer cancel()
	if err := mgr.stopRecorded(ctx, ws, srt, true); err != nil {
		t.Fatal(err)
	}
	if stopErr != nil {
		t.Fatalf("the Stop got a finished context: %v", stopErr)
	}

	short, cancel2 := context.WithTimeout(context.Background(), usageStopMinRemaining/2)
	defer cancel2()
	if err := mgr.stopRecorded(short, ws, rt, true); err != nil {
		t.Fatal(err)
	}
	if q := ag.seen(); len(q) != 0 {
		t.Fatalf("a Stop with too little time left still called the Agent: %q", q)
	}
}

// A hand-back the Agent never answers before a Stop: the report's totals are stored all the
// same, the cursor stays for the next pull, and the Stop still gets a live context.
func TestMCPCallsSlowHandBackBeforeAStop(t *testing.T) {
	ctx := context.Background()
	st, mgr, ws, _, _ := mcpCallsFixture(t)
	today := time.Now().UTC().Format(usageDayFmt)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(usageDayFmt)
	if err := st.FoldMCPCalls(ctx, ws.MembershipID, ws.TenantID, []store.MCPCallDay{{Day: yesterday, Closed: true}},
		[]store.MCPCallCount{{Day: yesterday, ServerID: "gmail", Sent: 9}}, "", "", yesterday, "run-1"); err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/workspace/mcp-calls":
			_ = json.NewEncoder(w).Encode(meterReport("run-2", today, today,
				meterDay(yesterday, true, false, meterDef{"id": "gmail", "sent": 2, "assumed": 0, "limited": 0, "partial": false}),
				meterDay(today, false, false, meterDef{"id": "gmail", "sent": 4, "assumed": 1, "limited": 0, "partial": false})))
		case r.URL.Path == "/workspace/mcp-calls/collected":
			select {
			case <-block:
			case <-r.Context().Done():
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(agent.Close)
	// Cleanups run last first: release the held hand-back before Close waits for it.
	t.Cleanup(func() { close(block) })
	var stopErr error
	srt := ctxStopRT{stubRuntime: stubRuntime{endpoint: agent.URL, token: "tok"}, stopErr: &stopErr}
	sctx, cancel := context.WithTimeout(ctx, usageStopMinRemaining+500*time.Millisecond)
	defer cancel()
	if err := mgr.stopRecorded(sctx, ws, srt, true); err != nil {
		t.Fatal(err)
	}
	if stopErr != nil {
		t.Fatalf("the Stop got a finished context: %v", stopErr)
	}
	_, counts := storedMCPCalls(t, st, ws.TenantID)
	if c := counts[today+"/gmail"]; c.Sent != 4 || c.Assumed != 1 || counts[yesterday+"/gmail"].Sent != 9 {
		t.Fatalf("the report's totals are stored though the hand-back timed out: %+v", counts)
	}
	if since, run, _ := st.MCPCallCursor(ctx, ws.MembershipID); since != yesterday || run != "run-1" {
		t.Fatalf("the cursor waits for the hand-back: %q %q", since, run)
	}
}

// A collector that runs out of time on a slow Agent leaves the next one to start after it, so
// the workspaces behind a wedged one are still collected.
func TestMCPCallsSweepDoesNotStarveTheTail(t *testing.T) {
	st, mgr, ws, ag, rt := mcpCallsFixture(t)
	today := time.Now().UTC().Format(usageDayFmt)
	ag.set(meterReport("r", today, today, meterDay(today, false, false, meterDef{"id": "gmail", "sent": 6})))
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	wedged := ws
	wedged.ID = "W-wedged"
	jobs := []mcpCallJob{{ws: wedged, rt: stubRuntime{endpoint: slow.URL}}, {ws: ws, rt: rt}}
	u := newUsageSampler(mgr, 200*time.Millisecond)
	u.pullMCPCallJobs(context.Background(), jobs)
	u.mcpWG.Wait()
	if q := ag.seen(); len(q) != 0 {
		t.Fatalf("the budget was spent on the wedged Agent, yet the next was asked: %q", q)
	}
	u.pullMCPCallJobs(context.Background(), jobs)
	u.mcpWG.Wait()
	if _, counts := storedMCPCalls(t, st, ws.TenantID); counts[today+"/gmail"].Sent != 6 {
		t.Fatalf("the workspace behind the wedged one was not collected: %+v", counts)
	}
}

// A first pull of a full window with every definition known goes through the normal pull, within
// the sweep's per-Agent budget.
func TestMCPCallsStoresAFullWindowWithinThePullBudget(t *testing.T) {
	st, mgr, ws, ag, rt := mcpCallsFixture(t)
	ctx := context.Background()
	var rows []store.MCPServerRow
	for j := 0; j < 129; j++ {
		rows = append(rows, store.MCPServerRow{
			ID: fmt.Sprintf("%032d", j), Name: fmt.Sprintf("def-%d", j), Transport: "http", URL: "https://mcp.example/" + fmt.Sprint(j),
			Targets: "session", Enabled: true, Auth: "oauth", CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		})
	}
	if _, err := st.CreateMCPServers(ctx, ws.TenantID, rows); err != nil {
		t.Fatal(err)
	}
	open := time.Now().UTC()
	days := []map[string]any{}
	for i := 90; i >= 0; i-- {
		defs := []meterDef{{"id": "gmail", "sent": 1}}
		for _, r := range rows {
			defs = append(defs, meterDef{"id": r.ID, "sent": 2})
		}
		days = append(days, meterDay(open.AddDate(0, 0, -i).Format(usageDayFmt), i > 0, false, defs...))
	}
	ag.set(meterReport("r", open.Format(usageDayFmt), open.Format(usageDayFmt), days...))
	pctx, cancel := context.WithTimeout(ctx, usageSessionTimeout)
	defer cancel()
	if err := mgr.pullMCPCalls(pctx, ws, rt); err != nil {
		t.Fatal(err)
	}
	if d, c := storedMCPCalls(t, st, ws.TenantID); len(d) != 91 || len(c) != 91*130 {
		t.Fatalf("stored %d days, %d counts", len(d), len(c))
	}
}

// A report naming a day or a definition twice is stored once, at its highest; a day past the
// CP's retention is not stored at all.
func TestMCPCallsDuplicatesAndExpiredDays(t *testing.T) {
	st, mgr, ws, ag, rt := mcpCallsFixture(t)
	today := time.Now().UTC().Format(usageDayFmt)
	expired := time.Now().UTC().AddDate(0, 0, -mcpcalls.RetentionDays-1).Format(usageDayFmt)
	ag.set(meterReport("r", today, today,
		meterDay(expired, true, false, meterDef{"id": "gmail", "sent": 1}),
		meterDay(today, false, false, meterDef{"id": "gmail", "sent": 2}, meterDef{"id": "gmail", "sent": 5, "assumed": 1}),
		meterDay(today, false, true, meterDef{"id": "gmail", "sent": 3, "partial": true})))
	if err := mgr.pullMCPCalls(context.Background(), ws, rt); err != nil {
		t.Fatal(err)
	}
	days, counts := storedMCPCalls(t, st, ws.TenantID)
	if len(days) != 1 || !days[today].Partial {
		t.Fatalf("days %+v", days)
	}
	if c := counts[today+"/gmail"]; len(counts) != 1 || c.Sent != 5 || c.Assumed != 1 || !c.Partial {
		t.Fatalf("counts %+v", counts)
	}
}
