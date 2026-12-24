package teamsx

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// answerer is a poster whose calls come from a session with a watch of the test channel. told is what
// the Control Plane was asked, claim how it answers a claim, and kept what it still allows.
type answerer struct {
	*poster
	sub   watch.Subscription
	turns bool
	told  []string
	claim string
	kept  []string
	fail  bool
}

func (a *answerer) Find(owner, id string) (watch.Subscription, bool) {
	return a.sub, owner == runName && id == a.sub.ID
}

func (a *answerer) SetReplies(owner, id string, until time.Time) bool {
	_, ok := a.Find(owner, id)
	if ok {
		a.sub.RepliesUntil = until
	}
	return ok
}

func (a *answerer) Replying() []watch.Subscription {
	if a.sub.RepliesUntil.IsZero() {
		return nil
	}
	return []watch.Subscription{a.sub}
}

func (a *answerer) TellsTurns(string) bool { return a.turns }

func newAnswerer(t *testing.T) *answerer {
	t.Helper()
	a := &answerer{poster: newPoster(t), turns: true, claim: `{"state":"go","startWithinMs":20000}`}
	a.bridge.app = strings.Replace(postingOn, "}", `,"unattended":true}`, 1)
	a.sub = watch.Subscription{ID: "w1", Owner: runName, Source: WatchKind, Subject: mentionSubject(messageRef{Team: testTeam, Channel: testChannel}),
		Until: watch.UntilDeadline, Expires: time.Now().Add(24 * time.Hour)}
	a.bridge.runs = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var in map[string]any
		if json.Unmarshal(b, &in) != nil || strings.Contains(string(b), "Done") {
			t.Errorf("%s was told %s", r.URL.Path, b)
		}
		delete(in, "id")
		delete(in, "endsAt")
		b, _ = json.Marshal(in)
		what := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/internal/teams/")
		if strings.HasSuffix(what, "/report") {
			what = "report"
		}
		a.told = append(a.told, what+" "+string(b))
		switch {
		case a.fail:
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasSuffix(what, "/claim"):
			_, _ = w.Write([]byte(a.claim))
		case strings.HasPrefix(what, "PUT"):
			_ = json.NewEncoder(w).Encode(replyWatchesBody{a.kept})
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}
	oldCaller, oldWait, oldWatches, oldTold := callerSession, reportWait, Watches, repliesTold
	callerSession, reportWait, Watches = func(*http.Request) (string, bool) { return runName, true }, time.Millisecond, a
	t.Cleanup(func() { callerSession, reportWait, Watches, repliesTold = oldCaller, oldWait, oldWatches, oldTold })
	return a
}

// notice types a notice about the mentions 101 and 102 in the thread 100, and starts its turn.
func (a *answerer) notice(t *testing.T) {
	t.Helper()
	arm := NoticeOf(runName, runSID, a.sub, []watch.Event{{Version: "2", Data: []watch.DataItem{{Key: "100/101"}, {Key: "100/102"}, {Text: "no key"}}}})
	if arm == nil {
		t.Fatal("the notice arms nothing")
	}
	arm()
	status.PersistOpen(runSID, "working", "")
}

