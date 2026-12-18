package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// SSHDevice is one registered key of one membership (ADR 0152): a machine the member signed in
// from. Times are unix seconds; RevokedAt is 0 while the device is live.
type SSHDevice struct {
	ID, MembershipID, TenantID, IdentityID string
	Name, OS, HelperVersion                string
	PublicKey, Fingerprint, CodeHash       string
	LastAddr                               string
	CreatedAt, LastUsedAt                  int64
	IdleExpiresAt, AbsExpiresAt, RevokedAt int64
	RevokedReason                          string
}

const (
	// SSHApprovalTicket is the member's consent on the approval page, spent by one POST.
	SSHApprovalTicket = "ticket"
	// SSHApprovalCode is what the helper redeems for a device.
	SSHApprovalCode = "code"
)

// SSHApproval is a consent ticket or an approval code. Hash is the SHA-256 of the value, which
// is never stored. The device it will become is fixed here, on the approval page, and not by
// whoever redeems the code.
type SSHApproval struct {
	Hash, Kind, MembershipID, TenantID, IdentityID string
	PublicKey, Fingerprint                         string
	Name, OS, HelperVersion, State                 string
	ExpiresAt, UsedAt                              int64
}

// SSHSpend is what ConsumeSSHApproval found.
type SSHSpend int

const (
	// SSHSpendOK: the row was live and is now spent.
	SSHSpendOK SSHSpend = iota
	// SSHSpendUnknown: no such row of that kind, or it has expired.
	SSHSpendUnknown
	// SSHSpendReplayed: the row had been spent already.
	SSHSpendReplayed
)

var (
	// ErrSSHDisabled: the tenant has not opted in to Workspace SSH, or turned it off meanwhile.
	ErrSSHDisabled = errors.New("ssh: not enabled for this tenant")
	// ErrSSHApprovalGone: the approval code is unknown, expired or already spent.
	ErrSSHApprovalGone = errors.New("ssh: approval code unknown, expired or spent")
	// ErrSSHKeyMismatch: the key presented is not the one the member approved.
	ErrSSHKeyMismatch = errors.New("ssh: key differs from the approved one")
	// ErrSSHDeviceExists: the key is registered already.
	ErrSSHDeviceExists = errors.New("ssh: key already registered")
)

// SSHDeviceStore holds the tenant opt-in, the approvals and the devices.
type SSHDeviceStore interface {
	// GetTenantSSH reads the opt-in without caching: admission and sign-in decide on it.
	GetTenantSSH(ctx context.Context, tenantID string) (bool, error)
	// SetTenantSSH switches the opt-in and audits it. Turning it off revokes every device and
	// deletes every approval of the tenant in the same transaction, so turning it on again does
	// not bring old keys back.
	SetTenantSSH(ctx context.Context, tenantID string, enabled bool, actorID string, now int64) error

	// InsertSSHApproval stores a consent ticket or a code. It refuses (ErrSSHDisabled,
	// ErrMembershipInactive) when the tenant is not opted in or the membership is not active.
	InsertSSHApproval(ctx context.Context, a SSHApproval) error
	// ConsumeSSHApproval spends a row of the given kind exactly once, however many callers race
	// for it: one conditional UPDATE decides.
	ConsumeSSHApproval(ctx context.Context, hash, kind string, now int64) (SSHApproval, SSHSpend, error)
	// RedeemSSHCode spends the code and registers the device it approved in one transaction,
	// with the tenant opt-in and the membership checked in it. A code presented again revokes the
	// device made from it. idle and abs are the device's lifetimes in seconds.
	RedeemSSHCode(ctx context.Context, codeHash, publicKey, deviceID string, now, idle, abs int64) (SSHDevice, error)

	GetSSHDevice(ctx context.Context, id string) (SSHDevice, bool, error)
	// GetLiveSSHDevice is the authorization point of a stream: the device only when it is
	// unrevoked and unexpired and its membership is active and its tenant is opted in, all
	// read together.
	GetLiveSSHDevice(ctx context.Context, id string, now int64) (SSHDevice, bool, error)
	ListSSHDevices(ctx context.Context, membershipID string) ([]SSHDevice, error)
	// TouchSSHDevice records use and pushes the idle deadline to now+idle, never past the
	// absolute one.
	TouchSSHDevice(ctx context.Context, id, addr string, now, idle int64) error
	// RevokeSSHDeviceOf revokes one of the member's own devices and audits it. false: it was
	// not theirs, or already revoked.
	RevokeSSHDeviceOf(ctx context.Context, id, membershipID, actorID, reason string, now int64) (bool, error)
	// PruneSSH deletes expired approvals and devices that ended before devicesBefore.
	PruneSSH(ctx context.Context, now, devicesBefore int64) error
}

