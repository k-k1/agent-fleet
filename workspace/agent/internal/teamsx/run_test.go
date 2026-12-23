package teamsx

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

const (
	runSID  = "00000000-0000-5000-8000-000000000001"
	runName = "srun01"
)

// scheduled is a poster whose calls come from the timed run of a schedule, in its first turn. told
// is what the Control Plane was asked, claim how it answers a claim.
type scheduled struct {
	*poster
	told  []string
	claim string
	fail  map[string]bool
}

func newScheduled(t *testing.T) *scheduled {
	t.Helper()
	s := &scheduled{poster: newPoster(t), claim: `{"state":"go","startWithinMs":20000}`, fail: map[string]bool{}}
	s.bridge.runs = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		what := strings.TrimPrefix(r.URL.Path, "/internal/teams/")
		if f := strings.Split(what, "/"); len(f) == 3 {
			what = f[2]
		}
		var in map[string]any
		if json.Unmarshal(b, &in) != nil || strings.Contains(string(b), "All good") {
			t.Errorf("%s was told %s", what, b)
		}
		delete(in, "id")
		b, _ = json.Marshal(in)
		s.told = append(s.told, what+" "+string(b))
		switch {
		case s.fail[what]:
			w.WriteHeader(http.StatusInternalServerError)
		case what == "posts/claim":
			_, _ = w.Write([]byte(s.claim))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}
	oldCaller, oldWait := callerSession, reportWait
	callerSession, reportWait = func(*http.Request) (string, bool) { return runName, true }, time.Millisecond
	t.Cleanup(func() { callerSession, reportWait = oldCaller, oldWait })
	status.ArmFirstTurn(runSID, false)
	if err := ArmRun(runName, runSID, "sch_1", "2026-12-22T09:00:00Z", false); err != nil {
		t.Fatal(err)
	}
	status.MarkFirstTurnDelivering(runSID, "")
	status.PersistTurnStart(runSID, "")
	return s
}

func (s *scheduled) wantTold(t *testing.T, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(s.told, want) {
		t.Errorf("the Control Plane was told\n%s\nwant\n%s", strings.Join(s.told, "\n"), strings.Join(want, "\n"))
	}
	s.told = nil
}

const (
	runBody    = `"schedule":"sch_1","session":"srun01","slot":"2026-12-22T09:00:00Z"`
	claimBody  = `posts/claim {"account":"o","channel":"` + testChannel + `",` + runBody + `,"team":"` + testTeam + `"}`
	claimReply = `posts/claim {"account":"o","channel":"` + testChannel + `","root":"100",` + runBody + `,"team":"` + testTeam + `"}`
)

func TestAPermittedPostNeedsNoCard(t *testing.T) {
	s := newScheduled(t)
	s.want(t, newPost, "posted", 1)
	s.wantTold(t, claimBody, `report {"messageId":"900","state":"posted"}`)
	s.want(t, aReply, "posted", 2)
	s.wantTold(t, claimReply, `report {"messageId":"900","state":"posted"}`)
	if len(s.cards) != 0 {
		t.Errorf("%d cards", len(s.cards))
	}
}

func TestAPostThatIsNotPermittedIsRefusedWithoutACard(t *testing.T) {
	s := newScheduled(t)
	s.claim = `{"state":"denied","reason":"count"}`
	if w := s.post(newPost); !strings.Contains(w.Body.String(), denied["count"]) {
		t.Errorf("answer %s", w.Body.String())
	}
	s.wantTold(t, claimBody)
	// An answer that was lost: the claim is given back, and nothing goes out.
	s.fail["posts/claim"] = true
	s.want(t, newPost, "teams_post_not_checked", 0)
	s.wantTold(t, claimBody, `report {"reason":"claim_unanswered","state":"refused"}`)
	s.fail["posts/claim"] = false
	// The same id again would answer "open".
	s.claim = `{"state":"open"}`
	s.want(t, newPost, "teams_post_not_permitted", 0)
	s.told = nil
	s.claim = `{"state":"go","startWithinMs":0}`
	s.want(t, newPost, "teams_post_not_permitted", 0)
	s.wantTold(t, claimBody, `report {"reason":"too_late","state":"refused"}`)
	callerSession = func(*http.Request) (string, bool) { return runName, false }
	s.want(t, newPost, "teams_post_not_permitted", 0)
	s.wantTold(t)
	if len(s.cards) != 0 {
		t.Errorf("%d cards", len(s.cards))
	}
}

