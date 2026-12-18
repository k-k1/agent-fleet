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
	// ErrSSHTicketKind: only a consent ticket is inserted directly. A code comes from ApproveSSHTicket.
	ErrSSHTicketKind = errors.New("ssh: only a consent ticket can be inserted")
)

// SSHDeviceStore holds the tenant opt-in, the approvals and the devices.
type SSHDeviceStore interface {
	// GetTenantSSH reads the opt-in without caching: admission and sign-in decide on it.
	GetTenantSSH(ctx context.Context, tenantID string) (bool, error)
	// SetTenantSSH switches the opt-in and audits it. Turning it off revokes every device and
	// deletes every approval of the tenant in the same transaction, so turning it on again does
	// not bring old keys back.
	SetTenantSSH(ctx context.Context, tenantID string, enabled bool, actorID string, now int64) error

	// InsertSSHTicket stores the member's consent ticket, which the approval page issues. It
	// refuses (ErrSSHDisabled, ErrMembershipInactive) when the tenant is not opted in or the
	// membership is not an active one of that tenant and identity.
	InsertSSHTicket(ctx context.Context, a SSHApproval) error
	// ApproveSSHTicket is the member's "Allow": it spends the ticket and inserts the approval code
	// in one transaction, with the tenant opt-in and the membership checked in it, and returns the
	// code row. The ticket's key and device details are carried over, never taken from the
	// request. membershipID and identityID are those of the authenticated request: a ticket is
	// good only for the member it was issued to. A ticket spent before a deactivation or an
	// opt-out cannot make a code after it, because both remove the ticket.
	ApproveSSHTicket(ctx context.Context, ticketHash, membershipID, identityID, codeHash string, now, codeTTL int64) (SSHApproval, error)
	// ConsumeSSHApproval spends a row of the given kind exactly once, however many callers race
	// for it: one conditional UPDATE decides.
	ConsumeSSHApproval(ctx context.Context, hash, kind string, now int64) (SSHApproval, SSHSpend, error)
	// RedeemSSHCode spends the code and registers the device it approved in one transaction,
	// with the tenant opt-in and the membership checked in it. A code that was spent before, at
	// any time, revokes the device made from it. A code for another key is spent. idle and abs
	// are the device's lifetimes in seconds.
	RedeemSSHCode(ctx context.Context, codeHash, publicKey, deviceID string, now, idle, abs int64) (SSHDevice, error)

	GetSSHDevice(ctx context.Context, id string) (SSHDevice, bool, error)
	// GetLiveSSHDevice is the authorization point of a stream: the device only when it is
	// unrevoked and unexpired and its membership is active and its tenant is opted in, all
	// read together.
	GetLiveSSHDevice(ctx context.Context, id string, now int64) (SSHDevice, bool, error)
	ListSSHDevices(ctx context.Context, membershipID string) ([]SSHDevice, error)
	// TouchSSHDevice records use and pushes the idle deadline to now+idle, never past the
	// absolute one. A device past either deadline, or revoked, is not touched back to life, and a
	// use older than the recorded one changes nothing.
	TouchSSHDevice(ctx context.Context, id, addr string, now, idle int64) error
	// RevokeSSHDeviceOf revokes one of the member's own devices and audits it. false: it was
	// not theirs, or already revoked.
	RevokeSSHDeviceOf(ctx context.Context, id, membershipID, actorID, reason string, now int64) (bool, error)
	// PruneSSH deletes unspent approvals past their expiry, spent ones that expired before
	// devicesBefore (a spent code is kept to recognise a replay), and devices that ended before
	// devicesBefore: revoked, past their absolute deadline or past their idle one.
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

// verifyMembershipSSHTx locks the membership row and requires it to be an active membership of
// exactly this tenant and identity. Row and tenant are given separately by callers, and a pair
// that does not belong together would pass each check on its own.
func verifyMembershipSSHTx(ctx context.Context, tx *sqlTx, membershipID, tenantID, identityID string) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE membership SET status=status WHERE id=? AND status='active' AND tenant_id=? AND identity_id=?`,
		membershipID, tenantID, identityID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrMembershipInactive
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
//
// Lock order: tenant, memberships by id, then devices, then approvals. A tenant-wide call takes
// every membership of the tenant first, as a membership delete does, so the two reach the SSH
// rows in the same order.
func revokeSSHTx(ctx context.Context, tx *sqlTx, column, id, reason string, now int64) error {
	if column == "tenant_id" {
		ids, err := queryIDs(ctx, tx, `SELECT id FROM membership WHERE tenant_id=? ORDER BY id`, id)
		if err != nil {
			return err
		}
		if err = lockMemberships(ctx, tx, ids); err != nil {
			return err
		}
	}
	live, err := tx.QueryContext(ctx, `SELECT id, tenant_id FROM ssh_device WHERE `+column+`=? AND revoked_at=0 ORDER BY id`, id)
	if err != nil {
		return err
	}
	type dev struct{ id, tenant string }
	var devs []dev
	for live.Next() {
		var d dev
		if err := live.Scan(&d.id, &d.tenant); err != nil {
			live.Close()
			return err
		}
		devs = append(devs, d)
	}
	live.Close()
	if err := live.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE ssh_device SET revoked_at=?, revoked_reason=? WHERE `+column+`=? AND revoked_at=0`,
		now, reason, id); err != nil {
		return err
	}
	for _, d := range devs {
		if err := auditSSHRevokeTx(ctx, tx, d.tenant, "system", "", d.id, reason); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM ssh_approval WHERE `+column+`=?`, id)
	return err
}

// auditSSHRevokeTx records one device's revocation, with the reason and no key material.
func auditSSHRevokeTx(ctx context.Context, tx *sqlTx, tenantID, actorKind, actorID, deviceID, reason string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log(id, tenant_id, actor_kind, actor_id, action, target, detail, at) VALUES(?, ?, ?, ?, 'ssh.device.revoke', ?, ?, ?)`,
		NewID(), tenantID, actorKind, actorID, deviceID, reason, NowTS())
	return err
}

