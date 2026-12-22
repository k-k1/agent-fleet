package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func (r *relayEnv) sshState(t *testing.T, method, target, body string) (sshWorkspaceWire, *httptest.ResponseRecorder) {
	t.Helper()
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, httptest.NewRequest(method, testBase+target, strings.NewReader(body)))
	var w sshWorkspaceWire
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &w); err != nil {
			t.Fatalf("%s %s: %v in %s", method, target, err, rec.Body)
		}
	}
	return w, rec
}

func (r *relayEnv) held() bool {
	n, _, _ := r.mgr.conns.snapshot(r.ws.ID)
	return n > 0
}

func (r *relayEnv) setLease(t *testing.T, until int64) {
	t.Helper()
	if _, err := r.base.DB().Exec(`UPDATE ssh_workspace SET lease_until=? WHERE workspace_id=?`, until, r.ws.ID); err != nil {
		t.Fatal(err)
	}
}

// The state follows an open connection: not started, held, released, renewed. A release ends the
// hold of a stream that stays open, a renewal brings it back, and each action is audited once.
func TestSSHWorkspaceHoldIsShownRenewedAndReleased(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	r.relay.reauthEvery = time.Hour // what follows is this replica's own doing, not a re-check
	r.relay.deadline = 2 * time.Hour

	got, rec := r.sshState(t, http.MethodGet, sshWorkspacePath, "")
	if rec.Code != http.StatusOK || !got.Open || got.Hold.Active || got.Hold.Until != 0 || got.Hold.Renewable || got.Hold.MaxSeconds != 8*3600 {
		t.Fatalf("before any connection: %d %+v", rec.Code, got)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("the state may be cached")
	}
	if _, rec := r.sshState(t, http.MethodPost, sshWorkspaceHoldPath, ""); rec.Code != http.StatusConflict {
		t.Errorf("renewing with no hold: %d %s, want 409", rec.Code, rec.Body)
	}

	c := r.open(t)
	echoes(t, c, "x")
	waitSSH(t, "the hold to be shown", func() bool {
		got, _ = r.sshState(t, http.MethodGet, sshWorkspacePath, "")
		return got.Hold.Active
	})
	if want := r.clock.Add(sshLeaseDefault).Unix(); got.Hold.Until != want || !got.Hold.Renewable {
		t.Errorf("held: %+v, want until %d", got.Hold, want)
	}

	got, rec = r.sshState(t, http.MethodDelete, sshWorkspaceHoldPath, "")
	if rec.Code != http.StatusOK || got.Hold.Active || got.Hold.Until != r.clock.Unix() || !got.Hold.Renewable {
		t.Errorf("released: %d %+v", rec.Code, got.Hold)
	}
	waitSSH(t, "the open stream to stop holding", func() bool { return !r.held() })
	echoes(t, c, "still open")
	if _, rec = r.sshState(t, http.MethodDelete, sshWorkspaceHoldPath, ""); rec.Code != http.StatusOK {
		t.Errorf("releasing again: %d", rec.Code)
	}

	r.clock = r.clock.Add(time.Minute)
	got, rec = r.sshState(t, http.MethodPost, sshWorkspaceHoldPath, "")
	if want := r.clock.Add(sshLeaseDefault).Unix(); rec.Code != http.StatusOK || got.Hold.Until != want {
		t.Errorf("renewed: %d %+v, want until %d", rec.Code, got.Hold, want)
	}
	waitSSH(t, "the open stream to hold again", r.held)

	c.Close()
	waitSSH(t, "the hold to go with the stream", func() bool { return !r.held() })
	if a, b := r.auditCount(t, "ssh.hold.renew"), r.auditCount(t, "ssh.hold.release"); a != 1 || b != 1 {
		t.Errorf("audited %d renewals and %d releases, want 1 and 1", a, b)
	}
}

// A renewal or release another replica handled reaches an open stream through its re-check.
func TestSSHRelayAnOpenStreamFollowsTheLeaseByItsRecheck(t *testing.T) {
	r := newRelayEnv(t)
	r.relay.reauthEvery = 30 * time.Millisecond
	r.setLease(t, 1)
	c := r.open(t)
	echoes(t, c, "x")
	if r.held() {
		t.Fatal("a stream opened past the lease holds the Workspace")
	}
	r.setLease(t, time.Now().Add(time.Hour).Unix())
	waitSSH(t, "the renewal to reach the stream", r.held)
	r.setLease(t, time.Now().Unix()-1)
	waitSSH(t, "the release to reach the stream", func() bool { return !r.held() })
	echoes(t, c, "still open")
}

