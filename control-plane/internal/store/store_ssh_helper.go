package store

import (
	"context"
	"database/sql"
	"errors"
)

var (
	// ErrSSHRequestExpired: the signed request ran out while the call waited for its locks.
	ErrSSHRequestExpired = errors.New("ssh: the signed request has expired")
	// ErrSSHNeverStarted: no host key has been recorded for the member's Workspace yet.
	ErrSSHNeverStarted = errors.New("ssh: the workspace has not presented a host key yet")
	// ErrSSHKeyUnverified: the running incarnation's host key has not been checked against its Agent
	// yet, so the key on record may be the previous start's.
	ErrSSHKeyUnverified = errors.New("ssh: the running workspace's host key is not verified yet")
)

// SSHHostKeyRead is what the host-key route answers: the recorded key, or that a changed one is
// held and no key may be handed out.
type SSHHostKeyRead struct {
	Held bool
	// Key is the recorded host key, empty while Held.
	Key string
}

// SSHHelperStore is what the helper's own routes decide: its logout and its host-key lookup.
type SSHHelperStore interface {
	// LogoutSSHDevice is the device revoking itself, in one transaction. It locks the device row
	// (any state), records the nonce, judges the request's expiry once those are held, and revokes
	// the device if it is still live, with an audit row. revoked is false when the device was
	// revoked already: that is a success, and the nonce is spent all the same, so a replay of the
	// request is refused either way. ErrSSHDeviceGone: no such device. ErrSSHReplay: the nonce was
	// used. ErrSSHRequestExpired: the request ran out. A refusal rolls everything back, nonce
	// included. Tenant, membership and network rule are not asked: leaving is always allowed.
	LogoutSSHDevice(ctx context.Context, deviceID, nonce string, nonceExpires int64, clock func() int64) (revoked bool, err error)
	// ReadSSHHostKey is the host-key lookup of a live device, in the lock order tenant, membership,
	// device. It requires the tenant opted in and active, the membership active and check to pass,
	// records the nonce, and judges the expiry and the device's two deadlines on one clock reading
	// taken after the locks. It does not need the Workspace to be running and starts nothing. The
	// refusals (ErrSSHDisabled, ErrMembershipInactive, ErrSSHRuleRefused, ErrSSHDeviceGone,
	// ErrSSHReplay, ErrSSHRequestExpired, ErrSSHNeverStarted, ErrSSHKeyUnverified) roll back and spend no nonce.
	ReadSSHHostKey(ctx context.Context, deviceID, nonce string, nonceExpires int64, clock func() int64, check SSHRuleCheck) (SSHHostKeyRead, error)
}

