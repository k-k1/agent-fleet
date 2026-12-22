package store

import (
	"context"
	"database/sql"
	"errors"
)

var (
	// ErrSSHDeviceGone also covers expiry and other failures to reauthorise a stream.
	ErrSSHDeviceGone = errors.New("ssh: device unknown, revoked or expired")
	// ErrSSHDeviceRevoked means the device's row records a revocation.
	ErrSSHDeviceRevoked = errors.New("ssh: device revoked")
	// ErrSSHReplay: this device has used this nonce already.
	ErrSSHReplay = errors.New("ssh: nonce already used")
	// ErrSSHNoWorkspace: the member has no Workspace that admission is open for.
	ErrSSHNoWorkspace = errors.New("ssh: no running workspace is open for SSH")
)

// SSHAdmission is what an admitted stream is given: the device, the Workspace row it was admitted
// against (the incarnation to sign for) and how long it may hold the Workspace awake.
type SSHAdmission struct {
	Device     SSHDevice
	Workspace  SSHWorkspace
	LeaseUntil int64
}

// SSHRelayStore is the relay's decisions: admit a stream, check it still stands, renew the hold.
type SSHRelayStore interface {
	// AdmitSSHStream is the one decision that lets a stream in. In one transaction, under the
	// tenant row's lock and then the membership's, it requires the device live, the tenant opted
	// in and active, the membership an active one of that tenant and identity and check (the
	// tenant's network rule for this address) to pass, locks the device row while it is still live
	// (an individual revocation takes no tenant or membership lock, so this is what serialises
	// with it), records the nonce, takes the Workspace's
	// row for its open incarnation, sets the hold's deadline if this is the incarnation's first
	// stream, and notes the device's use. A stop or revocation that commits first makes it
	// refuse; one that commits after finds the stream registered and closes it. clock is read
	// once, after every lock is held (tenant, membership, device, Workspace), so no wait for one
	// is spent from an earlier reading: the signed request's expiry and the device's two
	// deadlines are judged then, and a request that has run out rolls everything back.
	AdmitSSHStream(ctx context.Context, deviceID, nonce string, nonceExpires int64, clock func() int64, leaseTTL, idle int64, addr string, check SSHRuleCheck) (SSHAdmission, error)
	// ReauthorizeSSHStream reads everything admission looked at, in one statement, for a stream
	// that is open on the incarnation: device, membership, tenant, rules and incarnation. nil
	// means the stream may go on, and leaseUntil is the hold's deadline as it stands: the member may
	// have moved it since the stream was admitted. Nothing is written.
	ReauthorizeSSHStream(ctx context.Context, deviceID, incarnation string, now int64, check SSHRuleCheck) (leaseUntil int64, err error)
	// RenewSSHLease moves the hold's deadline of a Workspace with an open incarnation to now+ttl:
	// the member's explicit action in the Console, audited in the same transaction. false: there
	// was none to renew, because admission is closed or no stream has started a hold yet (the first
	// one starts it at its full length anyway).
	RenewSSHLease(ctx context.Context, workspaceID string, now, ttl int64, audit AuditLog) (bool, error)
	// ReleaseSSHLease ends the hold now, audited in the same transaction. The deadline becomes now,
	// not 0, because 0 means "not started" and the next stream would start it again. false: it had
	// ended already or never started.
	ReleaseSSHLease(ctx context.Context, workspaceID string, now int64, audit AuditLog) (bool, error)
	// NoteSSHHold records that a stream of the incarnation holds the Workspace awake, as good until
	// the given time. It never moves the record back, and does nothing for another incarnation.
	NoteSSHHold(ctx context.Context, workspaceID, incarnation string, until int64) error
}

