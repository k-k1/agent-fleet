package mcpcalls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// foldStore records what Pull hands the store.
type foldStore struct {
	days     []store.MCPCallDay
	counts   []store.MCPCallCount
	adopted  []store.MCPAdoption
	adoptRun string
	defs     []store.MCPServerRow
}

func (f *foldStore) MCPCallCursor(context.Context, string) (string, string, error) {
	return "", "", nil
}
func (f *foldStore) ListMCPServers(context.Context, string) ([]store.MCPServerRow, error) {
	if f.defs != nil {
		return f.defs, nil
	}
	return []store.MCPServerRow{{ID: "a"}, {ID: "b"}}, nil
}
func (f *foldStore) RecordMCPAdoption(_ context.Context, _, _, run string, adopted []store.MCPAdoption) error {
	f.adopted, f.adoptRun = adopted, run
	return nil
}
func (f *foldStore) ListMCPCalls(context.Context, string, string, string, string) ([]store.MCPCallDayLabelled, []store.MCPCallCount, error) {
	return nil, nil, nil
}
func (f *foldStore) FoldMCPCalls(_ context.Context, _, _ string, days []store.MCPCallDay, counts []store.MCPCallCount, _, _, _, _ string) error {
	// The cursor-only fold after the totals carries none.
	if days == nil && counts == nil {
		return nil
	}
	f.days, f.counts = days, counts
	return nil
}

