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
