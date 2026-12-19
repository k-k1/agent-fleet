package store

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

func (f sshFix) ticket(t *testing.T, hash, key string) SSHApproval {
	t.Helper()
	a := SSHApproval{Hash: hash, Kind: SSHApprovalTicket, MembershipID: f.mem.ID, TenantID: f.tenant,
		IdentityID: f.mem.IdentityID, PublicKey: key, Fingerprint: "SHA256:" + key, Name: "laptop",
		OS: "windows", HelperVersion: "1", CallbackPort: 53682, State: "state-" + hash, ExpiresAt: 10_000}
	if err := f.st.InsertSSHTicket(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

// code is what the approval page makes: a ticket, then "Allow" at time 500 for a code that lives
// until expires.
func (f sshFix) code(t *testing.T, hash, key string, expires int64) SSHApproval {
	t.Helper()
	f.ticket(t, "t-"+hash, key)
	a, err := f.st.ApproveSSHTicket(context.Background(), "t-"+hash, f.mem.ID, f.mem.IdentityID, "google", hash, 500, expires-500, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (f sshFix) device(t *testing.T, hash, key string) SSHDevice {
	t.Helper()
	f.code(t, hash, key, 10_000)
	d, err := f.st.RedeemSSHCode(context.Background(), hash, key, "dev-"+hash, 1000, 500, 5000, nil)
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
		err := st.InsertSSHTicket(ctx, SSHApproval{Hash: "h", Kind: SSHApprovalTicket, MembershipID: f.mem.ID,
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
		if _, err := st.RedeemSSHCode(ctx, "c1", "key-1", "dev-again", 1002, 500, 5000, nil); !errors.Is(err, ErrSSHApprovalGone) {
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
		if _, err := st.RedeemSSHCode(ctx, "c1", "key-2", "dev-x", 1000, 500, 5000, nil); !errors.Is(err, ErrSSHKeyMismatch) {
			t.Fatalf("%s: wrong key: %v", name, err)
		}
		if _, err := st.RedeemSSHCode(ctx, "c1", "key-1", "dev-y", 1001, 500, 5000, nil); !errors.Is(err, ErrSSHApprovalGone) {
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
		if _, err := st.RedeemSSHCode(ctx, "old", "key-1", "d", 1000, 500, 5000, nil); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: an expired code: %v", name, err)
		}
		f.device(t, "c1", "key-2")
		f.code(t, "c2", "key-3", 10_000)
		// Another approval for a key that is registered: the fingerprint is unique.
		f.code(t, "c3", "key-2", 10_000)
		if _, err := st.RedeemSSHCode(ctx, "c3", "key-2", "dup", 1000, 500, 5000, nil); !errors.Is(err, ErrSSHDeviceExists) {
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
		// A use older than the recorded one changes nothing.
		if err := st.TouchSSHDevice(ctx, d.ID, "stale", 1300, 500); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHDevice(ctx, d.ID); got.LastAddr != "203.0.113.9" || got.IdleExpiresAt != 1900 {
			t.Errorf("%s: a stale use rewrote the device: %+v", name, got)
		}
		// Use never moves the idle deadline past the absolute one.
		if err := st.TouchSSHDevice(ctx, d.ID, "x", 1450, 10_000); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHDevice(ctx, d.ID); got.IdleExpiresAt != 6000 {
			t.Errorf("%s: idle deadline = %d, want the absolute 6000", name, got.IdleExpiresAt)
		}
		if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 6000); ok {
			t.Errorf("%s: live at its absolute deadline", name)
		}
		// Past its idle deadline a device stays dead, whatever touches it later.
		other := f.device(t, "c9", "key-9") // idle until 1500
		if err := st.TouchSSHDevice(ctx, other.ID, "late", 5000, 500); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetLiveSSHDevice(ctx, other.ID, 5001); ok {
			t.Errorf("%s: a touch revived a device past its idle deadline", name)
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
		if _, err := st.RedeemSSHCode(ctx, "pending", "key-2", "d2", 1003, 500, 5000, nil); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: an approval survived the deactivation: %v", name, err)
		}

		// A ticket issued before the deactivation makes no code after the re-invitation.
		f.ticket(t, "old-ticket", "key-4")
		if err := st.SetMembershipStatus(ctx, f.mem.ID, "inactive"); err != nil {
			t.Fatal(err)
		}
		if err := st.SetMembershipStatus(ctx, f.mem.ID, "active"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.ApproveSSHTicket(ctx, "old-ticket", f.mem.ID, f.mem.IdentityID, "", "code-from-old", 1003, 30, nil); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: an old ticket made a code: %v", name, err)
		}
		if n := f.auditCount(t, "ssh.device.revoke"); n < 1 {
			t.Errorf("%s: the automatic revocation was not audited per device (%d rows)", name, n)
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

func TestSSHDeletingAMembershipOrTenantDeletesItsRows(t *testing.T) {
	ctx := context.Background()
	count := func(st *SQL, table string) int {
		var n int
		if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for name, st := range homeOpStores(t) {
		// Rows are put in directly after the deactivation, so the deactivation's own clean-up does
		// not hide a missing line in the cascade.
		f := newSSHFix(t, st, true)
		if err := st.SetMembershipStatus(ctx, f.mem.ID, "inactive"); err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			`INSERT INTO ssh_device(id, membership_id, tenant_id, identity_id, public_key, fingerprint, created_at, idle_expires_at, abs_expires_at) VALUES('d1', ?, ?, ?, 'k', 'f1', 1, 2, 3)`,
			`INSERT INTO ssh_approval(hash, kind, membership_id, tenant_id, identity_id, public_key, fingerprint, expires_at) VALUES('a1', 'ticket', ?, ?, ?, 'k', 'f1', 9)`,
		} {
			if _, err := st.db.ExecContext(ctx, q, f.mem.ID, f.tenant, f.mem.IdentityID); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.DeleteMembership(ctx, f.mem.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, table := range []string{"ssh_device", "ssh_approval"} {
			if n := count(st, table); n != 0 {
				t.Errorf("%s: %s has %d rows after the membership was deleted", name, table, n)
			}
		}

		// A row that names the tenant only, which no membership cascade reaches.
		tn, err := st.CreateTenant(ctx, "gone-"+NewID()[:6], "Gone")
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			`INSERT INTO ssh_device(id, membership_id, tenant_id, identity_id, public_key, fingerprint, created_at, idle_expires_at, abs_expires_at) VALUES('d2', 'ghost', ?, 'i', 'k', 'f2', 1, 2, 3)`,
			`INSERT INTO ssh_approval(hash, kind, membership_id, tenant_id, identity_id, public_key, fingerprint, expires_at) VALUES('a2', 'ticket', 'ghost', ?, 'i', 'k', 'f2', 9)`,
		} {
			if _, err := st.db.ExecContext(ctx, q, tn.ID); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.DeleteTenant(ctx, tn.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, table := range []string{"ssh_device", "ssh_approval"} {
			if n := count(st, table); n != 0 {
				t.Errorf("%s: %s has %d rows after the tenant was deleted", name, table, n)
			}
		}
	}
}

func TestSSHPrune(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1") // idle until 1500, absolute until 6000
		f.code(t, "old", "key-2", 1100) // unspent, expired at 1100
		if _, err := st.RevokeSSHDeviceOf(ctx, d.ID, f.mem.ID, f.mem.IdentityID, "x", 1200); err != nil {
			t.Fatal(err)
		}
		exists := func(table, col, v string) bool {
			var n int
			_ = st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE `+col+`=?`, v).Scan(&n)
			return n != 0
		}
		if err := st.PruneSSH(ctx, 1200, 1100); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetSSHDevice(ctx, d.ID); !ok {
			t.Errorf("%s: a device revoked after the cutoff was pruned", name)
		}
		if exists("ssh_approval", "hash", "old") {
			t.Errorf("%s: an unspent expired approval was kept", name)
		}
		// The spent code of the device is kept for its replay check until the retention cutoff.
		if !exists("ssh_approval", "hash", "c1") {
			t.Errorf("%s: a spent code was pruned before the retention cutoff", name)
		}
		if err := st.PruneSSH(ctx, 1200, 20_000); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetSSHDevice(ctx, d.ID); ok || exists("ssh_approval", "hash", "c1") {
			t.Errorf("%s: ended rows survived the retention cutoff", name)
		}
		// A device past its idle deadline has ended too, even with an absolute one far ahead.
		idle := f.device(t, "c3", "key-3")
		if err := st.PruneSSH(ctx, 1200, 1501); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := st.GetSSHDevice(ctx, idle.ID); ok {
			t.Errorf("%s: a device idle past the cutoff was kept", name)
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
				_, err := st.RedeemSSHCode(ctx, "c1", "key-1", "dev-"+strconv.Itoa(i), 1000, 500, 5000, nil)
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
			t.Fatalf("%s: %d devices", name, len(list))
		}
		// Every loser saw a spent code, so the winner's device is down, once and audited once.
		if list[0].RevokedAt == 0 || list[0].RevokedReason != "approval code replayed" {
			t.Errorf("%s: the replayed code left its device live: %+v", name, list[0])
		}
		if n := f.auditCount(t, "ssh.device.revoke"); n != 1 {
			t.Errorf("%s: %d revocation audit rows, want 1", name, n)
		}
	}
}

// A redemption racing the opt-out ends either refused or revoked: never a live device in a
// tenant that is off, and no code that works after the opt-in is switched on again.
func TestSSHRedeemRacingOptOutLeavesNoLiveDevice(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		for i := 0; i < 10; i++ {
			f := newSSHFix(t, st, true)
			hash := "r" + strconv.Itoa(i)
			f.code(t, hash, "key-"+hash, 10_000)
			var wg sync.WaitGroup
			var redeemErr, offErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, redeemErr = st.RedeemSSHCode(ctx, hash, "key-"+hash, "dev-"+hash, 1000, 500, 5000, nil)
			}()
			go func() {
				defer wg.Done()
				offErr = st.SetTenantSSH(ctx, f.tenant, false, f.mem.IdentityID, 1000)
			}()
			wg.Wait()
			if offErr != nil {
				t.Fatalf("%s: round %d: opt-out: %v", name, i, offErr)
			}
			if redeemErr != nil && !errors.Is(redeemErr, ErrSSHDisabled) && !errors.Is(redeemErr, ErrSSHApprovalGone) {
				t.Fatalf("%s: round %d: redeem: %v", name, i, redeemErr)
			}
			if on, err := st.GetTenantSSH(ctx, f.tenant); err != nil || on {
				t.Fatalf("%s: round %d: the opt-out was lost (%v)", name, i, err)
			}
			var rows int
			if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_approval WHERE tenant_id=?`, f.tenant).Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("%s: round %d: %d approval rows survived the opt-out (%v)", name, i, rows, err)
			}
			list, err := st.ListSSHDevices(ctx, f.mem.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range list {
				if d.RevokedAt == 0 {
					t.Fatalf("%s: round %d left a live device after the opt-out", name, i)
				}
			}
			if err := st.SetTenantSSH(ctx, f.tenant, true, f.mem.IdentityID, 1001); err != nil {
				t.Fatal(err)
			}
			if _, err := st.RedeemSSHCode(ctx, hash, "key-"+hash, "again-"+hash, 1002, 500, 5000, nil); !errors.Is(err, ErrSSHApprovalGone) {
				t.Fatalf("%s: round %d: the code after the tenant was switched off and on: %v, want ErrSSHApprovalGone", name, i, err)
			}
		}
	}
}

// A membership and a tenant that do not belong together are refused whichever way they are
// mixed, and a ticket is good only for the member it was issued to.
func TestSSHApprovalsNeedTheRightMemberAndTenant(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		other, err := st.CreateTenant(ctx, "other-"+NewID()[:6], "Other")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetTenantSSH(ctx, other.ID, true, f.mem.IdentityID, 100); err != nil {
			t.Fatal(err)
		}
		// This member's membership with the other tenant, which is opted in: each alone is fine.
		err = st.InsertSSHTicket(ctx, SSHApproval{Hash: "mixed", Kind: SSHApprovalTicket, MembershipID: f.mem.ID,
			TenantID: other.ID, IdentityID: f.mem.IdentityID, PublicKey: "k", Fingerprint: "f", ExpiresAt: 9999})
		if !errors.Is(err, ErrMembershipInactive) {
			t.Errorf("%s: a mixed membership and tenant: %v", name, err)
		}
		err = st.InsertSSHTicket(ctx, SSHApproval{Hash: "wrong-id", Kind: SSHApprovalTicket, MembershipID: f.mem.ID,
			TenantID: f.tenant, IdentityID: "somebody-else", PublicKey: "k", Fingerprint: "f", ExpiresAt: 9999})
		if !errors.Is(err, ErrMembershipInactive) {
			t.Errorf("%s: a membership with another identity: %v", name, err)
		}
		// A code is not inserted directly.
		err = st.InsertSSHTicket(ctx, SSHApproval{Hash: "c", Kind: SSHApprovalCode, MembershipID: f.mem.ID,
			TenantID: f.tenant, IdentityID: f.mem.IdentityID, PublicKey: "k", Fingerprint: "f", ExpiresAt: 9999})
		if !errors.Is(err, ErrSSHTicketKind) {
			t.Errorf("%s: a code inserted directly: %v", name, err)
		}

		f.ticket(t, "mine", "key-1")
		id2, _ := st.UpsertIdentity(ctx, "", "u-"+NewID()[:8], "")
		mem2, err := st.EnsureMembership(ctx, id2.ID, f.tenant, "member")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.ApproveSSHTicket(ctx, "mine", mem2.ID, id2.ID, "", "stolen", 600, 30, nil); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: another member used the ticket: %v", name, err)
		}
		if _, err := st.ApproveSSHTicket(ctx, "mine", f.mem.ID, f.mem.IdentityID, "", "ok", 600, 30, nil); err != nil {
			t.Errorf("%s: the owner's ticket: %v", name, err)
		}
		if _, err := st.ApproveSSHTicket(ctx, "mine", f.mem.ID, f.mem.IdentityID, "", "twice", 601, 30, nil); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: a ticket made two codes: %v", name, err)
		}
		if _, err := st.ApproveSSHTicket(ctx, "missing", f.mem.ID, f.mem.IdentityID, "", "x", 601, 30, nil); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: an unknown ticket: %v", name, err)
		}
	}
}

// The same key presented in two tenants registers once, and the loser's code is spent.
func TestSSHSameKeyInTwoTenantsRegistersOnce(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		a := newSSHFix(t, st, true)
		tn2, err := st.CreateTenant(ctx, "second-"+NewID()[:6], "Second")
		if err != nil {
			t.Fatal(err)
		}
		id2, _ := st.UpsertIdentity(ctx, "", "u-"+NewID()[:8], "")
		mem2, err := st.EnsureMembership(ctx, id2.ID, tn2.ID, "member")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetTenantSSH(ctx, tn2.ID, true, id2.ID, 100); err != nil {
			t.Fatal(err)
		}
		b := sshFix{st: st, tenant: tn2.ID, mem: mem2}
		a.code(t, "ca", "same-key", 10_000)
		b.code(t, "cb", "same-key", 10_000)
		var wg sync.WaitGroup
		var ea, eb error
		wg.Add(2)
		go func() { defer wg.Done(); _, ea = st.RedeemSSHCode(ctx, "ca", "same-key", "da", 1000, 500, 5000, nil) }()
		go func() { defer wg.Done(); _, eb = st.RedeemSSHCode(ctx, "cb", "same-key", "db", 1000, 500, 5000, nil) }()
		wg.Wait()
		if (ea == nil) == (eb == nil) {
			t.Fatalf("%s: both or neither registered: %v / %v", name, ea, eb)
		}
		loser, hash, key := "b", "cb", "same-key"
		if ea != nil {
			loser, hash = "a", "ca"
		}
		if lerr := map[string]error{"a": ea, "b": eb}[loser]; !errors.Is(lerr, ErrSSHDeviceExists) {
			t.Errorf("%s: the loser got %v, want ErrSSHDeviceExists", name, lerr)
		}
		// Its code is spent: it does not come back when the winner's device goes away.
		if _, err := st.db.ExecContext(ctx, `DELETE FROM ssh_device`); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RedeemSSHCode(ctx, hash, key, "again", 1001, 500, 5000, nil); err == nil {
			t.Errorf("%s: the loser's code worked again", name)
		}
	}
}

// A code presented after it expired is still a replay of one that was spent.
func TestSSHReplayAfterExpiryStillRevokes(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1") // the code lived until 10_000
		if _, err := st.RedeemSSHCode(ctx, "c1", "key-1", "x", 20_000, 500, 5000, nil); !errors.Is(err, ErrSSHApprovalGone) {
			t.Fatalf("%s: %v", name, err)
		}
		if got, _, _ := st.GetSSHDevice(ctx, d.ID); got.RevokedAt == 0 || got.RevokedReason != "approval code replayed" {
			t.Errorf("%s: a late replay left the device alone: %+v", name, got)
		}
		if f.auditCount(t, "ssh.device.revoke") != 1 {
			t.Errorf("%s: the replay revocation was not audited", name)
		}
		// An unspent code past its expiry is just gone.
		f.code(t, "c2", "key-2", 900)
		if _, err := st.RedeemSSHCode(ctx, "c2", "key-2", "y", 1000, 500, 5000, nil); !errors.Is(err, ErrSSHApprovalGone) {
			t.Errorf("%s: an expired code: %v", name, err)
		}
	}
}

// Pruning must not forget a spent code while the device made from it is still there: the replay
// of that code is what takes the device down.
func TestSSHPruneKeepsTheCodeOfALiveDevice(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		f.code(t, "c1", "key-1", 1030)
		d, err := st.RedeemSSHCode(ctx, "c1", "key-1", "dev-1", 1000, 1600, 5000, nil) // idle until 2600
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PruneSSH(ctx, 2000, 1500); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := st.GetLiveSSHDevice(ctx, d.ID, 2001); err != nil || !ok {
			t.Fatalf("%s: the device did not outlive the prune (%v)", name, err)
		}
		if _, err := st.RedeemSSHCode(ctx, "c1", "key-1", "dev-2", 2001, 1600, 5000, nil); !errors.Is(err, ErrSSHApprovalGone) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok, err := st.GetLiveSSHDevice(ctx, d.ID, 2002); err != nil || ok {
			t.Errorf("%s: a replay after the prune left the device live (%v)", name, err)
		}
		// Once the device is gone too, the spent code goes with the next prune.
		if err := st.PruneSSH(ctx, 3000, 20_000); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_approval WHERE hash='c1'`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: the spent code outlived its device row (%d, %v)", name, n, err)
		}
	}
}

// The two interleavings below need a row lock held across statements, which SQLite does not
// have (one connection): they run on Postgres only.
func pgOnlySSH(t *testing.T) *SQL {
	t.Helper()
	// Before homeOpStores migrates a SQLite database that would only be thrown away.
	if os.Getenv("AF_TEST_DATABASE_URL") == "" {
		t.Skip("needs AF_TEST_DATABASE_URL")
	}
	st, ok := homeOpStores(t)["postgres"]
	if !ok {
		t.Skip("needs AF_TEST_DATABASE_URL")
	}
	return st
}

// waitBlockedBy returns once a statement of another connection waits for a lock the backend
// holderPID holds, and fails the test if none does within five seconds: a test that relied on a
// sleep would pass on a busy host without ever having raced.
func waitBlockedBy(t *testing.T, st *SQL, holderPID int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		var n int
		if err := st.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, holderPID).Scan(&n); err != nil {
			t.Fatalf("waiting for the lock wait: %v", err)
		}
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func backendPID(t *testing.T, tx *sqlTx) int {
	t.Helper()
	var pid int
	if err := tx.QueryRowContext(context.Background(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

// A prune that waits for a redemption's row lock must not delete the code of the device that
// redemption registered, which the prune's statement snapshot cannot see.
func TestSSHPruneRacingARedemptionKeepsTheCode(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	f := newSSHFix(t, st, true)
	f.code(t, "c1", "key-1", 1030)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// What RedeemSSHCode does at 1029, held open before its commit.
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_approval SET used_at=1029 WHERE hash='c1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ssh_device(id, membership_id, tenant_id, identity_id, public_key, fingerprint, code_hash, created_at, idle_expires_at, abs_expires_at) VALUES('d1', ?, ?, ?, 'key-1', 'SHA256:key-1', 'c1', 1029, 2600, 5000)`,
		f.mem.ID, f.tenant, f.mem.IdentityID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- st.PruneSSH(ctx, 1032, 1031) }()
	waitBlockedBy(t, st, backendPID(t, tx)) // the prune is waiting on the row lock
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_approval WHERE hash='c1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the prune deleted the code of a device registered while it waited (%d rows, %v)", n, err)
	}
}

// An automatic revocation that waits for an explicit one on the same device records nothing: it
// changed nothing, and the explicit one holds the record.
func TestSSHAutomaticRevokeWaitingOnAnExplicitOneWritesNoAudit(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	f := newSSHFix(t, st, true)
	d := f.device(t, "c1", "key-1")
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// What RevokeSSHDeviceOf does: the revocation and its record in one transaction.
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_device SET revoked_at=1100, revoked_reason='explicit' WHERE id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := auditSSHRevokeRowTx(ctx, tx, f.tenant, d.ID, f.mem.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- st.SetTenantSSH(ctx, f.tenant, false, f.mem.IdentityID, 1200) }()
	waitBlockedBy(t, st, backendPID(t, tx)) // the opt-out is waiting on the device row
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := f.auditCount(t, "ssh.device.revoke"); n != 1 {
		t.Fatalf("%d revocation records, want only the explicit one", n)
	}
	if got, _, _ := st.GetSSHDevice(ctx, d.ID); got.RevokedReason != "explicit" || got.RevokedAt != 1100 {
		t.Fatalf("the explicit revocation was overwritten: %+v", got)
	}
}

// A revocation record names the membership, which outlives the device row.
func TestSSHRevocationRecordNamesTheMembership(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1")
		if _, err := st.RevokeSSHDeviceOf(ctx, d.ID, f.mem.ID, f.mem.IdentityID, "lost", 2000); err != nil {
			t.Fatal(err)
		}
		var detail string
		if err := st.db.QueryRowContext(ctx, `SELECT detail FROM audit_log WHERE action='ssh.device.revoke' AND target=?`, d.ID).Scan(&detail); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(detail, "lost") || !strings.Contains(detail, f.mem.ID) {
			t.Errorf("%s: record %q lacks the reason or the membership", name, detail)
		}
	}
}

// auditSSHRevokeRowTx writes the explicit revocation's record by hand for the test above.
func auditSSHRevokeRowTx(ctx context.Context, tx *sqlTx, tenantID, deviceID, membershipID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log(id, tenant_id, actor_kind, actor_id, action, target, detail, at) VALUES(?, ?, 'user', 'x', 'ssh.device.revoke', ?, ?, ?)`,
		NewID(), tenantID, deviceID, "explicit (membership "+membershipID+")", NowTS())
	return err
}

// The redirect target and the sign-in provider ride from the ticket to the code, and the code
// can be read without being spent.
func TestSSHCodeCarriesThePortAndTheProvider(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		code := f.code(t, "c1", "key-1", 10_000)
		if code.CallbackPort != 53682 || code.Provider != "google" || code.State != "state-t-c1" {
			t.Errorf("%s: code = %+v", name, code)
		}
		got, ok, err := st.GetSSHApproval(ctx, "c1", SSHApprovalCode)
		if err != nil || !ok || got.TenantID != f.tenant || got.PublicKey != "key-1" || got.Provider != "google" || got.UsedAt != 0 {
			t.Fatalf("%s: GetSSHApproval = %+v ok=%v err=%v", name, got, ok, err)
		}
		if _, ok, err := st.GetSSHApproval(ctx, "c1", SSHApprovalTicket); err != nil || ok {
			t.Errorf("%s: a code was read as a ticket (%v, %v)", name, ok, err)
		}
		if _, ok, _ := st.GetSSHApproval(ctx, "nope", SSHApprovalCode); ok {
			t.Errorf("%s: an unknown code was found", name)
		}
		if _, err := st.RedeemSSHCode(ctx, "c1", "key-1", "d", 1000, 500, 5000, nil); err != nil {
			t.Fatal(err)
		}
		if got, ok, _ := st.GetSSHApproval(ctx, "c1", SSHApprovalCode); !ok || got.UsedAt != 1000 {
			t.Errorf("%s: a spent code is read as %+v", name, got)
		}
	}
}

// The tenant's rules are read inside the transaction and refuse before anything is spent.
func TestSSHRuleCheckRunsInsideTheTransactionAndSpendsNothing(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		if err := st.SetTenantAllowedCIDRs(ctx, f.tenant, "203.0.113.0/24"); err != nil {
			t.Fatal(err)
		}
		if err := st.SetTenantLogin(ctx, f.tenant, "google", "", "", ""); err != nil {
			t.Fatal(err)
		}
		f.ticket(t, "t1", "key-1")
		var seen SSHTenantRules
		saw := func(r SSHTenantRules) bool { seen = r; return true }
		refuse := func(SSHTenantRules) bool { return false }

		if _, err := st.ApproveSSHTicket(ctx, "t1", f.mem.ID, f.mem.IdentityID, "google", "c1", 500, 100, refuse); !errors.Is(err, ErrSSHRuleRefused) {
			t.Fatalf("%s: a refusing check: %v", name, err)
		}
		// Nothing was spent: the same ticket still makes a code, and the check saw the rules.
		code, err := st.ApproveSSHTicket(ctx, "t1", f.mem.ID, f.mem.IdentityID, "google", "c1", 500, 100, saw)
		if err != nil {
			t.Fatalf("%s: the ticket after a refusal: %v", name, err)
		}
		if !seen.Enabled || seen.AllowedCIDRs != "203.0.113.0/24" || seen.AllowedProviders != "google" || seen.Slug == "" {
			t.Errorf("%s: the check saw %+v", name, seen)
		}
		if _, err := st.RedeemSSHCode(ctx, "c1", code.PublicKey, "d1", 520, 500, 5000, refuse); !errors.Is(err, ErrSSHRuleRefused) {
			t.Fatalf("%s: a refusing check at redemption: %v", name, err)
		}
		if got, _, _ := st.GetSSHApproval(ctx, "c1", SSHApprovalCode); got.UsedAt != 0 {
			t.Errorf("%s: a refused redemption spent the code", name)
		}
		if _, err := st.RedeemSSHCode(ctx, "c1", code.PublicKey, "d1", 520, 500, 5000, saw); err != nil {
			t.Fatalf("%s: the code after a refusal: %v", name, err)
		}
		if r, ok, err := st.GetSSHTenantRules(ctx, f.tenant); err != nil || !ok || r != seen {
			t.Errorf("%s: GetSSHTenantRules = %+v ok=%v err=%v, want %+v", name, r, ok, err, seen)
		}
		if _, ok, _ := st.GetSSHTenantRules(ctx, "nope"); ok {
			t.Errorf("%s: rules of an unknown tenant", name)
		}
	}
}

// A rule change that commits while a redemption waits for the tenant row is seen by it: the
// redemption's check runs on the rules in force when it can take the lock.
func TestSSHRuleChangeCommittingFirstIsSeenByARedemption(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	f := newSSHFix(t, st, true)
	f.code(t, "c1", "key-1", 10_000)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE tenant SET allowed_cidrs='198.51.100.0/24' WHERE id=?`, f.tenant); err != nil {
		t.Fatal(err)
	}
	var seen string
	done := make(chan error, 1)
	go func() {
		_, err := st.RedeemSSHCode(ctx, "c1", "key-1", "d1", 1000, 500, 5000, func(r SSHTenantRules) bool {
			seen = r.AllowedCIDRs
			return r.AllowedCIDRs == "" // what the caller saw before the change
		})
		done <- err
	}()
	waitBlockedBy(t, st, backendPID(t, tx)) // the redemption waits for the tenant row
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrSSHRuleRefused) {
		t.Fatalf("the redemption after the rule change: %v, want ErrSSHRuleRefused", err)
	}
	if seen != "198.51.100.0/24" {
		t.Errorf("the check saw %q, want the rule that committed first", seen)
	}
	list, err := st.ListSSHDevices(ctx, f.mem.ID)
	if err != nil || len(list) != 0 {
		t.Errorf("%d devices registered (%v)", len(list), err)
	}
}

