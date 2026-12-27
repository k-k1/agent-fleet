package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/egresssrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// What the deployment configures reaches the routes, and each route asks who is calling.
func TestEgressRoutesOnTheRealManager(t *testing.T) {
	ctx := context.Background()
	st, mgr, _, _, member := networkFixture(t)
	mgr.publicBaseURL, mgr.internalBaseURL = "https://console.example.test", "http://cp.internal.test:8081"
	if _, err := st.UpsertIdentity(ctx, "super@example.com", "super-example-com", "super_admin"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerTenantAdminRoutes(mux, config{mgr: mgr, egressToken: "tok", egressProxyAddr: "proxy:3128", egressDedup: &egresssrv.AuditDedup{},
		egressInfra: []netip.Prefix{netip.MustParsePrefix("10.9.0.0/16")}, egressEventRetention: 24 * time.Hour})
	do := func(method, path, email, bearer, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if email != "" {
			r.Header.Set("X-Forwarded-Email", email)
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}

	for _, route := range []string{"GET /api/admin/egress", "GET /api/admin/egress/events", "GET /api/admin/egress/allowlist",
		"POST /api/admin/egress/allowlist", "POST /api/admin/egress/allowlist/x/state", "GET /api/admin/egress/mode", "PUT /api/admin/egress/mode"} {
		method, path, _ := strings.Cut(route, " ")
		if w := do(method, path, member.Email, "", `{"entry":"a.example","state":"active","enforce":true}`); w.Code != http.StatusForbidden {
			t.Errorf("%s as a member: %d, want 403", route, w.Code)
		}
	}
	if w := do(http.MethodGet, "/internal/egress/policy", "super@example.com", "", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("the policy without the token: %d", w.Code)
	}

	var policy struct {
		Allowlist []string `json:"allowlist"`
	}
	w := do(http.MethodGet, "/internal/egress/policy", "", "tok", "")
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &policy) != nil {
		t.Fatalf("policy: %d %s", w.Code, w.Body)
	}
	for _, h := range []string{"console.example.test", "cp.internal.test"} {
		if !slices.Contains(policy.Allowlist, h) {
			t.Errorf("the policy does not admit the CP's own host %s", h)
		}
	}
	if w := do(http.MethodGet, "/api/egress/check?host=a.example", member.Email, "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"configured":true`) {
		t.Errorf("check with a proxy configured: %d %s", w.Code, w.Body)
	}

	// An event past the retention is refused, one from the infrastructure's range is told apart.
	now := time.Now()
	batch, _ := json.Marshal(map[string]any{"events": []map[string]any{
		{"id": "old", "host": "old.example", "count": 1, "at": now.Add(-48 * time.Hour).UnixMilli(), "source": "10.9.0.1"},
		{"id": "new", "host": "new.example", "count": 1, "at": now.UnixMilli(), "source": "10.9.0.1"},
	}})
	if w := do(http.MethodPost, "/internal/egress", "", "tok", string(batch)); w.Code >= 300 {
		t.Fatalf("ingest: %d %s", w.Code, w.Body)
	}
	w = do(http.MethodGet, "/api/admin/egress/events?minutes=10000", "super@example.com", "", "")
	if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, "old.example") || !strings.Contains(body, "new.example") ||
		!strings.Contains(body, `"attribution":"infrastructure"`) {
		t.Errorf("events: %d %s", w.Code, body)
	}
}

type egressSnapshot struct{ runtime.AddressSnapshot }

type egressSnapshotFactory struct {
	stubFactory
	snap runtime.AddressSnapshot
}

func (f egressSnapshotFactory) AddressSnapshot(context.Context) runtime.AddressSnapshot {
	return f.snap
}

// The address recorder gets the manager's runtimes, and a sweep-wide read only from a family that has one.
func TestEgressWorkspacesAreTheManagersRuntimes(t *testing.T) {
	ctx := context.Background()
	_, ws, mgr := reaperLifecycleFixture(t)
	rt := stubRuntime{endpoint: "http://workspace.test"}
	mgr.rts, mgr.rtFactory = map[string]cachedRT{}, stubFactory{rt: rt}
	if got := (egressWorkspaces{mgr}).Runtime(ws); got != runtime.Runtime(rt) {
		t.Errorf("Runtime = %v", got)
	}
	if got := (egressWorkspaces{mgr}).AddressSnapshot(ctx); got != nil {
		t.Errorf("a family without a snapshot gave %v", got)
	}
	snap := &egressSnapshot{}
	mgr.rtFactory = egressSnapshotFactory{stubFactory{rt: rt}, snap}
	if got := (egressWorkspaces{mgr}).AddressSnapshot(ctx); got != runtime.AddressSnapshot(snap) {
		t.Errorf("AddressSnapshot = %v", got)
	}
}

// The runtimes are configured before the store is there, and record what they release once it is.
func TestEgressReleaseHookReadsTheStoreAtTheCall(t *testing.T) {
	ctx := context.Background()
	st, ws, _ := reaperLifecycleFixture(t)
	mgr := &manager{}
	hook := runtimeConfig("docker", mgr).OnAddressesReleasing
	held := []runtime.HeldAddress{{Address: "10.4.0.7", Ref: "container-1", From: time.Now()}}
	hook(ctx, ws.MembershipID, ws.ID, held) // no store: nothing to record, and no panic
	mgr.store = store.Store(st)
	hook(ctx, ws.MembershipID, ws.ID, held)
	if refs, err := st.OpenWorkspaceAddressRefs(ctx, ws.MembershipID); err != nil || len(refs) != 1 || refs[0] != "container-1" {
		t.Errorf("open refs = %v %v, want the released address", refs, err)
	}
}
