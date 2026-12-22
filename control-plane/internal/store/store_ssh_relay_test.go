package store

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
)

// relayFix is a member with a device and a Workspace whose incarnation is open.
type relayFix struct {
	sshFix
	ws  Workspace
	dev SSHDevice
}

var relaySeq atomic.Int64

func newRelayFix(t *testing.T, st *SQL) relayFix {
	t.Helper()
	ctx := context.Background()
	f := newSSHFix(t, st, true)
	// The default tenant is shared by the fixtures of one store: put it back as a case left it.
	if _, err := st.db.ExecContext(ctx, `UPDATE tenant SET status='active', ssh_enabled=1 WHERE id=?`, f.tenant); err != nil {
		t.Fatal(err)
	}
	n := strconv.FormatInt(relaySeq.Add(1), 10)
	ws := Workspace{ID: NewID(), TenantID: f.tenant, MembershipID: f.mem.ID, ContainerName: "c-" + NewID()[:8], Network: "n",
		DataDir: "d", AgentPort: "1", AgentToken: "t", State: "running", CreatedAt: NowTS()}
	if err := st.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if err := st.BeginSSHIncarnation(ctx, ws.ID, ws.MembershipID, ws.TenantID, "inc-1", 900); err != nil {
		t.Fatal(err)
	}
	// The device is registered at 1000: idle until 1500, absolute until 6000.
	return relayFix{sshFix: f, ws: ws, dev: f.device(t, "code-"+n, "key-"+n)}
}

var (
	allowAll = func(SSHTenantRules) bool { return true }
	denyAll  = func(SSHTenantRules) bool { return false }
	nonceSeq atomic.Int64
)

func freshNonce() string { return "nonce-" + strconv.FormatInt(nonceSeq.Add(1), 10) }

func (r relayFix) admit(t *testing.T, nonce string, now int64, check SSHRuleCheck) (SSHAdmission, error) {
	t.Helper()
	return r.st.AdmitSSHStream(context.Background(), r.dev.ID, nonce, now+30, func() int64 { return now }, 3600, 500, "203.0.113.9", check)
}

func TestSSHAdmissionOpensAStreamAndConsumesTheNonce(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		n := freshNonce()
		a, err := r.admit(t, n, 1100, allowAll)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if a.Device.ID != r.dev.ID || a.Workspace.WorkspaceID != r.ws.ID || a.Workspace.Incarnation != "inc-1" || a.LeaseUntil != 1100+3600 {
			t.Errorf("%s: admission = %+v", name, a)
		}
		got, _, _ := st.GetSSHDevice(ctx, r.dev.ID)
		if got.LastAddr != "203.0.113.9" || got.LastUsedAt != 1100 || got.IdleExpiresAt != 1600 {
			t.Errorf("%s: the device's use was not noted: %+v", name, got)
		}
		// The same request again is a replay, and a new one is not.
		if _, err := r.admit(t, n, 1101, allowAll); !errors.Is(err, ErrSSHReplay) {
			t.Errorf("%s: the same nonce twice: %v, want ErrSSHReplay", name, err)
		}
		b, err := r.admit(t, freshNonce(), 1200, allowAll)
		if err != nil {
			t.Fatalf("%s: a second stream: %v", name, err)
		}
		// The hold's deadline belongs to the incarnation: the second stream does not move it.
		if b.LeaseUntil != a.LeaseUntil {
			t.Errorf("%s: the hold moved from %d to %d", name, a.LeaseUntil, b.LeaseUntil)
		}
	}
}