// A suspended tenant offers nothing: no ticket, no approval, no redemption, and its devices are
// not live. Its SSH opt-in stays as it was, so reactivating it brings the settings back but the
// devices are judged again on the way.
func TestSSHSuspendedTenantIsRefusedEverywhere(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		f := newSSHFix(t, st, true)
		d := f.device(t, "c1", "key-1")
		f.ticket(t, "t2", "key-2")
		f.code(t, "c3", "key-3", 10_000)
		if _, err := st.db.ExecContext(ctx, `UPDATE tenant SET status='suspended' WHERE id=?`, f.tenant); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := st.GetLiveSSHDevice(ctx, d.ID, 1001); err != nil || ok {
			t.Errorf("%s: a device of a suspended tenant is live (%v)", name, err)
		}
		if _, ok, err := st.GetSSHTenantRules(ctx, f.tenant); err != nil || ok {
			t.Errorf("%s: a suspended tenant has rules to read (%v)", name, err)
		}
		err := st.InsertSSHTicket(ctx, SSHApproval{Hash: "t9", Kind: SSHApprovalTicket, MembershipID: f.mem.ID, TenantID: f.tenant,
			IdentityID: f.mem.IdentityID, PublicKey: "k", Fingerprint: "f", ExpiresAt: 9999})
		if !errors.Is(err, ErrSSHDisabled) {
			t.Errorf("%s: a ticket for a suspended tenant: %v", name, err)
		}
		yes := func(SSHTenantRules) bool { return true }
		if _, err := st.ApproveSSHTicket(ctx, "t2", f.mem.ID, f.mem.IdentityID, "", "c2", 600, 30, yes); !errors.Is(err, ErrSSHDisabled) {
			t.Errorf("%s: approval for a suspended tenant: %v", name, err)
		}
		if _, err := st.RedeemSSHCode(ctx, "c3", "key-3", "d3", 700, 500, 5000, yes); !errors.Is(err, ErrSSHDisabled) {
			t.Errorf("%s: redemption for a suspended tenant: %v", name, err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE tenant SET status='active' WHERE id=?`, f.tenant); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := st.GetLiveSSHDevice(ctx, d.ID, 1002); err != nil || !ok {
			t.Errorf("%s: the device did not come back with the tenant (%v)", name, err)
		}
	}
}

// What a member may be offered comes from one read, which leaves out tenants that are off,
// suspended or unknown.
func TestSSHListOptedInRules(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		on := newSSHFix(t, st, true)
		off, err := st.CreateTenant(ctx, "off-"+NewID()[:6], "Off")
		if err != nil {
			t.Fatal(err)
		}
		susp, err := st.CreateTenant(ctx, "susp-"+NewID()[:6], "Susp")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetTenantSSH(ctx, susp.ID, true, on.mem.IdentityID, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE tenant SET status='suspended' WHERE id=?`, susp.ID); err != nil {
			t.Fatal(err)
		}
		if err := st.SetTenantAllowedCIDRs(ctx, on.tenant, "203.0.113.0/24"); err != nil {
			t.Fatal(err)
		}
		got, err := st.ListSSHOptedInRules(ctx, []string{on.tenant, off.ID, susp.ID, "unknown"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !got[on.tenant].Enabled || got[on.tenant].AllowedCIDRs != "203.0.113.0/24" || got[on.tenant].Slug == "" {
			t.Errorf("%s: rules = %+v, want only the opted-in active tenant", name, got)
		}
		// More ids than one statement takes: all of them are read.
		ids := make([]string, 0, 1203)
		for i := 0; i < 1200; i++ {
			ids = append(ids, "none-"+strconv.Itoa(i))
		}
		ids = append(ids, on.tenant)
		if got, err := st.ListSSHOptedInRules(ctx, ids); err != nil || len(got) != 1 {
			t.Errorf("%s: with %d ids: %d rules (%v)", name, len(ids), len(got), err)
		}
		if got, err := st.ListSSHOptedInRules(ctx, nil); err != nil || len(got) != 0 {
			t.Errorf("%s: no ids: %v %v", name, got, err)
		}
	}
}
