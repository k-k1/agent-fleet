package store

import (
	"context"
	"database/sql"
	"errors"
)

var (
	// ErrSSHStaleIncarnation: the report is for an incarnation that is not the current one.
	ErrSSHStaleIncarnation = errors.New("ssh: the incarnation is not the current one")
	// ErrSSHWorkspaceGone: there is no such Workspace (it was deleted, or never was).
	ErrSSHWorkspaceGone = errors.New("ssh: no such workspace")
)

// SSHWorkspace is what the SSH relay keeps about one Workspace: the incarnation admission is
// open for ("" = closed) and the host key the Workspace presented.
type SSHWorkspace struct {
	WorkspaceID, MembershipID, TenantID string
	Incarnation                         string
	StartedAt                           int64
	HostKey, PendingHostKey             string
	HostKeyChangedAt                    int64
	// HostKeyVerified: the host key has been checked against the Agent of this incarnation (a start
	// clears it, recording the Agent's key sets it).
	HostKeyVerified bool
	// LeaseUntil is how long streams may hold the Workspace awake against idle stop (0: no stream
	// has been admitted for this incarnation). HoldSeenUntil is until when a stream was last seen
	// to do so: only the two together say that the Workspace is held now.
	LeaseUntil, HoldSeenUntil int64
}

// SSHHostKeyState is what RecordSSHHostKey found.
type SSHHostKeyState int

const (
	// SSHHostKeyTrusted: the key is the one on record, or the first this Workspace presented.
	SSHHostKeyTrusted SSHHostKeyState = iota
	// SSHHostKeyHeld: the key differs from the one on record. It is kept as pending and not
	// adopted: new connections and new pinning wait for a person to approve it.
	SSHHostKeyHeld
)

// SSHWorkspaceStore holds the incarnation and the host key per Workspace.
type SSHWorkspaceStore interface {
	// BeginSSHIncarnation records the incarnation a start was given, which opens admission for it.
	// The host key on record is kept. A Workspace that is not there (ErrSSHWorkspaceGone) is not
	// written to, and the Workspace row is locked first, as the delete does, so a start racing a
	// delete cannot leave a row behind.
	BeginSSHIncarnation(ctx context.Context, workspaceID, membershipID, tenantID, incarnation string, now int64) error
	// CloseSSHIncarnation closes admission: every path that stops or destroys a Workspace calls it
	// before it stops the runtime. It is safe to call for a Workspace with no row. A stop that then
	// fails leaves it closed: an error from a stop does not say the stop did not begin.
	CloseSSHIncarnation(ctx context.Context, workspaceID string) error
	// CloseSSHIncarnationIf closes it only while it is still the given one: a start that failed
	// takes back its own incarnation, never a later start's.
	CloseSSHIncarnationIf(ctx context.Context, workspaceID, incarnation string) error
	GetSSHWorkspace(ctx context.Context, workspaceID string) (SSHWorkspace, bool, error)
	// ListSSHWorkspacesUnverified lists the Workspaces whose open incarnation has not had its host
	// key checked against the Agent yet. It is served by a partial index, so it costs nothing while
	// nothing is owed.
	ListSSHWorkspacesUnverified(ctx context.Context) ([]SSHWorkspace, error)
	// RecordSSHHostKey records the key the Workspace presented while it was running the given
	// incarnation. The first one is trusted; the same again changes nothing; a different one is
	// held as pending, never adopted. A report for an incarnation that is no longer the current one
	// (a late answer, or a row that is gone) changes nothing: ErrSSHStaleIncarnation.
	RecordSSHHostKey(ctx context.Context, workspaceID, incarnation, key string, now int64) (SSHHostKeyState, error)
	// ApproveSSHHostKey makes the pending key the trusted one: the explicit rotation. false: there
	// was none pending, or it is no longer the key the caller approved. The audit row is written in
	// the same transaction, so a key never becomes trusted without a record of who approved it.
	ApproveSSHHostKey(ctx context.Context, workspaceID, pendingKey string, now int64, audit AuditLog) (bool, error)
}

const sshWorkspaceCols = `workspace_id, membership_id, tenant_id, incarnation, started_at, host_key, pending_host_key, host_key_changed_at, host_key_verified, lease_until, hold_seen_until`

func scanSSHWorkspace(r interface{ Scan(...any) error }) (SSHWorkspace, error) {
	var w SSHWorkspace
	var verified int
	err := r.Scan(&w.WorkspaceID, &w.MembershipID, &w.TenantID, &w.Incarnation, &w.StartedAt,
		&w.HostKey, &w.PendingHostKey, &w.HostKeyChangedAt, &verified, &w.LeaseUntil, &w.HoldSeenUntil)
	w.HostKeyVerified = verified != 0
	return w, err
}

