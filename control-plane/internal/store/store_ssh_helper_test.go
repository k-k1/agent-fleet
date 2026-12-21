package store

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func nonceRows(t *testing.T, st *SQL, nonce string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM ssh_nonce WHERE nonce=?`, nonce).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (r relayFix) logout(t *testing.T, nonce string, now int64) (bool, error) {
	t.Helper()
	return r.st.LogoutSSHDevice(context.Background(), r.dev.ID, nonce, now+30, func() int64 { return now })
}

func (r relayFix) hostKey(t *testing.T, nonce string, now int64, check SSHRuleCheck) (SSHHostKeyRead, error) {
	t.Helper()
	return r.st.ReadSSHHostKey(context.Background(), r.dev.ID, nonce, now+30, func() int64 { return now }, check)
}

func TestSSHLogoutRevokesTheDeviceOnceAndSpendsTheNonce(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		n := freshNonce()
		revoked, err := r.logout(t, n, 1100)
		if err != nil || !revoked {
			t.Fatalf("%s: %v %v, want a revocation", name, revoked, err)
		}
		got, _, _ := st.GetSSHDevice(ctx, r.dev.ID)
		if got.RevokedAt != 1100 || got.RevokedReason == "" {
			t.Errorf("%s: the device after logout: %+v", name, got)
		}
		if c := r.auditCount(t, "ssh.device.revoke"); c != 1 {
			t.Errorf("%s: %d revoke audit rows, want 1", name, c)
		}
		// The same request again is a replay, even though the device is revoked.
		if _, err := r.logout(t, n, 1101); !errors.Is(err, ErrSSHReplay) {
			t.Errorf("%s: the same nonce twice: %v, want ErrSSHReplay", name, err)
		}
		// A fresh request on a revoked device is a success that revokes nothing and audits nothing.
		again, err := r.logout(t, freshNonce(), 1102)
		if err != nil || again {
			t.Errorf("%s: a second logout: %v %v, want success without a revocation", name, again, err)
		}
		if c := r.auditCount(t, "ssh.device.revoke"); c != 1 {
			t.Errorf("%s: %d revoke audit rows after the repeat, want still 1", name, c)
		}
		if _, err := st.AdmitSSHStream(ctx, r.dev.ID, freshNonce(), 1130, func() int64 { return 1110 }, 3600, 500, "x", allowAll); !errors.Is(err, ErrSSHDeviceRevoked) {
			t.Errorf("%s: admission after logout: %v", name, err)
		}
	}
}

func TestSSHLogoutRefusals(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		if _, err := st.LogoutSSHDevice(ctx, "dv-nope", freshNonce(), 1130, func() int64 { return 1100 }); !errors.Is(err, ErrSSHDeviceGone) {
			t.Errorf("%s: an unknown device: %v", name, err)
		}
		// The request ran out while the call waited: time is read once, after the locks, and the
		// device is neither revoked nor its nonce spent.
		n := freshNonce()
		reads := 0
		_, err := st.LogoutSSHDevice(ctx, r.dev.ID, n, 1130, func() int64 { reads++; return 1131 })
		if !errors.Is(err, ErrSSHRequestExpired) || reads != 1 {
			t.Errorf("%s: %v after %d clock reads, want ErrSSHRequestExpired after one", name, err, reads)
		}
		if nonceRows(t, st, n) != 0 {
			t.Errorf("%s: an expired request spent its nonce", name)
		}
		if got, _, _ := st.GetSSHDevice(ctx, r.dev.ID); got.RevokedAt != 0 {
			t.Errorf("%s: an expired request revoked the device", name)
		}
		// A device past its idle deadline is still the caller's to revoke: leaving is always allowed.
		revoked, err := r.logout(t, freshNonce(), 1600)
		if err != nil || !revoked {
			t.Errorf("%s: logout of an idle-expired device: %v %v", name, revoked, err)
		}
	}
}

// A revocation that is mid-transaction when a logout arrives wins: the logout waits on the device
// row, finds it revoked, succeeds without revoking again and still spends its nonce. Postgres only.
func TestSSHLogoutRacingARevocationFindsItRevoked(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	r := newRelayFix(t, st)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_device SET revoked_at=1050, revoked_reason='lost' WHERE id=?`, r.dev.ID); err != nil {
		t.Fatal(err)
	}
	n := freshNonce()
	type res struct {
		revoked bool
		err     error
	}
	done := make(chan res, 1)
	go func() { v, err := r.logout(t, n, 1100); done <- res{v, err} }()
	waitBlockedBy(t, st, backendPID(t, tx))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || got.revoked {
		t.Fatalf("a logout behind a revocation: %+v, want success without a second revocation", got)
	}
	if nonceRows(t, st, n) != 1 {
		t.Error("the logout behind a revocation did not spend its nonce")
	}
	if c := r.auditCount(t, "ssh.device.revoke"); c != 0 {
		t.Errorf("%d revoke audit rows from the logout, want none (the revocation it found audited itself)", c)
	}
}

