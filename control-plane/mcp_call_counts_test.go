package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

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
	srv     *httptest.Server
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
	days, counts, err := st.ListMCPCalls(context.Background(), tenantID, "2000-01-01", "2100-01-01")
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
	newUsageSampler(mgr, 5*time.Minute).sample(context.Background())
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
		Targets: "session", Enabled: true, Auth: "oauth", CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().AddDate(0, 0, -1).Format(usageDayFmt)
	quiet := time.Now().UTC().Format(usageDayFmt)
	if err := st.FoldMCPCalls(ctx, wmem.ID, tn.ID,
		[]store.MCPCallDay{{Day: day, Closed: true}, {Day: quiet, Partial: true}},
		[]store.MCPCallCount{{Day: day, ServerID: "gmail", Sent: 7, Assumed: 2}}, quiet, "r"); err != nil {
		t.Fatal(err)
	}
	if err := st.FoldMCPCalls(ctx, om.ID, other.ID, []store.MCPCallDay{{Day: day}},
		[]store.MCPCallCount{{Day: day, ServerID: "x", Sent: 1}}, day, "r"); err != nil {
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
}