func TestSSHAdmissionRefuses(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(t *testing.T, r relayFix)
		check SSHRuleCheck
		now   int64
		want  error
	}{
		{"a device that is not there", func(t *testing.T, r relayFix) {
			if _, err := r.st.db.ExecContext(ctx, `DELETE FROM ssh_device WHERE id=?`, r.dev.ID); err != nil {
				t.Fatal(err)
			}
		}, allowAll, 1100, ErrSSHDeviceGone},
		{"a revoked device", func(t *testing.T, r relayFix) {
			if ok, err := r.st.RevokeSSHDeviceOf(ctx, r.dev.ID, r.mem.ID, r.mem.IdentityID, "lost", 1050); err != nil || !ok {
				t.Fatal(err)
			}
		}, allowAll, 1100, ErrSSHDeviceRevoked},
		{"a device past its idle deadline", func(*testing.T, relayFix) {}, allowAll, 1600, ErrSSHDeviceGone},
		{"the tenant opted out", func(t *testing.T, r relayFix) {
			if _, err := r.st.db.ExecContext(ctx, `UPDATE tenant SET ssh_enabled=0 WHERE id=?`, r.tenant); err != nil {
				t.Fatal(err)
			}
		}, allowAll, 1100, ErrSSHDisabled},
		{"a suspended tenant", func(t *testing.T, r relayFix) {
			if _, err := r.st.db.ExecContext(ctx, `UPDATE tenant SET status='suspended' WHERE id=?`, r.tenant); err != nil {
				t.Fatal(err)
			}
		}, allowAll, 1100, ErrSSHDisabled},
		{"an inactive membership", func(t *testing.T, r relayFix) {
			if _, err := r.st.db.ExecContext(ctx, `UPDATE membership SET status='inactive' WHERE id=?`, r.mem.ID); err != nil {
				t.Fatal(err)
			}
		}, allowAll, 1100, ErrMembershipInactive},
		{"a network the rule refuses", func(*testing.T, relayFix) {}, denyAll, 1100, ErrSSHRuleRefused},
		{"admission closed by a stop", func(t *testing.T, r relayFix) {
			if err := r.st.CloseSSHIncarnation(ctx, r.ws.ID); err != nil {
				t.Fatal(err)
			}
		}, allowAll, 1100, ErrSSHNoWorkspace},
		{"a Workspace that was never opened", func(t *testing.T, r relayFix) {
			if _, err := r.st.db.ExecContext(ctx, `DELETE FROM ssh_workspace WHERE workspace_id=?`, r.ws.ID); err != nil {
				t.Fatal(err)
			}
		}, allowAll, 1100, ErrSSHNoWorkspace},
	}
	for name, st := range homeOpStores(t) {
		for _, c := range cases {
			r := newRelayFix(t, st)
			c.setup(t, r)
			n := freshNonce()
			if _, err := r.admit(t, n, c.now, c.check); !errors.Is(err, c.want) {
				t.Errorf("%s / %s: %v, want %v", name, c.name, err, c.want)
			}
			// A refusal leaves the nonce unspent: the same request is not turned into a replay.
			var used int
			if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_nonce WHERE nonce=?`, n).Scan(&used); err != nil || used != 0 {
				t.Errorf("%s / %s: %d nonce rows after a refusal (%v)", name, c.name, used, err)
			}
		}
	}
}

func TestSSHReauthorizeSeesWhatAdmissionLookedAt(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		if _, err := r.admit(t, freshNonce(), 1100, allowAll); err != nil {
			t.Fatal(err)
		}
		re := func(inc string, now int64, check SSHRuleCheck) error {
			_, err := st.ReauthorizeSSHStream(ctx, r.dev.ID, inc, now, check)
			return err
		}
		if err := re("inc-1", 1200, allowAll); err != nil {
			t.Fatalf("%s: a standing stream: %v", name, err)
		}
		if err := re("inc-1", 1200, denyAll); !errors.Is(err, ErrSSHRuleRefused) {
			t.Errorf("%s: a rule that now refuses: %v", name, err)
		}
		if err := re("inc-0", 1200, allowAll); !errors.Is(err, ErrSSHDeviceGone) {
			t.Errorf("%s: another incarnation: %v", name, err)
		}
		// A stop closes it, and a new start is another incarnation.
		if err := st.CloseSSHIncarnation(ctx, r.ws.ID); err != nil {
			t.Fatal(err)
		}
		if err := re("inc-1", 1200, allowAll); !errors.Is(err, ErrSSHDeviceGone) {
			t.Errorf("%s: after a stop: %v", name, err)
		}
		if err := st.BeginSSHIncarnation(ctx, r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-2", 1300); err != nil {
			t.Fatal(err)
		}
		if err := re("inc-1", 1300, allowAll); !errors.Is(err, ErrSSHDeviceGone) {
			t.Errorf("%s: a stream of the earlier start on the next one: %v", name, err)
		}
		if err := re("inc-2", 1300, allowAll); err != nil {
			t.Fatalf("%s: the next start's own: %v", name, err)
		}
		if err := re("inc-2", 1600, allowAll); !errors.Is(err, ErrSSHDeviceGone) {
			t.Errorf("%s: past the idle deadline: %v", name, err)
		}
	}
	for _, c := range []struct {
		what, sql string
		want      error
	}{
		{"a revoked device", `UPDATE ssh_device SET revoked_at=1 WHERE id=?`, ErrSSHDeviceRevoked},
		{"an opt-out", `UPDATE tenant SET ssh_enabled=0 WHERE id=?`, ErrSSHDeviceGone},
		{"an inactive member", `UPDATE membership SET status='inactive' WHERE id=?`, ErrSSHDeviceGone},
		{"a suspended tenant", `UPDATE tenant SET status='suspended' WHERE id=?`, ErrSSHDeviceGone},
	} {
		for name, st := range homeOpStores(t) {
			r := newRelayFix(t, st)
			if _, err := st.ReauthorizeSSHStream(ctx, r.dev.ID, "inc-1", 1100, allowAll); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			id := map[string]string{"a revoked device": r.dev.ID, "an opt-out": r.tenant, "an inactive member": r.mem.ID, "a suspended tenant": r.tenant}[c.what]
			if _, err := st.db.ExecContext(ctx, c.sql, id); err != nil {
				t.Fatal(err)
			}
			if _, err := st.ReauthorizeSSHStream(ctx, r.dev.ID, "inc-1", 1100, allowAll); !errors.Is(err, c.want) {
				t.Errorf("%s / %s: %v, want %v", name, c.what, err, c.want)
			}
		}
	}
}

func TestSSHLeaseBelongsToTheIncarnationAndIsRenewedOnPurpose(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		a, err := r.admit(t, freshNonce(), 1100, allowAll)
		if err != nil || a.LeaseUntil != 4700 {
			t.Fatalf("%s: %+v %v", name, a, err)
		}
		if ok, err := st.RenewSSHLease(ctx, r.ws.ID, 2000, 3600, sshAudit(r.ws.TenantID)); err != nil || !ok {
			t.Fatalf("%s: renewing: %v %v", name, ok, err)
		}
		b, err := r.admit(t, freshNonce(), 1200, allowAll)
		if err != nil || b.LeaseUntil != 5600 {
			t.Errorf("%s: after the renewal the hold ends at %d, want 5600 (%v)", name, b.LeaseUntil, err)
		}
		// A new start begins with no hold, and a closed Workspace has none to renew.
		if err := st.BeginSSHIncarnation(ctx, r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-2", 1300); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, r.ws.ID); got.Incarnation != "inc-2" {
			t.Fatalf("%s: %+v", name, got)
		}
		c, err := r.admit(t, freshNonce(), 1400, allowAll)
		if err != nil || c.LeaseUntil != 1400+3600 {
			t.Errorf("%s: the next start's hold ends at %d, want %d (%v)", name, c.LeaseUntil, 1400+3600, err)
		}
		if err := st.CloseSSHIncarnation(ctx, r.ws.ID); err != nil {
			t.Fatal(err)
		}
		if ok, _ := st.RenewSSHLease(ctx, r.ws.ID, 1500, 3600, sshAudit(r.ws.TenantID)); ok {
			t.Errorf("%s: a closed Workspace's hold was renewed", name)
		}
	}
}

func TestSSHPruneDropsNoncesOfExpiredRequests(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		old, recent := freshNonce(), freshNonce()
		if _, err := r.admit(t, old, 1100, allowAll); err != nil {
			t.Fatal(err)
		}
		if _, err := r.admit(t, recent, 1500, allowAll); err != nil { // idle deadline moved by the first
			t.Fatal(err)
		}
		if err := st.PruneSSH(ctx, 1500+30+300+1, 1); err != nil {
			t.Fatal(err)
		}
		count := func(n string) int {
			var c int
			if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_nonce WHERE nonce=?`, n).Scan(&c); err != nil {
				t.Fatal(err)
			}
			return c
		}
		if count(old) != 0 {
			t.Errorf("%s: a nonce of an expired request was kept", name)
		}
		if count(recent) != 0 {
			t.Errorf("%s: a nonce past its request's expiry and margin was kept", name)
		}
		// One whose request has not expired yet stays.
		fresh := freshNonce()
		if _, err := r.admit(t, fresh, 1900, allowAll); err != nil { // the device was used at 1500: idle until 2000
			t.Fatal(err)
		}
		if err := st.PruneSSH(ctx, 1901, 1); err != nil {
			t.Fatal(err)
		}
		if count(fresh) != 1 {
			t.Errorf("%s: a nonce of a live request was pruned", name)
		}
	}
}

