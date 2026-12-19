package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// waitBlockedCount returns once at least n statements of other connections wait, directly or
// behind each other, for a lock the backend holderPID holds, and fails the test if they do not
// within five seconds. Only the first waiter on a row is blocked by its holder; the rest queue
// behind that waiter, hence the recursion. Like waitBlockedBy it replaces a sleep, so a loaded
// host cannot turn a race into a sequence.
func waitBlockedCount(t *testing.T, st *SQL, holderPID, n int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		var got int
		if err := st.db.QueryRowContext(ctx,
			`WITH RECURSIVE w(pid) AS (
			   SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
			   UNION
			   SELECT a.pid FROM pg_stat_activity a JOIN w ON w.pid = ANY(pg_blocking_pids(a.pid)))
			 SELECT COUNT(*) FROM w`, holderPID).Scan(&got); err != nil {
			t.Fatalf("waiting for %d lock waits (saw %d so far): %v", n, got, err)
		}
		if got >= n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Several exchanges of one code that are all in flight at once: one registers the device, every
// other one is a replay, and the replay takes the winner's device down (#6543, "concurrent
// exchanges"). Every caller reads the code as unspent before any of them holds the tenant lock,
// so the single-use guard on the spending UPDATE is what has to decide. Postgres only: SQLite
// has one writer, and TestSSHCodeIsRedeemedByOneOfManyCallers covers what it can show.
func TestSSHConcurrentExchangesOfOneCodeAreSerialisedBehindTheTenantLock(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	f := newSSHFix(t, st, true)
	f.code(t, "c1", "key-1", 10_000)

	// What a stop of the opt-in or a concurrent registration holds: the tenant row's lock, taken
	// the way the store takes it. Every redemption reads its code first and then waits here.
	// Every database call here has a bound: a failure releases the lock and joins the workers
	// instead of leaving them parked on it.
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tx, err := st.db.BeginTx(lctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	const callers = 6
	errs := make([]error, callers)
	var wg sync.WaitGroup
	defer func() { _ = tx.Rollback(); wg.Wait() }()
	if _, err := tx.ExecContext(lctx, `UPDATE tenant SET ssh_enabled=ssh_enabled WHERE id=?`, f.tenant); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = st.RedeemSSHCode(lctx, "c1", "key-1", "dev-"+strconv.Itoa(i), 1000, 500, 5000, nil)
		}()
	}
	waitBlockedCount(t, st, backendPID(t, tx), callers)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()

	var won, replays int
	for i, err := range errs {
		switch {
		case err == nil:
			won++
		case errors.Is(err, ErrSSHApprovalGone):
			replays++
		default:
			t.Errorf("caller %d: %v, want a replay (ErrSSHApprovalGone)", i, err)
		}
	}
	if won != 1 || replays != callers-1 {
		t.Fatalf("%d registered and %d were refused as replays, want 1 and %d", won, replays, callers-1)
	}
	list, err := st.ListSSHDevices(ctx, f.mem.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("devices = %d (%v), want 1", len(list), err)
	}
	if list[0].RevokedAt == 0 || list[0].RevokedReason != "approval code replayed" {
		t.Errorf("the replayed code left its device live: %+v", list[0])
	}
	if n := f.auditCount(t, "ssh.device.revoke"); n != 1 {
		t.Errorf("%d revocation audit rows, want 1", n)
	}
}