// Postgres refuses to update one row twice in one INSERT ... ON CONFLICT, so Pull hands the store
// each day and each day x definition once, merged at its highest, and nothing past retention.
func TestPullHandsTheStoreEachKeyOnce(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	expired := time.Now().UTC().AddDate(0, 0, -RetentionDays-1).Format(dayFmt)
	rep := map[string]any{"run": "r", "open": today, "cursor": today, "days": []map[string]any{
		{"date": expired, "closed": true, "defs": []map[string]any{{"id": "a", "sent": 1}}},
		{"date": today, "defs": []map[string]any{{"id": "a", "sent": 2}, {"id": "a", "sent": 4, "assumed": 1}, {"id": "x", "sent": 9}}},
		{"date": today, "partial": true, "defs": []map[string]any{{"id": "a", "sent": 3, "limited": 2, "partial": true}, {"id": "b", "sent": 1}}},
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(rep) }))
	defer srv.Close()
	f := &foldStore{}
	if err := Pull(context.Background(), f, Agent{Client: srv.Client(), Endpoint: srv.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
	if len(f.days) != 1 || !reflect.DeepEqual(f.days[0], store.MCPCallDay{Day: today, Partial: true}) {
		t.Fatalf("days %+v", f.days)
	}
	want := []store.MCPCallCount{{Day: today, ServerID: "a", Sent: 4, Assumed: 1, Limited: 2, Partial: true}, {Day: today, ServerID: "b", Sent: 1}}
	if len(f.counts) != 2 || f.counts[0] != want[0] || f.counts[1] != want[1] {
		t.Fatalf("counts %+v", f.counts)
	}
}

func pullReport(t *testing.T, f *foldStore, rep map[string]any) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(rep) }))
	defer srv.Close()
	if err := Pull(context.Background(), f, Agent{Client: srv.Client(), Endpoint: srv.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
}

// A date partial except for its write-ahead definitions (ADR 0149 decision 5) is stored complete,
// with every other current definition partial in its own row, so the exceptions read complete.
func TestPullStoresTheWriteAheadExceptions(t *testing.T) {
	now := time.Now().UTC()
	today, yesterday := now.Format(dayFmt), now.AddDate(0, 0, -1).Format(dayFmt)
	before := now.AddDate(0, 0, -5).Format(dayFmt)
	f := &foldStore{defs: []store.MCPServerRow{
		{ID: "g", CreatedAt: "2020-01-01T00:00:00Z"}, {ID: "u", CreatedAt: "2020-01-01T00:00:00Z"},
		{ID: "late", CreatedAt: now.Format(time.RFC3339)}, // created after "before" ended
	}}
	pullReport(t, f, map[string]any{"run": "r", "open": today, "cursor": today, "days": []map[string]any{
		{"date": before, "closed": true, "partial": true, "exact": []string{"g"}, "defs": []map[string]any{{"id": "g", "sent": 3}}},
		{"date": yesterday, "closed": true, "partial": true, "exact": []string{"g"}, "defs": []map[string]any{{"id": "g", "sent": 1}}},
		// The same date partial for every definition in another copy: no exception is left.
		{"date": yesterday, "closed": true, "partial": true, "defs": []map[string]any{}},
		// One date twice: only what both copies left out stays complete.
		{"date": today, "partial": true, "exact": []string{"g", "u"}, "defs": []map[string]any{}},
		{"date": today, "partial": true, "exact": []string{"g"}, "defs": []map[string]any{{"id": "u", "sent": 2}}},
	}})
	days := map[string]store.MCPCallDay{}
	for _, d := range f.days {
		days[d.Day] = d
	}
	counts := map[string]store.MCPCallCount{}
	for _, c := range f.counts {
		counts[c.Day+"/"+c.ServerID] = c
	}
	if days[before].Partial || days[today].Partial || !days[yesterday].Partial {
		t.Fatalf("days %+v", f.days)
	}
	if !slices.Equal(days[before].Exact, []string{"g"}) || !slices.Equal(days[today].Exact, []string{"g"}) || days[yesterday].Exact != nil {
		t.Fatalf("the exceptions go to the store with the date: %+v", f.days)
	}
	for k, want := range map[string]store.MCPCallCount{
		before + "/g":   {Day: before, ServerID: "g", Sent: 3},
		before + "/u":   {Day: before, ServerID: "u", Partial: true, Coverage: true}, // no report named it
		today + "/u":    {Day: today, ServerID: "u", Sent: 2, Partial: true},
		today + "/late": {Day: today, ServerID: "late", Partial: true, Coverage: true},
	} {
		if counts[k] != want {
			t.Fatalf("%s: %+v, want %+v", k, counts[k], want)
		}
	}
	if _, ok := counts[before+"/late"]; ok {
		t.Fatal("a definition created after the date got a row on it")
	}
	if _, ok := counts[today+"/g"]; ok {
		t.Fatal("a write-ahead definition with no calls got a partial row")
	}
	if _, ok := counts[yesterday+"/u"]; ok {
		t.Fatal("a date partial for every definition is stored as such, not row by row")
	}
}

// A definition counts as created after a date only once the date has ended in every zone: at noon
// UTC of the following day.
func TestPullCreatedAfterADateInEveryZone(t *testing.T) {
	now := time.Now().UTC()
	date := now.AddDate(0, 0, -3)
	day, next := date.Format(dayFmt), date.AddDate(0, 0, 1).Format(dayFmt)
	f := &foldStore{defs: []store.MCPServerRow{
		{ID: "g", CreatedAt: "2020-01-01T00:00:00Z"},
		{ID: "morning", CreatedAt: next + "T11:59:59Z"}, // still the date at UTC-12
		{ID: "noon", CreatedAt: next + "T12:00:00Z"},
		{ID: "later", CreatedAt: next + "T23:00:00Z"},
	}}
	pullReport(t, f, map[string]any{"run": "r", "open": now.Format(dayFmt), "cursor": now.Format(dayFmt), "days": []map[string]any{
		{"date": day, "closed": true, "partial": true, "exact": []string{"g"}, "defs": []map[string]any{}},
	}})
	var got []string
	for _, c := range f.counts {
		got = append(got, c.ServerID)
	}
	if !slices.Equal(got, []string{"morning"}) {
		t.Fatalf("rows %v, want only the definition that may have existed on %s", got, day)
	}
}

// Metadata past a report's bounds does not cost the counts: more adopted definitions than a date
// may carry are recorded as far as the tenant has them, and more exceptions than that leave the
// date partial for every definition.
func TestPullMetadataPastTheBoundsKeepsTheCounts(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	var adopted []map[string]any
	exact := []string{}
	for i := 0; i <= maxDefs; i++ {
		adopted = append(adopted, map[string]any{"id": fmt.Sprintf("d%d", i), "revision": 1})
		exact = append(exact, fmt.Sprintf("d%d", i))
	}
	f := &foldStore{defs: []store.MCPServerRow{{ID: "d1", CreatedAt: "2020-01-01T00:00:00Z"}}}
	pullReport(t, f, map[string]any{"run": "r", "open": today, "cursor": today, "adopted": adopted, "days": []map[string]any{
		{"date": today, "partial": true, "exact": exact, "defs": []map[string]any{{"id": "d1", "sent": 1}}},
	}})
	if len(f.counts) != 1 || f.counts[0].Sent != 1 || len(f.days) != 1 || !f.days[0].Partial || f.days[0].Exact != nil {
		t.Fatalf("days %+v counts %+v", f.days, f.counts)
	}
	if len(f.adopted) != 1 || f.adopted[0].ServerID != "d1" {
		t.Fatalf("adopted %+v", f.adopted)
	}
}

// A date naming more definitions than a tenant may have now (deleted ones, a tenant from before
// the bound) does not cost the report: every date is stored, the tenant's current definitions
// counted.
func TestPullTakesADateWithMoreDefinitionsThanTheBound(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	owed := time.Now().UTC().AddDate(0, 0, -agentWindowDays-5).Format(dayFmt)
	var many []map[string]any
	for i := 0; i <= maxDefs; i++ {
		many = append(many, map[string]any{"id": fmt.Sprintf("d%d", i), "sent": 1})
	}
	f := &foldStore{defs: []store.MCPServerRow{{ID: "d1"}, {ID: "d2"}}}
	pullReport(t, f, map[string]any{"run": "r", "open": today, "cursor": today, "days": []map[string]any{
		{"date": owed, "closed": true, "defs": many},
		{"date": today, "defs": []map[string]any{{"id": "d2", "sent": 3}}},
	}})
	if len(f.days) != 2 || len(f.counts) != 3 {
		t.Fatalf("days %+v counts %+v", f.days, f.counts)
	}
}

func TestPullRecordsTheAdoptedRevisions(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	f := &foldStore{}
	pullReport(t, f, map[string]any{"run": "r", "open": today, "cursor": today, "days": []map[string]any{},
		"adopted": []map[string]any{{"id": "a", "revision": 3}, {"id": "x", "revision": 9}, {"id": "a", "revision": 4}}})
	if len(f.adopted) != 1 || f.adopted[0] != (store.MCPAdoption{ServerID: "a", Revision: 4}) || f.adoptRun != "r" {
		t.Fatalf("only the tenant's definitions, each once at its highest, of the report's run: %+v run %q", f.adopted, f.adoptRun)
	}
	f = &foldStore{}
	pullReport(t, f, map[string]any{"run": "r", "open": today, "cursor": today, "days": []map[string]any{}})
	if f.adopted != nil || f.adoptRun != "r" {
		t.Fatalf("an Agent that reports none records none, still for its run (it ends an earlier run's): %+v run %q", f.adopted, f.adoptRun)
	}
	var rep Report
	_ = json.Unmarshal([]byte(`{"run":"r","open":"`+today+`","cursor":"`+today+`","adopted":[{"id":"a","revision":-1}]}`), &rep)
	if rep.Check(time.Now()) == nil {
		t.Fatal("a negative revision is refused")
	}
}

// The stored totals go back only where the report came in below them, on the dates the report
// covers: a covered date or definition it left out counts as zero, and a stored date before the
// covered range is not the Agent's to judge unless it reported that date.
func TestCollectedAboveOnlyWhatTheReportCameInBelow(t *testing.T) {
	var rep Report
	if err := json.Unmarshal([]byte(`{"run":"r2","open":"2027-01-20","cursor":"2027-01-20","days":[
		{"date":"2027-01-02","closed":true,"defs":[{"id":"a","sent":1}]},
		{"date":"2027-01-18","closed":true,"defs":[{"id":"a","sent":5},{"id":"b","sent":9}]},
		{"date":"2027-01-20","defs":[]}]}`), &rep); err != nil {
		t.Fatal(err)
	}
	stored := []store.MCPCallCount{
		{Day: "2027-01-02", ServerID: "a", Sent: 3},  // owed date it reported: compared
		{Day: "2027-01-05", ServerID: "a", Sent: 4},  // before the range, not reported: skipped
		{Day: "2027-01-17", ServerID: "a", Sent: 2},  // covered, left out: zero
		{Day: "2027-01-18", ServerID: "a", Sent: 5},  // equal: nothing
		{Day: "2027-01-18", ServerID: "b", Sent: 10}, // above
		{Day: "2027-01-18", ServerID: "c", Sent: 0},  // zero is never above
		{Day: "2027-01-21", ServerID: "a", Sent: 6},  // past the open date: skipped
	}
	got := collectedAbove(rep, "2027-01-10", stored)
	want := Collected{Run: "r2", Days: []CollectedDay{
		{Date: "2027-01-02", Defs: []CollectedDef{{ID: "a", Sent: 3}}},
		{Date: "2027-01-17", Defs: []CollectedDef{{ID: "a", Sent: 2}}},
		{Date: "2027-01-18", Defs: []CollectedDef{{ID: "b", Sent: 10}}},
	}}
	gj, _ := json.Marshal(got)
	wj, _ := json.Marshal(want)
	if string(gj) != string(wj) {
		t.Fatalf("got  %s\nwant %s", gj, wj)
	}
}

// A report naming many ids the store never saw compares the same as one without them: the stored
// totals above it, deleted definitions included, are handed back, and nothing else.
func TestCollectedAboveIgnoresIdsTheStoreNeverSaw(t *testing.T) {
	stored := []store.MCPCallCount{
		{Day: "2027-01-10", ServerID: "a", Sent: 5},
		{Day: "2027-01-10", ServerID: "deleted", Sent: 2},
		{Day: "2027-01-10", ServerID: "b", Sent: 1},
	}
	defs := []map[string]any{{"id": "a", "sent": 3}, {"id": "b", "sent": 4}}
	var plain, noisy Report
	mk := func(defs []map[string]any) Report {
		b, _ := json.Marshal(map[string]any{"run": "r", "open": "2027-01-10", "cursor": "2027-01-10",
			"days": []map[string]any{{"date": "2027-01-10", "defs": defs}}})
		var rep Report
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	plain = mk(defs)
	many := slices.Clone(defs)
	for i := 0; i <= 2*maxDefs; i++ {
		many = append(many, map[string]any{"id": fmt.Sprintf("x%d", i), "sent": 9})
	}
	noisy = mk(many)
	want := Collected{Run: "r", Days: []CollectedDay{{Date: "2027-01-10", Defs: []CollectedDef{{ID: "a", Sent: 5}, {ID: "deleted", Sent: 2}}}}}
	for name, rep := range map[string]Report{"plain": plain, "noisy": noisy} {
		if got := collectedAbove(rep, "2027-01-01", stored); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %+v, want %+v", name, got, want)
		}
	}
}

func TestIsGoogle(t *testing.T) {
	for u, want := range map[string]bool{
		"https://gmailmcp.googleapis.com/mcp/v1":  true,
		"https://GoogleAPIs.com/x":                true,
		"https://evil-googleapis.com/mcp":         false,
		"https://googleapis.com.evil.example/mcp": false,
		"https://mcp.example/googleapis.com":      false,
		"::not a url":                             false,
	} {
		if got := IsGoogle(u); got != want {
			t.Errorf("IsGoogle(%q) = %v", u, got)
		}
	}
}

// pullStore holds one membership's cursor and stored counts, and answers ListMCPCalls by range.
type pullStore struct {
	since, run string
	stored     []store.MCPCallCount
	listErr    error
	folded     []store.MCPCallCount
	foldedDays []store.MCPCallDay
	foldErr    error
	adoptRuns  []string
	adoptErr   error
	// adoptHangs: the adoption write waits for its context to end, as a lock wait does.
	adoptHangs bool
}

func (p *pullStore) MCPCallCursor(context.Context, string) (string, string, error) {
	return p.since, p.run, nil
}
func (p *pullStore) ListMCPServers(context.Context, string) ([]store.MCPServerRow, error) {
	return []store.MCPServerRow{{ID: "a"}}, nil
}
func (p *pullStore) RecordMCPAdoption(ctx context.Context, _, _, run string, _ []store.MCPAdoption) error {
	p.adoptRuns = append(p.adoptRuns, run)
	if p.adoptHangs {
		<-ctx.Done()
		return ctx.Err()
	}
	return p.adoptErr
}
func (p *pullStore) ListMCPCalls(_ context.Context, _, _, from, to string) ([]store.MCPCallDayLabelled, []store.MCPCallCount, error) {
	if p.listErr != nil {
		return nil, nil, p.listErr
	}
	var out []store.MCPCallCount
	for _, c := range p.stored {
		if c.Day >= from && c.Day <= to {
			out = append(out, c)
		}
	}
	return nil, out, nil
}
func (p *pullStore) FoldMCPCalls(_ context.Context, _, _ string, days []store.MCPCallDay, counts []store.MCPCallCount, fromSince, fromRun, since, run string) error {
	if p.foldErr != nil {
		return p.foldErr
	}
	p.folded = append(p.folded, counts...)
	p.foldedDays = append(p.foldedDays, days...)
	if p.since == fromSince && p.run == fromRun {
		p.since, p.run = since, run
	}
	return nil
}

// On a pull of the same run, the Agent reports from its cursor but never before its own window,
// so a stored date between an old cursor and the window's start is not the Agent's to judge.
func TestPullComparesOnlyWhatTheAgentReported(t *testing.T) {
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, -n).Format(dayFmt) }
	var mu sync.Mutex
	var got []Collected
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			var c Collected
			_ = json.NewDecoder(r.Body).Decode(&c)
			mu.Lock()
			got = append(got, c)
			mu.Unlock()
			takeAll(w, c)
			return
		}
		_, _ = w.Write([]byte(`{"run":"r1","open":"` + day(0) + `","cursor":"` + day(0) + `","days":[]}`))
	}))
	defer agent.Close()
	st := &pullStore{since: day(200), run: "r1", stored: []store.MCPCallCount{
		{Day: day(150), ServerID: "a", Sent: 5}, // after the old cursor, before the window: skipped
		{Day: day(10), ServerID: "a", Sent: 4},  // in the window, not reported: zero there
	}}
	if err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || len(got[0].Days) != 1 || got[0].Days[0].Date != day(10) {
		t.Fatalf("handed back %+v", got)
	}
	if st.since != day(0) {
		t.Fatalf("the cursor moves once the hand-back is taken: %q", st.since)
	}
}