// A stop that closes the incarnation while an admission holds the Workspace's row: the stop waits
// for the admission, which has been let in, and the stream is the one the stop's caller closes.
// And an admission that comes after finds it closed. Postgres only: SQLite has one writer.
func TestSSHAdmissionRacingAStopIsOrdered(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	r := newRelayFix(t, st)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// What a stop does, held open before it commits.
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_workspace SET incarnation='' WHERE workspace_id=?`, r.ws.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := r.admit(t, freshNonce(), 1100, allowAll); done <- err }()
	waitBlockedBy(t, st, backendPID(t, tx))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrSSHNoWorkspace) {
		t.Fatalf("an admission behind a stop's lock: %v, want ErrSSHNoWorkspace", err)
	}
}

// An individual revocation takes no tenant or membership lock. One that is mid-transaction when an
// admission arrives must still win once it commits: the admission waits on the device row and is
// rolled back, nonce included. Postgres only.
func TestSSHAdmissionRacingAnIndividualRevocationIsRefused(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	r := newRelayFix(t, st)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_device SET revoked_at=1000, revoked_reason='lost' WHERE id=?`, r.dev.ID); err != nil {
		t.Fatal(err)
	}
	n := freshNonce()
	done := make(chan error, 1)
	go func() { _, err := r.admit(t, n, 1100, allowAll); done <- err }()
	waitBlockedBy(t, st, backendPID(t, tx))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrSSHDeviceRevoked) {
		t.Fatalf("an admission behind a revocation: %v, want ErrSSHDeviceRevoked", err)
	}
	var used int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_nonce WHERE nonce=?`, n).Scan(&used); err != nil || used != 0 {
		t.Errorf("%d nonce rows after the refusal (%v)", used, err)
	}
}

// The clock is read after the locks: a request that ran out while it waited is not admitted, and
// nothing it did stays.
func TestSSHAdmissionJudgesTimeAfterTheLocks(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		n := freshNonce()
		reads := 0
		_, err := st.AdmitSSHStream(ctx, r.dev.ID, n, 1130, func() int64 { reads++; return 1131 }, 3600, 500, "203.0.113.9", allowAll)
		if !errors.Is(err, ErrSSHDeviceGone) || reads != 1 {
			t.Errorf("%s: %v after %d clock reads, want ErrSSHDeviceGone after one", name, err, reads)
		}
		var used int
		if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_nonce WHERE nonce=?`, n).Scan(&used); err != nil || used != 0 {
			t.Errorf("%s: %d nonce rows after the refusal (%v)", name, used, err)
		}
		if w, _, _ := st.GetSSHWorkspace(ctx, r.ws.ID); w.Incarnation != "inc-1" {
			t.Errorf("%s: %+v", name, w)
		}
		// The device's own deadline is judged on that same reading.
		if _, err := st.AdmitSSHStream(ctx, r.dev.ID, freshNonce(), 99999, func() int64 { return 1600 }, 3600, 500, "x", allowAll); !errors.Is(err, ErrSSHDeviceGone) {
			t.Errorf("%s: a device past its idle deadline at the reading: %v", name, err)
		}
	}
}