func (s *SQL) LogoutSSHDevice(ctx context.Context, deviceID, nonce string, nonceExpires int64, clock func() int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	d, err := scanSSHDevice(tx.QueryRowContext(ctx, `SELECT `+sshDeviceCols+` FROM ssh_device WHERE id=?`, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrSSHDeviceGone
	}
	if err != nil {
		return false, err
	}
	// Only the device row is taken: an individual revocation does the same, and a tenant-wide one
	// reaches the device after the tenant and the memberships, so no order is crossed. The row is
	// locked whatever its state, so a revocation that commits first is seen as one.
	res, err := tx.ExecContext(ctx, `UPDATE ssh_device SET revoked_at=revoked_at WHERE id=?`, deviceID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, err
	} else if n == 0 {
		return false, ErrSSHDeviceGone
	}
	if err = spendSSHNonceTx(ctx, tx, deviceID, nonce, nonceExpires); err != nil {
		return false, err
	}
	now := clock()
	if nonceExpires <= now {
		return false, ErrSSHRequestExpired
	}
	ids, err := revokeLiveSSHTx(ctx, tx, `id=?`, []any{deviceID}, "signed out on the device", now, "user", d.IdentityID)
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

func (s *SQL) ReadSSHHostKey(ctx context.Context, deviceID, nonce string, nonceExpires int64, clock func() int64, check SSHRuleCheck) (SSHHostKeyRead, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SSHHostKeyRead{}, err
	}
	defer tx.Rollback()
	// The device is read first only to learn whose it is; it is locked, and judged, after the
	// tenant and the membership.
	d, err := scanSSHDevice(tx.QueryRowContext(ctx, `SELECT `+sshDeviceCols+` FROM ssh_device WHERE id=?`, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHHostKeyRead{}, ErrSSHDeviceGone
	}
	if err != nil {
		return SSHHostKeyRead{}, err
	}
	if err = lockTenantSSHTx(ctx, tx, d.TenantID); err != nil {
		return SSHHostKeyRead{}, err
	}
	if err = verifyMembershipSSHTx(ctx, tx, d.MembershipID, d.TenantID, d.IdentityID); err != nil {
		return SSHHostKeyRead{}, err
	}
	if err = checkSSHRulesTx(ctx, tx, d.TenantID, check); err != nil {
		return SSHHostKeyRead{}, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE ssh_device SET revoked_at=revoked_at WHERE id=? AND revoked_at=0`, deviceID)
	if err != nil {
		return SSHHostKeyRead{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return SSHHostKeyRead{}, err
	} else if n == 0 {
		return SSHHostKeyRead{}, ErrSSHDeviceGone
	}
	// The Workspace's row is the last lock, so a key being recorded (RecordSSHHostKey locks the same
	// row first) either commits before this reads it or waits for this to commit: an answer is
	// never the old key next to a change that has already committed.
	// With no row there is nothing to lock: the request is still judged (nonce, clock, device) first,
	// and only a request that passes is told 409, which rolls back and spends nothing.
	var wsID string
	err = tx.QueryRowContext(ctx, `SELECT workspace_id FROM ssh_workspace WHERE membership_id=? ORDER BY started_at DESC, workspace_id LIMIT 1`, d.MembershipID).Scan(&wsID)
	noRow := errors.Is(err, sql.ErrNoRows)
	if err != nil && !noRow {
		return SSHHostKeyRead{}, err
	}
	if !noRow {
		if _, err = tx.ExecContext(ctx, `UPDATE ssh_workspace SET workspace_id=workspace_id WHERE workspace_id=?`, wsID); err != nil {
			return SSHHostKeyRead{}, err
		}
	}
	if err = spendSSHNonceTx(ctx, tx, deviceID, nonce, nonceExpires); err != nil {
		return SSHHostKeyRead{}, err
	}
	// Every lock is held: time is read once, here.
	now := clock()
	if nonceExpires <= now {
		return SSHHostKeyRead{}, ErrSSHRequestExpired
	}
	var live int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_device WHERE id=? AND revoked_at=0 AND idle_expires_at>? AND abs_expires_at>?`,
		deviceID, now, now).Scan(&live); err != nil {
		return SSHHostKeyRead{}, err
	}
	if live == 0 {
		return SSHHostKeyRead{}, ErrSSHDeviceGone
	}
	if noRow {
		return SSHHostKeyRead{}, ErrSSHNeverStarted
	}
	var have, pending, inc string
	var verified int
	err = tx.QueryRowContext(ctx, `SELECT host_key, pending_host_key, incarnation, host_key_verified FROM ssh_workspace WHERE workspace_id=?`, wsID).Scan(&have, &pending, &inc, &verified)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && have == "") {
		return SSHHostKeyRead{}, ErrSSHNeverStarted
	}
	if err != nil {
		return SSHHostKeyRead{}, err
	}
	// A running incarnation whose key has not been checked against its Agent yet may still carry the
	// previous start's key: it is not handed out as the current one. A stopped Workspace (no open
	// incarnation) keeps answering with the key it has. Rolls back, so the nonce is not spent.
	if inc != "" && verified == 0 {
		return SSHHostKeyRead{}, ErrSSHKeyUnverified
	}
	if err = tx.Commit(); err != nil {
		return SSHHostKeyRead{}, err
	}
	if pending != "" {
		return SSHHostKeyRead{Held: true}, nil
	}
	return SSHHostKeyRead{Key: have}, nil
}

// spendSSHNonceTx records the nonce under the device's unique key; a second use is a replay.
func spendSSHNonceTx(ctx context.Context, tx *sqlTx, deviceID, nonce string, expires int64) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO ssh_nonce(device_id, nonce, expires_at) VALUES(?, ?, ?) ON CONFLICT(device_id, nonce) DO NOTHING`,
		deviceID, nonce, expires)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrSSHReplay
	}
	return nil
}
