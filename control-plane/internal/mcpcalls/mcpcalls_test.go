package mcpcalls

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// foldStore records what Pull hands the store.
type foldStore struct {
	days    []store.MCPCallDay
	counts  []store.MCPCallCount
	adopted []store.MCPAdoption
	defs    []store.MCPServerRow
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
func (f *foldStore) RecordMCPAdoption(_ context.Context, _, _ string, adopted []store.MCPAdoption) error {
	f.adopted = adopted
	return nil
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
		before + "/u":   {Day: before, ServerID: "u", Partial: true},
		today + "/u":    {Day: today, ServerID: "u", Sent: 2, Partial: true},
		today + "/late": {Day: today, ServerID: "late", Partial: true},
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

func TestPullRecordsTheAdoptedRevisions(t *testing.T) {
	today := time.Now().UTC().Format(dayFmt)
	f := &foldStore{}
	pullReport(t, f, map[string]any{"run": "r", "open": today, "cursor": today, "days": []map[string]any{},
		"adopted": []map[string]any{{"id": "a", "revision": 3}, {"id": "x", "revision": 9}, {"id": "a", "revision": 4}}})
	if len(f.adopted) != 1 || f.adopted[0] != (store.MCPAdoption{ServerID: "a", Revision: 4}) {
		t.Fatalf("only the tenant's definitions, each once at its highest: %+v", f.adopted)
	}
	f = &foldStore{}
	pullReport(t, f, map[string]any{"run": "r", "open": today, "cursor": today, "days": []map[string]any{}})
	if f.adopted != nil {
		t.Fatalf("an Agent that reports none records none: %+v", f.adopted)
	}
	var rep Report
	_ = json.Unmarshal([]byte(`{"run":"r","open":"`+today+`","cursor":"`+today+`","adopted":[{"id":"a","revision":-1}]}`), &rep)
	if rep.Check(time.Now()) == nil {
		t.Fatal("a negative revision is refused")
	}
}
