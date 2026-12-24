package teamsx

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// Posts of a schedule that the member permitted beforehand (ADR 0154 decision 8). The Control Plane
// opened the run and decides on each post; what is kept here is only which session is that run, for
// as long as the turn that delivers the schedule's prompt lasts.

// scheduledRun says that a session is the timed run of a schedule with a permission.
type scheduledRun struct {
	SID      string `json:"sid"`
	Schedule string `json:"schedule"`
	Slot     string `json:"slot"`
	ArmedAt  int64  `json:"armedAt"`
	// Self: the permission is for the member's own chat, so send_to_self goes through it.
	Self bool `json:"self,omitempty"`
	// Closed: the run is over here and only the report of it is still owed.
	Closed bool `json:"closed,omitempty"`
}

// runKeep is longer than any run may post, so the Control Plane closed one of this age by itself.
const runKeep = 7 * time.Hour

var (
	runs = fstore.JSON[scheduledRun](paths.AgentStateDir, "teams-runs", ".json")

	// callerSession names the session a request came from; a test replaces it.
	callerSession = mcpreg.CallerSession
)

// ArmRun marks name as the run of schedule at slot; self says that it posts to the member's own chat. It is called after status.ArmFirstTurn and
// before anything can start a turn.
func ArmRun(name, sid, schedule, slot string, self bool) error {
	return runs.Write(name, scheduledRun{SID: sid, Schedule: schedule, Slot: slot, Self: self, ArmedAt: time.Now().Unix()})
}

// CloseRun ends name's run before other input reaches the session, or because no session came of the
// create, and what the member allowed for the turn of a notice (NoticeOf). The report to the Control
// Plane follows from WatchRuns.
func CloseRun(name string) {
	sendGate.Lock()
	defer sendGate.Unlock()
	notices.Remove(name)
	run, ok := runs.Read(name)
	if !ok || run.Closed {
		return
	}
	run.Closed = true
	if err := runs.Write(name, run); err != nil {
		// Without the mark the run would stay open, so the file has to go instead.
		log.Printf("teams run %s: %v", name, err)
		runs.Remove(name)
	}
}

// sendGate orders the decision to send without a card and the end of its run: after CloseRun returned
// no send is decided on, and none that was decided on still has local work before its request. The
// request itself may leave a moment later. It is the run's own post either way, fixed before the other
// input, and waiting for the network here would hold that input up.
var sendGate sync.Mutex

// CloseRuns ends every run at the Agent's start, before it serves anything: the turn may have ended
// while nobody was there to see it.
func CloseRuns() {
	for _, dir := range []string{runs.Dir(), notices.Dir()} {
		ents, _ := os.ReadDir(dir) // missing when none was ever armed
		for _, e := range ents {
			if name, ok := strings.CutSuffix(e.Name(), ".json"); ok && !e.IsDir() {
				CloseRun(name)
			}
		}
	}
}

// openRun is name's run while the turn that delivers the schedule's prompt lasts.
func openRun(name string) (scheduledRun, bool) {
	run, ok := runs.Read(name)
	return run, ok && !run.Closed && status.FirstTurnRunning(run.SID)
}

