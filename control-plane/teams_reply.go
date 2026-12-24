package main

// Replies to mentions a member allowed for a watch (ADR 0155 decision 4): the Agent's calls around the
// store, which makes every decision (internal/store/store_teams_reply.go). The member answers the card
// at the Agent, as for every post, so the Agent is who says that they allowed it.

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	teamsMaxWatches  = 500
	teamsMaxMentions = 200
)

// teamsNameRe is a session's name, a watch's id and a notice's number.
var teamsNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

type teamsRepliesAllowIn struct {
	Watch       string `json:"watch"`
	Session     string `json:"session"`
	Account     string `json:"account"`
	ClientID    string `json:"clientId"`
	DirectoryID string `json:"directoryId"`
	Team        string `json:"team"`
	Channel     string `json:"channel"`
	EndsAt      int64  `json:"endsAt"`
}

// teamsRepliesAllow (POST /internal/teams/replies) stores what the member allowed.
func (a gitOAuthBridgeAPI) teamsRepliesAllow(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in teamsRepliesAllowIn
	if !teamsBody(w, r, &in) {
		return
	}
	now := time.Now()
	if !teamsNameRe.MatchString(in.Watch) || !teamsNameRe.MatchString(in.Session) || in.Account == "" || !teamsPlaceRe.MatchString(in.Team) ||
		!teamsPlaceRe.MatchString(in.Channel) || in.EndsAt <= now.Unix() || in.EndsAt > now.Add(store.TeamsMaxReplyDays*24*time.Hour+time.Hour).Unix() {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "watch, session, account, team, channel and an end are required"})
		return
	}
	err := a.mgr.store.AllowTeamsReplies(r.Context(), store.TeamsReplyPermission{MembershipID: mv.MembershipID, Session: in.Session, WatchID: in.Watch,
		AccountID: in.Account, ClientID: in.ClientID, DirectoryID: in.DirectoryID, TeamID: in.Team, ChannelID: in.Channel, EndsAt: in.EndsAt}, now)
	switch {
	case errors.Is(err, store.ErrTeamsNotAllowed):
		writeAPIErr(w, &apiError{http.StatusForbidden, "teams_unattended_off", "a tenant administrator has to allow posts without a confirmation first"})
	case err != nil:
		writeAPIErr(w, internalErr(err))
	default:
		writeJSON(w, http.StatusOK, teamsRunOut{OK: true})
	}
}

// teamsReplyWatches is the set of watches whose replies are allowed: what the Agent has, and what of
// it the Control Plane still allows.
type teamsReplyWatches struct {
	Watches []string `json:"watches"`
}

// teamsRepliesKeep (PUT /internal/teams/replies) ends the permissions of watches that are over.
func (a gitOAuthBridgeAPI) teamsRepliesKeep(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in teamsReplyWatches
	if !teamsBody(w, r, &in) {
		return
	}
	if in.Watches == nil || len(in.Watches) > teamsMaxWatches || slices.ContainsFunc(in.Watches, func(id string) bool { return !teamsNameRe.MatchString(id) }) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "watches is required"})
		return
	}
	kept, err := a.mgr.store.KeepTeamsReplies(r.Context(), mv.MembershipID, in.Watches, time.Now())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, teamsReplyWatches{Watches: kept})
}

type teamsReplyClaimIn struct {
	ID       string   `json:"id"`
	Watch    string   `json:"watch"`
	Session  string   `json:"session"`
	Notice   string   `json:"notice"`
	Account  string   `json:"account"`
	Team     string   `json:"team"`
	Channel  string   `json:"channel"`
	Root     string   `json:"root"`
	Messages []string `json:"messages"`
}

// teamsReplyClaim (POST /internal/teams/replies/claim) asks for one reply without a card.
func (a gitOAuthBridgeAPI) teamsReplyClaim(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in teamsReplyClaimIn
	if !teamsBody(w, r, &in) {
		return
	}
	if !teamsPostIDRe.MatchString(in.ID) || !teamsNameRe.MatchString(in.Watch) || !teamsNameRe.MatchString(in.Session) || !teamsNameRe.MatchString(in.Notice) ||
		!teamsPlaceRe.MatchString(in.Team) || !teamsPlaceRe.MatchString(in.Channel) || !teamsPlaceRe.MatchString(in.Root) ||
		len(in.Messages) == 0 || len(in.Messages) > teamsMaxMentions || slices.ContainsFunc(in.Messages, func(id string) bool { return !teamsPlaceRe.MatchString(id) }) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "the claim is incomplete"})
		return
	}
	ans, err := a.mgr.store.ClaimTeamsReply(r.Context(), store.TeamsReplyClaim{ID: in.ID, MembershipID: mv.MembershipID, WatchID: in.Watch, Session: in.Session,
		AccountID: in.Account, TeamID: in.Team, ChannelID: in.Channel, RootID: in.Root, Notice: in.Notice, Messages: in.Messages}, time.Now())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := teamsClaimOut{State: ans.State, Reason: ans.Reason}
	if ans.State == store.TeamsClaimGo {
		out.StartWithinMs = store.TeamsStartWithin.Milliseconds()
	}
	writeJSON(w, http.StatusOK, out)
}
