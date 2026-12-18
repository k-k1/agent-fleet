package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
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
	// CallbackPort is the helper's loopback port, kept from the approval page to the redirect.
	// Provider is the sign-in provider of the session that pressed Allow, kept on the code.
	CallbackPort      int
	Provider          string
	ExpiresAt, UsedAt int64
}

// SSHTenantRules are the settings of a tenant that decide whether a sign-in may go on, read in
// one row. AllowedProviders and AllowedCIDRs are as stored (comma separated).
type SSHTenantRules struct {
	Slug             string
	Enabled          bool
	AllowedProviders string
	AllowedCIDRs     string
}

// SSHRuleCheck decides from a tenant's rules whether a step may go on. The store calls it inside
// the transaction, after the tenant row's lock, so the rules it sees are the ones in force when
// the step commits: a change to them that commits first is seen, and one that comes later waits
// for the step. nil means no check.
type SSHRuleCheck func(SSHTenantRules) bool

var (
	// ErrSSHRuleRefused: the tenant's rules refuse this request.
	ErrSSHRuleRefused = errors.New("ssh: the tenant's rules refuse this request")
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
	// provider is the sign-in provider of the authenticated request, stored on the code.
	// check is applied to the tenant's rules inside the transaction (ErrSSHRuleRefused).
	ApproveSSHTicket(ctx context.Context, ticketHash, membershipID, identityID, provider, codeHash string, now, codeTTL int64, check SSHRuleCheck) (SSHApproval, error)
	// GetSSHTenantRules reads one active tenant's rules (a suspended tenant is not found), for
	// deciding what to offer. The step that
	// matters is checked again inside its own transaction.
	GetSSHTenantRules(ctx context.Context, tenantID string) (SSHTenantRules, bool, error)
	// ListSSHOptedInRules reads, in a few statements however many ids there are, the rules of
	// those of the given tenants that are active and opted in, keyed by tenant id. The others are
	// simply absent: what a member may be offered is decided from this one read.
	ListSSHOptedInRules(ctx context.Context, tenantIDs []string) (map[string]SSHTenantRules, error)
	// GetSSHApproval reads an approval row of the given kind by hash, spent or expired or not,
	// and changes nothing: the exchange looks at the code's tenant, key and provider before it
	// lets the code be spent.
	GetSSHApproval(ctx context.Context, hash, kind string) (SSHApproval, bool, error)
	// RedeemSSHCode spends the code and registers the device it approved in one transaction,
	// with the tenant opt-in and the membership checked in it. A code that was spent before, at
	// any time, revokes the device made from it. A code for another key is spent. idle and abs
	// are the device's lifetimes in seconds.
	// check is applied to the tenant's rules inside the transaction, before the code is spent
	// (ErrSSHRuleRefused).
	RedeemSSHCode(ctx context.Context, codeHash, publicKey, deviceID string, now, idle, abs int64, check SSHRuleCheck) (SSHDevice, error)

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
	// PruneSSH deletes devices that ended before devicesBefore (revoked, past their absolute
	// deadline or past their idle one), unspent approvals past their expiry, and spent ones that
	// expired before devicesBefore once no device made from them is left: a spent code is how a
	// replay finds its device.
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
	name, os, helper_version, state, callback_port, provider, expires_at, used_at`

func scanSSHApproval(r interface{ Scan(...any) error }) (SSHApproval, error) {
	var a SSHApproval
	err := r.Scan(&a.Hash, &a.Kind, &a.MembershipID, &a.TenantID, &a.IdentityID, &a.PublicKey, &a.Fingerprint,
		&a.Name, &a.OS, &a.HelperVersion, &a.State, &a.CallbackPort, &a.Provider, &a.ExpiresAt, &a.UsedAt)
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
	res, err := tx.ExecContext(ctx, `UPDATE tenant SET ssh_enabled=ssh_enabled WHERE id=? AND ssh_enabled<>0 AND status='active'`, tenantID)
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
	if _, err := revokeLiveSSHTx(ctx, tx, column+"=?", []any{id}, reason, now, "system", ""); err != nil {
		return err
	}
	var err error
	_, err = tx.ExecContext(ctx, `DELETE FROM ssh_approval WHERE `+column+`=?`, id)
	return err
}

// revokeLiveSSHTx revokes the live devices matching where and audits exactly the rows this
// statement changed, so a concurrent revocation of the same device is recorded once, by whoever
// did it. The record names the membership as well: the device row may be pruned later.
func revokeLiveSSHTx(ctx context.Context, tx *sqlTx, where string, args []any, reason string, now int64, actorKind, actorID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`UPDATE ssh_device SET revoked_at=?, revoked_reason=? WHERE `+where+` AND revoked_at=0 RETURNING id, tenant_id, membership_id`,
		append([]any{now, reason}, args...)...)
	if err != nil {
		return nil, err
	}
	type rev struct{ id, tenant, membership string }
	var revoked []rev
	for rows.Next() {
		var r rev
		if err := rows.Scan(&r.id, &r.tenant, &r.membership); err != nil {
			rows.Close()
			return nil, err
		}
		revoked = append(revoked, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(revoked, func(i, j int) bool { return revoked[i].id < revoked[j].id })
	ids := make([]string, 0, len(revoked))
	for _, r := range revoked {
		if _, err := tx.ExecContext(ctx, `INSERT INTO audit_log(id, tenant_id, actor_kind, actor_id, action, target, detail, at) VALUES(?, ?, ?, ?, 'ssh.device.revoke', ?, ?, ?)`,
			NewID(), r.tenant, actorKind, actorID, r.id, fmt.Sprintf("%s (membership %s)", reason, r.membership), NowTS()); err != nil {
			return nil, err
		}
		ids = append(ids, r.id)
	}
	return ids, nil
}

func insertSSHApprovalTx(ctx context.Context, tx *sqlTx, a SSHApproval) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO ssh_approval(`+sshApprovalCols+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.Hash, a.Kind, a.MembershipID, a.TenantID, a.IdentityID, a.PublicKey, a.Fingerprint,
		a.Name, a.OS, a.HelperVersion, a.State, a.CallbackPort, a.Provider, a.ExpiresAt, a.UsedAt)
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