// Time is read after the last lock, the Workspace row's, not before the wait for it. Postgres only.
func TestSSHAdmissionReadsTheClockAfterTheLastLock(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	r := newRelayFix(t, st)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_workspace SET started_at=started_at WHERE workspace_id=?`, r.ws.ID); err != nil {
		t.Fatal(err)
	}
	var released atomic.Bool
	done := make(chan error, 1)
	go func() {
		_, err := st.AdmitSSHStream(ctx, r.dev.ID, freshNonce(), 1130, func() int64 {
			if !released.Load() {
				t.Error("the clock was read while admission still waited for a lock")
			}
			return 1100
		}, 3600, 500, "203.0.113.9", allowAll)
		done <- err
	}()
	waitBlockedBy(t, st, backendPID(t, tx))
	released.Store(true)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("admission after the wait: %v", err)
	}
}

// An admission read from a slow clock, committed after a newer one, moves nothing backwards.
func TestSSHAdmissionFromASlowClockDoesNotRewindTheDevice(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		if _, err := st.AdmitSSHStream(ctx, r.dev.ID, freshNonce(), 1230, func() int64 { return 1200 }, 3600, 500, "198.51.100.7", allowAll); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AdmitSSHStream(ctx, r.dev.ID, freshNonce(), 1130, func() int64 { return 1100 }, 3600, 500, "203.0.113.9", allowAll); err != nil {
			t.Fatal(err)
		}
		got, _, _ := st.GetSSHDevice(ctx, r.dev.ID)
		if got.LastUsedAt != 1200 || got.IdleExpiresAt != 1700 || got.LastAddr != "198.51.100.7" {
			t.Errorf("%s: after the older admission: used=%d idle=%d addr=%q, want 1200 1700 198.51.100.7", name, got.LastUsedAt, got.IdleExpiresAt, got.LastAddr)
		}
	}
}