// WatchRuns tells the Control Plane of the runs that ended, until ctx ends.
func WatchRuns(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		reportEndedRuns(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func reportEndedRuns(ctx context.Context, now time.Time) {
	ents, err := os.ReadDir(runs.Dir())
	if err != nil {
		return // none was ever armed
	}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		run, ok := runs.Read(name)
		if !ok {
			continue
		}
		// Age ends a run whose prompt never started a turn, too.
		old := now.Sub(time.Unix(run.ArmedAt, 0)) > runKeep
		if !run.Closed && !old && !status.FirstTurnOver(run.SID) {
			continue
		}
		if err := tellRun(ctx, "end", name, run, nil); err != nil && !old {
			if !owed[name] {
				log.Printf("teams run %s: the end could not be reported yet: %v", name, err)
				owed[name] = true
			}
			continue
		}
		delete(owed, name)
		runs.Remove(name)
	}
}

// owed are the runs whose late report was logged; only reportEndedRuns touches it.
var owed = map[string]bool{}

type runRef struct {
	Schedule string `json:"schedule"`
	Slot     string `json:"slot"`
	Session  string `json:"session"`
}

func tellRun(ctx context.Context, what, name string, run scheduledRun, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	body, err := json.Marshal(runRef{run.Schedule, run.Slot, name})
	if err != nil {
		return err
	}
	if out == nil {
		out = &struct{}{}
	}
	return callBridge(ctx, http.MethodPost, "/internal/teams/runs/"+what, body, out)
}

// HandleNothing — POST /connections/teams/nothing: the agent's statement that its scheduled run has
// nothing to post.
func HandleNothing(w http.ResponseWriter, r *http.Request) {
	name, verified := callerSession(r)
	run, ok := openRun(name)
	if !ok || !verified {
		httpx.WriteErr(w, http.StatusConflict, "teams_no_run", "this session is not a scheduled run that may post by itself, so there is nothing to state")
		return
	}
	var out struct {
		OK bool `json:"ok"`
	}
	if err := tellRun(r.Context(), "nothing", name, run, &out); err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "teams_not_stated", "Agent Fleet could not record it. Try again")
		return
	}
	if !out.OK {
		httpx.WriteErr(w, http.StatusConflict, "teams_run_closed", "this run may no longer post, so there is nothing to state")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"recorded": true})
}

// claimIn asks the Control Plane for one post, claimOut is its answer.
type claimIn struct {
	runRef
	ID      string `json:"id"`
	Account string `json:"account"`
	Team    string `json:"team"`
	Channel string `json:"channel"`
	Root    string `json:"root,omitempty"`
}

type claimOut struct {
	State         string `json:"state"`
	Reason        string `json:"reason"`
	StartWithinMs int64  `json:"startWithinMs"`
}

type reportIn struct {
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	MessageID string `json:"messageId,omitempty"`
	Suspend   string `json:"suspend,omitempty"`
}

// The words of the Control Plane's answers and of the reports to it (store_teams_permission.go).
const (
	claimGo       = "go"
	reportPosted  = "posted"
	reportRefused = "refused"
	reportUnknown = "unknown"
	noAccess      = "no_access"
	gone          = "gone"
)

// denied words the reasons not to post.
var denied = map[string]string{
	"no_permission": "the member no longer permits this schedule to post",
	"suspended":     "the permission to post is suspended until the member gives it again",
	"expired":       "the permission to post has ended",
	"switched_off":  "a tenant administrator does not allow scheduled runs to post",
	"account":       "another Teams account is connected than the one the permission was given for",
	"run_closed":    "the time in which this run may post is over",
	"destination":   "the permission does not cover this channel or thread",
	"count":         "this run has already sent as many posts as the member permitted",
	"busy":          "another post of this schedule is still under way. Try again in two minutes",
}

