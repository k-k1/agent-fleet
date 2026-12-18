package store

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

type sshFix struct {
	st     *SQL
	tenant string
	mem    Membership
}

func newSSHFix(t *testing.T, st *SQL, optIn bool) sshFix {
	t.Helper()
	ctx := context.Background()
	tn, err := st.EnsureDefaultTenant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.UpsertIdentity(ctx, "", "u-"+NewID()[:8], "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.EnsureMembership(ctx, id.ID, tn.ID, "member")
	if err != nil {
		t.Fatal(err)
	}
	if optIn {
		if err := st.SetTenantSSH(ctx, tn.ID, true, id.ID, 100); err != nil {
			t.Fatal(err)
		}
	}
	return sshFix{st: st, tenant: tn.ID, mem: mem}
}

func (f sshFix) code(t *testing.T, hash, key string, expires int64) SSHApproval {
	t.Helper()
	a := SSHApproval{Hash: hash, Kind: SSHApprovalCode, MembershipID: f.mem.ID, TenantID: f.tenant,
		IdentityID: f.mem.IdentityID, PublicKey: key, Fingerprint: "SHA256:" + key, Name: "laptop",
		OS: "windows", HelperVersion: "1", ExpiresAt: expires}
	if err := f.st.InsertSSHApproval(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

func (f sshFix) device(t *testing.T, hash, key string) SSHDevice {
	t.Helper()
	f.code(t, hash, key, 10_000)
	d, err := f.st.RedeemSSHCode(context.Background(), hash, key, "dev-"+hash, 1000, 500, 5000)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f sshFix) auditCount(t *testing.T, action string) int {
	t.Helper()
	var n int
	if err := f.st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_log WHERE action=?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSSHIsOffUntilTheTenantOptsIn(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, false)
		if on, err := st.GetTenantSSH(ctx, f.tenant); err != nil || on {
			t.Fatalf("%s: default opt-in = %v, %v; want off", name, on, err)
		}
		err := st.InsertSSHApproval(ctx, SSHApproval{Hash: "h", Kind: SSHApprovalCode, MembershipID: f.mem.ID,
			TenantID: f.tenant, IdentityID: f.mem.IdentityID, PublicKey: "k", Fingerprint: "f", ExpiresAt: 9999})
		if !errors.Is(err, ErrSSHDisabled) {
			t.Errorf("%s: approval before opt-in: %v, want ErrSSHDisabled", name, err)
		}
		if err := st.SetTenantSSH(ctx, f.tenant, true, f.mem.IdentityID, 100); err != nil {
			t.Fatal(err)
		}
		if f.auditCount(t, "tenant.ssh") != 1 {
			t.Errorf("%s: the opt-in was not audited", name)
		}
	}
}

func TestSSHCodeRegistersADeviceOnce(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1")
		if d.MembershipID != f.mem.ID || d.Name != "laptop" || d.IdleExpiresAt != 1500 || d.AbsExpiresAt != 6000 {
			t.Errorf("%s: device = %+v", name, d)
		}
		if _, ok, err := st.GetLiveSSHDevice(ctx, d.ID, 1001); err != nil || !ok {
			t.Errorf("%s: the new device is not live: %v %v", name, ok, err)
		}
		// The same code again: refused, and the device made from it goes.
		if _, err := st.RedeemSSHCode(ctx, "c1", "key-1", "dev-again", 1002, 500, 5000); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: a spent code was redeemed again: %v", name, err)
		}
		if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 1003); ok {
			t.Errorf("%s: a replayed code left its device live", name)
		}
		if f.auditCount(t, "ssh.device.register") != 1 {
			t.Errorf("%s: the registration was not audited exactly once", name)
		}
	}
}

func TestSSHCodeForAnotherKeyIsSpent(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		f.code(t, "c1", "key-1", 10_000)
		if _, err := st.RedeemSSHCode(ctx, "c1", "key-2", "dev-x", 1000, 500, 5000); !errors.Is(err, ErrSSHKeyMismatch) {
			t.Fatalf("%s: wrong key: %v", name, err)
		}
		if _, err := st.RedeemSSHCode(ctx, "c1", "key-1", "dev-y", 1001, 500, 5000); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: the code survived a wrong key: %v", name, err)
		}
		if list, _ := st.ListSSHDevices(ctx, f.mem.ID); len(list) != 0 {
			t.Errorf("%s: %d devices registered", name, len(list))
		}
	}
}