func (s *SQL) AdmitSSHStream(ctx context.Context, deviceID, nonce string, nonceExpires int64, clock func() int64, leaseTTL, idle int64, addr string, check SSHRuleCheck) (SSHAdmission, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SSHAdmission{}, err
	}
	defer tx.Rollback()
	// The device is read first only to learn whose it is: the tenant and the membership are what
	// get locked, and the device row itself is locked, and judged, after them.
	d, err := scanSSHDevice(tx.QueryRowContext(ctx, `SELECT `+sshDeviceCols+` FROM ssh_device WHERE id=?`, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHAdmission{}, ErrSSHDeviceGone
	}
	if err != nil {
		return SSHAdmission{}, err
	}
	if err = lockTenantSSHTx(ctx, tx, d.TenantID); err != nil {
		return SSHAdmission{}, err
	}
	if err = verifyMembershipSSHTx(ctx, tx, d.MembershipID, d.TenantID, d.IdentityID); err != nil {
		return SSHAdmission{}, err
	}
	if err = checkSSHRulesTx(ctx, tx, d.TenantID, check); err != nil {
		return SSHAdmission{}, err
	}
	// An individual revocation takes no tenant or membership lock, so only the device row
	// serialises with it. This write only locks it: the conditions are re-evaluated on the row a
	// concurrent revocation committed, and no row means revoked, so the admission is rolled back.
	// Nothing about time is decided yet, because every wait for a lock is still ahead.
	res, err := tx.ExecContext(ctx, `UPDATE ssh_device SET revoked_at=revoked_at WHERE id=? AND revoked_at=0`, deviceID)
	if err != nil {
		return SSHAdmission{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return SSHAdmission{}, err
	} else if n == 0 {
		// A revocation may have committed while the lock waited. Check the current
		// row so a pruned device still receives the generic refusal.
		var revokedAt int64
		err := tx.QueryRowContext(ctx, `SELECT revoked_at FROM ssh_device WHERE id=?`, deviceID).Scan(&revokedAt)
		if err == nil && revokedAt != 0 {
			return SSHAdmission{}, ErrSSHDeviceRevoked
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return SSHAdmission{}, err
		}
		return SSHAdmission{}, ErrSSHDeviceGone
	}
	res, err = tx.ExecContext(ctx, `INSERT INTO ssh_nonce(device_id, nonce, expires_at) VALUES(?, ?, ?) ON CONFLICT(device_id, nonce) DO NOTHING`,
		deviceID, nonce, nonceExpires)
	if err != nil {
		return SSHAdmission{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return SSHAdmission{}, err
	} else if n == 0 {
		return SSHAdmission{}, ErrSSHReplay
	}
	// The Workspace's row, locked, and only while an incarnation is open: a stop that closes it
	// waits for this to commit, and one that committed first leaves nothing to take.
	res, err = tx.ExecContext(ctx, `UPDATE ssh_workspace SET workspace_id=workspace_id WHERE membership_id=? AND incarnation<>''`, d.MembershipID)
	if err != nil {
		return SSHAdmission{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return SSHAdmission{}, err
	} else if n == 0 {
		return SSHAdmission{}, ErrSSHNoWorkspace
	}
	w, err := scanSSHWorkspace(tx.QueryRowContext(ctx, `SELECT `+sshWorkspaceCols+` FROM ssh_workspace WHERE membership_id=? AND incarnation<>''`, d.MembershipID))
	if err != nil {
		return SSHAdmission{}, err
	}
	// Every lock is held: time is read now, once, and everything that depends on it is decided on
	// this reading. A request or a device that ran out while any of the waits above went on is
	// refused, and the rollback takes the nonce with it.
	now := clock()
	if nonceExpires <= now {
		return SSHAdmission{}, ErrSSHDeviceGone
	}
	// The device's use is noted in one statement whose three columns follow the same comparison,
	// so an admission read from a slow clock cannot pull the idle deadline or the address back
	// behind a newer one.
	res, err = tx.ExecContext(ctx,
		`UPDATE ssh_device SET
		   last_addr=CASE WHEN last_used_at>? THEN last_addr ELSE ? END,
		   idle_expires_at=CASE WHEN last_used_at>? THEN idle_expires_at
		                        WHEN abs_expires_at<? THEN abs_expires_at ELSE ? END,
		   last_used_at=CASE WHEN last_used_at>? THEN last_used_at ELSE ? END
		 WHERE id=? AND revoked_at=0 AND idle_expires_at>? AND abs_expires_at>?`,
		now, addr, now, now+idle, now+idle, now, now, deviceID, now, now)
	if err != nil {
		return SSHAdmission{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return SSHAdmission{}, err
	} else if n == 0 {
		return SSHAdmission{}, ErrSSHDeviceGone
	}
	d, err = scanSSHDevice(tx.QueryRowContext(ctx, `SELECT `+sshDeviceCols+` FROM ssh_device WHERE id=?`, deviceID))
	if err != nil {
		return SSHAdmission{}, err
	}
	var lease int64
	if err = tx.QueryRowContext(ctx, `SELECT lease_until FROM ssh_workspace WHERE workspace_id=?`, w.WorkspaceID).Scan(&lease); err != nil {
		return SSHAdmission{}, err
	}
	if lease == 0 {
		// The first stream of this incarnation starts the hold. Later ones, and keepalives, do not move it.
		lease = now + leaseTTL
		if _, err = tx.ExecContext(ctx, `UPDATE ssh_workspace SET lease_until=? WHERE workspace_id=? AND lease_until=0`, lease, w.WorkspaceID); err != nil {
			return SSHAdmission{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return SSHAdmission{}, err
	}
	return SSHAdmission{Device: d, Workspace: w, LeaseUntil: lease}, nil
}

func (s *SQL) ReauthorizeSSHStream(ctx context.Context, deviceID, incarnation string, now int64, check SSHRuleCheck) (int64, error) {
	var r SSHTenantRules
	var on int
	var revokedAt, lease int64
	// One statement is one snapshot: device, membership, tenant, rules and incarnation are read
	// together, so the answer is not a mixture of before and after a change.
	err := s.db.QueryRowContext(ctx,
		`SELECT t.slug, t.ssh_enabled, t.allowed_providers, t.allowed_cidrs, d.revoked_at, w.lease_until
		 FROM ssh_device d
		 JOIN membership m ON m.id=d.membership_id AND m.status='active' AND m.tenant_id=d.tenant_id AND m.identity_id=d.identity_id
		 JOIN tenant t ON t.id=d.tenant_id AND t.ssh_enabled<>0 AND t.status='active'
		 JOIN ssh_workspace w ON w.membership_id=d.membership_id AND w.incarnation=? AND w.incarnation<>''
		 WHERE d.id=? AND (d.revoked_at<>0 OR (d.idle_expires_at>? AND d.abs_expires_at>?))`,
		incarnation, deviceID, now, now).Scan(&r.Slug, &on, &r.AllowedProviders, &r.AllowedCIDRs, &revokedAt, &lease)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrSSHDeviceGone
	}
	if err != nil {
		return 0, err
	}
	if revokedAt != 0 {
		return 0, ErrSSHDeviceRevoked
	}
	r.Enabled = on != 0
	if check != nil && !check(r) {
		return 0, ErrSSHRuleRefused
	}
	return lease, nil
}

func (s *SQL) RenewSSHLease(ctx context.Context, workspaceID string, now, ttl int64, audit AuditLog) (bool, error) {
	return s.auditedSSHChange(ctx, audit,
		`UPDATE ssh_workspace SET lease_until=? WHERE workspace_id=? AND incarnation<>'' AND lease_until>0`, now+ttl, workspaceID)
}

func (s *SQL) ReleaseSSHLease(ctx context.Context, workspaceID string, now int64, audit AuditLog) (bool, error) {
	return s.auditedSSHChange(ctx, audit,
		`UPDATE ssh_workspace SET lease_until=? WHERE workspace_id=? AND incarnation<>'' AND lease_until>?`, now, workspaceID, now)
}

func (s *SQL) NoteSSHHold(ctx context.Context, workspaceID, incarnation string, until int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE ssh_workspace SET hold_seen_until=? WHERE workspace_id=? AND incarnation=? AND incarnation<>'' AND hold_seen_until<?`,
		until, workspaceID, incarnation, until)
	return err
}
