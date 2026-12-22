package store

import (
	"context"
	"testing"
)

func sshAudit(tenantID string) AuditLog {
	return AuditLog{ID: NewID(), TenantID: tenantID, ActorKind: "user", ActorID: "someone", Action: "ssh.test", At: NowTS()}
}

func sshAuditRows(t *testing.T, st *SQL, tenantID string) int {
	t.Helper()
	rows, err := st.ListAuditByTenant(context.Background(), tenantID, 200)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range rows {
		if a.Action == "ssh.test" {
			n++
		}
	}
	return n
}

// The hold is renewed only once a stream started it, a release ends it without letting the next
// stream start it again, and the open streams read both from their re-check.
func TestSSHLeaseRenewAndRelease(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		lease := func() int64 {
			t.Helper()
			l, err := st.ReauthorizeSSHStream(ctx, r.dev.ID, "inc-1", 1100, allowAll)
			if err != nil {
				t.Fatalf("%s: re-check: %v", name, err)
			}
			return l
		}
		if ok, err := st.RenewSSHLease(ctx, r.ws.ID, 1000, 3600, sshAudit(r.ws.TenantID)); err != nil || ok {
			t.Errorf("%s: renewed a hold no stream has started: %v %v", name, ok, err)
		}
		if ok, err := st.ReleaseSSHLease(ctx, r.ws.ID, 1000, sshAudit(r.ws.TenantID)); err != nil || ok {
			t.Errorf("%s: released a hold no stream has started: %v %v", name, ok, err)
		}
		if n := sshAuditRows(t, st, r.ws.TenantID); n != 0 {
			t.Errorf("%s: %d audit rows for changes that did not happen", name, n)
		}
		if _, err := r.admit(t, freshNonce(), 1100, allowAll); err != nil {
			t.Fatal(err)
		}
		if got := lease(); got != 4700 {
			t.Errorf("%s: the re-check reads a lease of %d, want 4700", name, got)
		}
		if ok, err := st.ReleaseSSHLease(ctx, r.ws.ID, 1200, sshAudit(r.ws.TenantID)); err != nil || !ok {
			t.Fatalf("%s: releasing: %v %v", name, ok, err)
		}
		if got := lease(); got != 1200 {
			t.Errorf("%s: after the release the lease is %d, want 1200", name, got)
		}
		if ok, err := st.ReleaseSSHLease(ctx, r.ws.ID, 1300, sshAudit(r.ws.TenantID)); err != nil || ok {
			t.Errorf("%s: a hold that had ended was released again: %v %v", name, ok, err)
		}
		if a, err := r.admit(t, freshNonce(), 1300, allowAll); err != nil || a.LeaseUntil != 1200 {
			t.Errorf("%s: a new stream moved a released hold: %+v %v", name, a, err)
		}
		if ok, err := st.RenewSSHLease(ctx, r.ws.ID, 1400, 3600, sshAudit(r.ws.TenantID)); err != nil || !ok {
			t.Fatalf("%s: renewing: %v %v", name, ok, err)
		}
		if got := lease(); got != 5000 {
			t.Errorf("%s: after the renewal the lease is %d, want 5000", name, got)
		}
		if n := sshAuditRows(t, st, r.ws.TenantID); n != 2 {
			t.Errorf("%s: %d audit rows, want one per change (2)", name, n)
		}
	}
}

// The record that a stream holds the Workspace only moves forward, belongs to one incarnation and
// starts empty at every start.
func TestSSHHoldSeenIsPerIncarnationAndMovesForward(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		note := func(inc string, until, want int64) {
			t.Helper()
			if err := st.NoteSSHHold(ctx, r.ws.ID, inc, until); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got, _, err := st.GetSSHWorkspace(ctx, r.ws.ID); err != nil || got.HoldSeenUntil != want {
				t.Errorf("%s: noted %q until %d: %d, want %d (%v)", name, inc, until, got.HoldSeenUntil, want, err)
			}
		}
		note("inc-1", 1160, 1160)
		note("inc-1", 1150, 1160)
		note("inc-0", 9999, 1160)
		note("", 9999, 1160)
		if err := st.BeginSSHIncarnation(ctx, r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-2", 1200); err != nil {
			t.Fatal(err)
		}
		note("inc-1", 9999, 0)
	}
}

// An approval and its record are one change: with the record refused the key stays held.
func TestSSHHostKeyApprovalNeedsItsAuditRow(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		for _, k := range []string{"key-A", "key-B"} {
			if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-1", k, 10); err != nil {
				t.Fatal(err)
			}
		}
		taken := sshAudit(r.ws.TenantID)
		if err := st.InsertAudit(ctx, taken); err != nil {
			t.Fatal(err)
		}
		if ok, err := st.ApproveSSHHostKey(ctx, r.ws.ID, "key-B", 20, taken); err == nil || ok {
			t.Errorf("%s: approved with an audit row that could not be written: %v %v", name, ok, err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, r.ws.ID); got.HostKey != "key-A" || got.PendingHostKey != "key-B" {
			t.Errorf("%s: the key changed without its record: %+v", name, got)
		}
	}
}
