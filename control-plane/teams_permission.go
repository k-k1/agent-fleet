package main

// Posts to Teams a member permits a schedule beforehand (ADR 0154 decision 8): the calls around the
// store, which makes every decision (internal/store/store_teams_permission.go).
//
//	scheduler ── opens the timed run just before it creates the session
//	Agent ── claims each post, sends it once, reports the outcome, and reports the end of the turn
//	member (Console) ── gives and stops the permission; a session has no route for either

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/datalayout"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// teamsPostSettler is the part of the store the scheduler's tick needs.
type teamsPostSettler interface {
	SettleTeamsPosts(ctx context.Context, now time.Time) error
}

type teamsRunEnder interface {
	EndTeamsRun(ctx context.Context, membershipID, scheduleID, slot, session, reason string, now time.Time) error
}

// endUnstartedTeamsRun closes the run of a fire that failed for good, so that nothing can post for it.
func (sc *scheduler) endUnstartedTeamsRun(ctx context.Context, sch store.Schedule, slot, now time.Time) {
	st, ok := sc.store.(teamsRunEnder)
	if !ok || sch.FireOrigin() != store.ScheduleOriginTimer {
		return
	}
	if err := st.EndTeamsRun(ctx, sch.MembershipID, sch.ID, store.TeamsSlot(slot), "", store.TeamsRunNotStarted, now); err != nil {
		log.Printf("scheduler: schedule %s: close its Teams run: %v", sch.ID, err)
	}
}

// teamsPermittedErr words the store's refusal to let the workspace move the time a permission is bound
// to: a session may neither run such a schedule nor bring its next run forward by resuming it.
func teamsPermittedErr(err error) *apiError {
	if errors.Is(err, store.ErrTeamsPermitted) {
		return &apiError{http.StatusConflict, "teams_permission",
			"this schedule may post to Teams by itself, so only the member can run or resume it, in the Console"}
	}
	return internalErr(err)
}

// teamsRunResultDTO is what came of a run's posting, in the schedule's history.
type teamsRunResultDTO struct {
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Posted  int    `json:"posted"`
	Unknown int    `json:"unknown"`
	Failed  int    `json:"failed"`
}

// teamsPermissionDTO is the permission as the member's Console shows it.
type teamsPermissionDTO struct {
	ScheduleID  string `json:"schedule_id"`
	Account     string `json:"account"`
	TeamID      string `json:"team_id"`
	ChannelID   string `json:"channel_id"`
	RootID      string `json:"root_id,omitempty"`
	Team        string `json:"team"`
	Channel     string `json:"channel"`
	PostsPerRun int    `json:"posts_per_run"`
	RunSeconds  int64  `json:"run_seconds"`
	EndsAt      string `json:"ends_at"`
	Suspended   string `json:"suspended,omitempty"`
	Expired     bool   `json:"expired,omitempty"`
}

type teamsPermissionOut struct {
	Permission *teamsPermissionDTO `json:"permission"`
	// Unavailable says why the member cannot give one now: teams_unattended_off or
	// teams_schedule_unfit, "" when they can.
	Unavailable string `json:"unavailable,omitempty"`
	// SelfAvailable: one for the member's own chat can be given, which has a tenant setting of its own.
	SelfAvailable bool `json:"self_available,omitempty"`
	// RunsPerWeek is how often the schedule fires in the coming week, for the most it can post.
	RunsPerWeek    int   `json:"runs_per_week"`
	MaxPostsPerRun int   `json:"max_posts_per_run"`
	MaxRunSeconds  int64 `json:"max_run_seconds"`
	MaxDays        int   `json:"max_days"`
}