// A failed read of the stored totals does not cost the report: its totals are stored, the cursor
// stays, and the pull reports the failure so the next one compares again.
func TestPullStoresTheReportWhenTheComparisonCannotBeRead(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"run":"r2","open":"` + today + `","cursor":"` + today + `","days":[{"date":"` + today + `","defs":[{"id":"a","sent":3}]}]}`))
	}))
	defer agent.Close()
	st := &pullStore{since: "2026-01-01", run: "r1", listErr: errors.New("database is locked")}
	err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t")
	if err == nil {
		t.Fatal("the failed read is reported")
	}
	if len(st.folded) != 1 || st.folded[0].Sent != 3 {
		t.Fatalf("the report's totals are stored: %+v", st.folded)
	}
	if st.since != "2026-01-01" || st.run != "r1" {
		t.Fatalf("the cursor stays: %q %q", st.since, st.run)
	}
	if !slices.Equal(st.adoptRuns, []string{"r2"}) {
		t.Fatalf("the report's adoption is stored too, even when it reports none: %v", st.adoptRuns)
	}
}

// An adoption write that fails does not stop the hand-back or the cursor, which the Agent waits
// on: they are done, and the pull reports the failure.
func TestPullHandsBackAndMovesTheCursorWhenTheAdoptionWriteFails(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	var puts int
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts++
			takeAll(w, Collected{})
			return
		}
		_, _ = w.Write([]byte(`{"run":"r2","open":"` + today + `","cursor":"` + today + `","days":[{"date":"` + today + `","defs":[]}]}`))
	}))
	defer agent.Close()
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(dayFmt)
	st := &pullStore{since: yesterday, run: "r2", stored: []store.MCPCallCount{{Day: today, ServerID: "a", Sent: 5}}, adoptErr: errors.New("database is locked")}
	err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t")
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("the failed write is reported: %v", err)
	}
	if puts != 1 || st.since != today {
		t.Fatalf("hand-backs %d, cursor %q (want 1 and %s)", puts, st.since, today)
	}
}

// An adoption write that waits (a lock) is cut at its own share of the pull's deadline, so the
// hand-back and the cursor still finish inside it.
func TestPullCutsAHangingAdoptionWriteBeforeTheDeadline(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(dayFmt)
	var puts int
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts++
			takeAll(w, Collected{})
			return
		}
		_, _ = w.Write([]byte(`{"run":"r2","open":"` + today + `","cursor":"` + today + `","days":[{"date":"` + today + `","defs":[]}]}`))
	}))
	defer agent.Close()
	st := &pullStore{since: yesterday, run: "r2", stored: []store.MCPCallCount{{Day: today, ServerID: "a", Sent: 5}}, adoptHangs: true}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	err := Pull(ctx, st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the cut write is reported: %v", err)
	}
	if puts != 1 || st.since != today || ctx.Err() != nil {
		t.Fatalf("hand-backs %d, cursor %q, pull deadline passed %v", puts, st.since, ctx.Err())
	}
}

// A hand-back the Agent never answers does not cost the run's adoption either.
func TestPullStoresTheAdoptionWhenTheHandBackFails(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"run":"r2","open":"` + today + `","cursor":"` + today + `","days":[{"date":"` + today + `","defs":[]}]}`))
	}))
	defer agent.Close()
	st := &pullStore{since: today, run: "r2", stored: []store.MCPCallCount{{Day: today, ServerID: "a", Sent: 5}}}
	if err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t"); err == nil {
		t.Fatal("the failed hand-back is reported")
	}
	if !slices.Equal(st.adoptRuns, []string{"r2"}) {
		t.Fatalf("adoption: %v", st.adoptRuns)
	}
}

