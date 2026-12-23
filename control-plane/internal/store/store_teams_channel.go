package store

import (
	"context"
	"database/sql"
	"errors"
)

// TeamsChannel is the one change subscription an Entra app may have for a channel, shared by the
// tenant's members who watch it (ADR 0155 decision 2). Times are Unix seconds.
type TeamsChannel struct {
	ID, TenantID, ClientID, TeamID, ChannelID string
	// Seq counts what Microsoft reported about the channel. It never goes back.
	Seq int64
	// Generation moves when a maker starts and when one ends. The secret of a subscription belongs to one.
	Generation int64
	// MakerID is the membership whose Agent makes and renews the subscription until LeaseUntil.
	// The lease has to outlive the subscription: Microsoft refuses a second one for the channel, and
	// the next maker cannot touch the first one's.
	MakerID        string
	SubscriptionID string
	LeaseUntil     int64
	// RestUntil keeps MakerID, who gave up, from being asked again at once.
	RestUntil int64
}

// TeamsChannelRef names a channel.
type TeamsChannelRef struct{ TeamID, ChannelID string }

// TeamsChannelStore holds the shared channel subscriptions. It never holds a message or a token.
type TeamsChannelStore interface {
	// WatchTeamsChannels makes refs the whole set of channels membershipID watches until expiresAt,
	// and answers the row of each in the order given. The member becomes the maker of a channel
	// whose lease ran out before now, with a lease until leaseTo. Callers pass refs in one order,
	// so that two members cannot lock the same rows crosswise. More than max is ErrWatchLimit
	// and changes nothing.
	WatchTeamsChannels(ctx context.Context, membershipID, tenantID, clientID string, refs []TeamsChannelRef, now, expiresAt, leaseTo int64, max int) ([]TeamsChannel, error)
	GetTeamsChannel(ctx context.Context, id string) (TeamsChannel, bool, error)
	// HoldTeamsChannel extends the maker's lease, never shortens it, and records the subscription
	// unless that is "". A maker calls it before it asks Microsoft, so that a slow answer cannot
	// leave a subscription nobody has a lease for. A new subscription raises the count by one, because
	// what happened before it was there went unreported. false: the caller is not the maker any more.
	HoldTeamsChannel(ctx context.Context, id, membershipID, subscriptionID string, now, leaseUntil int64) (bool, error)
	// LeaveTeamsChannel ends the maker's lease at once, so it is only for a maker who knows that
	// Microsoft has no subscription of theirs. One who does not know lets the lease run out. The
	// maker is not asked again before restUntil.
	LeaveTeamsChannel(ctx context.Context, id, membershipID string, restUntil int64) (bool, error)
	// LapseTeamsChannel ends the lease on subscriptionID, which Microsoft removed.
	LapseTeamsChannel(ctx context.Context, id, subscriptionID string) error
	// RaiseTeamsChannel adds n to the count and returns the new one. ok is false when generation is
	// over, so what an earlier maker's secret vouched for changes nothing.
	RaiseTeamsChannel(ctx context.Context, id string, generation int64, n int) (seq int64, ok bool, err error)
	// TeamsChannelTargets are the running workspaces that watch the channel.
	TeamsChannelTargets(ctx context.Context, id string, now int64, limit int) ([]WatchTarget, error)
}

const teamsChannelCols = `id, tenant_id, client_id, team_id, channel_id, seq, generation, maker_id, subscription_id, lease_until, rest_until`

func scanTeamsChannel(row interface{ Scan(...any) error }) (TeamsChannel, error) {
	var c TeamsChannel
	err := row.Scan(&c.ID, &c.TenantID, &c.ClientID, &c.TeamID, &c.ChannelID, &c.Seq, &c.Generation, &c.MakerID, &c.SubscriptionID, &c.LeaseUntil, &c.RestUntil)
	return c, err
}

