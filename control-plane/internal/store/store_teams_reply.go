package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Replies to mentions in a watched Teams channel that a member allowed beforehand, for one watch
// (ADR 0155 decision 4). As with a schedule's posts the Control Plane decides and the Agent sends.
// Which messages a notice held and whether its turn still runs is the Agent's word: only it sees them.
//
// Lock order: membership, the tenant's Teams app, permission, claim.

// Why a reply is not allowed, besides the reasons a schedule's post shares.
const (
	TeamsDenyAnswered = "answered" // every message was answered, or this notice's thread was
)

// TeamsRunWatchEnded: the watch the replies were allowed for is over.
const TeamsRunWatchEnded = "watch_ended"

// TeamsReplyPermission is what a member allowed for one watch. Its times are Unix seconds.
type TeamsReplyPermission struct {
	ID, MembershipID, TenantID       string
	Session, WatchID                 string
	AccountID, ClientID, DirectoryID string
	TeamID, ChannelID                string
	EndsAt, CreatedAt                int64
}

// TeamsReplyClaim is what the Agent asks before a reply without a card.
type TeamsReplyClaim struct {
	// ID is the Agent's own id of the reply.
	ID, MembershipID          string
	WatchID, Session          string
	AccountID                 string
	TeamID, ChannelID, RootID string
	// Notice names the notice whose turn this is, and Messages its mentions in the thread RootID.
	Notice   string
	Messages []string
}

// TeamsReplyStore keeps the permissions to reply and the messages that were answered under them.
type TeamsReplyStore interface {
	// AllowTeamsReplies stores p, for a watch that has one already in its place: what it answered
	// stays answered. ErrTeamsNotAllowed when the tenant does not allow posts without a confirmation.
	AllowTeamsReplies(ctx context.Context, p TeamsReplyPermission, now time.Time) error
	// KeepTeamsReplies ends the member's permissions but those of watches, and answers which of these
	// still have one.
	KeepTeamsReplies(ctx context.Context, membershipID string, watches []string, now time.Time) ([]string, error)
	// ClaimTeamsReply decides on one reply. TeamsClaimGo allows one send.
	ClaimTeamsReply(ctx context.Context, c TeamsReplyClaim, now time.Time) (TeamsClaimAnswer, error)
	// ReportTeamsReply is the outcome of a claim. unsent frees its messages for another reply.
	ReportTeamsReply(ctx context.Context, membershipID, id string, unsent bool) (found bool, err error)
}

const teamsReplyCols = `SELECT id, membership_id, tenant_id, session, watch_id, account_id, client_id, directory_id,
	team_id, channel_id, ends_at, created_at FROM teams_reply_permission`