const sshDeviceCols = `id, membership_id, tenant_id, identity_id, name, os, helper_version, public_key,
	fingerprint, code_hash, last_addr, created_at, last_used_at, idle_expires_at, abs_expires_at,
	revoked_at, revoked_reason`

// prefixCols puts a table alias before each column of a comma-separated list.
func prefixCols(prefix, cols string) string {
	parts := strings.Split(cols, ",")
	for i, c := range parts {
		parts[i] = prefix + strings.TrimSpace(c)
	}
	return strings.Join(parts, ", ")
}

func scanSSHDevice(r interface{ Scan(...any) error }) (SSHDevice, error) {
	var d SSHDevice
	err := r.Scan(&d.ID, &d.MembershipID, &d.TenantID, &d.IdentityID, &d.Name, &d.OS, &d.HelperVersion,
		&d.PublicKey, &d.Fingerprint, &d.CodeHash, &d.LastAddr, &d.CreatedAt, &d.LastUsedAt,
		&d.IdleExpiresAt, &d.AbsExpiresAt, &d.RevokedAt, &d.RevokedReason)
	return d, err
}

const sshApprovalCols = `hash, kind, membership_id, tenant_id, identity_id, public_key, fingerprint,
	name, os, helper_version, state, expires_at, used_at`

func scanSSHApproval(r interface{ Scan(...any) error }) (SSHApproval, error) {
	var a SSHApproval
	err := r.Scan(&a.Hash, &a.Kind, &a.MembershipID, &a.TenantID, &a.IdentityID, &a.PublicKey, &a.Fingerprint,
		&a.Name, &a.OS, &a.HelperVersion, &a.State, &a.ExpiresAt, &a.UsedAt)
	return a, err
}

func (s *SQL) GetTenantSSH(ctx context.Context, tenantID string) (bool, error) {
	var enabled int
	err := s.db.QueryRowContext(ctx, `SELECT ssh_enabled FROM tenant WHERE id=?`, tenantID).Scan(&enabled)
	return enabled != 0 && err == nil, err
}

// lockTenantSSHTx takes the tenant row's lock, which serialises everything below with the opt-in
// being switched off across Control Plane instances, and reports whether SSH is on. The lock
// order is tenant, then membership, then the SSH tables.
func lockTenantSSHTx(ctx context.Context, tx *sqlTx, tenantID string) error {
	res, err := tx.ExecContext(ctx, `UPDATE tenant SET ssh_enabled=ssh_enabled WHERE id=? AND ssh_enabled<>0`, tenantID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrSSHDisabled
	}
	return nil
}

