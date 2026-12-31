package sessionx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// arrivalProbe is a paused project with one session, which the member has resumed, and a session
// outside it. Both are Terminal ones with no pane.
type arrivalProbe struct {
	*pauseProbe
	own    session.Meta
	events map[string]time.Time // what waits for a session in the watch engine
}

func newArrivalProbe(t *testing.T) *arrivalProbe {
	p := &arrivalProbe{pauseProbe: newPauseProbe(t), events: map[string]time.Time{}}
	freshPeerRate(t)
	prev, prevIdle := watchWaitsSince, pendingPeerIdlePoll
	watchWaitsSince = func(owner string) (time.Time, bool) { at, ok := p.events[owner]; return at, ok }
	pendingPeerIdlePoll = 5 * time.Millisecond
	t.Cleanup(func() {
		drainPendingLoops()
		watchWaitsSince, pendingPeerIdlePoll = prev, prevIdle
	})
	p.own = session.Meta{Name: "own", ProjectID: p.project.ID, Kind: session.KindClaude, Dir: p.repo}
	p.has(p.own)
	p.has(session.Meta{Name: "other"})
	p.ask(HandleProjectPause)
	if _, err := noteResumed(context.Background(), p.own); err != nil {
		t.Fatal(err)
	}
	p.set("own", true)
	return p
}

func TestAPausedSessionTakesTheMembersInputOnly(t *testing.T) {
	p := newArrivalProbe(t)
	auto := func(w http.ResponseWriter, r *http.Request) {
		HandleSessionInput(w, r.WithContext(context.WithValue(r.Context(), autoInputKey{}, true)))
	}
	arrivals := []struct {
		name, to string
		h        http.HandlerFunc
		query    string
		body     string
		member   bool
	}{
		{"a message to it", "own", HandleSessionInput, "", `{"prompt":"x","peer_from":"other","peer_intent":"notice"}`, false},
		{"a message from it", "other", HandleSessionInput, "", `{"prompt":"x","peer_from":"own","peer_intent":"notice"}`, false},
		{"a start for its message", "other", HandleStartSession, "?peer_from=own", ``, false},
		{"an instruction", "own", HandleSessionInput, "", `{"prompt":"x","report_to":"c1"}`, false},
		{"an instruction without a report", "own", HandleSessionInput, "?by=assistant", `{"prompt":"x"}`, false},
		{"a schedule", "own", HandleSessionInput, "", `{"prompt":"x","source":"schedule","schedule_id":"s1"}`, false},
		{"over /mcp", "own", HandleSessionMCPInput, "", `{"prompt":"x","connection":"c"}`, false},
		{"the Agent's own", "own", auto, "", `{"prompt":"x"}`, false},
		{"an assistant's answer", "own", HandleSessionAnswerQuestion, "?by=assistant", `{"choices":[1]}`, false},
		{"an assistant's decision", "own", HandleSessionPlanRespond, "?by=assistant", `{"decision":"approve"}`, false},
		{"the plan review's decision", "own", HandleSessionPlanRespond, "", `{"decision":"reject","expect_plan":"p"}`, false},
		{"the member's input", "own", HandleSessionInput, "", `{"prompt":"x"}`, true},
		{"the member's answer", "own", HandleSessionAnswerQuestion, "", `{"choices":[1]}`, true},
		{"the member's decision", "own", HandleSessionPlanRespond, "", `{"decision":"approve"}`, true},
	}
	for _, c := range arrivals {
		status, out := post(c.h, c.to, c.query, c.body)
		if got := strings.Contains(out, `"project_paused"`); got == c.member || got && status != http.StatusConflict {
			t.Errorf("%s: %d %s", c.name, status, out)
		}
	}
	if err := injectRefusal("own", agents.Origin{Kind: agents.OriginNotice}, arrivalOf(agents.Origin{Kind: agents.OriginNotice})); !errors.Is(err, errInjectPaused) {
		t.Errorf("a notice: %v", err)
	}
	if err := injectRefusal("own", agents.Origin{Kind: agents.OriginDiscord}, arrivalOf(agents.Origin{Kind: agents.OriginDiscord})); err != nil {
		t.Errorf("a reply in a chat thread: %v", err)
	}
	p.ask(HandleProjectLift)
	for _, c := range arrivals {
		if status, out := post(c.h, c.to, c.query, c.body); strings.Contains(out, `"project_paused"`) {
			t.Errorf("after the pause, %s: %d %s", c.name, status, out)
		}
	}
	if err := injectRefusal("own", agents.Origin{Kind: agents.OriginNotice}, arrivalOf(agents.Origin{Kind: agents.OriginNotice})); err != nil {
		t.Errorf("a notice after the pause: %v", err)
	}
}

