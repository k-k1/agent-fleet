package enginecatalog_test

// The catalogue read through a source that is not the store: a borrowed engine's mirror (ADR 0079 decision 7).

import (
	"context"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// 🔴 HasModels answers TRUE for a catalogue it cannot read at all — deliberately, since the false
// direction stops a GPU and refuses every request. So a borrowed row whose mirror were merely
// absent would pass serve's no-models gate and then 404 every named model. An empty list is the
// honest "nothing enabled", which serve refuses with a sentence that says so.
func TestEngineCatalogReadsThroughItsSource(t *testing.T) {
	rows := []store.EngineModel{{Role: "llm", ID: "m1", Enabled: true}}
	calls := 0
	c := enginecatalog.New(nil, "llm")
	c.Source = func(context.Context) ([]store.EngineModel, error) {
		calls++
		return rows, nil
	}
	got := c.List(t.Context())
	if len(got) != 1 || got[0].ID != "m1" {
		t.Fatalf("list() = %+v, want the mirrored row", got)
	}
	if !c.HasModels(t.Context()) {
		t.Error("HasModels() = false for a mirror that holds an enabled model")
	}
	// Cached like the database read is: the gateway consults this on every request.
	c.List(t.Context())
	if calls != 1 {
		t.Errorf("source calls = %d, want 1 (the TTL did not hold)", calls)
	}

	// An EMPTY mirror is a definite answer and must read as one.
	empty := enginecatalog.New(nil, "llm")
	empty.Source = func(context.Context) ([]store.EngineModel, error) { return []store.EngineModel{}, nil }
	if empty.HasModels(t.Context()) {
		t.Error("HasModels() = true for an empty mirror — serve would wake an engine that holds nothing")
	}
	// And a row with NEITHER a store nor a source is the "cannot read at all" case, which stays
	// true. This is the shape a nil source would produce, and why the source must never be nil.
	if !enginecatalog.New(nil, "llm").HasModels(t.Context()) {
		t.Error("HasModels() = false with no source at all — the false direction stops a GPU")
	}
}

// A failed read keeps the previous answer, for the same reason the database path does: a
// transient error must not read as "no models", which means "do not start this engine".
func TestEngineCatalogSourceFailureKeepsThePreviousAnswer(t *testing.T) {
	rows := []store.EngineModel{{Role: "llm", ID: "m1", Enabled: true}}
	fail := false
	c := enginecatalog.New(nil, "llm")
	c.Source = func(context.Context) ([]store.EngineModel, error) {
		if fail {
			return nil, context.DeadlineExceeded
		}
		return rows, nil
	}
	c.List(t.Context())
	fail = true
	c.Invalidate()
	if got := c.List(t.Context()); len(got) != 1 {
		t.Fatalf("after a failed refresh list() = %+v, want the previous answer kept", got)
	}
}

// The second lock on the same failure: even handed a nil handle, the source answers an empty list
// rather than nil, so HasModels reports a definite "nothing enabled" instead of "cannot read".
func TestABorrowedCatalogSourceIsNeverNil(t *testing.T) {
	var none *engine.Remote
	src := none.CatalogSource()
	if src == nil {
		t.Fatal("catalogSource() on a nil handle returned nil — the row would read the local database")
	}
	rows, err := src(t.Context())
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("source() = (%v, %v), want an empty non-nil list", rows, err)
	}
	c := enginecatalog.New(nil, "llm")
	c.Source = src
	if c.HasModels(t.Context()) {
		t.Error("HasModels() = true through a nil handle — serve's no-models gate would be passed")
	}
}
