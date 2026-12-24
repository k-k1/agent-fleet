package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Posts to Teams a member permits a schedule beforehand (ADR 0154 decision 8). The Control Plane
// decides, the Agent sends: every post is claimed here first, and nothing here ever sees its text.
//
// Lock order of every write: membership, the tenant's Teams app, schedule, permission, run, claim.
// The first three are taken with an UPDATE that changes nothing, which also makes SQLite take its
// write lock before the first read.

// teamsProvider and the scope groups are the tenant's settings of the Teams app
// (tenant_git_oauth.provider and scope_groups).
const (
	teamsProvider = "teams"
	// TeamsGroupPost lets sessions post, each post behind the member's card.
	TeamsGroupPost = "teams_post"
	// TeamsGroupUnattended lets a member permit a schedule's posts beforehand. It needs TeamsGroupPost.
	TeamsGroupUnattended = "teams_unattended"
	// TeamsGroupChats lets sessions read the member's chats and send to the member's own.
	TeamsGroupChats = "teams_chats"

	// TeamsSelfChannel is the member's chat with themselves as a destination, with TeamsSelfTeam in
	// the place of a team. A run can send there without a permission too: one for it makes the
	// outcome count, in the history and in a notification.
	TeamsSelfTeam, TeamsSelfChannel = "self", "48:notes"
)

// Limits of a permission.
const (
	TeamsMaxPostsPerRun = 5
	TeamsMaxRunSeconds  = 6 * 3600
	TeamsMaxDays        = 90
	// TeamsMaxReplyDays is the longest a watch lasts.
	TeamsMaxReplyDays = 30
)

// TeamsSettleAfter is when a claim nobody reported on is settled as unknown. It has to be longer than
// the Agent may take to start a send (TeamsStartWithin) plus the send itself (30 s).
const (
	TeamsSettleAfter = 2 * time.Minute
	TeamsStartWithin = 20 * time.Second
)

// Why a run no longer allows a post, or why the permission is gone.
const (
	TeamsRunEnded         = "ended"          // its turn ended
	TeamsRunTimeUp        = "time_up"        // the time it may post ran out
	TeamsRunPaused        = "paused"         // the schedule was paused
	TeamsRunNotStarted    = "not_started"    // the fire failed, so no session came of it
	TeamsRunStopped       = "stopped"        // the member stopped the permission
	TeamsRunDisconnected  = "disconnected"   // the member disconnected Teams or connected another account
	TeamsRunMemberRemoved = "member_removed" // the member was removed
	TeamsRunSwitchedOff   = "switched_off"   // a tenant setting was turned off, or the app replaced
	TeamsRunSuspended     = "suspended"      // the permission was suspended
	TeamsRunReplaced      = "replaced"       // the member gave the permission again
	// The schedule was deleted. Only the audit log keeps it: the runs go with the schedule.
	TeamsRunScheduleDeleted = "schedule_deleted"
)

// Why a permission is suspended until the member gives it again.
const (
	TeamsSuspendedEdited   = "edited"    // the schedule runs something else now
	TeamsSuspendedNoAccess = "no_access" // Microsoft refused for want of access
	TeamsSuspendedGone     = "gone"      // the channel or thread is gone
	TeamsSuspendedUnknown  = "unknown"   // two posts in a row ended as unknown
	TeamsSuspendedRestored = "restored"  // the database was restored from a backup
)

// Claim states. TeamsClaimGo is only ever an answer: the one call that may send.
const (
	TeamsClaimGo      = "go"
	TeamsClaimOpen    = "open"
	TeamsClaimPosted  = "posted"
	TeamsClaimRefused = "refused"
	TeamsClaimUnknown = "unknown"
	TeamsClaimDenied  = "denied"
)

// Why a claim is denied.
const (
	TeamsDenyNoPermission = "no_permission"
	TeamsDenySuspended    = "suspended"
	TeamsDenyExpired      = "expired"
	TeamsDenySwitchedOff  = "switched_off"
	TeamsDenyAccount      = "account"
	TeamsDenyRunClosed    = "run_closed"
	TeamsDenyDestination  = "destination"
	TeamsDenyCount        = "count"
	TeamsDenyBusy         = "busy"
)

// Notification kinds of the posts without a card.
const (
	NotifyTeamsPosted  = "teams-schedule-posted"
	NotifyTeamsProblem = "teams-schedule-problem"
)

// TeamsPermission is one schedule's permission. Its times are Unix seconds.
type TeamsPermission struct {
	ScheduleID string
	// ID names the permission for the replies under its own posts: giving a suspended one again for
	// the same destination keeps it, anything else is a new permission with none.
	ID string
	// Generation moves with every giving, so a run and a claim of an earlier one cannot touch it.
	Generation                int
	MembershipID, TenantID    string
	AccountID, AccountName    string
	ClientID, DirectoryID     string
	Shape                     string
	TeamID, ChannelID, RootID string
	TeamName, ChannelName     string
	PostsPerRun               int
	RunSeconds, EndsAt        int64
	Suspended                 string
	UnknownStreak             int
	CreatedAt, UpdatedAt      int64
}

const teamsPermissionCols = `SELECT schedule_id, id, generation, membership_id, tenant_id, account_id, account_name,
	client_id, directory_id, shape, team_id, channel_id, root_id, team_name, channel_name, posts_per_run,
	run_seconds, ends_at, suspended, unknown_streak, created_at, updated_at FROM teams_permission`