func (a *answerer) allow(t *testing.T) string {
	t.Helper()
	w := httptest.NewRecorder()
	HandleAllowReplies(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"watch":"w1"}`)))
	return w.Body.String()
}

func (a *answerer) wantTold(t *testing.T, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(a.told, want) {
		t.Errorf("the Control Plane was told\n%s\nwant\n%s", strings.Join(a.told, "\n"), strings.Join(want, "\n"))
	}
	a.told = nil
}

const (
	replyClaim = `POST replies/claim {"account":"o","channel":"` + testChannel + `","messages":["101","102"],"notice":"2","root":"100","session":"srun01","team":"` + testTeam + `","watch":"w1"}`
	replyAllow = `POST replies {"account":"o","channel":"` + testChannel + `","clientId":"c","directoryId":"` + testDirectory + `","session":"srun01","team":"` + testTeam + `","watch":"w1"}`
)

func TestRepliesAreAllowedOnOneCard(t *testing.T) {
	a := newAnswerer(t)
	if got := a.allow(t); !strings.Contains(got, `"allowed":true`) || a.sub.RepliesUntil.Unix() != a.sub.Expires.Unix() {
		t.Fatalf("answer %s, until %v", got, a.sub.RepliesUntil)
	}
	a.wantTold(t, replyAllow)
	if c := a.cards[0]; c.RepliesUntil == "" || c.Channel != "General" || c.Team != "Ops" || c.RootID != "" || !strings.Contains(c.Account, "Megan") || !strings.Contains(c.Text, "without asking you") {
		t.Errorf("card %+v", c)
	}

	a.sub.RepliesUntil = time.Time{}
	for _, end := range []mcpreg.HoldEnd{mcpreg.HoldDeclined, mcpreg.HoldTimedOut, mcpreg.HoldClosed} {
		a.end = end
		if a.allow(t); !a.sub.RepliesUntil.IsZero() {
			t.Errorf("allowed by %v", end)
		}
	}
	a.end = mcpreg.HoldApproved
	a.wantTold(t)
	a.fail = true
	if a.allow(t); !a.sub.RepliesUntil.IsZero() {
		t.Error("allowed though the Control Plane did not store it")
	}

	a.fail, a.told, a.cards = false, nil, nil
	for name, change := range map[string]func(){
		"a kind whose turns are not told apart": func() { a.turns = false },
		"a watch that ends at once":             func() { a.sub.Until = watch.UntilFirst },
		"another source":                        func() { a.sub.Source = "github" },
		"another watch":                         func() { a.sub.ID = "w2" },
		"a tenant that does not allow it":       func() { a.bridge.app = postingOn },
		"an unproven caller":                    func() { callerSession = func(*http.Request) (string, bool) { return runName, false } },
	} {
		sub, app, caller := a.sub, a.bridge.app, callerSession
		change()
		if got := a.allow(t); !strings.Contains(got, "teams_replies_unavailable") || len(a.cards) != 0 {
			t.Errorf("%s: %s, %d cards", name, got, len(a.cards))
		}
		a.sub, a.bridge.app, callerSession, a.turns = sub, app, caller, true
	}
	a.wantTold(t)
}

func TestAnAllowedReplyNeedsNoCard(t *testing.T) {
	a := newAnswerer(t)
	a.sub.RepliesUntil = a.sub.Expires
	a.notice(t)
	a.want(t, aReply, "posted", 1)
	a.wantTold(t, replyClaim, `report {"messageId":"900","state":"posted"}`)
	if len(a.cards) != 0 {
		t.Fatalf("%d cards", len(a.cards))
	}
	// Whatever the Control Plane does not allow is put to the member.
	a.claim = `{"state":"denied","reason":"answered"}`
	a.want(t, aReply, "posted", 2)
	a.fail = true
	a.want(t, aReply, "posted", 3)
	if len(a.cards) != 2 {
		t.Errorf("%d cards, want 2", len(a.cards))
	}
}

func TestOnlyRepliesOfTheNoticeGoWithoutACard(t *testing.T) {
	a := newAnswerer(t)
	a.json(testMessages+"/200", msg("200", 0, "", "Another thread"))
	a.routes[testMessages+"/200/replies"] = a.routes[testMessages+"/100/replies"]
	until := a.sub.Expires
	other := strings.Replace(aReply, `"101"`, `"200"`, 1)
	for name, c := range map[string]struct {
		body   string
		change func()
	}{
		"a new post":                {newPost, func() {}},
		"another thread":            {other, func() {}},
		"after other input":         {aReply, func() { CloseRun(runName) }},
		"after a restart":           {aReply, CloseRuns},
		"after the turn":            {aReply, func() { status.PersistTurnEnd(runSID, "idle") }},
		"in the next turn":          {aReply, func() { status.PersistTurnEnd(runSID, "idle"); status.PersistOpen(runSID, "working", "") }},
		"after the watch ended":     {aReply, func() { a.sub.ID = "gone" }},
		"after the permission":      {aReply, func() { a.sub.RepliesUntil = time.Time{} }},
		"from an unproven caller":   {aReply, func() { callerSession = func(*http.Request) (string, bool) { return runName, false } }},
		"from a session without it": {aReply, func() { callerSession = func(*http.Request) (string, bool) { return "other", true } }},
	} {
		caller := callerSession
		a.sub.ID, a.sub.RepliesUntil, a.cards, a.told = "w1", until, nil, nil
		a.notice(t)
		c.change()
		if a.post(c.body); len(a.cards) != 1 || len(a.told) != 0 {
			t.Errorf("%s: %d cards, told %v", name, len(a.cards), a.told)
		}
		callerSession = caller
		status.Remove(runSID)
	}
	a.sub.RepliesUntil = time.Time{}
	if NoticeOf(runName, runSID, a.sub, []watch.Event{{Data: []watch.DataItem{{Key: "1/2"}}}}) != nil {
		t.Error("armed without a permission")
	}
}

func TestAReplyThatStartsTooLateIsNotSent(t *testing.T) {
	a := newAnswerer(t)
	a.sub.RepliesUntil = a.sub.Expires
	a.notice(t)
	a.claim = `{"state":"go","startWithinMs":0}`
	a.want(t, aReply, "teams_post_not_permitted", 0)
	a.wantTold(t, replyClaim, `report {"reason":"too_late","state":"refused"}`)
	// Unknown is told to the member by the Agent: the Control Plane does not for a reply.
	a.claim, a.status = `{"state":"go","startWithinMs":20000}`, http.StatusBadGateway
	before := unknownNotices()
	a.want(t, aReply, "teams_post_unknown", 1)
	if got := unknownNotices() - before; got != 1 {
		t.Errorf("%d notifications", got)
	}
}

func TestSyncRepliesFollowsBothSides(t *testing.T) {
	a := newAnswerer(t)
	repliesTold.set = ""
	sync := func() { SyncReplies(context.Background()) }
	sync()
	a.wantTold(t)
	a.sub.RepliesUntil, a.kept = a.sub.Expires, []string{"w1"}
	sync()
	sync()
	a.wantTold(t, `PUT replies {"watches":["w1"]}`)
	if a.sub.RepliesUntil.IsZero() {
		t.Error("a permission that stands was forgotten")
	}
	repliesTold.at, a.kept = time.Now().Add(-registerEvery), nil
	sync() // the member disconnected
	if !a.sub.RepliesUntil.IsZero() {
		t.Error("a permission the Control Plane ended is still shown")
	}
	sync()
	a.wantTold(t, `PUT replies {"watches":["w1"]}`, `PUT replies {"watches":[]}`)
}

func TestRepliesAreOfferedOnlyWhereTheyWork(t *testing.T) {
	a := newAnswerer(t)
	offered := func() bool {
		w := httptest.NewRecorder()
		HandleTools(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return strings.Contains(w.Body.String(), `"replies":true`)
	}
	if !offered() {
		t.Error("not offered")
	}
	a.turns = false
	if offered() {
		t.Error("offered to a session whose turns are not told apart")
	}
	a.turns, a.bridge.app = true, postingOn
	if offered() {
		t.Error("offered while the tenant does not allow it")
	}
	a.bridge.app = strings.Replace(postingOn, "}", `,"unattended":true}`, 1)
	update(t, func(s *secrets.Data) { s.Teams.Scope = "" })
	if offered() {
		t.Error("offered without the scope")
	}
}