// A comparison read that runs long does not cost the report: it has its own share of the pull's
// deadline, so the report is still asked for and stored before the deadline, and the cursor stays
// for a pull that can compare.
func TestPullStoresTheReportBeforeASlowComparison(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"run":"r2","open":"` + today + `","cursor":"` + today + `","days":[{"date":"` + today + `","defs":[{"id":"a","sent":3}]}]}`))
	}))
	defer agent.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st := &slowListStore{pullStore: pullStore{since: "2026-01-01", run: "r1"}}
	if err := Pull(ctx, st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t"); err == nil {
		t.Fatal("the comparison that did not finish is reported")
	}
	if ctx.Err() != nil {
		t.Fatal("the comparison used the whole deadline")
	}
	if len(st.folded) != 1 || st.folded[0].Sent != 3 {
		t.Fatalf("the report's totals are stored: %+v", st.folded)
	}
	if st.since != "2026-01-01" || st.run != "r1" {
		t.Fatalf("the cursor stays: %q %q", st.since, st.run)
	}
}

// slowListStore is a pullStore whose comparison read lasts until its context ends.
type slowListStore struct {
	pullStore
}

func (s *slowListStore) ListMCPCalls(ctx context.Context, _, _, _, _ string) ([]store.MCPCallDayLabelled, []store.MCPCallCount, error) {
	<-ctx.Done()
	return nil, nil, ctx.Err()
}

func (s *slowListStore) FoldMCPCalls(ctx context.Context, m, tn string, days []store.MCPCallDay, counts []store.MCPCallCount, fromSince, fromRun, since, run string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.pullStore.FoldMCPCalls(ctx, m, tn, days, counts, fromSince, fromRun, since, run)
}

// Another pull of the same membership stores a later report between this pull's read of the
// stored totals and its report: a count that grew as it should is not handed back. One stored
// before the read and above the report is, and the CP marks what the Agent took partial itself.
func TestPullComparesWithTheTotalsStoredBeforeTheReport(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	var mu sync.Mutex
	var got []Collected
	st := &pullStore{since: today, run: "r1"}
	sent := 4
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			var c Collected
			_ = json.NewDecoder(r.Body).Decode(&c)
			got = append(got, c)
			takeAll(w, c)
			return
		}
		// The other pull asked a moment later, after a call settled, and stored first.
		st.stored = []store.MCPCallCount{{Day: today, ServerID: "a", Sent: int64(sent + 1)}}
		_, _ = fmt.Fprintf(w, `{"run":"r1","open":"%s","cursor":"%s","days":[{"date":"%s","defs":[{"id":"a","sent":%d}]}]}`, today, today, today, sent)
	}))
	defer agent.Close()
	if err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("a count stored by a later report was handed back: %+v", got)
	}
	for _, c := range st.folded {
		if c.Partial {
			t.Fatalf("nothing is marked partial: %+v", st.folded)
		}
	}

	// A store gone back: 9 stored before the read, the report says 4.
	st = &pullStore{since: today, run: "r1", stored: []store.MCPCallCount{{Day: today, ServerID: "a", Sent: 9}}}
	agent2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			var c Collected
			_ = json.NewDecoder(r.Body).Decode(&c)
			got = append(got, c)
			takeAll(w, c)
			return
		}
		_, _ = fmt.Fprintf(w, `{"run":"r1","open":"%s","cursor":"%s","days":[{"date":"%s","defs":[{"id":"a","sent":4}]}]}`, today, today, today)
	}))
	defer agent2.Close()
	if err := Pull(context.Background(), st, Agent{Client: agent2.Client(), Endpoint: agent2.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Days[0].Defs[0] != (CollectedDef{ID: "a", Sent: 9}) {
		t.Fatalf("handed back %+v", got)
	}
	if last := st.folded[len(st.folded)-1]; last != (store.MCPCallCount{Day: today, ServerID: "a", Sent: 9, Partial: true}) {
		t.Fatalf("what the Agent took is marked partial on the CP: %+v", st.folded)
	}
}

// An Agent without the route takes nothing, so nothing is marked.
func TestPullMarksNothingAnAgentDidNotTake(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"run":"r1","open":"%s","cursor":"%s","days":[{"date":"%s","defs":[{"id":"a","sent":4}]}]}`, today, today, today)
	}))
	defer agent.Close()
	st := &pullStore{since: today, run: "r1", stored: []store.MCPCallCount{{Day: today, ServerID: "a", Sent: 9}}}
	if err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
	for _, c := range st.folded {
		if c.Partial {
			t.Fatalf("marked partial for an Agent that took nothing: %+v", st.folded)
		}
	}
	if st.since != today || st.run != "r1" {
		t.Fatalf("the cursor still moves: %q %q", st.since, st.run)
	}
}

