package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv/sshtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// sshSwitchSpy fails or records the opt-in writes the handler makes.
type sshSwitchSpy struct {
	store.Store
	fail  error
	calls []bool
	// beforeCommit runs before a write that goes through.
	beforeCommit func()
}

func (s *sshSwitchSpy) SetTenantSSH(ctx context.Context, tenantID string, enabled bool, actorID string, now int64) error {
	if s.fail != nil {
		return s.fail
	}
	s.calls = append(s.calls, enabled)
	if s.beforeCommit != nil {
		s.beforeCommit()
	}
	return s.Store.SetTenantSSH(ctx, tenantID, enabled, actorID, now)
}

func sshSwitchCall(mgr *manager, method, slug, email, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/admin/tenants/"+slug+"/ssh", strings.NewReader(body))
	r.SetPathValue("slug", slug)
	r.Header.Set("X-Forwarded-Email", email)
	w := httptest.NewRecorder()
	if method == http.MethodGet {
		newAdminAPI(mgr).tenantSSH(w, r)
	} else {
		newAdminAPI(mgr).setTenantSSH(w, r)
	}
	return w
}

func sshSwitchWire(t *testing.T, w *httptest.ResponseRecorder) (enabled, served bool) {
	t.Helper()
	var got struct{ Enabled, Served bool }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
	return got.Enabled, got.Served
}

func TestTenantSSHSwitchReadsAndWrites(t *testing.T) {
	st, mgr, tn, _, _ := networkFixture(t)
	ctx := context.Background()
	const boss = "boss@acme.co.jp"
	// Off by default, and the deployment's capability rides along.
	if w := sshSwitchCall(mgr, http.MethodGet, tn.Slug, boss, ""); w.Code != 200 {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	} else if en, sv := sshSwitchWire(t, w); en || sv {
		t.Errorf("a fresh tenant on a deployment without SSH: enabled=%v served=%v, want false false", en, sv)
	}
	serveSSH(t, mgr, true)
	if w := sshSwitchCall(mgr, http.MethodPut, tn.Slug, boss, `{"enabled":true}`); w.Code != 200 {
		t.Fatalf("on: %d %s", w.Code, w.Body)
	} else if en, sv := sshSwitchWire(t, w); !en || !sv {
		t.Errorf("after switching on: enabled=%v served=%v", en, sv)
	}
	if on, err := st.GetTenantSSH(ctx, tn.ID); err != nil || !on {
		t.Fatalf("stored: %v %v", on, err)
	}
	if w := sshSwitchCall(mgr, http.MethodGet, tn.Slug, boss, ""); true {
		if en, _ := sshSwitchWire(t, w); !en {
			t.Error("the read does not show what was stored")
		}
	}
	// Audited by the store, in the same transaction as the change.
	rows, err := st.ListAuditByTenant(ctx, tn.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	var audited bool
	for _, a := range rows {
		if a.Action == "tenant.ssh" && a.Detail == "enabled=true" {
			audited = true
		}
	}
	if !audited {
		t.Errorf("no tenant.ssh audit row: %+v", rows)
	}
}

func TestTenantSSHSwitchRefusesWhatItShould(t *testing.T) {
	st, mgr, tn, _, member := networkFixture(t)
	ctx := context.Background()
	other, err := st.CreateTenant(ctx, "other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertIdentity(ctx, "super@example.com", "super-example-com", "super_admin"); err != nil {
		t.Fatal(err)
	}
	if w := sshSwitchCall(mgr, http.MethodPut, tn.Slug, member.Email, `{"enabled":true}`); w.Code != http.StatusForbidden {
		t.Errorf("a plain member: %d", w.Code)
	}
	if w := sshSwitchCall(mgr, http.MethodGet, tn.Slug, member.Email, ""); w.Code != http.StatusForbidden {
		t.Errorf("a plain member reading: %d", w.Code)
	}
	if w := sshSwitchCall(mgr, http.MethodPut, other.Slug, "boss@acme.co.jp", `{"enabled":true}`); w.Code != http.StatusForbidden {
		t.Errorf("another tenant's admin: %d", w.Code)
	}
	if on, _ := st.GetTenantSSH(ctx, other.ID); on {
		t.Error("another tenant was switched on")
	}
	for _, body := range []string{``, `{}`, `{"enabled":"yes"}`, `[true]`, `{"enabled":null}`} {
		if w := sshSwitchCall(mgr, http.MethodPut, tn.Slug, "boss@acme.co.jp", body); w.Code != http.StatusBadRequest {
			t.Errorf("body %q: %d, want 400", body, w.Code)
		}
	}
	if w := sshSwitchCall(mgr, http.MethodPut, tn.Slug, "super@example.com", `{"enabled":true}`); w.Code != 200 {
		t.Errorf("a super admin: %d %s", w.Code, w.Body)
	}
}

// Turning the opt-in off ends this replica's open streams of that tenant, at once and only after the
// change has committed; turning it on, or a change that failed, ends nothing. (That another tenant's
// streams stay open is tested on the registry in internal/sshsrv.)
func TestTenantSSHSwitchOffClosesThatTenantsStreams(t *testing.T) {
	r := newRelayEnv(t)
	edge := httptest.NewServer(r.mux)
	t.Cleanup(edge.Close)
	conn, resp, err := websocket.DefaultDialer.Dial(streamURL(edge), r.streamHeader())
	if err != nil {
		t.Fatalf("dial: %v %v", err, resp)
	}
	defer conn.Close()
	sshtest.Echoes(t, conn, "open")

	spy := &sshSwitchSpy{Store: r.mgr.store}
	r.mgr.store = spy
	call := func(body string) int { // a dev login is the deployment's administrator
		return sshSwitchCall(r.mgr, http.MethodPut, r.tenant.Slug, "", body).Code
	}
	if got := call(`{"enabled":true}`); got != http.StatusOK {
		t.Fatalf("on: %d", got)
	}
	sshtest.Echoes(t, conn, "after switching on")
	spy.fail = errors.New("database down")
	if got := call(`{"enabled":false}`); got != http.StatusInternalServerError {
		t.Errorf("a failed write: %d", got)
	}
	sshtest.Echoes(t, conn, "after a failed switch-off") // the committed state still allows SSH
	spy.fail = nil
	spy.beforeCommit = func() { sshtest.Echoes(t, conn, "before the commit") }
	if got := call(`{"enabled":false}`); got != http.StatusOK {
		t.Fatalf("off: %d", got)
	}
	// Well inside the 20 s after which a re-check would have ended it.
	if !sshtest.Ends(conn, 3*time.Second) {
		t.Error("the stream outlived the switch-off")
	}
	if len(spy.calls) != 2 || !spy.calls[0] || spy.calls[1] {
		t.Errorf("store calls = %v, want [true false]", spy.calls)
	}
	sshtest.Wait(t, "the closing to be audited", func() bool { return len(r.audits("ssh.stream.close")) == 1 })
}