// The presence a stream registers ends at the lease it was made with, so a renewal has to replace it:
// otherwise the stream would stop holding at the old end.
func TestSSHWorkspaceARenewalOutlivesTheOldLease(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	old := time.Now().Add(time.Hour).Truncate(time.Second)
	r.setLease(t, old.Unix())
	c := r.open(t)
	echoes(t, c, "x")
	holdsAt := func(at time.Time) bool { return r.mgr.conns.watched(r.ws.ID, presenceGrace, at) }
	if !holdsAt(old.Add(-time.Second)) || holdsAt(old) {
		t.Fatal("the stream does not hold exactly until its lease's end")
	}
	if _, rec := r.sshState(t, http.MethodPost, sshWorkspaceHoldPath, ""); rec.Code != http.StatusOK {
		t.Fatalf("renewing: %d", rec.Code)
	}
	waitSSH(t, "the hold to reach past the old end", func() bool { return holdsAt(old.Add(time.Hour)) })
	if holdsAt(r.clock.Add(sshLeaseDefault + time.Minute)) {
		t.Error("the renewed hold has no end")
	}
}

// A stream past its lease writes nothing at its re-checks either: that would restart the idle clock.
func TestSSHRelayRechecksPastTheLeaseRegisterNothing(t *testing.T) {
	r := newRelayEnv(t)
	var writes, looks atomic.Int32
	r.mgr.store = relayStore{Store: r.mgr.store, activity: &writes, reauth: func(context.Context) error { looks.Add(1); return nil }}
	r.relay.reauthEvery = 20 * time.Millisecond
	r.setLease(t, 1)
	c := r.open(t)
	echoes(t, c, "x")
	waitSSH(t, "some re-checks", func() bool { return looks.Load() >= 5 })
	if writes.Load() != 0 || r.held() {
		t.Errorf("%d activity writes past the lease", writes.Load())
	}
}

// A changed key is shown by fingerprint only, approved only by the fingerprint shown, and once.
func TestSSHWorkspaceHostKeyApproval(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	if got, _ := r.sshState(t, http.MethodGet, sshWorkspacePath, ""); got.HostKey.State != sshKeyNone || got.HostKey.Checked {
		t.Errorf("before the first key: %+v", got.HostKey)
	}
	a, b, c := newSSHKey(t).line, newSSHKey(t).line, newSSHKey(t).line
	r.recordHostKey(t, a)
	got, _ := r.sshState(t, http.MethodGet, sshWorkspacePath, "")
	if got.HostKey.State != sshKeyTrusted || got.HostKey.Fingerprint != sshFingerprintOf(a) || got.HostKey.PendingFingerprint != "" || !got.HostKey.Checked {
		t.Errorf("the first key: %+v", got.HostKey)
	}
	approve := func(fp string) (sshWorkspaceWire, *httptest.ResponseRecorder) {
		return r.sshState(t, http.MethodPost, sshWorkspaceHostKeyPath, `{"fingerprint":"`+fp+`"}`)
	}
	if _, rec := approve(sshFingerprintOf(a)); rec.Code != http.StatusConflict {
		t.Errorf("approving with nothing held: %d", rec.Code)
	}
	r.recordHostKey(t, b)
	got, rec := r.sshState(t, http.MethodGet, sshWorkspacePath, "")
	if got.HostKey.State != sshKeyHeld || got.HostKey.Fingerprint != sshFingerprintOf(a) || got.HostKey.PendingFingerprint != sshFingerprintOf(b) {
		t.Errorf("a changed key: %+v", got.HostKey)
	}
	if strings.Contains(rec.Body.String(), "ssh-ed25519") {
		t.Errorf("the state carries a key line: %s", rec.Body)
	}
	// It changed again after the page was drawn.
	r.recordHostKey(t, c)
	if _, rec := approve(sshFingerprintOf(b)); rec.Code != http.StatusConflict {
		t.Errorf("approving a key that is no longer the held one: %d", rec.Code)
	}
	for _, body := range []string{``, `{}`, `{"fingerprint":""}`, `{"fingerprint":"x"} trailing`, `[]`, `{"fingerprint":"` + strings.Repeat("x", 2000) + `"}`} {
		if _, rec := r.sshState(t, http.MethodPost, sshWorkspaceHostKeyPath, body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %.40q: %d, want 400", body, rec.Code)
		}
	}
	if row, _, _ := r.base.GetSSHWorkspace(context.Background(), r.ws.ID); row.HostKey != a || r.auditCount(t, "ssh.hostkey.approve") != 0 {
		t.Fatalf("a refused approval changed the key: %+v", row)
	}
	got, rec = approve(sshFingerprintOf(c))
	if rec.Code != http.StatusOK || got.HostKey.State != sshKeyTrusted || got.HostKey.Fingerprint != sshFingerprintOf(c) {
		t.Errorf("the approval: %d %+v", rec.Code, got.HostKey)
	}
	if r.auditCount(t, "ssh.hostkey.approve") != 1 {
		t.Error("the approval was not audited once")
	}
	// The device can connect again.
	r.agent.set("inc-1", c)
	echoes(t, r.open(t), "x")
}

