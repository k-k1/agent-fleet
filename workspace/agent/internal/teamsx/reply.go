package teamsx

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// Replies to the mentions of a watched channel without a card each (ADR 0155 decision 4). The member
// allows them once per watch, on a card. After that a session may send one reply to each thread of a
// notice, in the turn the notice started. The Control Plane decides on each; whatever it does not
// allow is put to the member on a card.

// ReplyWatches is what this package needs of the watch engine and the sessions.
type ReplyWatches interface {
	Find(owner, id string) (watch.Subscription, bool)
	SetReplies(owner, id string, until time.Time) bool
	Replying() []watch.Subscription
	// TellsTurns reports whether the Agent can tell the session's calls and turns apart.
	TellsTurns(name string) bool
}

// Watches is set before the Agent serves.
var Watches ReplyWatches

// answeredNotice is the notice a session is answering: its mentions by the thread they are in.
type answeredNotice struct {
	SID     string              `json:"sid"`
	Watch   string              `json:"watch"`
	Version string              `json:"version"`
	Subject watch.SubjectID     `json:"subject"`
	Threads map[string][]string `json:"threads"`
}

var notices = fstore.JSON[answeredNotice](paths.AgentStateDir, "teams-notices", ".json")

// NoticeOf returns what arms name for the notice about evs, nil when the member allowed no replies to
// it. The caller runs it as the last step before the notice is typed, and CloseRun when the notice
// did not go out for certain.
func NoticeOf(name, sid string, sub watch.Subscription, evs []watch.Event) (arm func()) {
	if sub.Source != WatchKind || !time.Now().Before(sub.RepliesUntil) {
		return nil
	}
	n := answeredNotice{SID: sid, Watch: sub.ID, Subject: sub.Subject, Threads: map[string][]string{}}
	for _, ev := range evs {
		n.Version = ev.Version
		for _, d := range ev.Data {
			if root, id, ok := strings.Cut(d.Key, "/"); ok {
				n.Threads[root] = append(n.Threads[root], id)
			}
		}
	}
	if len(n.Threads) == 0 {
		return nil
	}
	return func() {
		sendGate.Lock()
		defer sendGate.Unlock()
		err := status.ArmNoticeTurn(sid)
		if err == nil {
			err = notices.Write(name, n)
		}
		if err != nil {
			// The replies then get a card, which is the careful side.
			notices.Remove(name)
			log.Printf("teams: the notice for %s was not stored: %v", name, err)
		}
	}
}

// openNotice is the notice name is answering, while its turn lasts.
func openNotice(name string) (answeredNotice, bool) {
	n, ok := notices.Read(name)
	return n, ok && status.NoticeTurnRunning(n.SID)
}