func (s *SQL) SetTenantSSH(ctx context.Context, tenantID string, enabled bool, actorID string, now int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	on := 0
	if enabled {
		on = 1
	}
	res, err := tx.ExecContext(ctx, `UPDATE tenant SET ssh_enabled=? WHERE id=?`, on, tenantID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO audit_log(id, tenant_id, actor_kind, actor_id, action, target, detail, at) VALUES(?, ?, 'user', ?, 'tenant.ssh', ?, ?, ?)`,
		NewID(), tenantID, actorID, tenantID, fmt.Sprintf("enabled=%t", enabled), NowTS()); err != nil {
		return err
	}
	if !enabled {
		if err = revokeSSHTx(ctx, tx, "tenant_id", tenantID, "tenant turned SSH off", now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// revokeSSHTx revokes the live devices selected by column and removes the approvals not yet
// redeemed (and the spent ones: a redemption that already spent its code finds the row gone when
// it registers the device). Reactivating a membership or the tenant opt-in must not bring any of
// them back, so this is permanent. column is a literal of this package, never input.
func revokeSSHTx(ctx context.Context, tx *sqlTx, column, id, reason string, now int64) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE ssh_device SET revoked_at=?, revoked_reason=? WHERE `+column+`=? AND revoked_at=0`,
		now, reason, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM ssh_approval WHERE `+column+`=?`, id)
	return err
}

func (s *SQL) InsertSSHApproval(ctx context.Context, a SSHApproval) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockTenantSSHTx(ctx, tx, a.TenantID); err != nil {
		return err
	}
	if err = lockActiveMembershipTx(ctx, tx, a.MembershipID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ssh_approval(`+sshApprovalCols+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.Hash, a.Kind, a.MembershipID, a.TenantID, a.IdentityID, a.PublicKey, a.Fingerprint,
		a.Name, a.OS, a.HelperVersion, a.State, a.ExpiresAt, a.UsedAt); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) ConsumeSSHApproval(ctx context.Context, hash, kind string, now int64) (SSHApproval, SSHSpend, error) {
	a, err := scanSSHApproval(s.db.QueryRowContext(ctx,
		`UPDATE ssh_approval SET used_at=? WHERE hash=? AND kind=? AND used_at=0 AND expires_at>?
		 RETURNING `+sshApprovalCols, now, hash, kind, now))
	if err == nil {
		return a, SSHSpendOK, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SSHApproval{}, SSHSpendUnknown, err
	}
	a, err = scanSSHApproval(s.db.QueryRowContext(ctx,
		`SELECT `+sshApprovalCols+` FROM ssh_approval WHERE hash=? AND kind=? AND expires_at>?`, hash, kind, now))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHApproval{}, SSHSpendUnknown, nil
	}
	if err != nil {
		return SSHApproval{}, SSHSpendUnknown, err
	}
	return a, SSHSpendReplayed, nil
}

func (s *SQL) RedeemSSHCode(ctx context.Context, codeHash, publicKey, deviceID string, now, idle, abs int64) (SSHDevice, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SSHDevice{}, err
	}
	defer tx.Rollback()
	// The tenant is known only from the code, so the code is read first and spent after the locks.
	ap, err := scanSSHApproval(tx.QueryRowContext(ctx,
		`SELECT `+sshApprovalCols+` FROM ssh_approval WHERE hash=? AND kind=? AND expires_at>?`, codeHash, SSHApprovalCode, now))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHDevice{}, ErrSSHApprovalGone
	}
	if err != nil {
		return SSHDevice{}, err
	}
	if err = lockTenantSSHTx(ctx, tx, ap.TenantID); err != nil {
		return SSHDevice{}, err
	}
	if err = lockActiveMembershipTx(ctx, tx, ap.MembershipID); err != nil {
		return SSHDevice{}, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE ssh_approval SET used_at=? WHERE hash=? AND kind=? AND used_at=0 AND expires_at>?`, now, codeHash, SSHApprovalCode, now)
	if err != nil {
		return SSHDevice{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return SSHDevice{}, err
	} else if n == 0 {
		// Spent already: whoever redeemed it first may be somebody else, so the device that came
		// of it goes, and this attempt fails. Committed, or the revocation would roll back.
		if _, err = tx.ExecContext(ctx,
			`UPDATE ssh_device SET revoked_at=?, revoked_reason='approval code replayed' WHERE code_hash=? AND revoked_at=0`, now, codeHash); err != nil {
			return SSHDevice{}, err
		}
		if err = tx.Commit(); err != nil {
			return SSHDevice{}, err
		}
		return SSHDevice{}, ErrSSHApprovalGone
	}
	if publicKey != ap.PublicKey {
		// The code is spent for good: a wrong key is not a second try.
		if err = tx.Commit(); err != nil {
			return SSHDevice{}, err
		}
		return SSHDevice{}, ErrSSHKeyMismatch
	}
	d := SSHDevice{ID: deviceID, MembershipID: ap.MembershipID, TenantID: ap.TenantID, IdentityID: ap.IdentityID,
		Name: ap.Name, OS: ap.OS, HelperVersion: ap.HelperVersion, PublicKey: ap.PublicKey,
		Fingerprint: ap.Fingerprint, CodeHash: codeHash, CreatedAt: now,
		IdleExpiresAt: now + idle, AbsExpiresAt: now + abs}
	if d.IdleExpiresAt > d.AbsExpiresAt {
		d.IdleExpiresAt = d.AbsExpiresAt
	}
	var taken int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_device WHERE fingerprint=?`, d.Fingerprint).Scan(&taken); err != nil {
		return SSHDevice{}, err
	}
	if taken != 0 {
		if err = tx.Commit(); err != nil {
			return SSHDevice{}, err
		}
		return SSHDevice{}, ErrSSHDeviceExists
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ssh_device(`+sshDeviceCols+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.MembershipID, d.TenantID, d.IdentityID, d.Name, d.OS, d.HelperVersion, d.PublicKey,
		d.Fingerprint, d.CodeHash, d.LastAddr, d.CreatedAt, d.LastUsedAt, d.IdleExpiresAt, d.AbsExpiresAt,
		d.RevokedAt, d.RevokedReason); err != nil {
		return SSHDevice{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO audit_log(id, tenant_id, actor_kind, actor_id, action, target, detail, at) VALUES(?, ?, 'user', ?, 'ssh.device.register', ?, ?, ?)`,
		NewID(), d.TenantID, d.IdentityID, d.ID, d.Fingerprint, NowTS()); err != nil {
		return SSHDevice{}, err
	}
	if err = tx.Commit(); err != nil {
		return SSHDevice{}, err
	}
	return d, nil
}