func TestSSHExpiredCodeAndKeyAlreadyRegistered(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		f.code(t, "old", "key-1", 900)
		if _, err := st.RedeemSSHCode(ctx, "old", "key-1", "d", 1000, 500, 5000); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: an expired code: %v", name, err)
		}
		f.device(t, "c1", "key-2")
		f.code(t, "c2", "key-3", 10_000)
		// Another approval for a key that is registered: the fingerprint is unique.
		a := SSHApproval{Hash: "c3", Kind: SSHApprovalCode, MembershipID: f.mem.ID, TenantID: f.tenant,
			IdentityID: f.mem.IdentityID, PublicKey: "key-2", Fingerprint: "SHA256:key-2", ExpiresAt: 10_000}
		if err := st.InsertSSHApproval(ctx, a); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RedeemSSHCode(ctx, "c3", "key-2", "dup", 1000, 500, 5000); !errors.Is(err, ErrSSHDeviceExists) {
			t.Errorf("%s: a key registered twice: %v", name, err)
		}
	}
}

func TestSSHDeviceExpires(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1") // registered at 1000: idle until 1500, absolute until 6000
		if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 1500); ok {
			t.Errorf("%s: live at its idle deadline", name)
		}
		if err := st.TouchSSHDevice(ctx, d.ID, "203.0.113.9", 1400, 500); err != nil {
			t.Fatal(err)
		}
		got, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 1600)
		if !ok || got.LastAddr != "203.0.113.9" || got.LastUsedAt != 1400 || got.IdleExpiresAt != 1900 {
			t.Errorf("%s: after use: %+v live=%v", name, got, ok)
		}
		// Use never moves the idle deadline past the absolute one.
		if err := st.TouchSSHDevice(ctx, d.ID, "x", 5900, 500); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHDevice(ctx, d.ID); got.IdleExpiresAt != 6000 {
			t.Errorf("%s: idle deadline = %d, want the absolute 6000", name, got.IdleExpiresAt)
		}
		if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 6000); ok {
			t.Errorf("%s: live at its absolute deadline", name)
		}
	}
}

// Removing a member and switching the tenant off end devices for good: the membership row is
// reused when the member is invited again, so nothing may depend on a flag the invitation clears.
func TestSSHRevocationSurvivesReactivation(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1")
		f.code(t, "pending", "key-2", 10_000)
		if err := st.SetMembershipStatus(ctx, f.mem.ID, "inactive"); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 1001); ok {
			t.Errorf("%s: a device of an inactive membership is live", name)
		}
		if err := st.SetMembershipStatus(ctx, f.mem.ID, "active"); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 1002); ok {
			t.Errorf("%s: a re-invitation revived a device", name)
		}
		if _, err := st.RedeemSSHCode(ctx, "pending", "key-2", "d2", 1003, 500, 5000); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: an approval survived the deactivation: %v", name, err)
		}

		d2 := f.device(t, "c2", "key-3")
		if err := st.SetTenantSSH(ctx, f.tenant, false, f.mem.IdentityID, 1004); err != nil {
			t.Fatal(err)
		}
		if err := st.SetTenantSSH(ctx, f.tenant, true, f.mem.IdentityID, 1005); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetLiveSSHDevice(ctx, d2.ID, 1006); ok {
			t.Errorf("%s: turning SSH off and on revived a device", name)
		}
	}
}

func TestSSHDeviceIsLiveOnlyWhileTheTenantIsOptedIn(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1")
		// A flag flipped behind the store's back still counts: the read joins the tenant row.
		if _, err := st.db.ExecContext(ctx, `UPDATE tenant SET ssh_enabled=0 WHERE id=?`, f.tenant); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 1001); ok {
			t.Errorf("%s: live with the tenant opted out", name)
		}
	}
}

