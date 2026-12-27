package main

import (
	"context"
	"errors"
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

// deletedMeanwhile answers a workspace the first time it is asked, as a read just before an
// administrator deletes it does.
type deletedMeanwhile struct {
	store.Store
	asked int
}

func (s *deletedMeanwhile) GetWorkspaceByMembership(context.Context, string) (store.Workspace, bool, error) {
	s.asked++
	return store.Workspace{}, s.asked == 1, nil
}

func (s *deletedMeanwhile) CreateWorkspace(context.Context, store.Workspace) error {
	return errors.New("a workspace was made")
}

func TestExistingRuntimeOfAWorkspaceDeletedMeanwhile(t *testing.T) {
	_, res, st, cleanup := newFSProxyTest(t, http.NotFoundHandler())
	defer cleanup()
	s := &deletedMeanwhile{Store: st}
	m := &manager{store: s, rts: map[string]cachedRT{}}
	rt, err := m.existingRuntime(context.Background(), res.ident, res.mv)
	if rt != nil || err != nil || s.asked != 2 {
		t.Errorf("runtime = %v, err = %v, asked %d times", rt, err, s.asked)
	}
}

// Marking as read arrives late, and must not bring a deleted workspace back.
func TestMarkingTheAssistantAsReadCreatesNoWorkspace(t *testing.T) {
	proxy, res, st, cleanup := newFSProxyTest(t, http.NotFoundHandler())
	defer cleanup()
	ident, err := st.UpsertIdentity(context.Background(), "late@example.com", "late", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.EnsureMembership(context.Background(), ident.ID, res.ws.TenantID, "member")
	if err != nil {
		t.Fatal(err)
	}
	proxy.mgr.rts = map[string]cachedRT{}
	got, aerr := proxy.mgr.resolveExisting(context.Background(), "late", "late@example.com", "")
	if got != nil || aerr == nil || aerr.code != "workspace_not_found" {
		t.Errorf("resolved %v, %v", got, aerr)
	}
	if _, ok, err := st.GetWorkspaceByMembership(context.Background(), mem.ID); ok || err != nil {
		t.Errorf("a workspace was made (%v, %v)", ok, err)
	}
	if rl := relayIndex["POST /api/assistant/read"]; !rl.passive || rl.wrapped {
		t.Errorf("the relay is not one that only looks: %+v", rl)
	}
}
