package mcpcalls

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// foldStore records what Pull hands the store.
type foldStore struct {
	days   []store.MCPCallDay
	counts []store.MCPCallCount
}

func (f *foldStore) MCPCallCursor(context.Context, string) (string, string, error) {
	return "", "", nil
}
func (f *foldStore) ListMCPServers(context.Context, string) ([]store.MCPServerRow, error) {
	return []store.MCPServerRow{{ID: "a"}, {ID: "b"}}, nil
}
func (f *foldStore) ListMCPCalls(context.Context, string, string, string, string) ([]store.MCPCallDayLabelled, []store.MCPCallCount, error) {
	return nil, nil, nil
}
func (f *foldStore) FoldMCPCalls(_ context.Context, _, _ string, days []store.MCPCallDay, counts []store.MCPCallCount, _, _, _, _ string) error {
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
	if len(f.days) != 1 || f.days[0] != (store.MCPCallDay{Day: today, Partial: true}) {
		t.Fatalf("days %+v", f.days)
	}
	want := []store.MCPCallCount{{Day: today, ServerID: "a", Sent: 4, Assumed: 1, Limited: 2, Partial: true}, {Day: today, ServerID: "b", Sent: 1}}
	if len(f.counts) != 2 || f.counts[0] != want[0] || f.counts[1] != want[1] {
		t.Fatalf("counts %+v", f.counts)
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