// Two logouts with the same nonce race on the unique key: one wins, the other is a replay and
// leaves nothing behind. Postgres only.
func TestSSHLogoutReplayRaceHasOneWinner(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	r := newRelayFix(t, st)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	n := freshNonce()
	// The first request holds the nonce, uncommitted.
	if _, err := tx.ExecContext(ctx, `INSERT INTO ssh_nonce(device_id, nonce, expires_at) VALUES(?, ?, 1130)`, r.dev.ID, n); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := r.logout(t, n, 1100); done <- err }()
	waitBlockedBy(t, st, backendPID(t, tx))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrSSHReplay) {
		t.Fatalf("the second of two requests with one nonce: %v, want ErrSSHReplay", err)
	}
	if got, _, _ := st.GetSSHDevice(ctx, r.dev.ID); got.RevokedAt != 0 {
		t.Error("a replayed logout revoked the device")
	}
}

func TestSSHHostKeyAnswers(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		if _, err := r.hostKey(t, freshNonce(), 1100, allowAll); !errors.Is(err, ErrSSHNeverStarted) {
			t.Errorf("%s: before any key was recorded: %v, want ErrSSHNeverStarted", name, err)
		}
		if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-1", "ssh-ed25519 KEY-A", 1050); err != nil {
			t.Fatal(err)
		}
		// It does not need the Workspace to be running.
		if err := st.CloseSSHIncarnation(ctx, r.ws.ID); err != nil {
			t.Fatal(err)
		}
		n := freshNonce()
		got, err := r.hostKey(t, n, 1100, allowAll)
		if err != nil || got.Held || got.Key != "ssh-ed25519 KEY-A" {
			t.Errorf("%s: a recorded key: %+v %v", name, got, err)
		}
		if nonceRows(t, st, n) != 1 {
			t.Errorf("%s: an answered request did not spend its nonce", name)
		}
		if _, err := r.hostKey(t, n, 1101, allowAll); !errors.Is(err, ErrSSHReplay) {
			t.Errorf("%s: the same nonce twice: %v, want ErrSSHReplay", name, err)
		}
		// A changed key is held, and then no key is handed out.
		if err := st.BeginSSHIncarnation(ctx, r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-2", 1200); err != nil {
			t.Fatal(err)
		}
		if state, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-2", "ssh-ed25519 KEY-B", 1210); err != nil || state != SSHHostKeyHeld {
			t.Fatalf("%s: %v %v", name, state, err)
		}
		held, err := r.hostKey(t, freshNonce(), 1220, allowAll)
		if err != nil || !held.Held || held.Key != "" {
			t.Errorf("%s: a held key: %+v %v, want held and no key", name, held, err)
		}
		// It wrote nothing about the Workspace.
		w, _, _ := st.GetSSHWorkspace(ctx, r.ws.ID)
		if w.HostKey != "ssh-ed25519 KEY-A" || w.PendingHostKey != "ssh-ed25519 KEY-B" || w.Incarnation != "inc-2" {
			t.Errorf("%s: the lookup changed the Workspace row: %+v", name, w)
		}
	}
}

