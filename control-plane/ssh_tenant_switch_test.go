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

	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv/sshtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// sshSwitchSpy fails or records the opt-in writes the handler makes.
type sshSwitchSpy struct {
	store.Store
	fail  error
	calls []bool
	// beforeCommit runs before a write that goes through, afterCommit once it has.
	beforeCommit, afterCommit func()
}

func (s *sshSwitchSpy) SetTenantSSH(ctx context.Context, tenantID string, enabled bool, actorID string, now int64) error {
	if s.fail != nil {
		return s.fail
	}
	s.calls = append(s.calls, enabled)
	if s.beforeCommit != nil {
		s.beforeCommit()
	}
	err := s.Store.SetTenantSSH(ctx, tenantID, enabled, actorID, now)
	if err == nil && s.afterCommit != nil {
		s.afterCommit()
	}
	return err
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

// Turning the opt-in off ends this replica's open streams of that tenant, after the change has
// committed and for that tenant only; turning it on, or a change that failed, ends nothing.
func TestTenantSSHSwitchOffClosesThatTenantsStreams(t *testing.T) {
	r := newRelayEnv(t)
	other := r.inAnotherTenant("other")
	// In place before the first stream: the relay reads mgr.store from goroutines of its own.
	spy := &sshSwitchSpy{Store: r.mgr.store}
	r.mgr.store = spy
	edge := httptest.NewServer(r.mux)
	t.Cleanup(edge.Close)
	own, others := r.openStream(edge), other.openStream(edge)
	// A close is made at once, but takes a moment to reach the device: carry traffic for a while.
	bothCarry := func(when string) {
		t.Helper()
		for i := 0; i < 10; i++ {
			sshtest.Echoes(t, own, when)
			sshtest.Echoes(t, others, when)
			time.Sleep(20 * time.Millisecond)
		}
	}
	call := func(body string) int { // a dev login is the deployment's administrator
		return sshSwitchCall(r.mgr, http.MethodPut, r.tenant.Slug, "", body).Code
	}
	if got := call(`{"enabled":true}`); got != http.StatusOK {
		t.Fatalf("on: %d", got)
	}
	bothCarry("after switching on")
	spy.fail = errors.New("database down")
	if got := call(`{"enabled":false}`); got != http.StatusInternalServerError {
		t.Errorf("a failed write: %d", got)
	}
	bothCarry("after a failed switch-off") // the committed state still allows SSH
	spy.fail = nil
	spy.beforeCommit = func() { bothCarry("before the commit") }
	spy.afterCommit = func() {
		if on, err := r.base.GetTenantSSH(context.Background(), r.tenant.ID); err != nil || on {
			t.Errorf("the switch-off is not committed: %v %v", on, err)
		}
		bothCarry("the write has not returned") // the handler closes, and only once it has the answer
	}
	if got := call(`{"enabled":false}`); got != http.StatusOK {
		t.Fatalf("off: %d", got)
	}
	// Well inside the 20 s after which a re-check would have ended it.
	if !sshtest.Ends(own, 3*time.Second) {
		t.Error("the stream outlived the switch-off")
	}
	sshtest.Wait(t, "the closing to be audited", func() bool { return len(r.audits("ssh.stream.close")) == 1 })
	for i := 0; i < 10; i++ {
		sshtest.Echoes(t, others, "another tenant's stream")
		time.Sleep(20 * time.Millisecond)
	}
	// Its handler writes the closing record on its own; the database must still be open then.
	others.Close()
	sshtest.Wait(t, "the other closing to be audited", func() bool { return len(other.audits("ssh.stream.close")) == 1 })
	if len(spy.calls) != 2 || !spy.calls[0] || spy.calls[1] {
		t.Errorf("store calls = %v, want [true false]", spy.calls)
	}
}