func TestSSHRevokeOnlyOwnDevice(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1")
		if ok, err := st.RevokeSSHDeviceOf(ctx, d.ID, "someone-else", f.mem.IdentityID, "lost", 2000); err != nil || ok {
			t.Errorf("%s: revoked another member's device: %v %v", name, ok, err)
		}
		if ok, err := st.RevokeSSHDeviceOf(ctx, d.ID, f.mem.ID, f.mem.IdentityID, "lost", 2000); err != nil || !ok {
			t.Fatalf("%s: own device: %v %v", name, ok, err)
		}
		if ok, _ := st.RevokeSSHDeviceOf(ctx, d.ID, f.mem.ID, f.mem.IdentityID, "lost", 2001); ok {
			t.Errorf("%s: revoked twice", name)
		}
		if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 2002); ok {
			t.Errorf("%s: a revoked device is live", name)
		}
		if f.auditCount(t, "ssh.device.revoke") != 1 {
			t.Errorf("%s: the revocation was not audited exactly once", name)
		}
		if got, _, _ := st.GetSSHDevice(ctx, d.ID); got.RevokedReason != "lost" || got.RevokedAt != 2000 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestSSHDeletingAMembershipDeletesItsRows(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		f.device(t, "c1", "key-1")
		f.code(t, "pending", "key-2", 10_000)
		if err := st.SetMembershipStatus(ctx, f.mem.ID, "inactive"); err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteMembership(ctx, f.mem.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, table := range []string{"ssh_device", "ssh_approval"} {
			var n int
			if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil || n != 0 {
				t.Errorf("%s: %s has %d rows after the membership was deleted (%v)", name, table, n, err)
			}
		}
	}
}

func TestSSHPrune(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1")
		f.code(t, "old", "key-2", 1100)
		if _, err := st.RevokeSSHDeviceOf(ctx, d.ID, f.mem.ID, f.mem.IdentityID, "x", 1200); err != nil {
			t.Fatal(err)
		}
		if err := st.PruneSSH(ctx, 1200, 1100); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetSSHDevice(ctx, d.ID); !ok {
			t.Errorf("%s: a device revoked after the cutoff was pruned", name)
		}
		var n int
		_ = st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_approval WHERE hash='old'`).Scan(&n)
		if n != 0 {
			t.Errorf("%s: an expired approval was kept", name)
		}
		if err := st.PruneSSH(ctx, 1200, 1300); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetSSHDevice(ctx, d.ID); ok {
			t.Errorf("%s: a device revoked before the cutoff was kept", name)
		}
	}
}

// One code is spent by one conditional UPDATE, so racing redemptions make one device.
func TestSSHCodeIsRedeemedByOneOfManyCallers(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		f.code(t, "c1", "key-1", 10_000)
		var ok, gone, other atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := st.RedeemSSHCode(ctx, "c1", "key-1", "dev-"+strconv.Itoa(i), 1000, 500, 5000)
				switch {
				case err == nil:
					ok.Add(1)
				case errors.Is(err, ErrSSHApprovalGone):
					gone.Add(1)
				default:
					other.Add(1)
					t.Logf("%s: %v", name, err)
				}
			}()
		}
		wg.Wait()
		// The losers see a replay and take the winner's device down, which is the rule.
		if ok.Load() != 1 || gone.Load() != 7 || other.Load() != 0 {
			t.Errorf("%s: ok=%d gone=%d other=%d, want 1/7/0", name, ok.Load(), gone.Load(), other.Load())
		}
		list, _ := st.ListSSHDevices(ctx, f.mem.ID)
		if len(list) != 1 {
			t.Errorf("%s: %d devices", name, len(list))
		}
	}
}

// A redemption racing the opt-out ends either refused or revoked: never a live device in a
// tenant that is off.
func TestSSHRedeemRacingOptOutLeavesNoLiveDevice(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		for i := 0; i < 10; i++ {
			f := newSSHFix(t, st, true)
			hash := "r" + strconv.Itoa(i)
			f.code(t, hash, "key-"+hash, 10_000)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = st.RedeemSSHCode(ctx, hash, "key-"+hash, "dev-"+hash, 1000, 500, 5000)
			}()
			go func() {
				defer wg.Done()
				_ = st.SetTenantSSH(ctx, f.tenant, false, f.mem.IdentityID, 1000)
			}()
			wg.Wait()
			list, _ := st.ListSSHDevices(ctx, f.mem.ID)
			for _, d := range list {
				if d.RevokedAt == 0 {
					t.Fatalf("%s: round %d left a live device after the opt-out", name, i)
				}
			}
			if err := st.SetTenantSSH(ctx, f.tenant, true, f.mem.IdentityID, 1001); err != nil {
				t.Fatal(err)
			}
		}
	}
}