func TestSSHHostKeyRefuses(t *testing.T) {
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
		}, allowAll, 1100, ErrSSHDeviceGone},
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
		{"no key recorded yet", func(*testing.T, relayFix) {}, allowAll, 1100, ErrSSHNeverStarted},
	}
	for name, st := range homeOpStores(t) {
		for _, c := range cases {
			r := newRelayFix(t, st)
			if c.want != ErrSSHNeverStarted {
				if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-1", "ssh-ed25519 KEY-A", 1000); err != nil {
					t.Fatal(err)
				}
			}
			c.setup(t, r)
			n := freshNonce()
			if _, err := r.hostKey(t, n, c.now, c.check); !errors.Is(err, c.want) {
				t.Errorf("%s / %s: %v, want %v", name, c.name, err, c.want)
			}
			if nonceRows(t, st, n) != 0 {
				t.Errorf("%s / %s: a refusal spent the nonce", name, c.name)
			}
		}
	}
}

// Time is judged once, after the locks: a request that ran out while the call waited is refused
// and leaves no nonce.
func TestSSHHostKeyJudgesTimeAfterTheLocks(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-1", "ssh-ed25519 KEY-A", 1000); err != nil {
			t.Fatal(err)
		}
		n := freshNonce()
		reads := 0
		_, err := st.ReadSSHHostKey(ctx, r.dev.ID, n, 1130, func() int64 { reads++; return 1131 }, allowAll)
		if !errors.Is(err, ErrSSHRequestExpired) || reads != 1 {
			t.Errorf("%s: %v after %d clock reads, want ErrSSHRequestExpired after one", name, err, reads)
		}
		if nonceRows(t, st, n) != 0 {
			t.Errorf("%s: an expired request spent its nonce", name)
		}
	}
}

// The clock is read after the last lock. Postgres only.
func TestSSHHostKeyReadsTheClockAfterTheLocks(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	r := newRelayFix(t, st)
	if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-1", "ssh-ed25519 KEY-A", 1000); err != nil {
		t.Fatal(err)
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// The device row, held as a revocation holds it.
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_device SET name=name WHERE id=?`, r.dev.ID); err != nil {
		t.Fatal(err)
	}
	var released atomic.Bool
	done := make(chan error, 1)
	go func() {
		_, err := st.ReadSSHHostKey(ctx, r.dev.ID, freshNonce(), 1130, func() int64 {
			if !released.Load() {
				t.Error("the clock was read while the lookup still waited for a lock")
			}
			return 1100
		}, allowAll)
		done <- err
	}()
	waitBlockedBy(t, st, backendPID(t, tx))
	released.Store(true)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the lookup after the wait: %v", err)
	}
}

// A tenant that switches SSH off while a lookup waits wins: the lookup is refused and spends no
// nonce, and a revocation that commits while it waits for the device row wins the same way.
// Postgres only.
func TestSSHHostKeyRacingAnOptOutOrARevocationIsRefused(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	for _, c := range []struct {
		what, sql string
		arg       func(r relayFix) string
		want      error
	}{
		{"an opt-out", `UPDATE tenant SET ssh_enabled=0 WHERE id=?`, func(r relayFix) string { return r.tenant }, ErrSSHDisabled},
		{"a revocation", `UPDATE ssh_device SET revoked_at=1050, revoked_reason='lost' WHERE id=?`, func(r relayFix) string { return r.dev.ID }, ErrSSHDeviceGone},
	} {
		r := newRelayFix(t, st)
		if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-1", "ssh-ed25519 KEY-A", 1000); err != nil {
			t.Fatal(err)
		}
		tx, err := st.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, c.sql, c.arg(r)); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		n := freshNonce()
		done := make(chan error, 1)
		go func() { _, err := r.hostKey(t, n, 1100, allowAll); done <- err }()
		waitBlockedBy(t, st, backendPID(t, tx))
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, c.want) {
			t.Errorf("%s: a lookup behind it: %v, want %v", c.what, err, c.want)
		}
		if nonceRows(t, st, n) != 0 {
			t.Errorf("%s: the refused lookup spent its nonce", c.what)
		}
	}
}

// An admission that holds the device row decides first: the logout waits for it, then revokes the
// device the admission just used, so the stream the admission let in is the one the caller closes.
// Postgres only.
func TestSSHLogoutRacingAnAdmissionRevokesAfterIt(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	r := newRelayFix(t, st)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// The lock an admission takes on the device while it is still live.
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_device SET revoked_at=revoked_at WHERE id=? AND revoked_at=0`, r.dev.ID); err != nil {
		t.Fatal(err)
	}
	type res struct {
		revoked bool
		err     error
	}
	done := make(chan res, 1)
	go func() { v, err := r.logout(t, freshNonce(), 1100); done <- res{v, err} }()
	waitBlockedBy(t, st, backendPID(t, tx))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || !got.revoked {
		t.Fatalf("a logout behind an admission: %+v, want a revocation", got)
	}
}