// A hand-back larger than one body is cut into bodies the Agent takes, every pair kept once.
func TestSplitCollectedFitsTheAgentsBounds(t *testing.T) {
	c := Collected{Run: "r"}
	want := 0
	for d := 0; d < 230; d++ {
		n := 3
		if d == 5 {
			n = 1201 // one date above a body's bound for one date
		}
		day := CollectedDay{Date: fmt.Sprintf("2027-%02d-%02d", 1+d/28, 1+d%28)}
		for i := 0; i < n; i++ {
			day.Defs = append(day.Defs, CollectedDef{ID: fmt.Sprintf("d%d", i), Sent: 1})
		}
		want += n
		c.Days = append(c.Days, day)
	}
	got := 0
	for _, b := range splitCollected(c) {
		if len(b.Days) > collectedDaysMax || b.Run != "r" {
			t.Fatalf("a body of %d dates", len(b.Days))
		}
		seen, pairs := map[string]bool{}, 0
		for _, d := range b.Days {
			if seen[d.Date] || len(d.Defs) > collectedDefsMax || len(d.Defs) == 0 {
				t.Fatalf("date %s twice or with %d definitions", d.Date, len(d.Defs))
			}
			seen[d.Date] = true
			pairs += len(d.Defs)
		}
		if pairs > collectedPairsMax {
			t.Fatalf("a body of %d pairs", pairs)
		}
		got += pairs
	}
	if got != want {
		t.Fatalf("%d pairs sent, want %d", got, want)
	}
	if len(splitCollected(Collected{Run: "r"})) != 0 {
		t.Fatal("nothing to hand back is no body")
	}
	// Owed dates go once, in the first body, and alone they are still a body.
	c.Owed = []string{"2026-09-01"}
	bodies := splitCollected(c)
	for i, b := range bodies {
		if (i == 0) != (len(b.Owed) == 1) {
			t.Fatalf("body %d carries owed dates %v", i, b.Owed)
		}
	}
	if b := splitCollected(Collected{Run: "r", Owed: []string{"2026-09-01"}}); len(b) != 1 || len(b[0].Days) != 0 || b[0].Days == nil {
		t.Fatalf("owed dates alone: %+v", b)
	}
}