func listTeamsReplies(ctx context.Context, tx *sqlTx, where string, args ...any) ([]TeamsReplyPermission, error) {
	rows, err := tx.QueryContext(ctx, teamsReplyCols+` WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TeamsReplyPermission
	for rows.Next() {
		var p TeamsReplyPermission
		if err := rows.Scan(&p.ID, &p.MembershipID, &p.TenantID, &p.Session, &p.WatchID, &p.AccountID, &p.ClientID, &p.DirectoryID,
			&p.TeamID, &p.ChannelID, &p.EndsAt, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func auditTeamsReply(ctx context.Context, tx *sqlTx, p TeamsReplyPermission, actorKind, actorID, action, detail string) error {
	return insertAuditRow(ctx, tx, AuditLog{ID: NewID(), TenantID: p.TenantID, ActorKind: actorKind, ActorID: actorID,
		Action: action, Target: p.Session, Detail: "permission=" + p.ID + " watch=" + p.WatchID + detail, HTTPStatus: 200, At: NowTS()})
}

// deleteTeamsReplies ends the permissions a condition names, with an audit row each.
func deleteTeamsReplies(ctx context.Context, tx *sqlTx, where string, args []any, reason, actorKind, actorID string) error {
	perms, err := listTeamsReplies(ctx, tx, where, args...)
	if err != nil {
		return err
	}
	for _, p := range perms {
		gone, err := affected(tx.ExecContext(ctx, `DELETE FROM teams_reply_permission WHERE id=?`, p.ID))
		if err != nil {
			return err
		}
		if !gone {
			continue
		}
		if err := auditTeamsReply(ctx, tx, p, actorKind, actorID, "teams.replies_end", " reason="+reason); err != nil {
			return err
		}
	}
	return nil
}

func (p TeamsReplyPermission) allowedBy(g TenantGitOAuth) bool {
	return TeamsUnattendedAllowed(g) && g.ClientID == p.ClientID && g.DirectoryID == p.DirectoryID
}

func (s *SQL) AllowTeamsReplies(ctx context.Context, p TeamsReplyPermission, now time.Time) error {
	// One hour of slack: the watch's end is counted by the Agent's clock.
	if p.Session == "" || p.WatchID == "" || p.AccountID == "" || p.TeamID == "" || p.ChannelID == "" || p.ChannelID == TeamsSelfChannel ||
		p.EndsAt <= now.Unix() || p.EndsAt > now.Add(TeamsMaxReplyDays*24*time.Hour+time.Hour).Unix() {
		return errors.New("store: a permission to reply outside its limits")
	}
	return s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		tenant, app, found, err := lockTeamsApp(ctx, tx, p.MembershipID)
		if err != nil {
			return err
		}
		if !found || !p.allowedBy(app) {
			return ErrTeamsNotAllowed
		}
		p.TenantID, p.ID = tenant, NewID()
		if err := tx.QueryRowContext(ctx, `INSERT INTO teams_reply_permission(id, membership_id, tenant_id, session, watch_id, account_id, client_id, directory_id,
			team_id, channel_id, ends_at, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(membership_id, watch_id) DO UPDATE SET session=excluded.session, account_id=excluded.account_id, client_id=excluded.client_id,
			  directory_id=excluded.directory_id, team_id=excluded.team_id, channel_id=excluded.channel_id, ends_at=excluded.ends_at
			RETURNING id`,
			p.ID, p.MembershipID, p.TenantID, p.Session, p.WatchID, p.AccountID, p.ClientID, p.DirectoryID,
			p.TeamID, p.ChannelID, p.EndsAt, now.Unix()).Scan(&p.ID); err != nil {
			return err
		}
		return auditTeamsReply(ctx, tx, p, "membership", p.MembershipID, "teams.replies_allow",
			fmt.Sprintf("%s until=%s", teamsPlace(p.TeamID, p.ChannelID, ""), time.Unix(p.EndsAt, 0).UTC().Format(time.RFC3339)))
	})
}

func (s *SQL) KeepTeamsReplies(ctx context.Context, membershipID string, watches []string, now time.Time) ([]string, error) {
	kept := []string{}
	err := s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		if err := lockMemberships(ctx, tx, []string{membershipID}); err != nil {
			return err
		}
		perms, err := listTeamsReplies(ctx, tx, "membership_id=?", membershipID)
		if err != nil {
			return err
		}
		for _, p := range perms {
			if slices.Contains(watches, p.WatchID) && now.Unix() < p.EndsAt {
				kept = append(kept, p.WatchID)
			} else if err := deleteTeamsReplies(ctx, tx, "id=?", []any{p.ID}, TeamsRunWatchEnded, "system", ""); err != nil {
				return err
			}
		}
		return nil
	})
	return kept, err
}

func (s *SQL) ClaimTeamsReply(ctx context.Context, c TeamsReplyClaim, now time.Time) (TeamsClaimAnswer, error) {
	if c.ID == "" || c.RootID == "" || c.Notice == "" || len(c.Messages) == 0 {
		return TeamsClaimAnswer{}, errors.New("store: a reply without an id, a thread, a notice or a message")
	}
	ans := TeamsClaimAnswer{State: TeamsClaimDenied, Reason: TeamsDenyNoPermission}
	err := s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		_, app, found, err := lockTeamsApp(ctx, tx, c.MembershipID)
		if err != nil || !found {
			return err
		}
		perms, err := listTeamsReplies(ctx, tx, "membership_id=? AND watch_id=?", c.MembershipID, c.WatchID)
		if err != nil || len(perms) == 0 {
			return err
		}
		p := perms[0]
		switch {
		case !p.allowedBy(app):
			ans.Reason = TeamsDenySwitchedOff
			return deleteTeamsReplies(ctx, tx, "id=?", []any{p.ID}, TeamsRunSwitchedOff, "system", "")
		case c.AccountID != p.AccountID:
			ans.Reason = TeamsDenyAccount
			return deleteTeamsReplies(ctx, tx, "id=?", []any{p.ID}, TeamsRunDisconnected, "system", "")
		case now.Unix() >= p.EndsAt:
			ans.Reason = TeamsDenyExpired
			return nil
		case c.Session != p.Session:
			return nil
		case c.TeamID != p.TeamID || c.ChannelID != p.ChannelID:
			ans.Reason = TeamsDenyDestination
			return nil
		}
		ans.Reason = TeamsDenyAnswered
		var same int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM teams_reply_claim WHERE permission_id=? AND notice=? AND root_id=?`, p.ID, c.Notice, c.RootID).Scan(&same); err != nil || same > 0 {
			return err
		}
		fresh := 0
		for _, m := range c.Messages {
			added, err := affected(tx.ExecContext(ctx, `INSERT INTO teams_reply_claim(permission_id, message_id, claim_id, notice, root_id, claimed_at)
				VALUES(?,?,?,?,?,?) ON CONFLICT(permission_id, message_id) DO NOTHING`, p.ID, m, c.ID, c.Notice, c.RootID, now.Unix()))
			if err != nil {
				return err
			}
			if added {
				fresh++
			}
		}
		if fresh == 0 {
			return nil
		}
		ans = TeamsClaimAnswer{State: TeamsClaimGo}
		return auditTeamsReply(ctx, tx, p, "membership", c.MembershipID, "teams.reply_unattended",
			fmt.Sprintf(" notice=%s claim=%s answers=%d%s", c.Notice, c.ID, fresh, teamsPlace(c.TeamID, c.ChannelID, c.RootID)))
	})
	if err != nil {
		return TeamsClaimAnswer{}, err
	}
	return ans, nil
}

func (s *SQL) ReportTeamsReply(ctx context.Context, membershipID, id string, unsent bool) (bool, error) {
	const mine = ` teams_reply_claim WHERE claim_id=? AND permission_id IN (SELECT id FROM teams_reply_permission WHERE membership_id=?)`
	if unsent {
		return affected(s.db.ExecContext(ctx, `DELETE FROM`+mine, id, membershipID))
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM`+mine, id, membershipID).Scan(&n)
	return n > 0, err
}