func scanTeamsPermission(row scanner) (TeamsPermission, error) {
	var p TeamsPermission
	err := row.Scan(&p.ScheduleID, &p.ID, &p.Generation, &p.MembershipID, &p.TenantID, &p.AccountID, &p.AccountName,
		&p.ClientID, &p.DirectoryID, &p.Shape, &p.TeamID, &p.ChannelID, &p.RootID, &p.TeamName, &p.ChannelName, &p.PostsPerRun,
		&p.RunSeconds, &p.EndsAt, &p.Suspended, &p.UnknownStreak, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

// TeamsClaim is what the Agent asks before a post without a card.
type TeamsClaim struct {
	// ID is the Agent's own id of the post.
	ID, MembershipID          string
	ScheduleID, Slot, Session string
	AccountID                 string
	TeamID, ChannelID, RootID string
}

// TeamsClaimAnswer says what became of a claim. Only TeamsClaimGo allows the send.
type TeamsClaimAnswer struct{ State, Reason, MessageID string }

// TeamsOutcome is the Agent's report on a claim it was allowed to send.
type TeamsOutcome struct {
	State, Reason, MessageID string
	// Suspend is TeamsSuspendedNoAccess or TeamsSuspendedGone when Microsoft's refusal means that no
	// later post can work either.
	Suspend string
}

// TeamsRunResult is what came of the posting of one run, derived from the run and its claims.
type TeamsRunResult struct {
	Slot string
	// State is running, posted, unknown (possibly posted), nothing (the agent said there was
	// nothing to post) or failed (Reason says why).
	State, Reason           string
	Posted, Unknown, Failed int
}

// Values of TeamsRunResult.State that are not a claim's.
const (
	TeamsResultRunning = "running"
	TeamsResultNothing = "nothing"
	TeamsResultFailed  = "failed"
)

var (
	// ErrTeamsScheduleUnfit: the schedule is not one that can have a permission.
	ErrTeamsScheduleUnfit = errors.New("store: the schedule cannot post to Teams by itself")
	// ErrTeamsRunUnbound: the run's session is not recorded yet, so nobody can tell whose end it is.
	ErrTeamsRunUnbound = errors.New("store: the session of the run is not recorded yet")
	// ErrTeamsNotAllowed: the tenant does not allow such posts, or its Teams app is another one.
	ErrTeamsNotAllowed = errors.New("store: the tenant does not allow posts without a confirmation")
)

// TeamsPermissionStore keeps the permissions, the runs they were opened for and the claims.
type TeamsPermissionStore interface {
	GetTeamsPermission(ctx context.Context, scheduleID, membershipID string) (TeamsPermission, bool, error)
	// GiveTeamsPermission creates the permission, or gives it again, for the version of the schedule
	// the member saw (generation). ErrScheduleChanged when it moved.
	GiveTeamsPermission(ctx context.Context, p TeamsPermission, generation int, now time.Time) (TeamsPermission, error)
	// StopTeamsPermission is the member's stop. stopped is false when there was none.
	StopTeamsPermission(ctx context.Context, scheduleID, membershipID, actorID string) (stopped bool, err error)
	// DropTeamsPermissions deletes the member's permissions, those to reply included, except those of
	// keepAccount when it is not empty.
	DropTeamsPermissions(ctx context.Context, membershipID, keepAccount, reason string) error
	// SuspendAllTeamsPermissions is the step after a restore: every permission of a schedule is
	// suspended, every open run and claim closed, and every permission to reply ended.
	SuspendAllTeamsPermissions(ctx context.Context, reason string, now time.Time) (int, error)
	// OpenTeamsRun opens the timed run of sch at slot, if the schedule has a permission and still
	// holds that booking. A run opened before answers as it is now, with no new posts and no more time.
	OpenTeamsRun(ctx context.Context, sch Schedule, slot string, now time.Time) (open bool, err error)
	// BindTeamsRun records the session that was created for the run. Nothing is claimed, stated or ended
	// for a run before that.
	BindTeamsRun(ctx context.Context, scheduleID, slot, session string) error
	// EndTeamsRun closes a run for reason. A run that ends with neither a post nor the agent's
	// statement files a notification. session is the one whose turn ended, and the run of another is
	// left alone; it is empty when the scheduler closes the run. ErrTeamsRunUnbound asks to try again.
	EndTeamsRun(ctx context.Context, membershipID, scheduleID, slot, session, reason string, now time.Time) error
	// StateTeamsNothing records the agent's statement that there is nothing to post.
	StateTeamsNothing(ctx context.Context, membershipID, scheduleID, slot, session string, now time.Time) (ok bool, err error)
	ClaimTeamsPost(ctx context.Context, c TeamsClaim, now time.Time) (TeamsClaimAnswer, error)
	ReportTeamsPost(ctx context.Context, membershipID, id string, out TeamsOutcome, now time.Time) (TeamsClaimAnswer, bool, error)
	// SettleTeamsPosts settles the claims nobody reported on and closes the runs whose time is up.
	SettleTeamsPosts(ctx context.Context, now time.Time) error
	ListTeamsRunResults(ctx context.Context, scheduleID, membershipID string) (map[string]TeamsRunResult, error)
}

// ScheduleShape is a digest of everything that decides what a fire of sc does, when and where, and its
// gate: what a member permits when they let the schedule post. A field added later has to be left out
// of the digest while it holds its default, or an update would suspend every permission.
func ScheduleShape(sc Schedule) string {
	b, _ := json.Marshal([]any{
		sc.Prompt, sc.SpecKind, sc.Spec, sc.TZ, sc.SpecLabel, sc.WakePolicy, sc.OverlapPolicy,
		sc.AgentKind, sc.Model, sc.Route, sc.RouteConnection, sc.Repo, sc.Worktree, sc.NewBranch,
		sc.SessionMode, sc.ReuseTarget, sc.Rotation, sc.MissingTargetPolicy,
		sc.Report, sc.StopAfterRun, sc.Silent, sc.DeliverTo, sc.GateKind, sc.GateSpec,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// TeamsScheduleFits says whether a schedule can have a permission: it runs at a time and starts a new
// session each time.
func TeamsScheduleFits(sc Schedule) bool {
	return (sc.SessionMode == "" || sc.SessionMode == "new") && sc.GateKind == "" && !sc.ApprovalPending && sc.ManagedKind != ScheduleKindLimitResume && sc.ManagedKind != ScheduleKindLimitResumeHeld
}

// TeamsUnattendedAllowed says whether the tenant's app lets scheduled runs post without a card.
func TeamsUnattendedAllowed(g TenantGitOAuth) bool {
	groups := strings.Split(g.ScopeGroups, ",")
	return g.ClientID != "" && slices.Contains(groups, TeamsGroupPost) && slices.Contains(groups, TeamsGroupUnattended)
}

// TeamsSelfAllowed says whether the tenant's app lets sessions send to the member's own chat.
func TeamsSelfAllowed(g TenantGitOAuth) bool {
	return g.ClientID != "" && slices.Contains(strings.Split(g.ScopeGroups, ","), TeamsGroupChats)
}

// Self says whether the permission is for the member's own chat.
func (p TeamsPermission) Self() bool { return p.ChannelID == TeamsSelfChannel }

// allowedBy says whether the tenant's app lets a run post where p says.
func (p TeamsPermission) allowedBy(g TenantGitOAuth) bool {
	if p.Self() {
		return TeamsSelfAllowed(g)
	}
	return TeamsUnattendedAllowed(g)
}

// teamsTx runs f in one transaction and hands its notifications on after the commit.
func (s *SQL) teamsTx(ctx context.Context, f func(tx *sqlTx, notify func(Notification) error) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var filed []Notification
	notify := func(n Notification) error {
		inserted, err := insertNotification(ctx, tx, n)
		if inserted {
			filed = append(filed, n)
		}
		return err
	}
	if err := f(tx, notify); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if s.onNotification != nil {
		for _, n := range filed {
			s.onNotification(n)
		}
	}
	return nil
}

// lockTeamsApp locks an active member and their tenant's Teams app, and reads the app. found is false
// when the member is not active; without an app, app is the zero value.
func lockTeamsApp(ctx context.Context, tx *sqlTx, membershipID string) (tenantID string, app TenantGitOAuth, found bool, err error) {
	if err = lockMemberships(ctx, tx, []string{membershipID}); err != nil {
		return
	}
	err = tx.QueryRowContext(ctx, `SELECT tenant_id FROM membership WHERE id=? AND status='active'`, membershipID).Scan(&tenantID)
	if err == sql.ErrNoRows {
		return "", app, false, nil
	}
	if err != nil {
		return
	}
	if _, err = tx.ExecContext(ctx, `UPDATE tenant_git_oauth SET provider=provider WHERE tenant_id=? AND provider=?`, tenantID, teamsProvider); err != nil {
		return
	}
	app, err = scanTenantGitOAuth(tx.QueryRowContext(ctx, tenantGitOAuthCols+` WHERE tenant_id=? AND provider=?`, tenantID, teamsProvider))
	if err == sql.ErrNoRows {
		return tenantID, TenantGitOAuth{}, true, nil
	}
	return tenantID, app, err == nil, err
}

// lockTeams takes the locks of a member's schedule and reads what they protect. found is false when
// the member is not active or the schedule is not theirs.
func lockTeams(ctx context.Context, tx *sqlTx, membershipID, scheduleID string) (sch Schedule, app TenantGitOAuth, found bool, err error) {
	if _, app, found, err = lockTeamsApp(ctx, tx, membershipID); err != nil || !found {
		return
	}
	if _, err = tx.ExecContext(ctx, `UPDATE schedule SET id=id WHERE id=? AND membership_id=?`, scheduleID, membershipID); err != nil {
		return
	}
	sch, err = scanSchedule(tx.QueryRowContext(ctx, scheduleCols+` WHERE id=? AND membership_id=?`, scheduleID, membershipID))
	if err == sql.ErrNoRows {
		return sch, app, false, nil
	}
	return sch, app, err == nil, err
}

func getTeamsPermission(ctx context.Context, q memoQuerier, scheduleID string) (TeamsPermission, bool, error) {
	p, err := scanTeamsPermission(q.QueryRowContext(ctx, teamsPermissionCols+` WHERE schedule_id=?`, scheduleID))
	if err == sql.ErrNoRows {
		return p, false, nil
	}
	return p, err == nil, err
}

func (s *SQL) GetTeamsPermission(ctx context.Context, scheduleID, membershipID string) (TeamsPermission, bool, error) {
	p, ok, err := getTeamsPermission(ctx, s.db, scheduleID)
	if err != nil || !ok || p.MembershipID != membershipID {
		return TeamsPermission{}, false, err
	}
	return p, true, nil
}

func auditTeams(ctx context.Context, tx *sqlTx, p TeamsPermission, actorKind, actorID, action, detail string) error {
	return insertAuditRow(ctx, tx, AuditLog{ID: NewID(), TenantID: p.TenantID, ActorKind: actorKind, ActorID: actorID,
		Action: action, Target: p.ScheduleID, Detail: detail, HTTPStatus: 200, At: NowTS()})
}

func teamsPlace(team, channel, root string) string {
	d := " team=" + team + " channel=" + channel
	if root != "" {
		d += " root=" + root
	}
	return d
}

func (s *SQL) GiveTeamsPermission(ctx context.Context, p TeamsPermission, generation int, now time.Time) (TeamsPermission, error) {
	if p.PostsPerRun < 1 || p.PostsPerRun > TeamsMaxPostsPerRun || p.RunSeconds < 60 || p.RunSeconds > TeamsMaxRunSeconds ||
		p.EndsAt <= now.Unix() || p.EndsAt > now.Add(TeamsMaxDays*24*time.Hour).Unix() ||
		p.AccountID == "" || p.TeamID == "" || p.ChannelID == "" || p.Self() != (p.TeamID == TeamsSelfTeam) || p.Self() && p.RootID != "" {
		return p, fmt.Errorf("store: a permission outside its limits")
	}
	err := s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		sch, app, found, err := lockTeams(ctx, tx, p.MembershipID, p.ScheduleID)
		switch {
		case err != nil:
			return err
		case !found || sch.Generation != generation:
			return ErrScheduleChanged
		case !TeamsScheduleFits(sch):
			return ErrTeamsScheduleUnfit
		case !p.allowedBy(app) || app.ClientID != p.ClientID || app.DirectoryID != p.DirectoryID:
			return ErrTeamsNotAllowed
		}
		old, had, err := getTeamsPermission(ctx, tx, p.ScheduleID)
		if err != nil {
			return err
		}
		p.TenantID, p.Shape, p.Suspended, p.UnknownStreak = sch.TenantID, ScheduleShape(sch), "", 0
		p.ID, p.Generation, p.CreatedAt, p.UpdatedAt = NewID(), 1, now.Unix(), now.Unix()
		if had {
			p.Generation = old.Generation + 1
			if old.AccountID == p.AccountID && old.TeamID == p.TeamID && old.ChannelID == p.ChannelID && old.RootID == p.RootID {
				p.ID, p.CreatedAt = old.ID, old.CreatedAt
			}
			if err := closeTeamsRuns(ctx, tx, "schedule_id=?", p.ScheduleID, TeamsRunReplaced); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM teams_permission WHERE schedule_id=?`, p.ScheduleID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO teams_permission(schedule_id, id, generation, membership_id, tenant_id, account_id, account_name,
			client_id, directory_id, shape, team_id, channel_id, root_id, team_name, channel_name, posts_per_run,
			run_seconds, ends_at, suspended, unknown_streak, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			p.ScheduleID, p.ID, p.Generation, p.MembershipID, p.TenantID, p.AccountID, p.AccountName,
			p.ClientID, p.DirectoryID, p.Shape, p.TeamID, p.ChannelID, p.RootID, p.TeamName, p.ChannelName, p.PostsPerRun,
			p.RunSeconds, p.EndsAt, p.Suspended, p.UnknownStreak, p.CreatedAt, p.UpdatedAt); err != nil {
			return err
		}
		return auditTeams(ctx, tx, p, "membership", p.MembershipID, "teams.permission_give", fmt.Sprintf("permission=%s/%d%s posts=%d run_seconds=%d until=%s",
			p.ID, p.Generation, teamsPlace(p.TeamID, p.ChannelID, p.RootID), p.PostsPerRun, p.RunSeconds, time.Unix(p.EndsAt, 0).UTC().Format(time.RFC3339)))
	})
	return p, err
}

// closeTeamsRuns closes the open runs a one-placeholder condition names. It files nothing: the
// caller's act is the reason, and the person knows it.
func closeTeamsRuns(ctx context.Context, tx *sqlTx, where, arg, reason string) error {
	_, err := tx.ExecContext(ctx, `UPDATE teams_permission_run SET closed_at=?, close_reason=? WHERE closed_at=0 AND `+where, time.Now().Unix(), reason, arg)
	return err
}

func deleteTeamsPermissions(ctx context.Context, tx *sqlTx, where, arg, reason, actorKind, actorID string) error {
	return deleteTeamsPermissionsWhere(ctx, tx, where, []any{arg}, reason, actorKind, actorID)
}

func deleteTeamsPermissionsWhere(ctx context.Context, tx *sqlTx, where string, args []any, reason, actorKind, actorID string) error {
	perms, err := listTeamsPermissions(ctx, tx, where, args...)
	if err != nil {
		return err
	}
	for _, p := range perms {
		gone, err := affected(tx.ExecContext(ctx, `DELETE FROM teams_permission WHERE schedule_id=? AND generation=?`, p.ScheduleID, p.Generation))
		if err != nil {
			return err
		}
		if !gone {
			continue // another transaction ended it and wrote its row
		}
		if err := closeTeamsRuns(ctx, tx, "schedule_id=?", p.ScheduleID, reason); err != nil {
			return err
		}
		if err := auditTeams(ctx, tx, p, actorKind, actorID, "teams.permission_end", fmt.Sprintf("permission=%s/%d reason=%s", p.ID, p.Generation, reason)); err != nil {
			return err
		}
	}
	return nil
}

func listTeamsPermissions(ctx context.Context, q memoQuerier, where string, args ...any) ([]TeamsPermission, error) {
	rows, err := q.QueryContext(ctx, teamsPermissionCols+` WHERE `+where+` ORDER BY schedule_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TeamsPermission
	for rows.Next() {
		p, err := scanTeamsPermission(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *SQL) StopTeamsPermission(ctx context.Context, scheduleID, membershipID, actorID string) (bool, error) {
	stopped := false
	err := s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		if _, _, found, err := lockTeams(ctx, tx, membershipID, scheduleID); err != nil || !found {
			return err
		}
		_, had, err := getTeamsPermission(ctx, tx, scheduleID)
		if err != nil || !had {
			return err
		}
		stopped = true
		return deleteTeamsPermissions(ctx, tx, "schedule_id=?", scheduleID, TeamsRunStopped, "user", actorID)
	})
	return stopped && err == nil, err
}

func (s *SQL) DropTeamsPermissions(ctx context.Context, membershipID, keepAccount, reason string) error {
	return s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		if err := lockMemberships(ctx, tx, []string{membershipID}); err != nil {
			return err
		}
		where, args := "membership_id=? AND account_id<>?", []any{membershipID, keepAccount}
		if err := deleteTeamsReplies(ctx, tx, where, args, reason, "membership", membershipID); err != nil {
			return err
		}
		return deleteTeamsPermissionsWhere(ctx, tx, where, args, reason, "membership", membershipID)
	})
}

// suspendTeamsPermission suspends p and closes its open run.
func suspendTeamsPermission(ctx context.Context, tx *sqlTx, p TeamsPermission, reason string) error {
	ok, err := affected(tx.ExecContext(ctx, `UPDATE teams_permission SET suspended=? WHERE schedule_id=? AND generation=? AND suspended=''`, reason, p.ScheduleID, p.Generation))
	if err != nil || !ok {
		return err
	}
	if err := closeTeamsRuns(ctx, tx, "schedule_id=?", p.ScheduleID, TeamsRunSuspended); err != nil {
		return err
	}
	return auditTeams(ctx, tx, p, "system", "", "teams.permission_suspend", fmt.Sprintf("permission=%s/%d reason=%s", p.ID, p.Generation, reason))
}

// suspendEditedTeamsPermission is called by the edit of a schedule, which holds its row.
func suspendEditedTeamsPermission(ctx context.Context, tx *sqlTx, sc Schedule) error {
	p, ok, err := getTeamsPermission(ctx, tx, sc.ID)
	if err != nil || !ok || p.Shape == ScheduleShape(sc) {
		return err
	}
	return suspendTeamsPermission(ctx, tx, p, TeamsSuspendedEdited)
}

func (s *SQL) SuspendAllTeamsPermissions(ctx context.Context, reason string, now time.Time) (int, error) {
	n := 0
	err := s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		perms, err := listTeamsPermissions(ctx, tx, "suspended=''")
		if err != nil {
			return err
		}
		for _, p := range perms {
			if err := suspendTeamsPermission(ctx, tx, p, reason); err != nil {
				return err
			}
		}
		n = len(perms)
		// A reply permission is not suspended but ended: its watch asks again, and which messages were
		// answered since the backup is not known.
		if err := deleteTeamsReplies(ctx, tx, "id<>?", []any{""}, reason, "system", ""); err != nil {
			return err
		}
		if err := closeTeamsRuns(ctx, tx, "schedule_id<>?", "", TeamsRunSuspended); err != nil {
			return err
		}
		// Claims too: the send of one is older than the restored state, so nobody will report on it.
		if _, err := tx.ExecContext(ctx, `UPDATE teams_permission_claim SET state=?, reason=?, settled_at=? WHERE state=?`,
			TeamsClaimUnknown, reason, now.Unix(), TeamsClaimOpen); err != nil {
			return err
		}
		return nil
	})
	return n, err
}

type teamsRun struct {
	ScheduleID, Slot, MembershipID string
	PermissionID                   string
	PermissionGeneration, PostsMax int
	ScheduleGeneration             int
	Session                        string
	ExpiresAt, ClosedAt            int64
	CloseReason                    string
	Nothing                        bool
	Denied                         string
}

const teamsRunCols = `SELECT schedule_id, slot, membership_id, permission_id, permission_generation, posts_max, schedule_generation, session,
	expires_at, closed_at, close_reason, no_post, denied FROM teams_permission_run`

func scanTeamsRun(row scanner) (teamsRun, error) {
	var r teamsRun
	var nothing int
	err := row.Scan(&r.ScheduleID, &r.Slot, &r.MembershipID, &r.PermissionID, &r.PermissionGeneration, &r.PostsMax, &r.ScheduleGeneration, &r.Session,
		&r.ExpiresAt, &r.ClosedAt, &r.CloseReason, &nothing, &r.Denied)
	r.Nothing = nothing != 0
	return r, err
}

func getTeamsRun(ctx context.Context, tx *sqlTx, scheduleID, slot string) (teamsRun, bool, error) {
	r, err := scanTeamsRun(tx.QueryRowContext(ctx, teamsRunCols+` WHERE schedule_id=? AND slot=?`, scheduleID, slot))
	if err == sql.ErrNoRows {
		return r, false, nil
	}
	return r, err == nil, err
}

func (r teamsRun) open(now time.Time) bool { return r.ClosedAt == 0 && now.Unix() < r.ExpiresAt }

// usableTeamsPermission says why p allows nothing now, or "". It suspends a permission whose schedule was edited by
// a Control Plane that knew nothing of permissions.
func usableTeamsPermission(ctx context.Context, tx *sqlTx, p TeamsPermission, sch Schedule, app TenantGitOAuth, now time.Time) (string, error) {
	switch {
	case !p.allowedBy(app) || app.ClientID != p.ClientID || app.DirectoryID != p.DirectoryID:
		return TeamsDenySwitchedOff, nil
	case p.Suspended != "":
		return TeamsDenySuspended, nil
	case p.Shape != ScheduleShape(sch) || !TeamsScheduleFits(sch):
		return TeamsDenySuspended, suspendTeamsPermission(ctx, tx, p, TeamsSuspendedEdited)
	case now.Unix() >= p.EndsAt:
		return TeamsDenyExpired, nil
	}
	return "", nil
}

func (s *SQL) OpenTeamsRun(ctx context.Context, read Schedule, slot string, now time.Time) (bool, error) {
	if read.FireOrigin() != ScheduleOriginTimer || !TeamsScheduleFits(read) {
		return false, nil
	}
	// Most schedules have none: no lock for them.
	if _, had, err := getTeamsPermission(ctx, s.db, read.ID); err != nil || !had {
		return false, err
	}
	open := false
	err := s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		sch, app, found, err := lockTeams(ctx, tx, read.MembershipID, read.ID)
		// The booking the fire was taken from: a pause, a run-now or another time since is not it.
		if err != nil || !found || sch.Arm() != read.Arm() || !sch.Enabled {
			return err
		}
		if r, had, err := getTeamsRun(ctx, tx, sch.ID, slot); err != nil || had {
			open = err == nil && r.open(now) && r.ScheduleGeneration == sch.Generation
			return err
		}
		p, had, err := getTeamsPermission(ctx, tx, sch.ID)
		if err != nil || !had {
			return err
		}
		if deny, err := usableTeamsPermission(ctx, tx, p, sch, app, now); err != nil || deny != "" {
			return err
		}
		if err := closeTeamsRuns(ctx, tx, "schedule_id=?", sch.ID, TeamsRunEnded); err != nil {
			return err
		}
		if err := pruneTeamsHistory(ctx, tx, p, now); err != nil {
			return err
		}
		open = true
		_, err = tx.ExecContext(ctx, `INSERT INTO teams_permission_run(schedule_id, slot, membership_id, permission_id, permission_generation, posts_max, schedule_generation, opened_at, expires_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, sch.ID, slot, sch.MembershipID, p.ID, p.Generation, p.PostsPerRun, sch.Generation, now.Unix(), min(now.Unix()+p.RunSeconds, p.EndsAt))
		return err
	})
	return open && err == nil, err
}

// pruneTeamsHistory drops what neither the schedule's history nor a reply under an own post needs.
func pruneTeamsHistory(ctx context.Context, tx *sqlTx, p TeamsPermission, now time.Time) error {
	before := now.Add(-TeamsMaxDays * 24 * time.Hour).Unix()
	if _, err := tx.ExecContext(ctx, `DELETE FROM teams_permission_claim WHERE schedule_id=? AND permission_id<>? AND state<>? AND claimed_at<?`,
		p.ScheduleID, p.ID, TeamsClaimOpen, before); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM teams_permission_run WHERE schedule_id=? AND closed_at<>0 AND opened_at<?`, p.ScheduleID, before)
	return err
}

func (s *SQL) BindTeamsRun(ctx context.Context, scheduleID, slot, session string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE teams_permission_run SET session=? WHERE schedule_id=? AND slot=? AND session=''`, session, scheduleID, slot)
	return err
}

// of says whether session is the one created for the run.
func (r teamsRun) of(session string) bool { return session != "" && r.Session == session }

func (s *SQL) StateTeamsNothing(ctx context.Context, membershipID, scheduleID, slot, session string, now time.Time) (bool, error) {
	ok := false
	err := s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		if _, _, found, err := lockTeams(ctx, tx, membershipID, scheduleID); err != nil || !found {
			return err
		}
		r, had, err := getTeamsRun(ctx, tx, scheduleID, slot)
		if err != nil || !had || !r.open(now) {
			return err
		}
		if !r.of(session) {
			return nil
		}
		ok = true
		_, err = tx.ExecContext(ctx, `UPDATE teams_permission_run SET no_post=1 WHERE schedule_id=? AND slot=?`, scheduleID, slot)
		return err
	})
	return ok && err == nil, err
}

func (s *SQL) ClaimTeamsPost(ctx context.Context, c TeamsClaim, now time.Time) (TeamsClaimAnswer, error) {
	ans := TeamsClaimAnswer{State: TeamsClaimDenied, Reason: TeamsDenyNoPermission}
	if c.ID == "" || c.TeamID == "" || c.ChannelID == "" {
		return ans, errors.New("store: a claim without an id or a destination")
	}
	err := s.teamsTx(ctx, func(tx *sqlTx, notify func(Notification) error) error {
		sch, app, found, err := lockTeams(ctx, tx, c.MembershipID, c.ScheduleID)
		if err != nil || !found {
			return err
		}
		// The same id again is a lost answer: it says what is recorded and allows nothing.
		if old, had, err := getTeamsClaim(ctx, tx, c.MembershipID, c.ID); err != nil || had {
			ans = TeamsClaimAnswer{State: old.State, Reason: old.Reason, MessageID: old.MessageID}
			return err
		}
		r, had, err := getTeamsRun(ctx, tx, c.ScheduleID, c.Slot)
		if err != nil || !had {
			return err
		}
		if r.Session == "" {
			if ans.Reason = TeamsDenyRunClosed; r.open(now) {
				ans.Reason = TeamsDenyBusy // the scheduler is about to record the session
			}
			return nil
		}
		if !r.of(c.Session) {
			return nil
		}
		reason, err := judgeTeamsClaim(ctx, tx, c, r, sch, app, now, notify)
		if err != nil {
			return err
		}
		ans.Reason = reason
		if reason == TeamsDenyBusy {
			return nil // worth another try, so not what the history should name
		}
		if reason != "" {
			_, err := tx.ExecContext(ctx, `UPDATE teams_permission_run SET denied=? WHERE schedule_id=? AND slot=?`, reason, c.ScheduleID, c.Slot)
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO teams_permission_claim(membership_id, id, schedule_id, slot, permission_id, permission_generation,
			team_id, channel_id, root_id, state, claimed_at, settle_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			c.MembershipID, c.ID, c.ScheduleID, c.Slot, r.PermissionID, r.PermissionGeneration,
			c.TeamID, c.ChannelID, c.RootID, TeamsClaimOpen, now.Unix(), now.Add(TeamsSettleAfter).Unix()); err != nil {
			return err
		}
		ans.State = TeamsClaimGo
		return insertAuditRow(ctx, tx, AuditLog{ID: NewID(), TenantID: sch.TenantID, ActorKind: "membership", ActorID: c.MembershipID,
			Action: "teams.post_unattended", Target: c.ScheduleID, HTTPStatus: 200, At: NowTS(),
			Detail: fmt.Sprintf("permission=%s/%d run=%s claim=%s%s", r.PermissionID, r.PermissionGeneration, c.Slot, c.ID, teamsPlace(c.TeamID, c.ChannelID, c.RootID))})
	})
	if err != nil {
		return TeamsClaimAnswer{}, err
	}
	return ans, nil
}

// judgeTeamsClaim says why the claim is denied, or "".
func judgeTeamsClaim(ctx context.Context, tx *sqlTx, c TeamsClaim, r teamsRun, sch Schedule, app TenantGitOAuth, now time.Time, notify func(Notification) error) (string, error) {
	// Its own time limit may have passed without a sweep; that also may suspend the permission.
	if err := settleTeamsClaims(ctx, tx, sch, now, notify); err != nil {
		return "", err
	}
	p, had, err := getTeamsPermission(ctx, tx, c.ScheduleID)
	if err != nil {
		return "", err
	}
	if !had {
		return TeamsDenyNoPermission, nil
	}
	if deny, err := usableTeamsPermission(ctx, tx, p, sch, app, now); err != nil || deny != "" {
		return deny, err
	}
	// Read again: the settling above may have closed it.
	if r, _, err = getTeamsRun(ctx, tx, c.ScheduleID, c.Slot); err != nil {
		return "", err
	}
	if !r.open(now) || r.PermissionID != p.ID || r.PermissionGeneration != p.Generation {
		return TeamsDenyRunClosed, nil
	}
	if r.ScheduleGeneration != sch.Generation {
		// Paused, resumed or edited by a Control Plane that knew nothing of runs.
		return TeamsDenyRunClosed, closeTeamsRuns(ctx, tx, "schedule_id=?", c.ScheduleID, TeamsRunPaused)
	}
	if c.AccountID != p.AccountID {
		return TeamsDenyAccount, deleteTeamsPermissions(ctx, tx, "schedule_id=?", p.ScheduleID, TeamsRunDisconnected, "system", "")
	}
	if c.TeamID != p.TeamID || c.ChannelID != p.ChannelID || (p.RootID != "" && c.RootID != p.RootID) {
		return TeamsDenyDestination, nil
	}
	if c.RootID != "" && p.RootID == "" {
		var own int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM teams_permission_claim WHERE schedule_id=? AND permission_id=? AND team_id=? AND channel_id=? AND root_id='' AND message_id=? AND state=?`,
			c.ScheduleID, p.ID, c.TeamID, c.ChannelID, c.RootID, TeamsClaimPosted).Scan(&own); err != nil {
			return "", err
		}
		if own == 0 {
			return TeamsDenyDestination, nil
		}
	}
	var open, count int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN state=? THEN 1 ELSE 0 END),0), COALESCE(SUM(CASE WHEN slot=? THEN 1 ELSE 0 END),0)
		FROM teams_permission_claim WHERE schedule_id=?`, TeamsClaimOpen, c.Slot, c.ScheduleID).Scan(&open, &count); err != nil {
		return "", err
	}
	switch {
	case open > 0:
		return TeamsDenyBusy, nil
	case count >= r.PostsMax:
		return TeamsDenyCount, nil
	}
	return "", nil
}

type teamsClaimRow struct {
	ID, ScheduleID, Slot, MembershipID string
	PermissionID                       string
	PermissionGeneration               int
	TeamID, ChannelID, RootID          string
	State, Reason, MessageID           string
	SettleAt                           int64
}

const teamsClaimCols = `SELECT id, schedule_id, slot, membership_id, permission_id, permission_generation, team_id, channel_id,
	root_id, state, reason, message_id, settle_at FROM teams_permission_claim`

func scanTeamsClaim(row scanner) (teamsClaimRow, error) {
	var c teamsClaimRow
	err := row.Scan(&c.ID, &c.ScheduleID, &c.Slot, &c.MembershipID, &c.PermissionID, &c.PermissionGeneration, &c.TeamID, &c.ChannelID,
		&c.RootID, &c.State, &c.Reason, &c.MessageID, &c.SettleAt)
	return c, err
}

func getTeamsClaim(ctx context.Context, q memoQuerier, membershipID, id string) (teamsClaimRow, bool, error) {
	c, err := scanTeamsClaim(q.QueryRowContext(ctx, teamsClaimCols+` WHERE membership_id=? AND id=?`, membershipID, id))
	if err == sql.ErrNoRows {
		return c, false, nil
	}
	return c, err == nil, err
}

// settleTeamsClaim writes the end of an open claim: the state, what it means for the permission it was
// made under, and the notification.
func settleTeamsClaim(ctx context.Context, tx *sqlTx, sch Schedule, c teamsClaimRow, out TeamsOutcome, now time.Time, notify func(Notification) error) error {
	if _, err := tx.ExecContext(ctx, `UPDATE teams_permission_claim SET state=?, reason=?, message_id=?, settled_at=? WHERE membership_id=? AND id=? AND state=?`,
		out.State, out.Reason, out.MessageID, now.Unix(), c.MembershipID, c.ID, TeamsClaimOpen); err != nil {
		return err
	}
	suspended := ""
	p, had, err := getTeamsPermission(ctx, tx, c.ScheduleID)
	if err != nil {
		return err
	}
	if had && p.ID == c.PermissionID && p.Generation == c.PermissionGeneration {
		streak := 0
		if out.State == TeamsClaimUnknown {
			streak = p.UnknownStreak + 1
		}
		if _, err := tx.ExecContext(ctx, `UPDATE teams_permission SET unknown_streak=? WHERE schedule_id=? AND generation=?`, streak, p.ScheduleID, p.Generation); err != nil {
			return err
		}
		switch {
		case streak >= 2:
			suspended = TeamsSuspendedUnknown
		case out.State == TeamsClaimRefused:
			suspended = out.Suspend
		}
		if suspended != "" && p.Suspended == "" {
			if err := suspendTeamsPermission(ctx, tx, p, suspended); err != nil {
				return err
			}
		}
	}
	kind := NotifyTeamsProblem
	if out.State == TeamsClaimPosted {
		kind = NotifyTeamsPosted
	}
	return notify(teamsNotification(sch, kind, "claim-"+c.ID, c.Slot, map[string]string{
		"state": out.State, "reason": out.Reason, "suspended": suspended, "team": c.TeamID, "channel": c.ChannelID, "root": c.RootID,
	}, now))
}

func teamsNotification(sch Schedule, kind, event, slot string, payload map[string]string, now time.Time) Notification {
	payload["schedule_id"], payload["slot"] = sch.ID, slot
	for k, v := range payload {
		if v == "" {
			delete(payload, k)
		}
	}
	b, _ := json.Marshal(payload)
	name := sch.SpecLabel
	if name == "" {
		name = sch.ID
	}
	return Notification{EventID: "teams-" + event, MembershipID: sch.MembershipID, Kind: kind, TargetType: "schedule", TargetID: sch.ID,
		TargetKind: sch.AgentKind, DisplayName: name, Payload: string(b), CreatedAt: now.UTC().Format(time.RFC3339)}
}

func (s *SQL) ReportTeamsPost(ctx context.Context, membershipID, id string, out TeamsOutcome, now time.Time) (TeamsClaimAnswer, bool, error) {
	if out.State != TeamsClaimPosted && out.State != TeamsClaimRefused && out.State != TeamsClaimUnknown {
		return TeamsClaimAnswer{}, false, errors.New("store: unknown outcome of a post")
	}
	if out.Suspend != "" && out.Suspend != TeamsSuspendedNoAccess && out.Suspend != TeamsSuspendedGone {
		return TeamsClaimAnswer{}, false, errors.New("store: unknown reason to suspend")
	}
	c, had, err := getTeamsClaim(ctx, s.db, membershipID, id)
	if err != nil || !had {
		return TeamsClaimAnswer{}, false, err
	}
	ans, found := TeamsClaimAnswer{}, false
	err = s.teamsTx(ctx, func(tx *sqlTx, notify func(Notification) error) error {
		sch, _, ok, err := lockTeams(ctx, tx, membershipID, c.ScheduleID)
		if err != nil || !ok {
			return err
		}
		if c, found, err = getTeamsClaim(ctx, tx, membershipID, id); err != nil || !found {
			return err
		}
		ans = TeamsClaimAnswer{State: c.State, Reason: c.Reason, MessageID: c.MessageID}
		switch {
		case c.State == TeamsClaimOpen:
			err = settleTeamsClaim(ctx, tx, sch, c, out, now, notify)
		case c.State == TeamsClaimUnknown && out.State != TeamsClaimUnknown:
			// Late: the history learns what happened, the permission does not change.
			_, err = tx.ExecContext(ctx, `UPDATE teams_permission_claim SET state=?, reason=?, message_id=?, settled_at=? WHERE membership_id=? AND id=?`,
				out.State, out.Reason, out.MessageID, now.Unix(), membershipID, id)
		default:
			return nil
		}
		ans = TeamsClaimAnswer{State: out.State, Reason: out.Reason, MessageID: out.MessageID}
		return err
	})
	return ans, found && err == nil, err
}

// settleTeamsClaims settles the schedule's claims whose time to report is over.
func settleTeamsClaims(ctx context.Context, tx *sqlTx, sch Schedule, now time.Time, notify func(Notification) error) error {
	// At most one is open (teams_permission_claim_open).
	c, err := scanTeamsClaim(tx.QueryRowContext(ctx, teamsClaimCols+` WHERE schedule_id=? AND state=? AND settle_at<=?`, sch.ID, TeamsClaimOpen, now.Unix()))
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return settleTeamsClaim(ctx, tx, sch, c, TeamsOutcome{State: TeamsClaimUnknown, Reason: "no_report"}, now, notify)
}

func (s *SQL) EndTeamsRun(ctx context.Context, membershipID, scheduleID, slot, session, reason string, now time.Time) error {
	return s.teamsTx(ctx, func(tx *sqlTx, notify func(Notification) error) error {
		sch, _, found, err := lockTeams(ctx, tx, membershipID, scheduleID)
		if err != nil || !found {
			return err
		}
		if session != "" {
			r, had, err := getTeamsRun(ctx, tx, scheduleID, slot)
			if err != nil || !had {
				return err
			}
			if r.Session == "" && r.open(now) {
				return ErrTeamsRunUnbound
			}
			if !r.of(session) {
				return nil
			}
		}
		return endTeamsRun(ctx, tx, sch, slot, reason, now, notify)
	})
}

func endTeamsRun(ctx context.Context, tx *sqlTx, sch Schedule, slot, reason string, now time.Time, notify func(Notification) error) error {
	closed, err := affected(tx.ExecContext(ctx, `UPDATE teams_permission_run SET closed_at=?, close_reason=? WHERE schedule_id=? AND slot=? AND closed_at=0`,
		now.Unix(), reason, sch.ID, slot))
	if err != nil || !closed || reason == TeamsRunNotStarted {
		// A fire that failed has a notification of its own.
		return err
	}
	r, _, err := getTeamsRun(ctx, tx, sch.ID, slot)
	if err != nil || r.Nothing {
		return err
	}
	var claims int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM teams_permission_claim WHERE schedule_id=? AND slot=?`, sch.ID, slot).Scan(&claims); err != nil || claims > 0 {
		return err
	}
	why := r.Denied
	if why == "" {
		why = "no_post"
	}
	return notify(teamsNotification(sch, NotifyTeamsProblem, "run-"+sch.ID+"-"+slot, slot, map[string]string{"state": TeamsResultFailed, "reason": why}, now))
}