// The owed dates a pull confirms are those before the Agent's window that the report carried
// closed, and only once the fold stored them: a failed fold confirms nothing, so the Agent keeps
// reporting them.
func TestPullConfirmsOwedDatesOnlyOnceStored(t *testing.T) {
	now := time.Now().UTC()
	today := now.Format(dayFmt)
	closed := now.AddDate(0, 0, -agentWindowDays-10).Format(dayFmt)
	open := now.AddDate(0, 0, -agentWindowDays-5).Format(dayFmt)
	inWindow := now.AddDate(0, 0, -3).Format(dayFmt)
	var puts []Collected
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			var c Collected
			_ = json.NewDecoder(r.Body).Decode(&c)
			puts = append(puts, c)
			takeAll(w, Collected{})
			return
		}
		_, _ = fmt.Fprintf(w, `{"run":"r1","open":"%s","cursor":"%s","days":[`+
			`{"date":"%s","closed":true,"defs":[{"id":"a","sent":1}]},{"date":"%s","closed":true,"defs":[{"id":"a","sent":1}]},`+
			`{"date":"%s","defs":[{"id":"a","sent":1}]},{"date":"%s","closed":true,"defs":[{"id":"a","sent":1}]}]}`,
			today, today, closed, closed, open, inWindow)
	}))
	defer agent.Close()
	a := Agent{Client: agent.Client(), Endpoint: agent.URL}
	failing := &pullStore{since: today, run: "r1", foldErr: errors.New("fold failed")}
	if err := Pull(context.Background(), failing, a, "m", "t"); err == nil {
		t.Fatal("a failed fold answered nil")
	}
	if len(puts) != 0 {
		t.Fatalf("a failed fold confirmed %+v", puts)
	}
	if err := Pull(context.Background(), &pullStore{since: today, run: "r1"}, a, "m", "t"); err != nil {
		t.Fatal(err)
	}
	if len(puts) != 1 || !slices.Equal(puts[0].Owed, []string{closed}) {
		t.Fatalf("confirmed %+v, want %s alone (closed, before the window, named once)", puts, closed)
	}
}

