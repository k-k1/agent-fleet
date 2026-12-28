package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/egresssrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The answer a client tells apart from a CP without the route is a JSON 404 not_found, over the
// real handlers of both ports: the main mux and the workspace listener. A path with no route (what
// an older CP is for this one) answers something else on both.
func TestScheduleOutcomeOverHTTP(t *testing.T) {
	restoreAuthExemptions(t)
	ctx := context.Background()
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	dt, err := st.EnsureDefaultTenant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mgr := &manager{
		rts: map[string]cachedRT{}, store: st, dataRoot: t.TempDir(),
		authMode: "dev", devUser: "smoke", provisionMode: "auto", defaultTenantID: dt.ID,
		conns: newConnRegistry(), master32: []byte("master-key-schedule-outcome-00000"),
		publicBaseURL: "https://af.example", rtFactory: &stopRecordingFactory{},
	}
	mux := buildMux(config{consoleDir: t.TempDir(), mgr: mgr, egressDedup: &egresssrv.AuditDedup{}, publicBaseURL: "https://af.example"})
	listener := workspaceListenerHandler(mux, mgr)

	ident, _ := st.UpsertIdentity(ctx, "booker@x", "booker-x", "")
	mem, err := st.EnsureMembership(ctx, ident.ID, dt.ID, "member")
	if err != nil {
		t.Fatal(err)
	}
	tok := schedsrv.MintToken(bridgeKeyAt(schedsrv.SignKey(mgr.tokenSigningRoot()), 0), mem.ID)
	now := store.NowTS()
	if err := st.CreateSchedule(ctx, store.Schedule{ID: "sch_live", MembershipID: mem.ID, TenantID: dt.ID, SpecKind: "once",
		Spec: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), SessionMode: "reuse", ReuseTarget: "s1", Prompt: "p",
		Enabled: true, NextRun: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	type errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	for name, h := range map[string]http.Handler{"main": mux, "workspace listener": listener} {
		get := func(path string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("GET", path, nil)
			r.RemoteAddr = privateWorkspaceTestPeer
			r.Header.Set("Authorization", "Bearer "+tok)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		w := get("/internal/schedules/sch_live/outcome")
		var o struct {
			Outcome string `json:"outcome"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &o) != nil || o.Outcome != "pending" {
			t.Fatalf("%s: live booking = %d %s", name, w.Code, w.Body.String())
		}
		w = get("/internal/schedules/sch_missing/outcome")
		var e errBody
		if w.Code != http.StatusNotFound || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Error.Code != "not_found" {
			t.Fatalf("%s: missing booking = %d %s", name, w.Code, w.Body.String())
		}
		w = get("/internal/schedules/sch_live/no-such-route")
		e = errBody{}
		if json.Unmarshal(w.Body.Bytes(), &e) == nil && e.Error.Code == "not_found" {
			t.Fatalf("%s: a path with no route answered like a missing booking: %d %s", name, w.Code, w.Body.String())
		}
	}
}