func TestMessagesWaitForTheMember(t *testing.T) {
	p := newArrivalProbe(t)
	var looks atomic.Int32
	prevReady, prevBlocker := peerDeliveryReady, peerQueueBlocker
	peerDeliveryReady = func(session.Meta) (bool, bool) { looks.Add(1); return false, false }
	peerQueueBlocker = func(session.Meta) string { return "" }
	t.Cleanup(func() {
		drainPendingLoops()
		peerDeliveryReady, peerQueueBlocker = prevReady, prevBlocker
	})
	send := func() (string, error) {
		on, _, err := enqueueDecision("own", p.own, "other", "notice", "hello", false, func() error { return nil })
		return on, err
	}
	if err := agents.PutPendingPeer("own", agents.PendingPeer{ID: "m1", From: "other", Intent: "notice", Message: "old",
		BlockedOn: "question", QueuedAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	kickPendingPeers("own")
	waits := func(when string) {
		t.Helper()
		time.Sleep(60 * time.Millisecond)
		if n := looks.Load(); n != 0 {
			t.Fatalf("%s: delivery was tried", when)
		}
	}
	waits("paused")
	p.ask(HandleProjectLift)
	if on, err := send(); on != peerBlockedPaused || err != nil {
		t.Errorf("a newer message: waits on %q, %v", on, err)
	}
	waits("lifted")
	if status, out := p.signed(HandleProjectTakeUp, map[string]any{"session": "own"}); status != http.StatusOK || out["session"] != "own" {
		t.Fatalf("taken up: %d %v", status, out)
	}
	for end := time.Now().Add(5 * time.Second); looks.Load() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not delivered after it was taken up")
		}
	}
	if got := len(agents.PendingPeers("own")); got != 2 {
		t.Errorf("%d messages, want both", got)
	}
}

func heldRow(t *testing.T, name string) []string {
	t.Helper()
	metas := map[string]session.Meta{}
	for _, m := range session.ListMetas() {
		metas[m.Name] = m
	}
	for _, row := range sessionRows(context.Background(), metas, map[string]bool{}) {
		if row.Name == name {
			return row.HeldByPause
		}
	}
	t.Fatalf("%s is not listed", name)
	return nil
}

