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
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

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
}

func teamsPermissionToDTO(p store.TeamsPermission, now time.Time) *teamsPermissionDTO {
	return &teamsPermissionDTO{ScheduleID: p.ScheduleID, Account: p.AccountName, TeamID: p.TeamID, ChannelID: p.ChannelID, RootID: p.RootID,
		Team: p.TeamName, Channel: p.ChannelName, PostsPerRun: p.PostsPerRun, RunSeconds: p.RunSeconds,
		EndsAt: time.Unix(p.EndsAt, 0).UTC().Format(time.RFC3339), Suspended: p.Suspended, Expired: now.Unix() >= p.EndsAt}
}

// teamsPermission (GET /api/schedules/{id}/teams-permission).
func (a scheduleAPI) teamsPermission(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	if _, aerr := a.getOwned(r, id, mv); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	p, ok, err := a.mgr.store.GetTeamsPermission(r.Context(), id, mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := teamsPermissionOut{}
	if ok {
		out.Permission = teamsPermissionToDTO(p, time.Now())
	}
	writeJSON(w, http.StatusOK, out)
}

// stopTeamsPermission (DELETE /api/schedules/{id}/teams-permission).
func (a scheduleAPI) stopTeamsPermission(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	if _, aerr := a.getOwned(r, id, mv); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if _, err := a.mgr.store.StopTeamsPermission(r.Context(), id, mv.MembershipID, mv.MembershipID); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, teamsPermissionOut{})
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

// restoredMarker is what deploy/compose/restore.sh leaves in the data directory: the database is a
// backup's, and a permission in it may have been stopped since.
const restoredMarker = ".af-restored"

// suspendTeamsAfterRestore runs before the scheduler starts. The marker goes only after the
// suspension, so a start that failed repeats it.
func suspendTeamsAfterRestore(ctx context.Context, st store.TeamsPermissionStore, dataDir string) error {
	marker := filepath.Join(dataDir, restoredMarker)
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