func insertSSHApprovalTx(ctx context.Context, tx *sqlTx, a SSHApproval) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO ssh_approval(`+sshApprovalCols+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.Hash, a.Kind, a.MembershipID, a.TenantID, a.IdentityID, a.PublicKey, a.Fingerprint,
		a.Name, a.OS, a.HelperVersion, a.State, a.ExpiresAt, a.UsedAt)
	return err
}

func (s *SQL) InsertSSHTicket(ctx context.Context, a SSHApproval) error {
	if a.Kind != SSHApprovalTicket {
		return ErrSSHTicketKind
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockTenantSSHTx(ctx, tx, a.TenantID); err != nil {
		return err
	}
	if err = verifyMembershipSSHTx(ctx, tx, a.MembershipID, a.TenantID, a.IdentityID); err != nil {
		return err
	}
	if err = insertSSHApprovalTx(ctx, tx, a); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) ApproveSSHTicket(ctx context.Context, ticketHash, membershipID, identityID, codeHash string, now, codeTTL int64) (SSHApproval, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SSHApproval{}, err
	}
	defer tx.Rollback()
	// The tenant is known only from the ticket, so it is read first and spent after the locks.
	tk, err := scanSSHApproval(tx.QueryRowContext(ctx,
		`SELECT `+sshApprovalCols+` FROM ssh_approval WHERE hash=? AND kind=? AND used_at=0 AND expires_at>?`,
		ticketHash, SSHApprovalTicket, now))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHApproval{}, ErrSSHApprovalGone
	}
	if err != nil {
		return SSHApproval{}, err
	}
	if tk.MembershipID != membershipID || tk.IdentityID != identityID {
		return SSHApproval{}, ErrSSHApprovalGone // not the member it was issued to
	}
	if err = lockTenantSSHTx(ctx, tx, tk.TenantID); err != nil {
		return SSHApproval{}, err
	}
	if err = verifyMembershipSSHTx(ctx, tx, tk.MembershipID, tk.TenantID, tk.IdentityID); err != nil {
		return SSHApproval{}, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE ssh_approval SET used_at=? WHERE hash=? AND kind=? AND used_at=0 AND expires_at>?`, now, ticketHash, SSHApprovalTicket, now)
	if err != nil {
		return SSHApproval{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return SSHApproval{}, err
	} else if n == 0 {
		return SSHApproval{}, ErrSSHApprovalGone
	}
	code := tk
	code.Hash, code.Kind, code.ExpiresAt, code.UsedAt = codeHash, SSHApprovalCode, now+codeTTL, 0
	if err = insertSSHApprovalTx(ctx, tx, code); err != nil {
		return SSHApproval{}, err
	}
	if err = tx.Commit(); err != nil {
		return SSHApproval{}, err
	}
	return code, nil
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
	// Expiry is not part of the read: a spent code presented late is still a replay.
	ap, err := scanSSHApproval(tx.QueryRowContext(ctx,
		`SELECT `+sshApprovalCols+` FROM ssh_approval WHERE hash=? AND kind=?`, codeHash, SSHApprovalCode))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHDevice{}, ErrSSHApprovalGone
	}
	if err != nil {
		return SSHDevice{}, err
	}
	if err = lockTenantSSHTx(ctx, tx, ap.TenantID); err != nil {
		return SSHDevice{}, err
	}
	if err = verifyMembershipSSHTx(ctx, tx, ap.MembershipID, ap.TenantID, ap.IdentityID); err != nil {
		return SSHDevice{}, err
	}
	// burn commits what the attempt did and fails it: the code is not given a second try.
	burn := func(cause error) (SSHDevice, error) {
		if err := tx.Commit(); err != nil {
			return SSHDevice{}, err
		}
		return SSHDevice{}, cause
	}
	if ap.UsedAt == 0 && ap.ExpiresAt <= now {
		return SSHDevice{}, ErrSSHApprovalGone
	}
	spent := ap.UsedAt != 0
	if !spent {
		res, err := tx.ExecContext(ctx,
			`UPDATE ssh_approval SET used_at=? WHERE hash=? AND kind=? AND used_at=0 AND expires_at>?`, now, codeHash, SSHApprovalCode, now)
		if err != nil {
			return SSHDevice{}, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return SSHDevice{}, err
		}
		spent = n == 0
	}
	if spent {
		// Spent before: whoever redeemed it first may be somebody else, so the device that came of
		// it goes, and this attempt fails.
		rows, err := tx.QueryContext(ctx, `SELECT id FROM ssh_device WHERE code_hash=? AND revoked_at=0 ORDER BY id`, codeHash)
		if err != nil {
			return SSHDevice{}, err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return SSHDevice{}, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return SSHDevice{}, err
		}
		for _, id := range ids {
			if _, err = tx.ExecContext(ctx,
				`UPDATE ssh_device SET revoked_at=?, revoked_reason='approval code replayed' WHERE id=? AND revoked_at=0`, now, id); err != nil {
				return SSHDevice{}, err
			}
			if err = auditSSHRevokeTx(ctx, tx, ap.TenantID, "system", "", id, "approval code replayed"); err != nil {
				return SSHDevice{}, err
			}
		}
		return burn(ErrSSHApprovalGone)
	}
	if publicKey != ap.PublicKey {
		return burn(ErrSSHKeyMismatch)
	}
	d := SSHDevice{ID: deviceID, MembershipID: ap.MembershipID, TenantID: ap.TenantID, IdentityID: ap.IdentityID,
		Name: ap.Name, OS: ap.OS, HelperVersion: ap.HelperVersion, PublicKey: ap.PublicKey,
		Fingerprint: ap.Fingerprint, CodeHash: codeHash, CreatedAt: now,
		IdleExpiresAt: now + idle, AbsExpiresAt: now + abs}
	if d.IdleExpiresAt > d.AbsExpiresAt {
		d.IdleExpiresAt = d.AbsExpiresAt
	}
	// The unique fingerprint decides, also against another tenant's concurrent registration, which
	// holds a different tenant lock: a lost race is a spent code, not a retry.
	res, err := tx.ExecContext(ctx, `INSERT INTO ssh_device(`+sshDeviceCols+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(fingerprint) DO NOTHING`,
		d.ID, d.MembershipID, d.TenantID, d.IdentityID, d.Name, d.OS, d.HelperVersion, d.PublicKey,
		d.Fingerprint, d.CodeHash, d.LastAddr, d.CreatedAt, d.LastUsedAt, d.IdleExpiresAt, d.AbsExpiresAt,
		d.RevokedAt, d.RevokedReason)
	if err != nil {
		return SSHDevice{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return SSHDevice{}, err
	} else if n == 0 {
		return burn(ErrSSHDeviceExists)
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
		   AND m.tenant_id=d.tenant_id AND m.identity_id=d.identity_id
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
		 WHERE id=? AND revoked_at=0 AND idle_expires_at>? AND abs_expires_at>? AND last_used_at<=?`,
		now, addr, now+idle, now+idle, id, now, now, now)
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
	var tenantID string
	if err = tx.QueryRowContext(ctx, `SELECT tenant_id FROM ssh_device WHERE id=?`, id).Scan(&tenantID); err != nil {
		return false, err
	}
	if err = auditSSHRevokeTx(ctx, tx, tenantID, "user", actorID, id, reason); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *SQL) PruneSSH(ctx context.Context, now, devicesBefore int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM ssh_approval WHERE (used_at=0 AND expires_at<=?) OR expires_at<?`, now, devicesBefore); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM ssh_device WHERE (revoked_at>0 AND revoked_at<?) OR abs_expires_at<? OR idle_expires_at<?`,
		devicesBefore, devicesBefore, devicesBefore)
	return err
}