func (s *SQL) GetSSHApproval(ctx context.Context, hash, kind string) (SSHApproval, bool, error) {
	a, err := scanSSHApproval(s.db.QueryRowContext(ctx,
		`SELECT `+sshApprovalCols+` FROM ssh_approval WHERE hash=? AND kind=?`, hash, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHApproval{}, false, nil
	}
	return a, err == nil, err
}

func readSSHTenantRulesTx(ctx context.Context, tx *sqlTx, tenantID string) (SSHTenantRules, error) {
	var r SSHTenantRules
	var on int
	err := tx.QueryRowContext(ctx, `SELECT slug, ssh_enabled, allowed_providers, allowed_cidrs FROM tenant WHERE id=? AND status='active'`, tenantID).
		Scan(&r.Slug, &on, &r.AllowedProviders, &r.AllowedCIDRs)
	r.Enabled = on != 0
	return r, err
}

func (s *SQL) GetSSHTenantRules(ctx context.Context, tenantID string) (SSHTenantRules, bool, error) {
	var r SSHTenantRules
	var on int
	err := s.db.QueryRowContext(ctx, `SELECT slug, ssh_enabled, allowed_providers, allowed_cidrs FROM tenant WHERE id=? AND status='active'`, tenantID).
		Scan(&r.Slug, &on, &r.AllowedProviders, &r.AllowedCIDRs)
	if errors.Is(err, sql.ErrNoRows) {
		return SSHTenantRules{}, false, nil
	}
	r.Enabled = on != 0
	return r, err == nil, err
}

func (s *SQL) ListSSHOptedInRules(ctx context.Context, tenantIDs []string) (map[string]SSHTenantRules, error) {
	out := map[string]SSHTenantRules{}
	const chunk = 500
	for start := 0; start < len(tenantIDs); start += chunk {
		part := tenantIDs[start:min(start+chunk, len(tenantIDs))]
		marks := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx,
			`SELECT id, slug, allowed_providers, allowed_cidrs FROM tenant
			 WHERE id IN (`+marks+`) AND status='active' AND ssh_enabled<>0`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			r := SSHTenantRules{Enabled: true}
			if err := rows.Scan(&id, &r.Slug, &r.AllowedProviders, &r.AllowedCIDRs); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = r
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// checkSSHRulesTx applies check to the tenant's rules as read inside the transaction.
func checkSSHRulesTx(ctx context.Context, tx *sqlTx, tenantID string, check SSHRuleCheck) error {
	if check == nil {
		return nil
	}
	rules, err := readSSHTenantRulesTx(ctx, tx, tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSSHRuleRefused // not an active tenant
	}
	if err != nil {
		return err
	}
	if !check(rules) {
		return ErrSSHRuleRefused
	}
	return nil
}

func (s *SQL) ApproveSSHTicket(ctx context.Context, ticketHash, membershipID, identityID, provider, codeHash string, now, codeTTL int64, check SSHRuleCheck) (SSHApproval, error) {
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
	if err = checkSSHRulesTx(ctx, tx, tk.TenantID, check); err != nil {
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
	code.Hash, code.Kind, code.ExpiresAt, code.UsedAt, code.Provider = codeHash, SSHApprovalCode, now+codeTTL, 0, provider
	if err = insertSSHApprovalTx(ctx, tx, code); err != nil {
		return SSHApproval{}, err
	}
	if err = tx.Commit(); err != nil {
		return SSHApproval{}, err
	}
	return code, nil
}

func (s *SQL) RedeemSSHCode(ctx context.Context, codeHash, publicKey, deviceID string, now, idle, abs int64, check SSHRuleCheck) (SSHDevice, error) {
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
	if err = checkSSHRulesTx(ctx, tx, ap.TenantID, check); err != nil {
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
		if _, err := revokeLiveSSHTx(ctx, tx, `code_hash=?`, []any{codeHash}, "approval code replayed", now, "system", ""); err != nil {
			return SSHDevice{}, err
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
		 JOIN tenant t ON t.id=d.tenant_id AND t.ssh_enabled<>0 AND t.status='active'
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
	// The revocation stays invisible until its audit row commits with it.
	ids, err := revokeLiveSSHTx(ctx, tx, `id=? AND membership_id=?`, []any{id, membershipID}, reason, now, "user", actorID)
	if err != nil || len(ids) == 0 {
		return false, err
	}
	return true, tx.Commit()
}

func (s *SQL) PruneSSH(ctx context.Context, now, devicesBefore int64) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM ssh_device WHERE (revoked_at>0 AND revoked_at<?) OR abs_expires_at<? OR idle_expires_at<?`,
		devicesBefore, devicesBefore, devicesBefore); err != nil {
		return err
	}
	// Two statements, not one with an OR. Under READ COMMITTED a row updated while a DELETE waits
	// for its lock is judged again on its new version, but a subquery keeps the statement's old
	// snapshot: one statement would see a code spent a moment ago as "spent, and no device" and
	// delete the code of a device that has just been registered. The unspent one has used_at=0 in
	// its own condition, which the new version fails.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM ssh_approval WHERE used_at=0 AND expires_at<=?`, now); err != nil {
		return err
	}
	// A nonce is useless once the request that carried it has expired, with a margin for clocks.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM ssh_nonce WHERE expires_at<?`, now-300); err != nil {
		return err
	}
	// A spent code is how a replay finds the device made from it, so it stays as long as that
	// device row does. It was spent, with its device registered, in one transaction: a snapshot
	// that sees one sees the other.
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM ssh_approval WHERE used_at<>0 AND expires_at<?
		   AND NOT EXISTS (SELECT 1 FROM ssh_device d WHERE d.code_hash=ssh_approval.hash)`, devicesBefore)
	return err
}