// The logout reads the clock after the device row's lock, not before the wait for it. Postgres only.
func TestSSHLogoutReadsTheClockAfterTheLock(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	r := newRelayFix(t, st)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_device SET name=name WHERE id=?`, r.dev.ID); err != nil {
		t.Fatal(err)
	}
	var released atomic.Bool
	done := make(chan error, 1)
	go func() {
		_, err := st.LogoutSSHDevice(ctx, r.dev.ID, freshNonce(), 1130, func() int64 {
			if !released.Load() {
				t.Error("the clock was read while the logout still waited for the device's lock")
			}
			return 1100
		})
		done <- err
	}()
	waitBlockedBy(t, st, backendPID(t, tx))
	released.Store(true)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the logout after the wait: %v", err)
	}
}

// A key being recorded wins over a lookup that arrives while its transaction is open: the lookup
// waits for the Workspace's row and then answers "held", never the old key beside a change that has
// committed. Postgres only.
func TestSSHHostKeyWaitsForAKeyBeingRecorded(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	r := newRelayFix(t, st)
	if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-1", "ssh-ed25519 KEY-A", 1000); err != nil {
		t.Fatal(err)
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// What RecordSSHHostKey does for a different key, held open before its commit.
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_workspace SET pending_host_key='ssh-ed25519 KEY-B', host_key_changed_at=1050 WHERE workspace_id=?`, r.ws.ID); err != nil {
		t.Fatal(err)
	}
	type res struct {
		got SSHHostKeyRead
		err error
	}
	n := freshNonce()
	done := make(chan res, 1)
	go func() { g, err := r.hostKey(t, n, 1100, allowAll); done <- res{g, err} }()
	waitBlockedBy(t, st, backendPID(t, tx))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || !got.got.Held || got.got.Key != "" {
		t.Fatalf("a lookup behind a key change: %+v, want held and no key", got)
	}
}

// With no Workspace row the request is still judged first: an expired device is gone (not "never
// started"), and a nonce a successful lookup spent stays spent after the Workspace is deleted.
func TestSSHHostKeyWithNoWorkspaceRowIsJudgedBeforeItIsTold409(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-1", "ssh-ed25519 KEY-A", 1000); err != nil {
			t.Fatal(err)
		}
		n := freshNonce()
		if _, err := r.hostKey(t, n, 1100, allowAll); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := st.db.ExecContext(ctx, `DELETE FROM ssh_workspace WHERE workspace_id=?`, r.ws.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := r.hostKey(t, n, 1100, allowAll); !errors.Is(err, ErrSSHReplay) {
			t.Errorf("%s: the spent nonce after the Workspace was deleted: %v, want a replay", name, err)
		}
		fresh := freshNonce()
		if _, err := r.hostKey(t, fresh, 1600, allowAll); !errors.Is(err, ErrSSHDeviceGone) {
			t.Errorf("%s: an expired device with no Workspace: %v, want gone", name, err)
		}
		if _, err := r.hostKey(t, fresh, 1100, allowAll); !errors.Is(err, ErrSSHNeverStarted) || nonceRows(t, st, fresh) != 0 {
			t.Errorf("%s: a good request with no Workspace: %v, want 409 and no nonce spent", name, err)
		}
	}
}