func (s *SQL) WatchTeamsChannels(ctx context.Context, membershipID, tenantID, clientID string, refs []TeamsChannelRef, now, expiresAt, leaseTo int64, max int) ([]TeamsChannel, error) {
	if len(refs) > max {
		return nil, ErrWatchLimit
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM teams_channel_watcher WHERE membership_id=? OR (expires_at<=? AND channel_ref IN
		 (SELECT id FROM teams_channel WHERE tenant_id=?))`, membershipID, now, tenantID); err != nil {
		return nil, err
	}
	out := make([]TeamsChannel, 0, len(refs))
	for _, ref := range refs {
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO teams_channel(id, tenant_id, client_id, team_id, channel_id, created_at) VALUES(?,?,?,?,?,?)
			 ON CONFLICT(tenant_id, client_id, team_id, channel_id) DO NOTHING`,
			NewID(), tenantID, clientID, ref.TeamID, ref.ChannelID, now); err != nil {
			return nil, err
		}
		where := ` WHERE tenant_id=? AND client_id=? AND team_id=? AND channel_id=?`
		key := []any{tenantID, clientID, ref.TeamID, ref.ChannelID}
		// One conditional write decides the maker, so two members who ask together cannot both be told
		// to subscribe: Microsoft refuses the second subscription of an app for a channel.
		if _, err = tx.ExecContext(ctx,
			`UPDATE teams_channel SET maker_id=?, generation=generation+1, subscription_id='', lease_until=?, rest_until=0`+where+
				` AND lease_until<=? AND (maker_id<>? OR rest_until<=?)`,
			append(append([]any{membershipID, leaseTo}, key...), now, membershipID, now)...); err != nil {
			return nil, err
		}
		c, err := scanTeamsChannel(tx.QueryRowContext(ctx, `SELECT `+teamsChannelCols+` FROM teams_channel`+where, key...))
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO teams_channel_watcher(channel_ref, membership_id, expires_at) VALUES(?,?,?)
			 ON CONFLICT(channel_ref, membership_id) DO UPDATE SET expires_at=excluded.expires_at`,
			c.ID, membershipID, expiresAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	// A channel nobody watches keeps its row while a subscription may still report to it.
	if _, err = tx.ExecContext(ctx,
		`DELETE FROM teams_channel WHERE tenant_id=? AND lease_until<=? AND NOT EXISTS
		 (SELECT 1 FROM teams_channel_watcher w WHERE w.channel_ref=teams_channel.id)`, tenantID, now); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

func (s *SQL) GetTeamsChannel(ctx context.Context, id string) (TeamsChannel, bool, error) {
	c, err := scanTeamsChannel(s.db.QueryRowContext(ctx, `SELECT `+teamsChannelCols+` FROM teams_channel WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return TeamsChannel{}, false, nil
	}
	return c, err == nil, err
}

func (s *SQL) HoldTeamsChannel(ctx context.Context, id, membershipID, subscriptionID string, now, leaseUntil int64) (bool, error) {
	return s.teamsChannelWrite(ctx,
		`UPDATE teams_channel SET seq=seq+CASE WHEN ?<>'' AND ?<>subscription_id THEN 1 ELSE 0 END, subscription_id=CASE WHEN ?='' THEN subscription_id ELSE ? END,
		 lease_until=CASE WHEN lease_until>? THEN lease_until ELSE ? END WHERE id=? AND maker_id=? AND lease_until>?`,
		subscriptionID, subscriptionID, subscriptionID, subscriptionID, leaseUntil, leaseUntil, id, membershipID, now)
}

func (s *SQL) LeaveTeamsChannel(ctx context.Context, id, membershipID string, restUntil int64) (bool, error) {
	return s.teamsChannelWrite(ctx,
		`UPDATE teams_channel SET subscription_id='', generation=generation+1, lease_until=0, rest_until=? WHERE id=? AND maker_id=?`,
		restUntil, id, membershipID)
}

func (s *SQL) LapseTeamsChannel(ctx context.Context, id, subscriptionID string) error {
	_, err := s.teamsChannelWrite(ctx,
		`UPDATE teams_channel SET subscription_id='', generation=generation+1, lease_until=0 WHERE id=? AND subscription_id=? AND subscription_id<>''`,
		id, subscriptionID)
	return err
}

func (s *SQL) teamsChannelWrite(ctx context.Context, q string, args ...any) (bool, error) {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *SQL) RaiseTeamsChannel(ctx context.Context, id string, generation int64, n int) (seq int64, ok bool, _ error) {
	err := s.db.QueryRowContext(ctx, `UPDATE teams_channel SET seq=seq+? WHERE id=? AND generation=? RETURNING seq`, n, id, generation).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return seq, err == nil, err
}

func (s *SQL) TeamsChannelTargets(ctx context.Context, id string, now int64, limit int) ([]WatchTarget, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT w.membership_id, w.id FROM teams_channel_watcher cw
		 JOIN teams_channel c ON c.id=cw.channel_ref
		 JOIN membership m ON m.id=cw.membership_id AND m.status='active'
		 JOIN workspace w ON w.membership_id=cw.membership_id AND w.tenant_id=c.tenant_id
		 WHERE cw.channel_ref=? AND cw.expires_at>? AND w.state='running' ORDER BY w.id LIMIT ?`, id, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WatchTarget
	for rows.Next() {
		var t WatchTarget
		if err := rows.Scan(&t.MembershipID, &t.WorkspaceID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
