package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The Console marks messages as read on its own, so that must not keep a workspace running; what the
// member does through the same relay must.
func TestMarkingTheAssistantAsReadIsNoActivity(t *testing.T) {
	proxy, res, _, cleanup := newFSProxyTest(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer cleanup()
	active := func() bool {
		_, _, seen := proxy.mgr.conns.snapshot(res.ws.ID)
		return seen
	}
	for _, c := range []struct {
		path  string
		moves bool
	}{{"/api/assistant/read", false}, {"/api/assistants", true}} {
		rec := httptest.NewRecorder()
		proxy.rest(rec, httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(`{"id":"m1"}`)), res)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s: %d %s", c.path, rec.Code, rec.Body)
		}
		if moved := active(); moved != c.moves {
			t.Errorf("%s: activity moved = %v, want %v", c.path, moved, c.moves)
		}
	}
}

// Opening the view of a member who has no workspace makes none.
func TestExistingRuntimeCreatesNoWorkspace(t *testing.T) {
	_, res, st, cleanup := newFSProxyTest(t, http.NotFoundHandler())
	defer cleanup()
	ctx := context.Background()
	ident, err := st.UpsertIdentity(ctx, "new@example.com", "new", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.EnsureMembership(ctx, ident.ID, res.ws.TenantID, "member")
	if err != nil {
		t.Fatal(err)
	}
	rt, err := (&manager{store: st}).existingRuntime(ctx, ident, store.MembershipView{MembershipID: mem.ID, TenantID: res.ws.TenantID})
	if rt != nil || err != nil {
		t.Errorf("runtime = %v, err = %v", rt, err)
	}
	if _, ok, err := st.GetWorkspaceByMembership(ctx, mem.ID); ok || err != nil {
		t.Errorf("a workspace was made (%v, %v)", ok, err)
	}
}