// The member's answer to a lost log starts afresh during the pause; anybody else's start does not.
func TestAFreshStartDuringThePauseIsTheMembers(t *testing.T) {
	p := newArrivalProbe(t)
	p.set("own", false)
	fresh := 0
	prev, prevLaunch := startFreshFn, launchTmuxFn
	t.Cleanup(func() { startFreshFn, launchTmuxFn = prev, prevLaunch })
	launchTmuxFn = func(session.Meta, bool) error { return nil } // no real CLI
	startFreshFn = func(string) error { fresh++; return nil }
	if status, out := post(HandleStartSession, "own", "?fresh=1", ""); status != http.StatusConflict || fresh != 0 {
		t.Errorf("an ordinary start: %d %s, prepared %d", status, out, fresh)
	}
	r := httptest.NewRequest(http.MethodPost, "/projects/resume?fresh=1", strings.NewReader(`{"session":"own"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	HandleProjectResume(w, r)
	if w.Code != http.StatusOK || fresh != 1 {
		t.Errorf("the member's: %d %s, prepared %d", w.Code, w.Body, fresh)
	}
}

func TestTheArchivedRowIsUnderItsParentsProject(t *testing.T) {
	p := newArrivalProbe(t)
	p.has(session.Meta{Name: "child", Archived: true, Origin: session.OriginSession, OriginSession: "own"})
	p.has(session.Meta{Name: "stranger", Archived: true})
	rows, _ := archivedRows(archiveCursor{}, 0)
	got := map[string]bool{}
	for _, r := range rows {
		got[r.Name] = r.UnderProject
	}
	if len(got) != 2 || !got["child"] || got["stranger"] {
		t.Errorf("under a project: %v", got)
	}
}

// The row says that something waits only while the member can take it up.
func TestTheRowOffersTheTakeUp(t *testing.T) {
	p := newArrivalProbe(t)
	offered := func(when string, want bool) {
		t.Helper()
		for _, name := range []string{"own", "child"} {
			if got := heldRow(t, name); slices.Equal(got, []string{p.project.ID}) != want || !want && got != nil {
				t.Errorf("%s: %s offered %v", when, name, got)
			}
		}
	}
	ctx := context.Background()
	second, err := projectx.Create(ctx, projectx.Draft{Name: "Second"})
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(context.Context, string) (projectx.Project, error){projectx.SetPaused, projectx.LiftPause} {
		if _, err := change(ctx, second.ID); err != nil {
			t.Fatal(err)
		}
	}
	// It was stopped before the pause and is no member itself.
	p.has(session.Meta{Name: "child", Origin: session.OriginSession, OriginSession: "own"})
	p.events["own"], p.events["child"] = time.Now(), time.Now()
	offered("paused", false)
	// What an earlier pause of another project holds back cannot be taken up during this one either.
	p.has(session.Meta{Name: "both", ProjectID: second.ID, UnderProjects: []string{p.project.ID}})
	p.events["both"] = time.Now().Add(-time.Hour)
	if got := heldRow(t, "both"); got != nil {
		t.Errorf("under a second pause: %v", got)
	}
	p.ask(HandleProjectLift)
	offered("lifted", true)
	at := p.events["own"]
	clear(p.events)
	offered("nothing waits", false)
	p.events["own"], p.events["child"] = at, at
	if got := heldRow(t, "other"); got != nil {
		t.Errorf("a session outside: %v", got)
	}
	// Under a second project, only the one whose pause holds the work is named.
	UpdateSessionMeta("child", func(cur *session.Meta) bool { cur.ProjectID = second.ID; return true })
	if got := heldRow(t, "child"); !slices.Equal(got, []string{p.project.ID}) {
		t.Errorf("a member of another project: %v", got)
	}
	for _, name := range []string{"own", "child"} {
		if status, out := p.signed(HandleProjectTakeUp, map[string]any{"session": name}); status != http.StatusOK {
			t.Fatalf("taken up: %d %v", status, out)
		}
	}
	offered("taken up", false)
}

func TestWatchesWaitForTheMember(t *testing.T) {
	f := newWatchFixture(t) // first: it has a sessions directory of its own
	p := newArrivalProbe(t)
	s := newWatchSink()
	now := time.Now()
	started := func(when string, want int) {
		t.Helper()
		now = now.Add(watchWakeRetry)
		if got := s.Ready("own", now); got != watch.Wait || len(f.started) != want {
			t.Fatalf("%s: %v, started %v", when, got, f.started)
		}
	}
	p.events["own"] = time.Now()
	started("paused", 0)
	f.alive["own"], f.ready["own"] = true, true
	started("resumed", 0)
	started("resumed, the second look", 0)
	f.alive["own"] = false
	p.ask(HandleProjectLift)
	started("lifted", 0)
	p.events["own"] = time.Now()
	started("an event after the pause", 1)
	p.events["own"] = time.Now().Add(-time.Minute)
	if status, out := p.signed(HandleProjectTakeUp, map[string]any{"session": "own"}); status != http.StatusOK {
		t.Fatalf("taken up: %d %v", status, out)
	}
	started("taken up", 2)
	session.WriteMeta(session.Meta{Name: "own", ProjectID: p.project.ID, Kind: session.KindClaude, Dir: p.repo, Archived: true})
	p.ask(HandleProjectPause)
	if got := s.Ready("own", now); got != watch.Unreachable {
		t.Errorf("archived: %v", got)
	}
}

func TestTakeUp(t *testing.T) {
	p := newArrivalProbe(t)
	p.has(session.Meta{Name: "managed", ProjectID: p.project.ID, Kind: session.KindCodex, Driver: session.DriverManaged, Dir: p.repo})
	launched := 0
	managedDrivers["codex"] = resumeDriver{promptProbeDriver{h: promptProbeHandle{sent: &p.sent}}, func() { launched++ }}
	want := func(when, name string, status int, code string) {
		t.Helper()
		got, out := p.signed(HandleProjectTakeUp, map[string]any{"session": name})
		e, _ := out["error"].(map[string]any)
		if c, _ := e["code"].(string); got != status || c != code {
			t.Errorf("%s: %d %v", when, got, out)
		}
	}
	p.events["managed"] = time.Now()
	want("paused", "managed", http.StatusConflict, errCodeProjectPaused)
	p.events["own"] = time.Now() // running: a start of it would answer that all is well
	want("paused, resumed by the member", "own", http.StatusConflict, errCodeProjectPaused)
	p.ask(HandleProjectLift)
	want("no such session", "gone", http.StatusNotFound, "not_found")
	want("nothing waits", "other", http.StatusConflict, "nothing_held")
	delete(p.events, "managed")
	want("what waited is gone", "managed", http.StatusConflict, "nothing_held")
	if launched != 0 || !p.stored().HoldsBack("managed", time.Time{}) {
		t.Fatalf("a refused request left something: %d starts", launched)
	}
	p.events["managed"] = p.at(t)
	want("held", "managed", http.StatusOK, "")
	if launched != 1 || p.stored().HoldsBack("managed", time.Time{}) {
		t.Errorf("%d starts, %+v", launched, p.stored())
	}
	if !p.stored().HoldsBack("own", time.Time{}) {
		t.Error("another session was taken up with it")
	}
}

// at is a moment during the pause.
func (p *arrivalProbe) at(t *testing.T) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, p.stored().At)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// A live Managed session gets its held inputs by a resume, which a start would not make.
func TestTakeUpFeedsALiveManagedSession(t *testing.T) {
	p := newArrivalProbe(t)
	t.Cleanup(agentreg.SwapForTest(session.KindCodex,
		&fakeRuntimeAgent{Agent: AgentOf(session.KindCodex), name: "managed", alive: true}))
	m := session.Meta{Name: "managed", ProjectID: p.project.ID, Kind: session.KindCodex, Driver: session.DriverManaged, Dir: p.repo}
	p.has(m)
	if _, err := noteResumed(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	resumed := 0
	managedDrivers["codex"] = resumeDriver{promptProbeDriver{h: promptProbeHandle{sent: &p.sent}}, func() {
		resumed++
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if x, err := lifegate.Lock(ctx, "managed"); err == nil {
			x.Unlock()
			t.Error("a move or an archive could begin under the resume")
		}
	}}
	p.events["managed"] = p.at(t)
	if status, out := p.signed(HandleProjectTakeUp, map[string]any{"session": "managed"}); status != http.StatusConflict || errCode(out) != errCodeProjectPaused || resumed != 0 {
		t.Errorf("while paused: %d %v, %d resumes", status, out, resumed)
	}
	p.ask(HandleProjectLift)
	if status, out := p.signed(HandleProjectTakeUp, map[string]any{"session": "managed"}); status != http.StatusOK || resumed != 1 {
		t.Errorf("%d %v, %d resumes", status, out, resumed)
	}
}

func TestWhatADeletedProjectHeldGoesOnWaiting(t *testing.T) {
	p := newArrivalProbe(t)
	during := time.Now()
	if !agents.HeldBack("own", during) || agents.HeldBack("other", during) {
		t.Fatal("the pause holds the wrong session's inputs")
	}
	got, err := projectx.Get(p.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := projectx.Delete(context.Background(), got.ID, got.Revision); err != nil {
		t.Fatal(err)
	}
	if !agents.HeldBack("own", during) || agents.HeldBack("own", time.Now()) {
		t.Error("the end of the project is not the end of a pause")
	}
	p.events["own"] = during
	if status, out := p.signed(HandleProjectTakeUp, map[string]any{"session": "own"}); status != http.StatusOK || agents.HeldBack("own", during) {
		t.Errorf("taken up: %d %v", status, out)
	}
}

// What the Agent would say of its own is not kept for the end of the pause.
func TestAutomaticNoticesAreDroppedByAPause(t *testing.T) {
	t.Run("a turn cut off", func(t *testing.T) {
		f := newAbortFixture(t)
		f.injectErr = errInjectPaused
		cut := time.Now()
		abortResumeAttempt(abMeta(), abState(t, "ab1"), retryableAbort(cut), cut.Add(abortResumeFirstDelay+time.Second))
		if st := abState(t, "ab1"); st.GaveUp != abortGaveUpUndeliverable {
			t.Errorf("goes on: %+v", st)
		}
	})
	t.Run("background work", func(t *testing.T) {
		f := newBgWakeFixture(t)
		f.fail = errInjectPaused
		f.busyThenQuiet(60)
		for s := 105; s <= 900; s += 15 {
			f.tick(secs(s))
		}
		if len(f.attempts) != 1 {
			t.Errorf("%d attempts", len(f.attempts))
		}
	})
	t.Run("a tree at rest", func(t *testing.T) {
		f := newStalledFixture(t)
		f.tree()
		f.fail = errInjectPaused
		f.tickAt(0)
		f.tickAt(mins(15))
		f.fail = nil
		for d := 16; d <= 60; d++ {
			f.tickAt(mins(d))
		}
		if len(f.sent) != 0 {
			t.Errorf("sent %v", f.sent)
		}
	})
	t.Run("a shared copy", func(t *testing.T) {
		if got := classifyNoticeErr(errInjectPaused, abMeta(), session.MetaOK); got != noticeDrop {
			t.Errorf("%v", got)
		}
	})
}

// pausable puts a session of a test that has its own fixture into a project.
func pausable(t *testing.T, name string) (pause, lift func()) {
	t.Helper()
	ctx := context.Background()
	project, err := projectx.Create(ctx, projectx.Draft{Name: "Checkout"})
	if err != nil {
		t.Fatal(err)
	}
	UpdateSessionMeta(name, func(cur *session.Meta) bool { cur.ProjectID = project.ID; return true })
	set := func(f func(context.Context, string) (projectx.Project, error)) func() {
		return func() {
			if _, err := changePause(ctx, project.ID, f); err != nil {
				t.Error(err)
			}
		}
	}
	return set(projectx.SetPaused), set(projectx.LiftPause)
}

// A session that waits for its stop still shows its question. Nobody answers it, the member neither.
func TestNoAnswerBeforeTheMemberResumes(t *testing.T) {
	p := newArrivalProbe(t)
	p.has(session.Meta{Name: "waits", ProjectID: p.project.ID})
	for name, c := range map[string]struct {
		h    http.HandlerFunc
		body string
	}{
		"question": {HandleSessionAnswerQuestion, `{"choices":[1]}`},
		"plan":     {HandleSessionPlanRespond, `{"decision":"approve"}`},
	} {
		if status, out := post(c.h, "waits", "", c.body); status != http.StatusConflict || !strings.Contains(out, `"project_paused"`) {
			t.Errorf("%s: %d %s", name, status, out)
		}
	}
}

// The decision that waited for the lock looks at the pause again as it types.
func TestAPlanDecisionStopsAtItsKey(t *testing.T) {
	for _, c := range []struct {
		name, query   string
		pauses, lifts bool
		wantTyped     int
	}{
		{"the member's", "", false, false, 1},
		{"the member's, paused", "", true, false, 0},
		{"the member's, after a pause", "", true, true, 1},
		{"an assistant's, after a pause", "?by=assistant", true, true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			keys, _ := dialogPane(t)
			raisePlan(t, sid, "# Plan", "toolu_1")
			pause, lift := pausable(t, m.Name)
			guard := func() bool {
				if c.pauses {
					pause()
				}
				if c.lifts {
					lift()
				}
				return true
			}
			h := func(w http.ResponseWriter, r *http.Request) {
				HandleSessionPlanRespond(w, r.WithContext(context.WithValue(r.Context(), planGuardKey{}, guard)))
			}
			status, out := post(h, m.Name, c.query, `{"decision":"approve"}`)
			if n := len(keys()); n != c.wantTyped || (status == http.StatusOK) != (c.wantTyped == 1) {
				t.Errorf("%d %s, keys %q", status, out, keys())
			}
		})
	}
}

// What passed the look at the pause and is sent after one came and went still waits for the member.
func TestADeliveryLooksAtWhenItBeganToWait(t *testing.T) {
	p := newArrivalProbe(t)
	waited := time.Now()
	p.ask(HandleProjectLift)
	status, out := post(func(w http.ResponseWriter, r *http.Request) {
		HandleSessionInput(w, r.WithContext(context.WithValue(r.Context(), pendingDeliveryKey{}, pendingDelivery{queuedAt: waited})))
	}, "own", "", `{"prompt":"x","peer_from":"other","peer_intent":"notice"}`)
	if status != http.StatusConflict || !strings.Contains(out, `"project_paused"`) {
		t.Errorf("a queued message: %d %s", status, out)
	}
	notice := agents.Origin{Kind: agents.OriginNotice}
	if err := injectWaiting("own", "x", notice, waited); !errors.Is(err, errInjectPaused) {
		t.Errorf("an event: %v", err)
	}
	pressed := 0
	press := func() error { pressed++; return nil }
	if err := pressUnlessPausedFor("own", true, arrival{Time: waited}, press); err == nil || pressed != 0 {
		t.Errorf("at the Enter: %v, %d presses", err, pressed)
	}
	if err := errors.Join(pressUnlessPausedFor("own", true, arrival{Time: time.Now()}, press), pressUnlessPausedFor("own", true, arrival{}, press)); err != nil || pressed != 2 {
		t.Errorf("a newer one and the member's: %v, %d presses", err, pressed)
	}
	var since time.Time
	prev := watchInject
	watchInject = func(_, _ string, _ agents.Origin, at time.Time) error { since = at; return nil }
	t.Cleanup(func() { watchInject = prev })
	evs := []watch.Event{{Type: "a.b", Since: time.Now()}, {Type: "a.c", Since: waited}}
	if err := newWatchSink().Inject(watch.Subscription{Owner: "own"}, evs); err != nil || !since.Equal(waited) {
		t.Errorf("the notice says it waits since %v, want %v: %v", since, waited, err)
	}
}

// A message that a stop finds before it is typed goes back.
func TestAMessageRefusedByAStopIsKept(t *testing.T) {
	m, _, keys, _ := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	freshPeerRate(t)
	session.WriteMeta(session.Meta{Name: "sender", Dir: t.TempDir(), Kind: session.KindClaude})
	pausable(t, m.Name)
	msg := agents.PendingPeer{ID: "m1", From: "sender", Intent: "notice", Message: "hello", QueuedAt: time.Now()}
	if err := agents.PutPendingPeer(m.Name, msg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopping(m.Name))
	before := len(keys())
	if deliverPendingPeer(m.Name, msg) || strings.Contains(strings.Join(keys()[before:], "\n"), "hello") {
		t.Errorf("it was typed: %q", keys()[before:])
	}
	if got := agents.PendingPeers(m.Name); len(got) != 1 {
		t.Errorf("%d messages are left", len(got))
	}
}

// stopping has the session look as if a stop for a pause were under way.
func stopping(name string) (done func()) {
	add := func(n int) {
		pauseStops.Lock()
		defer pauseStops.Unlock()
		if pauseStops.n[name] += n; pauseStops.n[name] == 0 {
			delete(pauseStops.n, name)
		}
	}
	add(1)
	return func() { add(-1) }
}

func pauseIsFree(project string) bool {
	l := lockOf(project)
	ok := l.state.TryLock()
	if ok {
		l.state.Unlock()
	}
	return ok
}

// A pause cannot come between a text that is not the member's and its Enter, nor wait for what follows.
func TestAPauseWaitsForTheEnterOfAnArrival(t *testing.T) {
	m, _, keys, _ := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	pause, _ := pausable(t, m.Name)
	project := projectsOver(readBack(t, m.Name))[0]
	free := func() bool { return pauseIsFree(project) }
	prev := submitPause
	t.Cleanup(func() { submitPause = prev })
	submitPause = func(time.Duration) {
		if free() {
			t.Error("the pause could come in between")
		}
	}
	before := enterCount(keys())
	if err := injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginNotice}); err != nil || enterCount(keys()) != before+1 {
		t.Fatalf("%v, keys %q", err, keys())
	}
	if !free() {
		t.Fatal("the pause still waits")
	}
	submitPause = prev
	pause()
	typed := len(keys())
	if err := injectSessionPrompt(m.Name, "and again", agents.Origin{Kind: agents.OriginNotice}); !errors.Is(err, errInjectPaused) || len(keys()) != typed {
		t.Errorf("paused: %v, keys %q", err, keys()[typed:])
	}
}

// A take-up that could not start the session leaves everything as it was.
func TestAFailedTakeUpCanBeRepeated(t *testing.T) {
	p := newArrivalProbe(t)
	p.has(session.Meta{Name: "managed", ProjectID: p.project.ID, Kind: session.KindCodex, Driver: session.DriverManaged, Dir: p.repo})
	p.ask(HandleProjectLift)
	p.events["managed"] = p.at(t)
	var looked agents.HoldMark
	managedDrivers["codex"] = failingResume{during: func() { looked = agents.MarkHold() }}
	for range 2 {
		if status, out := p.signed(HandleProjectTakeUp, map[string]any{"session": "managed"}); status == http.StatusOK || errCode(out) == "nothing_held" {
			t.Errorf("%d %v", status, out)
		}
		if looked.Stands() {
			t.Error("what was read during the take-up still stands")
		}
	}
	if !p.stored().HoldsBack("managed", p.at(t)) {
		t.Error("what waited was let go")
	}
}

type failingResume struct {
	agents.Driver
	during func()
}

func (d failingResume) Resume(session.Meta) (agents.ThreadHandle, error) {
	if d.during != nil {
		d.during()
	}
	return nil, errors.New("probe: no runtime")
}

// A message for a stopped session whose older ones wait does not start it, also when the pause came
// and went while the start was on its way. The member's start does.
func TestAMessageStartsNothingBehindOlderOnes(t *testing.T) {
	p := newArrivalProbe(t)
	p.ask(HandleProjectLift)
	prev := afterStartGate
	t.Cleanup(func() { afterStartGate = prev })
	afterStartGate = func() {
		afterStartGate = nil
		if err := agents.PutPendingPeer("own", agents.PendingPeer{ID: "m1", From: "other", Intent: "notice", Message: "old", QueuedAt: time.Now()}); err != nil {
			t.Error(err)
		}
		p.ask(HandleProjectPause)
		p.ask(HandleProjectLift)
	}
	if status, out := post(HandleStartSession, "own", "?peer_from=other", ""); status != http.StatusConflict || !strings.Contains(out, `"held_back"`) {
		t.Errorf("for a message: %d %s", status, out)
	}
	if _, out := post(HandleStartSession, "own", "", ""); strings.Contains(out, `"held_back"`) {
		t.Errorf("by hand: %s", out)
	}
}

// The resume of a turn that was cut off before or during a pause is dropped also when the session was
// stopped throughout, so that nothing could be tried.
func TestAPauseEndsAnAutomaticResume(t *testing.T) {
	f := newAbortFixture(t)
	m := abMeta()
	session.WriteMeta(m)
	pause, lift := pausable(t, m.Name)
	m, _ = session.ReadMeta(m.Name)
	cut := time.Now().Add(-time.Minute)
	pause()
	lift()
	later := time.Now().Add(abortResumeFirstDelay + time.Second)
	abortResumeAttempt(m, abState(t, m.Name), retryableAbort(cut), later)
	if st := abState(t, m.Name); st.GaveUp != abortGaveUpPaused || len(f.sent) != 0 {
		t.Errorf("cut off: %+v, sent %q", st, f.sent)
	}
	authResumeAttempt(m, authResumeState{}, retryableAbort(cut), later)
	if st, _ := authResumeStates.Read(m.Name); st.GaveUp != abortGaveUpPaused {
		t.Errorf("a login failure: %+v", st)
	}
	abortResumeStates.Remove(m.Name)
	stored, err := projectx.PauseOf(m.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	lifted, err := time.Parse(time.RFC3339Nano, stored.Lifted)
	if err != nil {
		t.Fatal(err)
	}
	cut = lifted.Add(time.Microsecond) // within the same second
	abortResumeAttempt(m, abState(t, m.Name), retryableAbort(cut), cut.Add(abortResumeFirstDelay+time.Second))
	if len(f.sent) != 1 {
		t.Errorf("one after the pause: %+v", abState(t, m.Name))
	}
}

// A live runtime that a stop is about to end takes no message, and the message goes back.
func TestAMessageForAStoppingRuntimeIsKept(t *testing.T) {
	p := newArrivalProbe(t)
	freshPeerRate(t)
	m := session.Meta{Name: "managed", ProjectID: p.project.ID, Kind: session.KindCodex, Driver: session.DriverManaged, Dir: p.repo}
	p.has(m)
	managedDrivers["codex"] = failingResume{}
	_, done := admitStop(p.project.ID, p.stored().ID, m.Name)
	p.ask(HandleProjectLift)
	t.Cleanup(done)
	msg := agents.PendingPeer{ID: "m1", From: "other", Intent: "notice", Message: "hello", QueuedAt: time.Now().Add(time.Second)}
	if err := agents.PutPendingPeer(m.Name, msg); err != nil {
		t.Fatal(err)
	}
	if deliverPendingPeer(m.Name, msg) || len(agents.PendingPeers(m.Name)) != 1 {
		t.Error("the message is gone")
	}
}

// An automatic notice whose Enter a stop cut off is refused, not sent with an unknown end.
func TestANoticeCutOffByAStopIsRefused(t *testing.T) {
	m, _, _, _ := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	pausable(t, m.Name)
	prev := submitPause
	t.Cleanup(func() { submitPause = prev })
	submitPause = func(time.Duration) { t.Cleanup(stopping(m.Name)) }
	if err := injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginNotice}); !errors.Is(err, errInjectPaused) {
		t.Errorf("answered %v", err)
	}
	if !pauseIsFree(projectsOver(readBack(t, m.Name))[0]) {
		t.Error("a pause waits for a send that is over")
	}
}

// What a kind does after the Enter, the watch of its composer, holds no pause up.
func TestAPauseDoesNotWaitForTheWatchOfASubmit(t *testing.T) {
	p := newGatePane(t, "gatepause", "healthy-wide", "healthy-wide")
	pausable(t, p.name)
	project := projectsOver(readBack(t, p.name))[0]
	read, watched := captureBootPane, false
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		s, err := read(ctx, pane)
		if got, _ := os.ReadFile(p.got); len(got) > 0 && !watched {
			watched = true
			if !pauseIsFree(project) {
				t.Error("the pause waits")
			}
		}
		return s, err
	}
	if err := injectSessionPrompt(p.name, "hello", agents.Origin{Kind: agents.OriginNotice}); err != nil || !watched {
		t.Errorf("watched %v: %v", watched, err)
	}
}

// The text of a cut-off message that cannot be taken out of the box stays there for the member. The
// message is not kept beside it, and nothing automatic is typed behind it.
func TestALeftMessageIsNotTypedAgain(t *testing.T) {
	m, _, keys, show := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	freshPeerRate(t)
	shortDelivery(t)
	session.WriteMeta(session.Meta{Name: "sender", Dir: t.TempDir(), Kind: session.KindClaude})
	pausable(t, m.Name)
	prev := submitPause
	stopped := func() {}
	t.Cleanup(func() { submitPause = prev })
	submitPause = func(time.Duration) {
		show(strings.Replace(composerFrame, "❯", "❯ a draft and hello there", 1)) // not the text alone, so not erased
		stopped = stopping(m.Name)
	}
	deliver := func(id, text string) (typed bool, wait int) {
		msg := agents.PendingPeer{ID: id, From: "sender", Intent: "notice", Message: text, QueuedAt: time.Now()}
		if err := agents.PutPendingPeer(m.Name, msg); err != nil {
			t.Fatal(err)
		}
		deliverPendingPeer(m.Name, msg)
		return strings.Contains(strings.Join(keys(), "\n"), text), len(agents.PendingPeers(m.Name))
	}
	if typed, wait := deliver("m1", "hello there"); !typed || wait != 0 {
		t.Errorf("cut off: typed %v, %d wait; keys %q", typed, wait, keys())
	}
	stopped()
	if typed, wait := deliver("m2", "another one"); typed || wait != 1 {
		t.Errorf("behind it: typed %v, %d wait", typed, wait)
	}
}

// Keys that a pause refused answered no plan: the member's decision after it goes through.
func TestRefusedKeysAnswerNoPlan(t *testing.T) {
	for _, body := range []string{`{"keys":["Enter"]}`, `{"seq":[{"k":"Enter"}]}`} {
		m, sid := planFileEnv(t, "")
		keys, _ := dialogPane(t)
		raisePlan(t, sid, "# Plan", "toolu_1")
		pause, lift := pausable(t, m.Name)
		pause()
		if rec := postInput(t, m.Name, body); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "project_paused") {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
		lift()
		if code, out := postPlanRespond(t, m.Name, `{"decision":"approve"}`, nil); code != http.StatusOK || len(keys()) != 1 {
			t.Errorf("after %s: %d %s, keys %q", body, code, out, keys())
		}
	}
}

// What was read before a change of a pause does not stand from before the change is stored.
func TestAPauseEndsWhatWasRead(t *testing.T) {
	p := newArrivalProbe(t)
	mark := agents.MarkHold()
	if !mark.Stands() {
		t.Fatal("a change is under way")
	}
	if _, err := changePause(context.Background(), p.project.ID, func(ctx context.Context, id string) (projectx.Project, error) {
		if mark.Stands() || agents.MarkHold().Stands() {
			t.Error("it stands during the change")
		}
		return projectx.LiftPause(ctx, id)
	}); err != nil {
		t.Fatal(err)
	}
	if mark.Stands() || !agents.MarkHold().Stands() {
		t.Error("after the change: the old mark stands, or a new one does not")
	}
}

func readBack(t *testing.T, name string) session.Meta {
	t.Helper()
	m, ok := session.ReadMeta(name)
	if !ok {
		t.Fatal("no record")
	}
	return m
}

// Once its Enter went out, no refusal of a later step puts a message back.
func TestAMessageWhoseEnterWentOutIsNotKept(t *testing.T) {
	m, _, keys, _ := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	freshPeerRate(t)
	shortDelivery(t)
	session.WriteMeta(session.Meta{Name: "sender", Dir: t.TempDir(), Kind: session.KindClaude})
	pause, _ := pausable(t, m.Name)
	msg := agents.PendingPeer{ID: "m1", From: "sender", Intent: "notice", Message: "hello", QueuedAt: time.Now()}
	if err := agents.PutPendingPeer(m.Name, msg); err != nil {
		t.Fatal(err)
	}
	before, paused := enterCount(keys()), false
	deliveryPaneBusy = func(string) bool {
		if !paused && enterCount(keys()) > before {
			paused = true
			pause()
		}
		return false
	}
	deliverPendingPeer(m.Name, msg)
	if !paused || enterCount(keys()) != before+1 || len(agents.PendingPeers(m.Name)) != 0 {
		t.Errorf("paused %v, %d Enters, %d messages wait", paused, enterCount(keys())-before, len(agents.PendingPeers(m.Name)))
	}
}

// Keys that waited behind a click are looked at again as they go out.
func TestKeysThatWaitedStopAtAPause(t *testing.T) {
	for body, passes := range map[string]bool{`{"keys":["Enter"]}`: false, `{"seq":[{"t":"1"}]}`: false, `{"keys":["Down"]}`: true} {
		t.Run(body, func(t *testing.T) {
			m, _, keys, _ := rejectedPlanReply(t, false)
			pause, _ := pausable(t, m.Name)
			gate := planKeyGate(m.Name)
			gate.Lock()
			before, done := len(keys()), make(chan *httptest.ResponseRecorder)
			go func() { done <- postInput(t, m.Name, body) }()
			time.Sleep(50 * time.Millisecond) // for the keys to reach the gate; too short, the test proves less
			pause()
			gate.Unlock()
			rec := <-done
			if (rec.Code == http.StatusOK) != passes || (len(keys()) > before) != passes {
				t.Errorf("%d %s, keys %q", rec.Code, rec.Body, keys()[before:])
			}
		})
	}
}

type lockedReply struct {
	agents.ThreadHandle
	during func()
}

func (h lockedReply) Snapshot() (agents.ThreadSnapshot, error) {
	return agents.ThreadSnapshot{Interaction: &agents.Interaction{ID: "q", Kind: agents.InteractionQuestion, Questions: []transcript.Question{
		{Question: "a", Options: []transcript.Option{{Label: "a1"}}}}}}, nil
}
func (h lockedReply) Respond(agents.InteractionReply) error { h.during(); return nil }

// A pause cannot be recorded while a runtime takes an answer, however long that is.
func TestAPauseWaitsForAnAnswer(t *testing.T) {
	p := newArrivalProbe(t)
	p.ask(HandleProjectLift)
	asked := false
	h := lockedReply{during: func() {
		asked = true
		if l := lockOf(p.project.ID); l.state.TryLock() {
			l.state.Unlock()
			t.Error("the pause could come in between")
		}
	}}
	if _, err := applyManagedAnswerAll(h, "own", []int{1}, arrival{}); err != nil || !asked {
		t.Errorf("asked %v: %v", asked, err)
	}
}

type slowResume struct {
	agents.Driver
	calls   *atomic.Int32
	release chan struct{}
}

func (d slowResume) Resume(session.Meta) (agents.ThreadHandle, error) {
	d.calls.Add(1)
	<-d.release
	return nil, errors.New("probe: no runtime")
}

// Two take-ups of one session go one after the other, so the first one's failure takes no note away
// that the second goes by.
func TestTakeUpsOfASessionTakeTurns(t *testing.T) {
	p := newArrivalProbe(t)
	p.has(session.Meta{Name: "managed", ProjectID: p.project.ID, Kind: session.KindCodex, Driver: session.DriverManaged, Dir: p.repo})
	p.set("managed", false)
	p.ask(HandleProjectLift)
	p.events["managed"] = p.at(t)
	d := slowResume{calls: &atomic.Int32{}, release: make(chan struct{})}
	managedDrivers["codex"] = d
	codes := make(chan string, 2)
	take := func() {
		_, out := p.signed(HandleProjectTakeUp, map[string]any{"session": "managed"})
		codes <- errCode(out)
	}
	go take()
	for d.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	go take()
	left := 2
	select {
	case code := <-codes:
		left--
		t.Errorf("the second did not wait: %s", code)
	case <-time.After(50 * time.Millisecond):
	}
	close(d.release)
	for range left {
		if code := <-codes; code == "nothing_held" {
			t.Error("one found nothing")
		}
	}
	if d.calls.Load() != 2 {
		t.Errorf("%d starts", d.calls.Load())
	}
}