// postPermitted sends one post of a scheduled run without a card, if the Control Plane allows it. A
// post that does not fit gets the reason and no card: nobody is there to answer one.
func postPermitted(r *http.Request, g *graph, ref messageRef, name string, run scheduledRun, subject, text string) (postOut, error) {
	// The caller leaving does not stop a post that was claimed.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), renewBudget+2*postTimeout+45*time.Second)
	defer cancel()
	card := mcpreg.HeldPost{TeamID: ref.Team, ChannelID: ref.Channel, Subject: subject, Text: text}
	var unread *reportIn
	if ref.Message != "" {
		root, err := findRoot(ctx, g, ref)
		var ge *GraphError
		switch {
		case err == nil && root.Deleted == "":
			card.RootID = root.ID
		case err == nil:
			card.RootID, unread = root.ID, &reportIn{State: reportRefused, Reason: "thread_deleted", Suspend: gone}
		case errors.As(err, &ge) && suspends(ge.Status) != "":
			// The permission may be for this very thread, and then the Control Plane has to learn that it
			// is out of reach: the claim says whether it is.
			card.RootID = ref.Message
			if ref.Parent != "" {
				card.RootID = ref.Parent
			}
			unread = &reportIn{State: reportRefused, Reason: "thread_unreadable", Suspend: suspends(ge.Status)}
		default:
			return postOut{}, err
		}
	}
	// A renewal must not eat into the time the claim allows.
	grant, err := Token(ctx)
	if err != nil {
		return postOut{}, err
	}
	if grant.SignInID != g.grant.SignInID {
		return postOut{}, errClosed
	}
	id := "tp_" + rand.Text()
	start := time.Now()
	var ans claimOut
	body, err := json.Marshal(claimIn{runRef: runRef{run.Schedule, run.Slot, name}, ID: id, Account: grant.ObjectID,
		Team: card.TeamID, Channel: card.ChannelID, Root: card.RootID})
	if err != nil {
		return postOut{}, err
	}
	if err := callBridge(ctx, http.MethodPost, "/internal/teams/posts/claim", body, &ans); err != nil {
		// It may have been counted. Said to be unsent, it frees the place at once.
		reportPost(ctx, id, reportIn{State: reportRefused, Reason: "claim_unanswered"}, 1)
		return postOut{}, postError{http.StatusBadGateway, "teams_post_not_checked", "Agent Fleet could not check whether this run may post. Nothing was posted. You may try once more"}
	}
	if ans.State != claimGo {
		why := denied[ans.Reason]
		if why == "" {
			why = "Agent Fleet did not allow it"
		}
		return postOut{}, postError{http.StatusForbidden, "teams_post_not_permitted", why + ". Nothing was posted, and nobody is asked for a confirmation in a scheduled run"}
	}
	if unread != nil {
		reportPost(ctx, id, *unread, reportTries)
		return postOut{}, postError{http.StatusBadGateway, "teams_post_refused", "the thread is gone or this account can no longer read it. Nothing was posted"}
	}
	return sendClaimed(ctx, grant, card, id, true, func() bool {
		_, open := openRun(name)
		return open && time.Since(start) < time.Duration(ans.StartWithinMs)*time.Millisecond
	})
}

// sendClaimed sends the post the Control Plane allowed under id and reports what became of it. open
// says whether the turn it was allowed in still runs: other input ends that at any moment. settled is
// send's.
func sendClaimed(ctx context.Context, grant secrets.TeamsGrant, card mcpreg.HeldPost, id string, settled bool, open func() bool) (postOut, error) {
	sendGate.Lock()
	leave := sync.OnceFunc(sendGate.Unlock)
	defer leave()
	if !open() {
		leave()
		reportPost(ctx, id, reportIn{State: reportRefused, Reason: "too_late"}, reportTries)
		return postOut{}, postError{http.StatusConflict, "teams_post_not_permitted", "the turn in which this could be posted ended first. Nothing was posted"}
	}
	out, sent, err := send(ctx, grant, card, nil, id, settled, leave)
	leave()
	rep := reportIn{State: reportUnknown, Reason: sent.reason()}
	switch sent.state {
	case postSent:
		rep = reportIn{State: reportPosted, MessageID: out.ID}
	case postFailed:
		rep.State, rep.Suspend = reportRefused, suspends(sent.status)
	}
	// Nobody reads the run's answers as they come, so a lost report would leave the history wrong.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	reportPost(ctx, id, rep, reportTries)
	return out, err
}

// suspends is what a refusal by Graph means for the permission.
func suspends(status int) string {
	switch status {
	case http.StatusForbidden:
		return noAccess
	case http.StatusNotFound, http.StatusGone:
		return gone
	}
	return ""
}

const reportTries = 4

// reportWait is the first pause between two tries; a test shortens it.
var reportWait = time.Second

// reportPost tells the Control Plane what became of a claimed post. A claim it hears nothing of is
// settled there as unknown.
func reportPost(ctx context.Context, id string, rep reportIn, tries int) {
	body, err := json.Marshal(rep)
	if err != nil {
		return
	}
	for try := 1; ; try++ {
		err = callBridge(ctx, http.MethodPost, "/internal/teams/posts/"+url.PathEscape(id)+"/report", body, &struct{}{})
		var be *BridgeError
		if err == nil || errors.As(err, &be) && be.Status < 500 {
			break
		}
		if try >= tries {
			break
		}
		select {
		case <-ctx.Done():
			log.Printf("teams post %s: the outcome was not reported: %v", id, err)
			return
		case <-time.After(reportWait << (2 * (try - 1))):
		}
	}
	if err != nil {
		log.Printf("teams post %s: the outcome was not reported: %v", id, err)
	}
}