type replyClaimIn struct {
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

// replyPermitted sends a reply to a thread of the notice name is answering, if the Control Plane
// allows it. tried is false when it did not, and nothing was sent: the reply then needs a card.
func replyPermitted(r *http.Request, g *graph, ref messageRef, name string, n answeredNotice, text string) (out postOut, tried bool, _ error) {
	// The caller leaving does not stop a reply that was claimed.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), renewBudget+2*postTimeout+45*time.Second)
	defer cancel()
	allowed := func() bool {
		if Watches == nil {
			return false
		}
		sub, ok := Watches.Find(name, n.Watch)
		return ok && time.Now().Before(sub.RepliesUntil)
	}
	place, ok := parseSubject(n.Subject)
	if !ok || !strings.EqualFold(place.Team, ref.Team) || place.Channel != ref.Channel || !allowed() {
		return out, false, nil
	}
	root, err := findRoot(ctx, g, ref)
	if err != nil || root.Deleted != "" || len(n.Threads[root.ID]) == 0 {
		return out, false, nil
	}
	// A renewal must not eat into the time the claim allows.
	grant, err := Token(ctx)
	if err != nil || grant.SignInID != g.grant.SignInID {
		return out, false, nil
	}
	id := "tr_" + rand.Text()
	start := time.Now()
	body, err := json.Marshal(replyClaimIn{ID: id, Watch: n.Watch, Session: name, Notice: n.Version, Account: grant.ObjectID,
		Team: place.Team, Channel: place.Channel, Root: root.ID, Messages: n.Threads[root.ID]})
	if err != nil {
		return out, false, nil
	}
	var ans claimOut
	if err := callBridge(ctx, http.MethodPost, "/internal/teams/replies/claim", body, &ans); err != nil {
		// It may have been counted. Said to be unsent, it frees the messages at once.
		log.Printf("teams: a reply could not be checked, so it needs a confirmation: %v", err)
		reportPost(ctx, id, reportIn{State: reportRefused, Reason: "claim_unanswered"}, 1)
		return out, false, nil
	}
	if ans.State != claimGo {
		return out, false, nil
	}
	card := mcpreg.HeldPost{TeamID: ref.Team, ChannelID: ref.Channel, RootID: root.ID, Text: text}
	out, err = sendClaimed(ctx, grant, card, id, false, func() bool {
		now, open := openNotice(name)
		return open && now.Watch == n.Watch && now.Version == n.Version && allowed() && time.Since(start) < time.Duration(ans.StartWithinMs)*time.Millisecond
	})
	return out, true, err
}

type allowRepliesIn struct {
	Watch string `json:"watch"`
}

type allowRepliesOut struct {
	Allowed bool   `json:"allowed"`
	Until   string `json:"until"`
}

type allowIn struct {
	Watch       string `json:"watch"`
	Session     string `json:"session"`
	Account     string `json:"account"`
	ClientID    string `json:"clientId"`
	DirectoryID string `json:"directoryId"`
	Team        string `json:"team"`
	Channel     string `json:"channel"`
	EndsAt      int64  `json:"endsAt"`
}

// repliesMu orders a permission being stored on both sides and SyncReplies, which ends the ones the
// other side does not have.
var repliesMu sync.Mutex

// HandleAllowReplies — POST /connections/teams/replies: asks the member, on one card, whether the
// session may answer the mentions of one of its watches without asking each time.
func HandleAllowReplies(w http.ResponseWriter, r *http.Request) {
	answerCall(w, r, allowReplies)
}

func allowReplies(r *http.Request, in allowRepliesIn) (allowRepliesOut, error) {
	var none allowRepliesOut
	refuse := func(msg string) (allowRepliesOut, error) {
		return none, postError{http.StatusConflict, "teams_replies_unavailable", msg + ". Nothing changed: each reply is still shown to the member"}
	}
	name, verified := callerSession(r)
	if name == "" || !verified || Watches == nil {
		return refuse("Agent Fleet could not tell which session is asking")
	}
	if _, open := openRun(name); open {
		return refuse("nobody is there to answer in a scheduled run")
	}
	if !Watches.TellsTurns(name) {
		return refuse("replies without a confirmation need a Claude Code session in the Terminal (CLI)")
	}
	sub, ok := Watches.Find(name, in.Watch)
	ref, isChannel := parseSubject(sub.Subject)
	switch {
	case !ok || sub.Source != WatchKind || !isChannel:
		return refuse("this is not a watch of yours for mentions in a Teams channel; take the id from list_watches")
	case sub.Until == watch.UntilFirst:
		return refuse("this watch ends with its first notice. Make it with until: deadline")
	}
	ctx, cancel := context.WithTimeout(r.Context(), postPrepare)
	defer cancel()
	g, err := newGraph(ctx)
	if err != nil {
		return none, err
	}
	if err := mayPost(ctx, g.grant); err != nil {
		return none, err
	}
	if app, err := readApp(ctx); err != nil || !app.Unattended {
		return refuse("a tenant administrator does not allow posts without a confirmation")
	}
	card, err := describeTarget(ctx, g, ref)
	if err != nil {
		return none, err
	}
	until := sub.Expires.UTC().Truncate(time.Second)
	card.Account, card.RepliesUntil = accountLabel(&g.grant), until.Format(time.RFC3339)
	card.Text = fmt.Sprintf("Allow this session to answer mentions of you in this channel without asking you each time, until %s? "+
		"It sends at most one reply to each thread it was told of. Anybody who can write in the channel can cause a reply.", until.Format("2006-01-02 15:04 MST"))
	done, err := waitOnce("replies\x00" + sub.ID)
	if err != nil {
		return none, err
	}
	defer done()
	if _, err := askMember(r, ToolReplies, in, card); err != nil {
		return none, err
	}

	// Approved: the caller leaving no longer stops it.
	ctx, cancel = context.WithTimeout(context.WithoutCancel(r.Context()), renewBudget+20*time.Second)
	defer cancel()
	now, err := sameSignIn(ctx, g.grant)
	if err != nil {
		return none, err
	}
	repliesMu.Lock()
	defer repliesMu.Unlock()
	if _, ok := Watches.Find(name, sub.ID); !ok {
		return refuse("the watch ended meanwhile")
	}
	body, err := json.Marshal(allowIn{Watch: sub.ID, Session: name, Account: now.ObjectID, ClientID: now.ClientID, DirectoryID: now.DirectoryID,
		Team: ref.Team, Channel: ref.Channel, EndsAt: until.Unix()})
	if err != nil {
		return none, err
	}
	if err := callBridge(ctx, http.MethodPost, "/internal/teams/replies", body, &struct{}{}); err != nil {
		log.Printf("teams: the permission to reply was not stored: %v", err)
		return refuse("Agent Fleet could not store the member's answer")
	}
	if !Watches.SetReplies(name, sub.ID, until) {
		return refuse("the watch ended meanwhile")
	}
	return allowRepliesOut{Allowed: true, Until: card.RepliesUntil}, nil
}

type replyWatchesBody struct {
	Watches []string `json:"watches"`
}

// repliesTold is the set last told to the Control Plane, and when; guarded by repliesMu.
var repliesTold struct {
	set string
	at  time.Time
}

// SyncReplies tells the Control Plane which watches still have a permission, so that one ends with its
// watch, and forgets those it ended, as after a disconnect. It is called on every tick of the engine
// and mostly does nothing.
func SyncReplies(ctx context.Context) {
	if Watches == nil {
		return
	}
	repliesMu.Lock()
	defer repliesMu.Unlock()
	subs, ids := Watches.Replying(), []string{}
	for _, s := range subs {
		ids = append(ids, s.ID)
	}
	slices.Sort(ids)
	set := strings.Join(ids, " ")
	if set == repliesTold.set && (set == "" || time.Since(repliesTold.at) < registerEvery) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	body, err := json.Marshal(replyWatchesBody{ids})
	if err != nil {
		return
	}
	var out replyWatchesBody
	if err := callBridge(ctx, http.MethodPut, "/internal/teams/replies", body, &out); err != nil {
		return // the next tick tries again; the Control Plane ends each at its time anyway
	}
	repliesTold.set, repliesTold.at = set, time.Now()
	for _, s := range subs {
		if !slices.Contains(out.Watches, s.ID) {
			Watches.SetReplies(s.Owner, s.ID, time.Time{})
		}
	}
}