func (s *SQL) GetSSHDevice(ctx context.Context, id string) (SSHDevice, bool, error) {
	d, err := scanSSHDevice(s.db.QueryRowContext(ctx, `SELECT `+sshDeviceCols+` FROM ssh_device WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHDevice{}, false, nil
	}
	return d, err == nil, err
}

func (s *SQL) GetLiveSSHDevice(ctx context.Context, id string, now int64) (SSHDevice, bool, error) {
	d, err := scanSSHDevice(s.db.QueryRowContext(ctx,
		`SELECT `+prefixCols("d.", sshDeviceCols)+` FROM ssh_device d
		 JOIN membership m ON m.id=d.membership_id AND m.status='active'
		 JOIN tenant t ON t.id=d.tenant_id AND t.ssh_enabled<>0
		 WHERE d.id=? AND d.revoked_at=0 AND d.idle_expires_at>? AND d.abs_expires_at>?`, id, now, now))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHDevice{}, false, nil
	}
	return d, err == nil, err
}

func (s *SQL) ListSSHDevices(ctx context.Context, membershipID string) ([]SSHDevice, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+sshDeviceCols+` FROM ssh_device WHERE membership_id=? ORDER BY created_at, id`, membershipID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SSHDevice
	for rows.Next() {
		d, err := scanSSHDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *SQL) TouchSSHDevice(ctx context.Context, id, addr string, now, idle int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE ssh_device SET last_used_at=?, last_addr=?,
		   idle_expires_at=CASE WHEN abs_expires_at<? THEN abs_expires_at ELSE ? END
		 WHERE id=? AND revoked_at=0`, now, addr, now+idle, now+idle, id)
	return err
}

func (s *SQL) RevokeSSHDeviceOf(ctx context.Context, id, membershipID, actorID, reason string, now int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE ssh_device SET revoked_at=?, revoked_reason=? WHERE id=? AND membership_id=? AND revoked_at=0`,
		now, reason, id, membershipID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	// The revocation stays invisible until its audit row commits with it.
	if _, err = tx.ExecContext(ctx, `INSERT INTO audit_log(id, tenant_id, actor_kind, actor_id, action, target, detail, at)
		SELECT ?, tenant_id, 'user', ?, 'ssh.device.revoke', id, ?, ? FROM ssh_device WHERE id=?`,
		NewID(), actorID, reason, NowTS(), id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *SQL) PruneSSH(ctx context.Context, now, devicesBefore int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM ssh_approval WHERE expires_at<=?`, now); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM ssh_device WHERE (revoked_at>0 AND revoked_at<?) OR abs_expires_at<?`, devicesBefore, devicesBefore)
	return err
}