// teamsPermissionAnswer is what the form needs beside the permission itself.
func (a scheduleAPI) teamsPermissionAnswer(ctx context.Context, sch store.Schedule, p *teamsPermissionDTO, now time.Time) (teamsPermissionOut, error) {
	out := teamsPermissionOut{Permission: p, RunsPerWeek: runsInWeek(sch, now),
		MaxPostsPerRun: store.TeamsMaxPostsPerRun, MaxRunSeconds: store.TeamsMaxRunSeconds, MaxDays: store.TeamsMaxDays}
	app, _, err := a.mgr.store.GetTenantGitOAuth(ctx, sch.TenantID, gitOAuthTeams)
	if err != nil {
		return out, err
	}
	channels, self := store.TeamsUnattendedAllowed(app), store.TeamsSelfAllowed(app)
	fits := store.TeamsScheduleFits(sch) && teamsRunKind(sch.AgentKind)
	switch {
	case !fits && (channels || self):
		out.Unavailable = teamsUnfit.code
	case !channels:
		out.Unavailable = "teams_unattended_off"
	}
	out.SelfAvailable = self && fits
	return out, nil
}

// runsInWeek counts the fires of the seven days after now, up to one a minute.
func runsInWeek(sch store.Schedule, now time.Time) int {
	end := now.Add(7 * 24 * time.Hour)
	n := 0
	next, err := initialNextRun(sch, now)
	if sch.SpecKind == "cron" {
		// A fire due right now belongs to the week behind, so that both ends are not counted.
		next, _, err = advanceNextRun(sch, now)
	}
	for err == nil && next != "" && n < 7*24*60 {
		t, perr := time.Parse(time.RFC3339, next)
		if perr != nil || t.After(end) {
			break
		}
		if n++; sch.SpecKind == "once" {
			break
		}
		next, _, err = advanceNextRun(sch, t)
	}
	return n
}

func teamsPermissionToDTO(p store.TeamsPermission, now time.Time) *teamsPermissionDTO {
	return &teamsPermissionDTO{ScheduleID: p.ScheduleID, Account: p.AccountName, TeamID: p.TeamID, ChannelID: p.ChannelID, RootID: p.RootID,
		Team: p.TeamName, Channel: p.ChannelName, PostsPerRun: p.PostsPerRun, RunSeconds: p.RunSeconds,
		EndsAt: time.Unix(p.EndsAt, 0).UTC().Format(time.RFC3339), Suspended: p.Suspended, Expired: now.Unix() >= p.EndsAt}
}