func (s *SQL) SettleTeamsPosts(ctx context.Context, now time.Time) error {
	type due struct{ scheduleID, membershipID, slot string }
	rows, err := s.db.QueryContext(ctx, `SELECT schedule_id, membership_id, '' FROM teams_permission_claim WHERE state=? AND settle_at<=?
		UNION SELECT schedule_id, membership_id, slot FROM teams_permission_run WHERE closed_at=0 AND expires_at<=?`, TeamsClaimOpen, now.Unix(), now.Unix())
	if err != nil {
		return err
	}
	var all []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.scheduleID, &d.membershipID, &d.slot); err != nil {
			rows.Close()
			return err
		}
		all = append(all, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, d := range all {
		errs = append(errs, s.teamsTx(ctx, func(tx *sqlTx, notify func(Notification) error) error {
			sch, _, found, err := lockTeams(ctx, tx, d.membershipID, d.scheduleID)
			if err != nil {
				return err
			}
			if !found {
				// The member is not active: nobody is told, but nothing stays open either.
				_, err := tx.ExecContext(ctx, `UPDATE teams_permission_claim SET state=?, reason='no_report', settled_at=? WHERE schedule_id=? AND state=? AND settle_at<=?`,
					TeamsClaimUnknown, now.Unix(), d.scheduleID, TeamsClaimOpen, now.Unix())
				if err != nil {
					return err
				}
				return closeTeamsRuns(ctx, tx, "schedule_id=?", d.scheduleID, TeamsRunMemberRemoved)
			}
			if d.slot == "" {
				return settleTeamsClaims(ctx, tx, sch, now, notify)
			}
			return endTeamsRun(ctx, tx, sch, d.slot, TeamsRunTimeUp, now, notify)
		}))
	}
	return errors.Join(errs...)
}