// takeAll answers a hand-back as an Agent that keeps every date and definition it names.
func takeAll(w http.ResponseWriter, c Collected) {
	taken := []CollectedTaken{}
	for _, d := range c.Days {
		t := CollectedTaken{Date: d.Date}
		for _, def := range d.Defs {
			t.IDs = append(t.IDs, def.ID)
		}
		taken = append(taken, t)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"taken": taken})
}

// The CP marks what the Agent says it took, no more: a date it did not keep (outside its window)
// is not marked, a date it lost whole is partial for every definition, and a date or definition
// the hand-back did not name is ignored whatever the Agent claims.
func TestTakenMarks(t *testing.T) {
	c := Collected{Days: []CollectedDay{
		{Date: "2027-01-01", Defs: []CollectedDef{{ID: "a", Sent: 5}, {ID: "b", Sent: 2}}},
		{Date: "2027-01-02", Defs: []CollectedDef{{ID: "a", Sent: 7}}},
		{Date: "2027-01-03", Defs: []CollectedDef{{ID: "a", Sent: 1}}}, // not kept
	}}
	days, counts := takenMarks([]Collected{c}, [][]CollectedTaken{{
		{Date: "2027-01-01", IDs: []string{"a", "x", "a"}},
		{Date: "2027-01-02", IDs: []string{"a"}, All: true},
		{Date: "2027-01-09", IDs: []string{"a"}, All: true},
	}})
	if !reflect.DeepEqual(days, []store.MCPCallDay{{Day: "2027-01-02", Partial: true}}) {
		t.Fatalf("days %+v", days)
	}
	want := []store.MCPCallCount{{Day: "2027-01-01", ServerID: "a", Sent: 5, Partial: true}, {Day: "2027-01-02", ServerID: "a", Sent: 7, Partial: true}}
	if !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts %+v", counts)
	}
}

// An answer is read against the body it answered: a date or definition another body named is not
// stored, even when the whole hand-back names it, and a date split across bodies is named once
// however many answers keep it.
func TestTakenMarksReadsEachAnswerAgainstItsOwnBody(t *testing.T) {
	bodies := []Collected{
		{Days: []CollectedDay{{Date: "2027-01-01", Defs: []CollectedDef{{ID: "a", Sent: 5}}}, {Date: "2027-01-02", Defs: []CollectedDef{{ID: "a", Sent: 6}}}}},
		{Days: []CollectedDay{{Date: "2027-01-01", Defs: []CollectedDef{{ID: "b", Sent: 2}}}, {Date: "2027-01-03", Defs: []CollectedDef{{ID: "c", Sent: 9}}}}},
	}
	days, counts := takenMarks(bodies, [][]CollectedTaken{
		{{Date: "2027-01-01", IDs: []string{"a", "b"}, All: true}},
		// The second body's answer names the first body's definition on its date, the first
		// body's date, and its own, and the date it shares with the first whole.
		{{Date: "2027-01-01", IDs: []string{"a", "b"}, All: true}, {Date: "2027-01-02", IDs: []string{"a"}, All: true}, {Date: "2027-01-03", IDs: []string{"c", "a"}}},
	})
	if !reflect.DeepEqual(days, []store.MCPCallDay{{Day: "2027-01-01", Partial: true}}) {
		t.Fatalf("days %+v: a date the answering body did not name is not marked", days)
	}
	want := []store.MCPCallCount{
		{Day: "2027-01-01", ServerID: "a", Sent: 5, Partial: true},
		{Day: "2027-01-01", ServerID: "b", Sent: 2, Partial: true},
		{Day: "2027-01-03", ServerID: "c", Sent: 9, Partial: true},
	}
	if !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts %+v, want %+v", counts, want)
	}
}

// A pull whose Agent answers one body with an entry only another body named does not store it.
func TestPullDoesNotStoreAnEntryAnotherBodyNamed(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	var stored []store.MCPCallCount
	defs := []store.MCPServerRow{}
	// Enough definitions on one date to split it across two bodies, and one more date after it.
	for i := 0; i < collectedDefsMax+5; i++ {
		id := fmt.Sprintf("d%03d", i)
		stored = append(stored, store.MCPCallCount{Day: today, ServerID: id, Sent: 1})
		defs = append(defs, store.MCPServerRow{ID: id})
	}
	var bodies []Collected
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			var c Collected
			_ = json.NewDecoder(r.Body).Decode(&c)
			bodies = append(bodies, c)
			// The first body is answered with nothing kept, the second with a definition only the
			// first named.
			taken := []CollectedTaken{}
			if len(bodies) > 1 {
				taken = append(taken, CollectedTaken{Date: today, IDs: []string{"d000"}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"taken": taken})
			return
		}
		_, _ = fmt.Fprintf(w, `{"run":"r1","open":"%s","cursor":"%s","days":[{"date":"%s","defs":[]}]}`, today, today, today)
	}))
	defer agent.Close()
	st := &defsStore{pullStore: pullStore{since: today, run: "r1", stored: stored}, defs: defs}
	if err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 {
		t.Fatalf("%d bodies", len(bodies))
	}
	// d000 is in the first body only: the second body's answer names it, which that body never sent.
	if len(st.lastCounts) != 0 || len(st.lastDays) != 0 {
		t.Fatalf("marks from an answer to another body: %+v %+v", st.lastDays, st.lastCounts)
	}
}