// teamsPermission (GET /api/schedules/{id}/teams-permission).
func (a scheduleAPI) teamsPermission(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	sch, aerr := a.getOwned(r, id, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	p, ok, err := a.mgr.store.GetTeamsPermission(r.Context(), id, mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	now := time.Now()
	var dto *teamsPermissionDTO
	if ok {
		dto = teamsPermissionToDTO(p, now)
	}
	out, err := a.teamsPermissionAnswer(r.Context(), sch, dto, now)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// teamsRunNote tells the agent that its run may post, where and how often. It names the destination by
// ids only: the names are text from Teams, which anybody there can write.
func teamsRunNote(p store.TeamsPermission) string {
	if p.Self() {
		return fmt.Sprintf("[agent-fleet] この定時実行の結果は、Microsoft Teams の本人のチャット（自分宛て）に送ることになっています。teams の send_to_self で、確認なしで %d 件まで送れます。"+
			"送ることが無いと判断したら、最後に nothing_to_post を呼んでください。どちらもしないと失敗として扱われます。この注記自体への返答は不要で、回答の言語も変えないでください。 / "+
			"The result of this scheduled run is expected in the member's own Microsoft Teams chat with themselves. Send it with send_to_self of the teams server, without a confirmation, at most %d time(s). "+
			"If you decide that there is nothing to send, call nothing_to_post at the end. A run that does neither counts as failed. No reply to this note is needed; keep your output language unchanged.",
			p.PostsPerRun, p.PostsPerRun)
	}
	where := "team " + p.TeamID + ", channel " + p.ChannelID
	jaHow, enHow := "post_message（自分の投稿への返信は reply_to_thread）", "post_message (reply_to_thread for replies under your own posts)"
	if p.RootID != "" {
		where += ", message " + p.RootID
		jaHow, enHow = "reply_to_thread", "reply_to_thread"
	}
	return fmt.Sprintf("[agent-fleet] この定時実行は、Microsoft Teams の決められた場所（%s）に、確認なしで %d 件まで投稿できます。投稿は teams の %s で行い、呼んだ時点で送信されます。"+
		"投稿することが無いと判断したら、最後に nothing_to_post を呼んでください。どちらもしないと失敗として扱われます。この注記自体への返答は不要で、回答の言語も変えないでください。 / "+
		"This scheduled run may post to one place in Microsoft Teams (%s) without a confirmation, at most %d time(s). Post with %s of the teams server; it is sent as soon as you call it. "+
		"If you decide that there is nothing to post, call nothing_to_post at the end. A run that does neither counts as failed. No reply to this note is needed; keep your output language unchanged.",
		where, p.PostsPerRun, jaHow, where, p.PostsPerRun, enHow)
}

// teamsRunKind says whether sessions of a schedule's kind can post without a card: the Agent has to
// tell which session called and when its turn ended (agents.FirstTurnAttributer in the Agent).
func teamsRunKind(kind string) bool {
	k := agentkinds.InjectKind(kind)
	return k == "claude" && agentkinds.InjectDriver(k) == ""
}

type teamsPermissionIn struct {
	// Generation is the version of the schedule the member saw, AccountID the account shown.
	Generation  int    `json:"generation"`
	AccountID   string `json:"account_id"`
	TeamID      string `json:"team_id"`
	ChannelID   string `json:"channel_id"`
	RootID      string `json:"root_id"`
	PostsPerRun int    `json:"posts_per_run"`
	RunSeconds  int64  `json:"run_seconds"`
	Days        int    `json:"days"`
}

// teamsDestination is the Agent's answer to GET /connections/teams/destination.
type teamsDestination struct {
	AccountID   string `json:"accountId"`
	Account     string `json:"account"`
	ClientID    string `json:"clientId"`
	DirectoryID string `json:"directoryId"`
	TeamID      string `json:"teamId"`
	ChannelID   string `json:"channelId"`
	RootID      string `json:"rootId"`
	Team        string `json:"team"`
	Channel     string `json:"channel"`
}

// lockTeams orders what changes a member's Teams account and what stores a permission for it. It is
// held over the calls to the workspace, which end with their request at the latest, and holds up
// nobody but that member. The result unlocks.
func (m *manager) lockTeams(membershipID string) func() {
	mu, _ := m.teamsLocks.LoadOrStore(membershipID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// teamsDisconnect is the sign-in's Disconnect around the relay to the Agent.
func (c config) teamsDisconnect(relay http.HandlerFunc) func(http.ResponseWriter, *http.Request, *resolved) {
	return func(w http.ResponseWriter, r *http.Request, res *resolved) {
		c.teams().Disconnect(w, r, signInWorkspace(res), relay)
	}
}

// teamsConfirm is the sign-in's Confirm around the relay to the Agent.
func (c config) teamsConfirm(relay http.HandlerFunc) func(http.ResponseWriter, *http.Request, *resolved) {
	return func(w http.ResponseWriter, r *http.Request, res *resolved) {
		c.teams().Confirm(w, r, signInWorkspace(res), func(w http.ResponseWriter, r *http.Request) int {
			sw := &statusWriter{ResponseWriter: w}
			relay(sw, r)
			return sw.code()
		})
	}
}

// giveTeamsPermission (PUT /api/schedules/{id}/teams-permission) is the member's permission. The
// Agent reads the destination again, so what is stored is what Microsoft says of the ids shown.
func (c config) giveTeamsPermission(a scheduleAPI) func(http.ResponseWriter, *http.Request, *resolved) {
	return func(w http.ResponseWriter, r *http.Request, res *resolved) {
		id := r.PathValue("id")
		sch, aerr := a.getOwned(r, id, res.mv)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		var in teamsPermissionIn
		if !teamsBody(w, r, &in) {
			return
		}
		switch {
		case !teamsPlaceRe.MatchString(in.TeamID) || !teamsPlaceRe.MatchString(in.ChannelID) || (in.RootID != "" && !teamsPlaceRe.MatchString(in.RootID)) || in.AccountID == "",
			(in.TeamID == store.TeamsSelfTeam) != (in.ChannelID == store.TeamsSelfChannel), in.ChannelID == store.TeamsSelfChannel && in.RootID != "",
			in.PostsPerRun < 1 || in.PostsPerRun > store.TeamsMaxPostsPerRun,
			in.RunSeconds < 60 || in.RunSeconds > store.TeamsMaxRunSeconds,
			in.Days < 1 || in.Days > store.TeamsMaxDays:
			aerr = &apiError{http.StatusBadRequest, "bad_request", "the permission is outside its limits"}
		case !store.TeamsScheduleFits(sch) || !teamsRunKind(sch.AgentKind):
			aerr = teamsUnfit
		}
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		defer c.mgr.lockTeams(res.mv.MembershipID)()
		q := url.Values{"team": {in.TeamID}, "channel": {in.ChannelID}}
		if in.RootID != "" {
			q.Set("message", in.RootID)
		}
		status, raw, err := agentsignin.Call(r.Context(), agentHTTPClient, res.rt, http.MethodGet, "/connections/teams/destination?"+q.Encode(), nil, nil)
		if err != nil {
			writeAPIErr(w, &apiError{http.StatusBadGateway, "workspace_unreachable", "workspace agent unreachable (is the workspace running?)"})
			return
		}
		var d teamsDestination
		if status != http.StatusOK {
			agentsignin.WriteError(w, status, raw)
			return
		}
		if json.Unmarshal(raw, &d) != nil || d.TeamID != in.TeamID || d.ChannelID != in.ChannelID || d.RootID != in.RootID {
			writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_error", "the workspace named another destination"})
			return
		}
		if d.AccountID != in.AccountID {
			writeAPIErr(w, &apiError{http.StatusConflict, "teams_account_changed", "another Teams account is connected than the one shown"})
			return
		}
		now := time.Now()
		p, err := a.mgr.store.GiveTeamsPermission(r.Context(), store.TeamsPermission{ScheduleID: id, MembershipID: res.mv.MembershipID,
			AccountID: d.AccountID, AccountName: d.Account, ClientID: d.ClientID, DirectoryID: d.DirectoryID,
			TeamID: d.TeamID, ChannelID: d.ChannelID, RootID: d.RootID, TeamName: d.Team, ChannelName: d.Channel,
			PostsPerRun: in.PostsPerRun, RunSeconds: in.RunSeconds, EndsAt: now.Add(time.Duration(in.Days) * 24 * time.Hour).Unix()}, in.Generation, now)
		switch {
		case errors.Is(err, store.ErrScheduleChanged):
			writeAPIErr(w, &apiError{http.StatusConflict, "schedule_changed", "the schedule changed since it was shown; look at it again"})
		case errors.Is(err, store.ErrTeamsScheduleUnfit):
			writeAPIErr(w, teamsUnfit)
		case errors.Is(err, store.ErrTeamsNotAllowed):
			writeAPIErr(w, &apiError{http.StatusForbidden, "teams_unattended_off", "a tenant administrator has to allow this destination for scheduled runs first"})
		case err != nil:
			writeAPIErr(w, internalErr(err))
		default:
			// The account may have changed since the destination was read.
			account, err := c.teams().KeepAccount(r.Context(), signInWorkspace(res))
			if err != nil {
				writeAPIErr(w, internalErr(err))
				return
			}
			if account != p.AccountID {
				writeAPIErr(w, &apiError{http.StatusConflict, "teams_account_changed", "another Teams account is connected than the one shown"})
				return
			}
			out, err := a.teamsPermissionAnswer(r.Context(), sch, teamsPermissionToDTO(p, now), now)
			if err != nil {
				writeAPIErr(w, internalErr(err))
				return
			}
			writeJSON(w, http.StatusOK, out)
		}
	}
}

var teamsUnfit = &apiError{http.StatusConflict, "teams_schedule_unfit",
	"only an approved schedule without a gate that starts a new Claude Code session each time can post by itself"}

// stopTeamsPermission (DELETE /api/schedules/{id}/teams-permission).
func (a scheduleAPI) stopTeamsPermission(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	sch, aerr := a.getOwned(r, id, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if _, err := a.mgr.store.StopTeamsPermission(r.Context(), id, mv.MembershipID, mv.MembershipID); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out, err := a.teamsPermissionAnswer(r.Context(), sch, nil, time.Now())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, out)
}

var (
	teamsPostIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,80}$`)
	// teamsReasonRe is the Agent's word for an outcome: a code, never a text of Microsoft's or of the post.
	teamsReasonRe = regexp.MustCompile(`^[a-z0-9_]{0,60}$`)
)

// teamsRunRef names a run: the schedule, its due time and the session the fire started.
type teamsRunRef struct {
	Schedule string `json:"schedule"`
	Slot     string `json:"slot"`
	Session  string `json:"session"`
}

func (n teamsRunRef) check() (slot string, _ *apiError) {
	t, err := time.Parse(time.RFC3339, n.Slot)
	if err != nil || n.Schedule == "" || n.Session == "" || len(n.Schedule) > 100 || len(n.Session) > 200 {
		return "", &apiError{http.StatusBadRequest, "bad_request", "schedule, session and an RFC 3339 slot are required"}
	}
	return store.TeamsSlot(t), nil
}

type teamsClaimIn struct {
	teamsRunRef
	ID      string `json:"id"`
	Account string `json:"account"`
	Team    string `json:"team"`
	Channel string `json:"channel"`
	Root    string `json:"root"`
}

// teamsClaimOut answers a claim and a report. Only state "go" allows the send, and only within
// StartWithinMs of the moment the Agent asked, by the Agent's own clock.
type teamsClaimOut struct {
	State         string `json:"state"`
	Reason        string `json:"reason,omitempty"`
	MessageID     string `json:"messageId,omitempty"`
	StartWithinMs int64  `json:"startWithinMs,omitempty"`
}

func teamsBody(w http.ResponseWriter, r *http.Request, into any) bool {
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(into); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return false
	}
	return true
}

// teamsClaim (POST /internal/teams/posts/claim) asks for one post without a card.
func (a gitOAuthBridgeAPI) teamsClaim(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in teamsClaimIn
	if !teamsBody(w, r, &in) {
		return
	}
	slot, aerr := in.check()
	if aerr == nil && (!teamsPostIDRe.MatchString(in.ID) || !teamsPlaceRe.MatchString(in.Team) || !teamsPlaceRe.MatchString(in.Channel) ||
		(in.Root != "" && !teamsPlaceRe.MatchString(in.Root))) {
		aerr = &apiError{http.StatusBadRequest, "bad_request", "id, team and channel are required"}
	}
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	ans, err := a.mgr.store.ClaimTeamsPost(r.Context(), store.TeamsClaim{ID: in.ID, MembershipID: mv.MembershipID,
		ScheduleID: in.Schedule, Slot: slot, Session: in.Session, AccountID: in.Account,
		TeamID: in.Team, ChannelID: in.Channel, RootID: in.Root}, time.Now())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := teamsClaimOut{State: ans.State, Reason: ans.Reason, MessageID: ans.MessageID}
	if ans.State == store.TeamsClaimGo {
		out.StartWithinMs = store.TeamsStartWithin.Milliseconds()
	}
	writeJSON(w, http.StatusOK, out)
}

type teamsReportIn struct {
	State     string `json:"state"`
	Reason    string `json:"reason"`
	MessageID string `json:"messageId"`
	Suspend   string `json:"suspend"`
}

// teamsReport (POST /internal/teams/posts/{id}/report) records what became of a claimed post.
func (a gitOAuthBridgeAPI) teamsReport(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in teamsReportIn
	if !teamsBody(w, r, &in) {
		return
	}
	okState := in.State == store.TeamsClaimPosted || in.State == store.TeamsClaimRefused || in.State == store.TeamsClaimUnknown
	okSuspend := in.Suspend == "" || in.Suspend == store.TeamsSuspendedNoAccess || in.Suspend == store.TeamsSuspendedGone
	if !okState || !okSuspend || !teamsReasonRe.MatchString(in.Reason) || (in.MessageID != "" && !teamsPlaceRe.MatchString(in.MessageID)) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "unknown outcome"})
		return
	}
	ans, found, err := a.mgr.store.ReportTeamsPost(r.Context(), mv.MembershipID, r.PathValue("id"),
		store.TeamsOutcome{State: in.State, Reason: in.Reason, MessageID: in.MessageID, Suspend: in.Suspend}, time.Now())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found {
		// The Agent reports a reply to a mention the same way.
		refused := in.State == store.TeamsClaimRefused
		if found, err = a.mgr.store.ReportTeamsReply(r.Context(), mv.MembershipID, r.PathValue("id"), refused); err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		if found {
			writeJSON(w, http.StatusOK, teamsClaimOut{State: in.State, Reason: in.Reason, MessageID: in.MessageID})
			return
		}
	}
	if !found {
		writeAPIErr(w, &apiError{http.StatusNotFound, "claim_not_found", "no such claim"})
		return
	}
	writeJSON(w, http.StatusOK, teamsClaimOut{State: ans.State, Reason: ans.Reason, MessageID: ans.MessageID})
}

type teamsRunOut struct {
	OK bool `json:"ok"`
}

// teamsNothing (POST /internal/teams/runs/nothing) records the agent's statement that the run has
// nothing to post. ok is false when the run is not open, or not this session's.
func (a gitOAuthBridgeAPI) teamsNothing(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in teamsRunRef
	if !teamsBody(w, r, &in) {
		return
	}
	slot, aerr := in.check()
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	ok, err := a.mgr.store.StateTeamsNothing(r.Context(), mv.MembershipID, in.Schedule, slot, in.Session, time.Now())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, teamsRunOut{OK: ok})
}

// teamsRunEnd (POST /internal/teams/runs/end) is the Agent's report that the turn of the run ended.
func (a gitOAuthBridgeAPI) teamsRunEnd(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in teamsRunRef
	if !teamsBody(w, r, &in) {
		return
	}
	slot, aerr := in.check()
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	err := a.mgr.store.EndTeamsRun(r.Context(), mv.MembershipID, in.Schedule, slot, in.Session, store.TeamsRunEnded, time.Now())
	if errors.Is(err, store.ErrTeamsRunUnbound) {
		writeAPIErr(w, &apiError{http.StatusConflict, "run_starting", "the session of this run is still being recorded; report again"})
		return
	}
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, teamsRunOut{OK: true})
}

// suspendTeamsAfterRestore runs before the scheduler starts. The marker goes only after the
// suspension, so a start that failed repeats it.
func suspendTeamsAfterRestore(ctx context.Context, st store.TeamsPermissionStore, dataRoot string) error {
	marker := filepath.Join(dataRoot, datalayout.RestoredMarker)
	if _, err := os.Stat(marker); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	n, err := st.SuspendAllTeamsPermissions(ctx, store.TeamsSuspendedRestored, time.Now())
	if err != nil {
		return err
	}
	log.Printf("restored database: suspended %d permissions to post to Teams until their members give them again", n)
	if err := os.Remove(marker); err != nil {
		// Not worth refusing to start: the next start suspends again, which is the careful side.
		log.Printf("WARN: remove %s: %v", marker, err)
	}
	return nil
}

// runSuspendTeamsPermissions is `control-plane suspend-teams-permissions`, the same step for a
// database restored some other way (a volume snapshot, a managed database). Run it before the
// Control Plane starts.
func runSuspendTeamsPermissions() {
	st, where, err := openRewrapStore()
	if err != nil {
		log.Printf("suspend-teams-permissions: open the metadata store: %v", err)
		os.Exit(2)
	}
	log.Printf("suspend-teams-permissions: %s", where)
	n, err := st.SuspendAllTeamsPermissions(context.Background(), store.TeamsSuspendedRestored, time.Now())
	st.Close()
	if err != nil {
		log.Printf("suspend-teams-permissions: %v", err)
		os.Exit(2)
	}
	log.Printf("suspended %d permissions to post to Teams until their members give them again", n)
}