// swapKeyStore changes the held key between the handler's read and its approval.
type swapKeyStore struct {
	store.Store
	before func()
}

func (s swapKeyStore) ApproveSSHHostKey(ctx context.Context, ws, key string, now int64, a store.AuditLog) (bool, error) {
	s.before()
	return s.Store.ApproveSSHHostKey(ctx, ws, key, now, a)
}

func TestSSHWorkspaceApprovalLosesToAKeyRecordedInBetween(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	a, b, c := newSSHKey(t).line, newSSHKey(t).line, newSSHKey(t).line
	r.recordHostKey(t, a)
	r.recordHostKey(t, b)
	r.mgr.store = swapKeyStore{Store: r.base, before: func() {
		if _, err := r.base.RecordSSHHostKey(context.Background(), r.ws.ID, "inc-1", c, r.clock.Unix()); err != nil {
			t.Error(err)
		}
	}}
	if _, rec := r.sshState(t, http.MethodPost, sshWorkspaceHostKeyPath, `{"fingerprint":"`+sshFingerprintOf(b)+`"}`); rec.Code != http.StatusConflict {
		t.Errorf("%d %s, want 409", rec.Code, rec.Body)
	}
	if row, _, _ := r.base.GetSSHWorkspace(context.Background(), r.ws.ID); row.HostKey != a || row.PendingHostKey != c {
		t.Errorf("after the lost approval: %+v", row)
	}
}

// Everything is scoped to the caller's own Workspace: a member without one sees the empty state
// and changes nothing, while another member's Workspace has a hold and a held key.
func TestSSHWorkspaceRoutesAreScopedToTheMember(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	held := newSSHKey(t).line
	r.recordHostKey(t, newSSHKey(t).line)
	r.recordHostKey(t, held)
	r.setLease(t, r.clock.Add(time.Hour).Unix())
	// The rows now belong to someone else's Workspace; the caller has none.
	otherID, _ := r.foreignDevice(t)
	for _, q := range []string{
		`UPDATE workspace SET membership_id=(SELECT membership_id FROM ssh_device WHERE id=?) WHERE id=?`,
		`UPDATE ssh_workspace SET membership_id=(SELECT membership_id FROM ssh_device WHERE id=?) WHERE workspace_id=?`,
	} {
		if _, err := r.base.DB().Exec(q, otherID, r.ws.ID); err != nil {
			t.Fatal(err)
		}
	}
	before, _, _ := r.base.GetSSHWorkspace(context.Background(), r.ws.ID)
	got, rec := r.sshState(t, http.MethodGet, sshWorkspacePath, "")
	if rec.Code != http.StatusOK || got.Open || got.Hold.Until != 0 || got.HostKey.State != sshKeyNone || got.HostKey.PendingFingerprint != "" {
		t.Errorf("a member with no Workspace: %d %+v", rec.Code, got)
	}
	if _, rec := r.sshState(t, http.MethodPost, sshWorkspaceHoldPath, ""); rec.Code != http.StatusConflict {
		t.Errorf("renew: %d", rec.Code)
	}
	r.sshState(t, http.MethodDelete, sshWorkspaceHoldPath, "")
	if _, rec := r.sshState(t, http.MethodPost, sshWorkspaceHostKeyPath, `{"fingerprint":"`+sshFingerprintOf(held)+`"}`); rec.Code != http.StatusConflict {
		t.Errorf("approve: %d", rec.Code)
	}
	if after, _, _ := r.base.GetSSHWorkspace(context.Background(), r.ws.ID); after != before {
		t.Errorf("another member's row changed: %+v, was %+v", after, before)
	}
}