func (s *SQL) ListTeamsRunResults(ctx context.Context, scheduleID, membershipID string) (map[string]TeamsRunResult, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.slot, r.closed_at, r.close_reason, r.no_post, r.denied, COALESCE(c.state,''), COALESCE(c.reason,'')
		FROM teams_permission_run r LEFT JOIN teams_permission_claim c ON c.schedule_id=r.schedule_id AND c.slot=r.slot
		WHERE r.schedule_id=? AND r.membership_id=? ORDER BY r.slot, c.claimed_at, c.id`, scheduleID, membershipID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type acc struct {
		TeamsRunResult
		closed, nothing, open bool
		denied, closeReason   string
	}
	runs := map[string]*acc{}
	for rows.Next() {
		var slot, closeReason, denied, state, reason string
		var closedAt int64
		var nothing int
		if err := rows.Scan(&slot, &closedAt, &closeReason, &nothing, &denied, &state, &reason); err != nil {
			return nil, err
		}
		a := runs[slot]
		if a == nil {
			a = &acc{TeamsRunResult: TeamsRunResult{Slot: slot}, closed: closedAt != 0, nothing: nothing != 0, denied: denied, closeReason: closeReason}
			runs[slot] = a
		}
		switch state {
		case TeamsClaimOpen:
			a.open = true
		case TeamsClaimPosted:
			a.Posted++
		case TeamsClaimUnknown:
			a.Unknown++
		case TeamsClaimRefused:
			a.Failed++
			a.Reason = reason
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]TeamsRunResult, len(runs))
	for slot, a := range runs {
		// A denial beside a post is a failed post too, and stays visible.
		if a.denied != "" {
			a.Failed++
			if a.Reason == "" {
				a.Reason = a.denied
			}
		}
		switch {
		case a.open || !a.closed:
			a.State = TeamsResultRunning
		case a.Unknown > 0:
			a.State = TeamsClaimUnknown
		case a.Posted > 0:
			a.State = TeamsClaimPosted
		case a.Failed > 0:
			a.State = TeamsResultFailed
		case a.nothing:
			a.State = TeamsResultNothing
		default:
			a.State, a.Reason = TeamsResultFailed, "no_post"
			if a.closeReason != TeamsRunEnded {
				a.Reason = a.closeReason
			}
		}
		out[slot] = a.TeamsRunResult
	}
	return out, nil
}

// TeamsSlot is the due time of a run as its key.
func TeamsSlot(t time.Time) string { return t.UTC().Format(time.RFC3339) }