func TestTheOutcomeOfAPermittedPostIsReported(t *testing.T) {
	s := newScheduled(t)
	told := 0
	old := putNotice
	putNotice = func(string, notice.Event) error { told++; return nil }
	t.Cleanup(func() { putNotice = old })
	s.status = http.StatusForbidden
	s.want(t, newPost, "teams_post_refused", 1)
	s.wantTold(t, claimBody, `report {"reason":"graph_403","state":"refused","suspend":"no_access"}`)
	s.status = http.StatusBadGateway
	s.want(t, newPost, "teams_post_unknown", 2)
	s.wantTold(t, claimBody, `report {"reason":"graph_502","state":"unknown"}`)
	s.status, s.fail["report"] = 0, true
	s.want(t, newPost, "teams_post_unknown", 3)
	lost := `report {"reason":"no_answer","state":"unknown"}`
	s.wantTold(t, claimBody, lost, lost, lost, lost)
	// The thread is out of reach: nothing to send, and the permission has to know.
	s.fail["report"] = false
	delete(s.routes, testMessages+"/101")
	s.want(t, aReply, "teams_post_refused", 3)
	s.wantTold(t, strings.Replace(claimReply, `"100"`, `"101"`, 1), `report {"reason":"thread_unreadable","state":"refused","suspend":"gone"}`)
	// The Agent stopped during the send. The Control Plane settles that one and tells of it.
	if err := putRecord(postRecord{ID: "tp_x", State: postOpen, Permitted: true}); err != nil {
		t.Fatal(err)
	}
	RecoverPosts()
	if got := states(t); !strings.HasSuffix(got, postUnknown) || told != 0 {
		t.Errorf("states %q, %d notifications beside the Control Plane's", got, told)
	}
}

func TestARunEndsWithItsTurnOrOtherInput(t *testing.T) {
	const end = `runs/end {` + runBody + `}`
	for name, stop := range map[string]func(){
		"turn end":    func() { status.PersistTurnEndReason(runSID, "idle", "") },
		"other input": func() { CloseRun(runName) },
		"a restart":   CloseRuns,
	} {
		t.Run(name, func(t *testing.T) {
			s := newScheduled(t)
			s.end = mcpreg.HoldDeclined
			reportEndedRuns(context.Background(), time.Now())
			s.wantTold(t)
			stop()
			s.want(t, newPost, "teams_post_declined", 0)
			if len(s.cards) != 1 {
				t.Error("no card after the run")
			}
			s.fail["end"], s.fail["runs/end"] = true, true
			reportEndedRuns(context.Background(), time.Now())
			s.fail["runs/end"] = false
			reportEndedRuns(context.Background(), time.Now())
			reportEndedRuns(context.Background(), time.Now())
			s.wantTold(t, end, end)
		})
	}
}

// Input that arrives while the claim is under way wins, and input after the send left does not wait
// for its answer.
func TestInputAndASendAreOrdered(t *testing.T) {
	s := newScheduled(t)
	answer := s.bridge.runs
	s.bridge.runs = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/claim") {
			CloseRun(runName)
		}
		answer(w, r)
	}
	s.want(t, newPost, "teams_post_not_permitted", 0)
	s.wantTold(t, claimBody, `report {"reason":"too_late","state":"refused"}`)

	s = newScheduled(t)
	closed := make(chan struct{})
	s.sending = func() {
		CloseRun(runName)
		close(closed)
	}
	s.want(t, newPost, "posted", 1)
	<-closed
}

func TestARunWhosePromptNeverStartedIsRetired(t *testing.T) {
	s := newScheduled(t)
	status.ArmFirstTurn(runSID, false)
	reportEndedRuns(context.Background(), time.Now().Add(runKeep-time.Minute))
	s.wantTold(t)
	reportEndedRuns(context.Background(), time.Now().Add(runKeep+time.Minute))
	s.wantTold(t, `runs/end {`+runBody+`}`)
	if _, ok := runs.Read(runName); ok {
		t.Error("the run is still kept")
	}
}