func (s *SQL) BeginSSHIncarnation(ctx context.Context, workspaceID, membershipID, tenantID, incarnation string, now int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The parent's lock, the one a delete takes first: either the Workspace is gone by the time
	// this is granted, or the delete waits for this to commit and then removes the row too.
	res, err := tx.ExecContext(ctx, `UPDATE workspace SET id=id WHERE id=?`, workspaceID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrSSHWorkspaceGone
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO ssh_workspace(workspace_id, membership_id, tenant_id, incarnation, started_at) VALUES(?, ?, ?, ?, ?)
		 ON CONFLICT(workspace_id) DO UPDATE SET incarnation=excluded.incarnation, started_at=excluded.started_at,
		   membership_id=excluded.membership_id, tenant_id=excluded.tenant_id, lease_until=0, hold_seen_until=0, host_key_verified=0`,
		workspaceID, membershipID, tenantID, incarnation, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) CloseSSHIncarnation(ctx context.Context, workspaceID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE ssh_workspace SET incarnation='' WHERE workspace_id=? AND incarnation<>''`, workspaceID)
	return err
}

func (s *SQL) CloseSSHIncarnationIf(ctx context.Context, workspaceID, incarnation string) error {
	if incarnation == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE ssh_workspace SET incarnation='' WHERE workspace_id=? AND incarnation=?`, workspaceID, incarnation)
	return err
}

func (s *SQL) GetSSHWorkspace(ctx context.Context, workspaceID string) (SSHWorkspace, bool, error) {
	w, err := scanSSHWorkspace(s.db.QueryRowContext(ctx,
		`SELECT `+sshWorkspaceCols+` FROM ssh_workspace WHERE workspace_id=?`, workspaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return SSHWorkspace{}, false, nil
	}
	return w, err == nil, err
}

// sshUnverifiedSQL is the rows still owed a host-key check; its WHERE is the partial index's, word
// for word, so the index serves it.
const sshUnverifiedSQL = `SELECT ` + sshWorkspaceCols + ` FROM ssh_workspace WHERE incarnation<>'' AND host_key_verified=0 ORDER BY workspace_id LIMIT 100`

func (s *SQL) ListSSHWorkspacesUnverified(ctx context.Context) ([]SSHWorkspace, error) {
	rows, err := s.db.QueryContext(ctx, ``+sshUnverifiedSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SSHWorkspace
	for rows.Next() {
		w, err := scanSSHWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *SQL) RecordSSHHostKey(ctx context.Context, workspaceID, incarnation, key string, now int64) (SSHHostKeyState, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SSHHostKeyHeld, err
	}
	defer tx.Rollback()
	// The row's lock first, and only a row that is on this incarnation: a late answer from an
	// earlier start, or one that comes after the Workspace was deleted, finds nothing to write.
	res, err := tx.ExecContext(ctx, `UPDATE ssh_workspace SET workspace_id=workspace_id WHERE workspace_id=? AND incarnation=? AND incarnation<>''`, workspaceID, incarnation)
	if err != nil {
		return SSHHostKeyHeld, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return SSHHostKeyHeld, err
	} else if n == 0 {
		return SSHHostKeyHeld, ErrSSHStaleIncarnation
	}
	var have, pending string
	if err = tx.QueryRowContext(ctx, `SELECT host_key, pending_host_key FROM ssh_workspace WHERE workspace_id=?`, workspaceID).Scan(&have, &pending); err != nil {
		return SSHHostKeyHeld, err
	}
	state := SSHHostKeyTrusted
	switch {
	case have == "":
		_, err = tx.ExecContext(ctx, `UPDATE ssh_workspace SET host_key=?, pending_host_key='', host_key_changed_at=? WHERE workspace_id=?`, key, now, workspaceID)
	case have == key:
		// Back to the trusted key: nothing is pending any more.
		if pending != "" {
			_, err = tx.ExecContext(ctx, `UPDATE ssh_workspace SET pending_host_key='' WHERE workspace_id=?`, workspaceID)
		}
	default:
		state = SSHHostKeyHeld
		if pending != key {
			_, err = tx.ExecContext(ctx, `UPDATE ssh_workspace SET pending_host_key=?, host_key_changed_at=? WHERE workspace_id=?`, key, now, workspaceID)
		}
	}
	if err != nil {
		return SSHHostKeyHeld, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE ssh_workspace SET host_key_verified=1 WHERE workspace_id=?`, workspaceID); err != nil {
		return SSHHostKeyHeld, err
	}
	return state, tx.Commit()
}

func (s *SQL) ApproveSSHHostKey(ctx context.Context, workspaceID, pendingKey string, now int64, audit AuditLog) (bool, error) {
	return s.auditedSSHChange(ctx, audit,
		`UPDATE ssh_workspace SET host_key=pending_host_key, pending_host_key='', host_key_changed_at=?
		 WHERE workspace_id=? AND pending_host_key<>'' AND pending_host_key=?`, now, workspaceID, pendingKey)
}

// auditedSSHChange runs one conditional update and, when it changed a row, writes audit with it.
// false: the condition did not hold, and nothing was written.
func (s *SQL) auditedSSHChange(ctx context.Context, audit AuditLog, update string, args ...any) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, ``+update, args...)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if err = insertAuditTx(ctx, tx, audit); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