type accountOut struct {
	AccountID string `json:"accountId"`
}

// HandleAccount — GET /connections/teams/account: the id of the account in use, "" for none.
func HandleAccount(w http.ResponseWriter, r *http.Request) {
	data, err := secrets.LoadContext(r.Context())
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	var out accountOut
	if data.Teams != nil {
		out.AccountID = data.Teams.ObjectID
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// destination is where a permission would let a schedule post, and as whom.
type destination struct {
	AccountID   string `json:"accountId"`
	Account     string `json:"account"`
	ClientID    string `json:"clientId"`
	DirectoryID string `json:"directoryId"`
	TeamID      string `json:"teamId"`
	ChannelID   string `json:"channelId"`
	RootID      string `json:"rootId,omitempty"`
	Team        string `json:"team"`
	Channel     string `json:"channel"`
	Shared      bool   `json:"shared,omitempty"`
	RootFrom    string `json:"rootFrom,omitempty"`
	RootSubject string `json:"rootSubject,omitempty"`
	RootText    string `json:"rootText,omitempty"`
}

// HandleDestination — GET /connections/teams/destination?link= or ?team=&channel=&message=: what the
// member sees before giving a permission, and what the Control Plane stores of it. link names a
// channel, or a message of the one thread to reply in. selfRef is the member's own chat, which has no
// names: the Console words it.
func HandleDestination(w http.ResponseWriter, r *http.Request) {
	out, err := findDestination(r.Context(), r.URL.Query())
	if err != nil {
		var pe postError
		e := refusal{}
		if errors.As(err, &pe) {
			e = refusal(pe)
		} else {
			e = describe(err)
		}
		httpx.WriteErr(w, e.status, e.code, e.msg)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func findDestination(ctx context.Context, q url.Values) (destination, error) {
	ctx, cancel := context.WithTimeout(ctx, postPrepare)
	defer cancel()
	g, err := newGraph(ctx)
	if err != nil {
		return destination{}, err
	}
	ref := messageRef{Team: q.Get("team"), Channel: q.Get("channel"), Message: q.Get("message")}
	if ref == selfRef && q.Get("link") == "" {
		if err := mayChat(ctx, g.grant, chatSendScope); err != nil {
			return destination{}, err
		}
		return destination{AccountID: g.grant.ObjectID, Account: accountLabel(&g.grant), ClientID: g.grant.ClientID, DirectoryID: g.grant.DirectoryID,
			TeamID: ref.Team, ChannelID: ref.Channel}, nil
	}
	if err := mayPost(ctx, g.grant); err != nil {
		return destination{}, err
	}
	if link := q.Get("link"); link != "" {
		var isChannel bool
		if ref, isChannel, err = parseChannelLink(link, g.grant.DirectoryID); !isChannel {
			ref, err = parseLink(link, g.grant.DirectoryID)
		}
	} else if err = checkTeam(ref.Team); err == nil {
		if err = checkChannel(ref.Channel); err == nil && ref.Message != "" {
			err = ref.check()
		}
	}
	if err != nil {
		return destination{}, err
	}
	card, err := describeTarget(ctx, g, ref)
	if err != nil {
		return destination{}, err
	}
	return destination{AccountID: g.grant.ObjectID, Account: accountLabel(&g.grant), ClientID: g.grant.ClientID, DirectoryID: g.grant.DirectoryID,
		TeamID: card.TeamID, ChannelID: card.ChannelID, RootID: card.RootID, Team: card.Team, Channel: card.Channel, Shared: card.Shared,
		RootFrom: card.RootFrom, RootSubject: card.RootSubject, RootText: card.RootText}, nil
}
