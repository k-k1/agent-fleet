package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/sessionlimitsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func sessionLimitCall(mgr *manager, token string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	sessionlimitsrv.Register(mux, cpSessionLimit{cpRoutePolicy{memberAuth{mgr}}})
	r := httptest.NewRequest(http.MethodGet, sessionlimitsrv.BridgePath, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestSessionLimitBridgeAnswersTheMembersLimit(t *testing.T) {
	st, mgr, mv := bridgeEnv(t)
	ctx := context.Background()
	key := sessionlimitsrv.SignKey(mgr.tokenSignMaster())
	token := sessionlimitsrv.MintToken(key, mv.MembershipID)
	want := func(when, body string) {
		t.Helper()
		if w := sessionLimitCall(mgr, token); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != body {
			t.Errorf("%s: %d %s, want %s", when, w.Code, w.Body.String(), body)
		}
	}
	want("no limit set", `{"limit":0}`)
	if err := st.SetTenantLimits(ctx, mv.TenantID, `{"max_sessions":4}`); err != nil {
		t.Fatal(err)
	}
	want("the tenant's", `{"limit":4}`)
	if err := st.PutUserLimit(ctx, mv.MembershipID, store.UserQuota{MaxSessions: 2}); err != nil {
		t.Fatal(err)
	}
	want("the member's own wins", `{"limit":2}`)
	mgr.nativeRuntime = true
	want("the native runtime", `{"limit":0}`)
	mgr.nativeRuntime = false

	for name, tok := range map[string]string{
		"no token":       "",
		"other bridge's": mintBranchRulesToken(branchRulesSignKey(mgr.tokenSignMaster()), mv.MembershipID),
		"wrong sign key": sessionlimitsrv.MintToken(branchRulesSignKey(mgr.tokenSignMaster()), mv.MembershipID),
	} {
		if w := sessionLimitCall(mgr, tok); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if err := st.SetMembershipStatus(ctx, mv.MembershipID, "inactive"); err != nil {
		t.Fatal(err)
	}
	if w := sessionLimitCall(mgr, token); w.Code != http.StatusUnauthorized {
		t.Errorf("deactivated membership: %d", w.Code)
	}
}

func TestWorkspaceEnvCarriesTheSessionLimitToken(t *testing.T) {
	_, mgr, mv := bridgeEnv(t)
	mgr.dataRoot = t.TempDir()
	mgr.publicBaseURL = "https://af.example"
	ws := store.Workspace{ID: "ws1", TenantID: mv.TenantID, MembershipID: mv.MembershipID}
	var token string
	for _, kv := range mgr.workspaceExtraEnv(context.Background(), ws) {
		if v, ok := strings.CutPrefix(kv, sessionlimitsrv.EnvToken+"="); ok {
			token = v
		}
	}
	key := sessionlimitsrv.SignKey(mgr.tokenSignMaster())
	if mid, ok := sessionlimitsrv.VerifyToken(key, token); !ok || mid != mv.MembershipID {
		t.Fatalf("injected token %q does not verify to this membership: (%q,%v)", token, mid, ok)
	}
}