// injectFailure makes the first statement that touches the table fail, on either dialect, and
// returns what removes it again.
func injectFailure(t *testing.T, st *SQL, name, table, event string) (remove func()) {
	t.Helper()
	ctx := context.Background()
	var create, drop []string
	if st.dialect == "postgres" {
		create = []string{
			`CREATE FUNCTION ` + name + `() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'injected'; END$$`,
			`CREATE TRIGGER ` + name + ` BEFORE ` + event + ` ON ` + table + ` FOR EACH ROW EXECUTE FUNCTION ` + name + `()`,
		}
		drop = []string{`DROP TRIGGER ` + name + ` ON ` + table, `DROP FUNCTION ` + name + `()`}
	} else {
		create = []string{`CREATE TRIGGER ` + name + ` BEFORE ` + event + ` ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'injected'); END`}
		drop = []string{`DROP TRIGGER ` + name}
	}
	for _, q := range create {
		if _, err := st.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return func() {
		for _, q := range drop {
			if _, err := st.db.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
}

// Removing a member and switching a tenant's SSH off each revoke the devices and delete the
// approvals in the same transaction as the change itself (#6543): when either half of the
// revocation fails, the member stays active (or the switch stays on) and nothing is revoked, so
// there is no committed state in which the member is gone and their device still works, and
// none in which a re-invitation finds the change undone half-way.
func TestSSHRemovalAndOptOutRevokeInTheSameTransaction(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		for _, fail := range []struct{ what, table, event string }{
			{"the device revocation", "ssh_device", "UPDATE OF revoked_at"},
			{"the approval delete", "ssh_approval", "DELETE"},
		} {
			f := newSSHFix(t, st, true)
			suffix := strconv.Itoa(len(fail.what)) + "-" + NewID()[:6]
			d := f.device(t, "c-"+suffix, "key-d-"+suffix)
			f.code(t, "pending-"+suffix, "key-p-"+suffix, 10_000)
			f.ticket(t, "ticket-"+suffix, "key-t-"+suffix)
			approvals := func() int {
				var n int
				if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_approval WHERE membership_id=? AND used_at=0`, f.mem.ID).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			wantApprovals := approvals() // the pending code and the ticket
			if wantApprovals != 2 {
				t.Fatalf("%s: %d unredeemed approvals set up, want 2", name, wantApprovals)
			}
			revokes := f.auditCount(t, "ssh.device.revoke")
			untouched := func(step string) {
				t.Helper()
				if _, ok, err := st.GetLiveSSHDevice(ctx, d.ID, 1001); err != nil || !ok {
					t.Errorf("%s / %s / %s: the device was revoked by a transaction that failed (%v)", name, fail.what, step, err)
				}
				if n := approvals(); n != wantApprovals {
					t.Errorf("%s / %s / %s: %d unredeemed approvals left, want %d", name, fail.what, step, n, wantApprovals)
				}
				if f.auditCount(t, "ssh.device.revoke") != revokes {
					t.Errorf("%s / %s / %s: a revocation was audited by a transaction that failed", name, fail.what, step)
				}
			}

			remove := injectFailure(t, st, "ssh_inject_failure", fail.table, fail.event)
			audits := f.auditCount(t, "tenant.ssh")

			if err := st.SetMembershipStatus(ctx, f.mem.ID, "inactive"); err == nil || !strings.Contains(err.Error(), "injected") {
				t.Errorf("%s / %s: removing the member gave %v, want the injected failure of %s", name, fail.what, err, fail.what)
			}
			var status string
			if err := st.db.QueryRowContext(ctx, `SELECT status FROM membership WHERE id=?`, f.mem.ID).Scan(&status); err != nil || status != "active" {
				t.Errorf("%s / %s: the member is %q after a failed removal (%v)", name, fail.what, status, err)
			}
			untouched("removal")

			if err := st.SetTenantSSH(ctx, f.tenant, false, f.mem.IdentityID, 1002); err == nil || !strings.Contains(err.Error(), "injected") {
				t.Errorf("%s / %s: the opt-out gave %v, want the injected failure of %s", name, fail.what, err, fail.what)
			}
			if on, err := st.GetTenantSSH(ctx, f.tenant); err != nil || !on {
				t.Errorf("%s / %s: the tenant is switched off after a failed opt-out (%v)", name, fail.what, err)
			}
			if n := f.auditCount(t, "tenant.ssh"); n != audits {
				t.Errorf("%s / %s: the opt-out's audit row stayed (%d, was %d) although it failed", name, fail.what, n, audits)
			}
			untouched("opt-out")
			remove()

			// With the fault gone the same two calls do what they are for, in one step each: the
			// removal on this member, and the opt-out on a fresh tenant with its own device.
			if err := st.SetMembershipStatus(ctx, f.mem.ID, "inactive"); err != nil {
				t.Fatalf("%s / %s: removal after the fault was taken away: %v", name, fail.what, err)
			}
			if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 1004); ok {
				t.Errorf("%s / %s: the device is live after the removal", name, fail.what)
			}
			if n := approvals(); n != 0 {
				t.Errorf("%s / %s: %d unredeemed approvals after the removal", name, fail.what, n)
			}
			f = newSSHFix(t, st, true)
			suffix = "again-" + suffix
			d = f.device(t, "c-"+suffix, "key-d-"+suffix)
			f.code(t, "pending-"+suffix, "key-p-"+suffix, 10_000)
			if err := st.SetTenantSSH(ctx, f.tenant, false, f.mem.IdentityID, 1003); err != nil {
				t.Fatalf("%s / %s: opt-out: %v", name, fail.what, err)
			}
			if _, ok, _ := st.GetLiveSSHDevice(ctx, d.ID, 1004); ok {
				t.Errorf("%s / %s: the device is live after the opt-out", name, fail.what)
			}
			if n := approvals(); n != 0 {
				t.Errorf("%s / %s: %d unredeemed approvals after the opt-out", name, fail.what, n)
			}
		}
	}
}