// Only a Workspace whose open incarnation has not had its key checked is owed the check, and a
// running incarnation does not hand out the key carried over from the previous start.
func TestSSHHostKeyVerificationFollowsTheIncarnation(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		r := newRelayFix(t, st)
		owed := func() bool {
			rows, err := st.ListSSHWorkspacesUnverified(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range rows {
				if w.WorkspaceID == r.ws.ID {
					return true
				}
			}
			return false
		}
		if !owed() {
			t.Errorf("%s: an open incarnation not yet checked is not listed", name)
		}
		if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-1", "ssh-ed25519 KEY-A", 1000); err != nil {
			t.Fatal(err)
		}
		if owed() {
			t.Errorf("%s: listed after its key was recorded", name)
		}
		if got, err := r.hostKey(t, freshNonce(), 1100, allowAll); err != nil || got.Key != "ssh-ed25519 KEY-A" {
			t.Fatalf("%s: a verified key: %+v %v", name, got, err)
		}
		// The next start carries key A over; it is not the current Agent's until checked.
		if err := st.BeginSSHIncarnation(ctx, r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-2", 1100); err != nil {
			t.Fatal(err)
		}
		if !owed() {
			t.Errorf("%s: a new start is not owed a check", name)
		}
		n := freshNonce()
		if _, err := r.hostKey(t, n, 1100, allowAll); !errors.Is(err, ErrSSHKeyUnverified) || nonceRows(t, st, n) != 0 {
			t.Errorf("%s: the carried key was handed out or spent the nonce: %v", name, err)
		}
		if _, err := st.RecordSSHHostKey(ctx, r.ws.ID, "inc-2", "ssh-ed25519 KEY-B", 1101); err != nil {
			t.Fatal(err)
		}
		if got, err := r.hostKey(t, freshNonce(), 1102, allowAll); err != nil || !got.Held || got.Key != "" {
			t.Errorf("%s: a changed key after the check: %+v %v, want held", name, got, err)
		}
		// A Workspace that is not running keeps answering with the key it has.
		if err := st.BeginSSHIncarnation(ctx, r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-3", 1110); err != nil {
			t.Fatal(err)
		}
		if err := st.CloseSSHIncarnation(ctx, r.ws.ID); err != nil {
			t.Fatal(err)
		}
		if owed() {
			t.Errorf("%s: a closed incarnation is listed", name)
		}
		if got, err := r.hostKey(t, freshNonce(), 1120, allowAll); err != nil || !got.Held {
			t.Errorf("%s: a stopped Workspace: %+v %v, want its answer (held here)", name, got, err)
		}
	}
}

// The listing of what is owed is answered from the partial index, on both databases.
func TestSSHUnverifiedListUsesItsIndex(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		var plan []string
		if name == "sqlite" {
			rows, err := st.db.QueryContext(ctx, `EXPLAIN QUERY PLAN `+sshUnverifiedSQL)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, detail)
			}
			rows.Close()
		} else {
			// The table is tiny, so the planner is told a scan is not an option; what is checked
			// is that the index can serve the query.
			tx, err := st.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, `SET LOCAL enable_seqscan=off`); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.QueryContext(ctx, `EXPLAIN `+sshUnverifiedSQL)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, line)
			}
			rows.Close()
			tx.Rollback()
		}
		if all := strings.Join(plan, "\n"); !strings.Contains(all, "ssh_workspace_unverified") {
			t.Errorf("%s: the listing does not use ssh_workspace_unverified:\n%s", name, all)
		}
	}
}