// A pull stores the whole-date mark the Agent answers with the fold that moves the cursor.
func TestPullStoresADateTheAgentLostWhole(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			_, _ = fmt.Fprintf(w, `{"marked":1,"taken":[{"date":"%s","ids":["a"],"all":true}]}`, today)
			return
		}
		_, _ = fmt.Fprintf(w, `{"run":"r1","open":"%s","cursor":"%s","days":[{"date":"%s","defs":[]}]}`, today, today, today)
	}))
	defer agent.Close()
	st := &pullStore{since: today, run: "r1", stored: []store.MCPCallCount{{Day: today, ServerID: "a", Sent: 5}}}
	if err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
	if n := len(st.foldedDays); n == 0 || !reflect.DeepEqual(st.foldedDays[n-1], store.MCPCallDay{Day: today, Partial: true}) {
		t.Fatalf("the date is stored partial: %+v", st.foldedDays)
	}
}

// An owed date older than the comparison read is not compared: a later report another pull stored
// there is not handed back, and nothing is marked.
func TestPullDoesNotCompareAnOwedDateBeforeTheRead(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	owed := time.Now().UTC().AddDate(0, 0, -agentWindowDays-10).Format(dayFmt)
	var puts []Collected
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			var c Collected
			_ = json.NewDecoder(r.Body).Decode(&c)
			puts = append(puts, c)
			takeAll(w, Collected{})
			return
		}
		_, _ = fmt.Fprintf(w, `{"run":"r1","open":"%s","cursor":"%s","days":[{"date":"%s","closed":true,"defs":[{"id":"a","sent":4}]}]}`, today, owed, owed)
	}))
	defer agent.Close()
	st := &pullStore{since: owed, run: "r1", stored: []store.MCPCallCount{{Day: owed, ServerID: "a", Sent: 5}}}
	if err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
	if len(puts) != 1 || len(puts[0].Days) != 0 || !slices.Equal(puts[0].Owed, []string{owed}) {
		t.Fatalf("hand-backs for an owed date before the read: %+v, want its confirmation alone", puts)
	}
	for _, c := range st.folded {
		if c.Partial {
			t.Fatalf("marked partial: %+v", st.folded)
		}
	}
}

// A date lost whole and split across bodies is answered whole by each: the pull folds it once,
// as one statement may name a key only once (Postgres refuses the second update).
func TestPullFoldsADateSplitAcrossBodiesOnce(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	var stored []store.MCPCallCount
	defs := []store.MCPServerRow{}
	for i := 0; i < collectedDefsMax+20; i++ {
		id := fmt.Sprintf("d%03d", i)
		stored = append(stored, store.MCPCallCount{Day: today, ServerID: id, Sent: 1})
		defs = append(defs, store.MCPServerRow{ID: id})
	}
	var puts int
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			var c Collected
			_ = json.NewDecoder(r.Body).Decode(&c)
			puts++
			taken := []CollectedTaken{}
			for _, d := range c.Days {
				tk := CollectedTaken{Date: d.Date, All: true}
				for _, def := range d.Defs {
					tk.IDs = append(tk.IDs, def.ID)
				}
				taken = append(taken, tk)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"taken": taken})
			return
		}
		_, _ = fmt.Fprintf(w, `{"run":"r1","open":"%s","cursor":"%s","days":[{"date":"%s","defs":[]}]}`, today, today, today)
	}))
	defer agent.Close()
	st := &defsStore{pullStore: pullStore{since: today, run: "r1", stored: stored}, defs: defs}
	if err := Pull(context.Background(), st, Agent{Client: agent.Client(), Endpoint: agent.URL}, "m", "t"); err != nil {
		t.Fatal(err)
	}
	if puts < 2 {
		t.Fatalf("%d bodies", puts)
	}
	// The last fold is the one that moves the cursor and carries the marks.
	if len(st.lastDays) != 1 || !st.lastDays[0].Partial || len(st.lastCounts) != len(stored) {
		t.Fatalf("the marks: %d days %+v, %d counts", len(st.lastDays), st.lastDays, len(st.lastCounts))
	}
	seen := map[string]bool{}
	for _, c := range st.lastCounts {
		if seen[c.ServerID] {
			t.Fatalf("%s named twice", c.ServerID)
		}
		seen[c.ServerID] = true
	}
}

// defsStore is a pullStore with the tenant's definitions given, that keeps the last fold's rows.
type defsStore struct {
	pullStore
	defs       []store.MCPServerRow
	lastDays   []store.MCPCallDay
	lastCounts []store.MCPCallCount
}

func (s *defsStore) ListMCPServers(context.Context, string) ([]store.MCPServerRow, error) {
	return s.defs, nil
}

func (s *defsStore) FoldMCPCalls(ctx context.Context, m, tn string, days []store.MCPCallDay, counts []store.MCPCallCount, fromSince, fromRun, since, run string) error {
	s.lastDays, s.lastCounts = days, counts
	return s.pullStore.FoldMCPCalls(ctx, m, tn, days, counts, fromSince, fromRun, since, run)
}