func TestAScheduledRunStatesThatItHasNothingToPost(t *testing.T) {
	s := newScheduled(t)
	tools := func() string {
		w := httptest.NewRecorder()
		HandleTools(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return strings.TrimSpace(w.Body.String())
	}
	nothing := func() int {
		w := httptest.NewRecorder()
		HandleNothing(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
		return w.Code
	}
	if got := tools(); got != `{"post":true,"run":true}` {
		t.Errorf("tools %s", got)
	}
	if got := nothing(); got != http.StatusOK {
		t.Errorf("nothing = %d", got)
	}
	s.wantTold(t, `runs/nothing {`+runBody+`}`)
	CloseRun(runName)
	if got := tools(); got != `{"post":true}` {
		t.Errorf("tools after the run %s", got)
	}
	if got := nothing(); got != http.StatusConflict {
		t.Errorf("nothing after the run = %d", got)
	}
}

func TestTheDestinationOfAPermission(t *testing.T) {
	newPoster(t)
	find := func(query string) (destination, int) {
		w := httptest.NewRecorder()
		HandleDestination(w, httptest.NewRequest(http.MethodGet, "/?"+query, nil))
		var d destination
		_ = json.Unmarshal(w.Body.Bytes(), &d)
		return d, w.Code
	}
	want := destination{AccountID: "o", Account: "Megan (megan@contoso.example)", ClientID: "c", DirectoryID: testDirectory,
		TeamID: testTeam, ChannelID: testChannel, Team: "Ops", Channel: "General", Shared: true}
	channel := "https://teams.microsoft.com/l/channel/" + url.PathEscape(testChannel) + "/General?groupId=" + testTeam + "&tenantId="
	for _, q := range []string{"link=" + url.QueryEscape(channel+testDirectory), "team=" + testTeam + "&channel=" + url.QueryEscape(testChannel)} {
		if got, code := find(q); got != want {
			t.Errorf("%s: %d %+v", q, code, got)
		}
	}
	// A reply's link names its thread.
	want.RootID, want.RootFrom, want.RootText = "100", "Alice", "Deploy now?"
	if got, code := find("team=" + testTeam + "&channel=" + url.QueryEscape(testChannel) + "&message=101"); got != want {
		t.Errorf("thread: %d %+v", code, got)
	}
	for _, q := range []string{"", "link=" + url.QueryEscape(channel+"00000000-0000-0000-0000-000000000009"), "link=https%3A%2F%2Fexample.com%2Fl%2Fchannel%2Fx"} {
		if _, code := find(q); code != http.StatusBadRequest {
			t.Errorf("%q = %d", q, code)
		}
	}
}

// newSelfRun is a scheduled run whose permission is for the member's own chat.
func newSelfRun(t *testing.T) *scheduled {
	t.Helper()
	s := newScheduled(t)
	s.bridge.app = chatsOn
	update(t, func(d *secrets.Data) { d.Teams.Scope = "Chat.Read ChatMessage.Send" })
	if err := ArmRun(runName, runSID, "sch_1", "2026-12-22T09:00:00Z", true); err != nil {
		t.Fatal(err)
	}
	s.routes[selfPath] = s.routes[testMessages]
	return s
}

func TestARunForTheOwnChatClaimsItsMessage(t *testing.T) {
	s := newSelfRun(t)
	const claim = `posts/claim {"account":"o","channel":"48:notes",` + runBody + `,"team":"self"}`
	if w := toSelf("done"); !strings.Contains(w.Body.String(), `"posted":true`) || len(s.sent) != 1 || !strings.HasPrefix(s.sent[0], selfPath) {
		t.Fatalf("%s, sent %v", w.Body.String(), s.sent)
	}
	s.wantTold(t, claim, `report {"messageId":"900","state":"posted"}`)
	s.status = http.StatusNotFound
	toSelf("done")
	s.wantTold(t, claim, `report {"reason":"graph_404","state":"refused","suspend":"gone"}`)
	s.status = http.StatusBadGateway
	if w := toSelf("done"); !strings.Contains(w.Body.String(), "chat with themselves") {
		t.Errorf("a lost answer: %s", w.Body.String())
	}
	s.told = nil
	s.claim = `{"state":"denied","reason":"count"}`
	if w := toSelf("done"); !strings.Contains(w.Body.String(), denied["count"]) || len(s.sent) != 3 {
		t.Errorf("over the count: %s", w.Body.String())
	}
	callerSession = func(*http.Request) (string, bool) { return runName, false }
	if w := toSelf("done"); !strings.Contains(w.Body.String(), "teams_post_not_permitted") {
		t.Errorf("not vouched for: %s", w.Body.String())
	}
}

func TestOnlyARunForTheOwnChatClaimsIt(t *testing.T) {
	s := newSelfRun(t)
	s.routes[selfPath] = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"id":"1"}`)) }
	sent := func(name string) {
		t.Helper()
		if w := toSelf("done"); !strings.Contains(w.Body.String(), `"posted":true`) {
			t.Errorf("%s: %s", name, w.Body.String())
		}
		s.wantTold(t)
	}
	CloseRun(runName)
	sent("after the run")
	if err := ArmRun(runName, runSID, "sch_1", "2026-12-22T09:00:00Z", false); err != nil {
		t.Fatal(err)
	}
	sent("a run for a channel")
}

func TestTheOwnChatAsTheDestinationOfAPermission(t *testing.T) {
	s := newSelfRun(t)
	find := func(q string) string {
		w := httptest.NewRecorder()
		HandleDestination(w, httptest.NewRequest(http.MethodGet, "/?"+q, nil))
		return w.Body.String()
	}
	if got := find("team=self&channel=48:notes"); !strings.Contains(got, `"teamId":"self","channelId":"48:notes"`) {
		t.Errorf("destination %s", got)
	}
	if got := find("team=self&channel=48:notes&message=1"); strings.Contains(got, `"teamId"`) {
		t.Errorf("a thread of it: %s", got)
	}
	s.bridge.app = postingOn
	if got := find("team=self&channel=48:notes"); !strings.Contains(got, "teams_chats_off") {
		t.Errorf("chats off: %s", got)
	}
	s.bridge.app = chatsOn
	w := httptest.NewRecorder()
	HandleTools(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := strings.TrimSpace(w.Body.String()); got != `{"post":false,"run":true,"chats":true,"self":true}` {
		t.Errorf("tools %s", got)
	}
}
