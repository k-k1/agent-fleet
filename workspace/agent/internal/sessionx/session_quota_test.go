package sessionx

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// useQuota sets the member's limit and what runs, for the test.
func useQuota(t *testing.T, limit int, running ...string) {
	t.Helper()
	prevLimit, prevLatest, prevRunning := quotaLimit, quotaLatestLimit, quotaRunning
	quotaLimit = func() int { return limit }
	quotaLatestLimit = func() int { return limit }
	quotaRunning = func() map[string]bool {
		m := map[string]bool{}
		for _, n := range running {
			m[n] = true
		}
		return m
	}
	t.Cleanup(func() { quotaLimit, quotaLatestLimit, quotaRunning = prevLimit, prevLatest, prevRunning })
}

func wantNoPlacesHeld(t *testing.T) {
	t.Helper()
	sessionQuota.mu.Lock()
	defer sessionQuota.mu.Unlock()
	if len(sessionQuota.inflight) != 0 {
		t.Errorf("places still held: %v", sessionQuota.inflight)
	}
}

func TestSessionPlaceIsJudgedAndTakenInOneStep(t *testing.T) {
	useQuota(t, 1)
	var (
		mu    sync.Mutex
		taken []*quotaClaim
		wg    sync.WaitGroup
	)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if c, ref := claimSessionPlace(session.KindClaude, string(rune('a'+i)), true); ref == nil {
				mu.Lock()
				taken = append(taken, c)
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if len(taken) != 1 {
		t.Fatalf("%d starts took the one place", len(taken))
	}
	taken[0].release()
	taken[0].release() // a second release must not free anyone else's place
	wantNoPlacesHeld(t)
}

func TestSessionPlaceCount(t *testing.T) {
	useQuota(t, 3, "a", "b")

	create, ref := claimSessionPlace(session.KindClaude, "", true)
	if ref != nil {
		t.Fatalf("third place refused: %+v", ref)
	}
	_, ref = claimSessionPlace(session.KindClaude, "c", true)
	if ref == nil || ref.Status != http.StatusTooManyRequests || ref.Code != errCodeQuotaSessions {
		t.Fatalf("fourth place = %+v, want 429 quota_sessions", ref)
	}
	for _, want := range []string{"3", "stop_session", "archive_child_session", "繰り返し試さないでください"} {
		if !strings.Contains(ref.Message, want) {
			t.Errorf("refusal lacks %q: %s", want, ref.Message)
		}
	}
	// A session that already counts takes no second place.
	again, ref := claimSessionPlace(session.KindClaude, "a", true)
	if ref != nil {
		t.Fatalf("a running session refused its own place: %+v", ref)
	}
	again.release()
	// Shell and SSM sessions take none.
	for _, kind := range []string{session.KindShell, session.KindSSM} {
		if _, ref := claimSessionPlace(kind, "sh", true); ref != nil {
			t.Errorf("%s refused: %+v", kind, ref)
		}
	}
	// A person's start goes over the limit, and is counted by the next judged one.
	person, ref := claimSessionPlace(session.KindClaude, "p", false)
	if ref != nil {
		t.Fatalf("a person's start refused: %+v", ref)
	}
	create.release()
	if _, ref := claimSessionPlace(session.KindClaude, "c", true); ref == nil {
		t.Error("the person's start in flight was not counted")
	}
	person.release()
	wantNoPlacesHeld(t)
}

// A create names its session once it has one; from then on the running session and its place are
// one.
func TestSessionPlaceOfANamedCreateIsCountedOnce(t *testing.T) {
	useQuota(t, 2, "new")
	create, _ := claimSessionPlace(session.KindClaude, "", false)
	create.named("new")
	other, ref := claimSessionPlace(session.KindClaude, "other", true)
	if ref != nil {
		t.Fatalf("the new session was counted twice: %+v", ref)
	}
	other.release()
	create.release()
	wantNoPlacesHeld(t)
}

func TestSessionPlaceAsksAgainBeforeRefusing(t *testing.T) {
	useQuota(t, 1, "a")
	quotaLatestLimit = func() int { return 2 }
	c, ref := claimSessionPlace(session.KindClaude, "b", true)
	if ref != nil {
		t.Fatalf("refused on a limit raised since: %+v", ref)
	}
	c.release()
}

// Only a start nobody pressed is refused: a tool's and an automatic one, never the member's Start.
func TestStartAtTheSessionLimit(t *testing.T) {
	for _, k := range carriedKinds {
		t.Run(k.label, func(t *testing.T) {
			c := newCarriedEnv(t, "")
			c.retiredStopped(t, k)
			if err := clearRetired("s"); err != nil {
				t.Fatal(err)
			}
			resumed := 0
			useLockingDriver(t, session.KindCodex, &lockingDriver{onResume: func() { resumed++ }})
			useQuota(t, 1, "other")

			for _, q := range []string{"?by_tool=1", "?origin=automatic"} {
				rec := c.start(t, q)
				if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), errCodeQuotaSessions) {
					t.Errorf("start%s = %d %s, want 429 quota_sessions", q, rec.Code, rec.Body.String())
				}
			}
			if resumed != 0 {
				t.Error("a refused start launched the session")
			}
			if rec := c.start(t, ""); rec.Code != http.StatusOK {
				t.Errorf("the member's Start = %d %s", rec.Code, rec.Body.String())
			}
			wantNoPlacesHeld(t)
		})
	}
}

// Input to a stopped Managed session starts it. The member's own goes over the limit; a peer's,
// an operator's and a notice's do not.
func TestManagedInputAtTheSessionLimit(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		refused    bool
	}{
		{"member", `{"prompt":"go on"}`, false},
		{"peer", `{"prompt":"go on","peer_from":"peerfrom","peer_intent":"request"}`, true},
		{"operator", `{"prompt":"go on","source":"operator"}`, true},
		{"report_to", `{"prompt":"go on","report_to":"conv"}`, true},
		{"notice", `{"prompt":"go on","source":"notice"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCarriedEnv(t, "")
			c.retiredStopped(t, carriedKinds[1])
			session.WriteMeta(session.Meta{Name: "peerfrom", Kind: session.KindClaude, Dir: t.TempDir()})
			if err := clearRetired("s"); err != nil {
				t.Fatal(err)
			}
			useQuota(t, 1, "other")

			rec := callHandler(HandleSessionInput, http.MethodPost, "s", tc.body)
			if got := strings.Contains(rec.Body.String(), errCodeQuotaSessions); got != tc.refused {
				t.Errorf("refused=%v, want %v: %d %s", got, tc.refused, rec.Code, rec.Body.String())
			}
			delivered := false
			select {
			case <-c.handle.got:
				delivered = true
			case <-time.After(time.Second):
			}
			if delivered == tc.refused {
				t.Errorf("delivered=%v, want %v", delivered, !tc.refused)
			}
			wantNoPlacesHeld(t)
		})
	}
}

func TestCreateAtTheSessionLimit(t *testing.T) {
	p := newCreateProbe(t)
	useQuota(t, 1, "other")
	spawn := map[string]any{"kind": "claude", "dir": p.repo, "origin": session.OriginSession,
		"origin_session": "parent1", "initial_prompt": "task"}
	rec := p.post(spawn, "")
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), errCodeQuotaSessions) {
		t.Fatalf("a child's create = %d %s, want 429 quota_sessions", rec.Code, rec.Body.String())
	}
	spawnInflight.mu.Lock()
	held := spawnInflight.n["parent1"]
	spawnInflight.mu.Unlock()
	if held != 0 {
		t.Errorf("the refused create kept %d child slot(s)", held)
	}
	if parent, _ := session.ReadMeta("parent1"); parent.ChildStarts != 0 {
		t.Errorf("the refused create was counted as a child start: %d", parent.ChildStarts)
	}
	// The Console's own create was judged by the Control Plane, and is judged again here against
	// what only the Agent sees.
	rec = p.post(map[string]any{"kind": "claude", "dir": p.repo}, "")
	if !strings.Contains(rec.Body.String(), errCodeQuotaSessions) {
		t.Errorf("the Console's create = %d %s, want quota_sessions", rec.Code, rec.Body.String())
	}
	// A schedule's new session is not judged, as the Control Plane does not judge it.
	rec = p.post(map[string]any{"kind": "claude", "dir": p.repo, "origin": session.OriginSchedule}, "")
	if strings.Contains(rec.Body.String(), errCodeQuotaSessions) {
		t.Errorf("a schedule's create was judged: %s", rec.Body.String())
	}
	wantNoPlacesHeld(t)
}

// A message already accepted and spooled is not lost to the limit: a target that stopped since it
// was found ready keeps it for a later delivery, while a new send is refused to its sender.
func TestSpooledPeerMessageIsKeptAtTheSessionLimit(t *testing.T) {
	c := newCarriedEnv(t, "")
	session.WriteMeta(session.Meta{Name: "peerfrom", Kind: session.KindClaude, Dir: t.TempDir()})
	c.retiredStopped(t, carriedKinds[1])
	if err := clearRetired("s"); err != nil {
		t.Fatal(err)
	}
	useQuota(t, 1, "other")
	p := agents.PendingPeer{ID: agents.NormalizeMsgID(""), From: "peerfrom", Intent: "request", Message: "go on",
		QueuedAt: pendingPeerNow()}
	if err := agents.PutPendingPeer("s", p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { agents.TakePendingPeer("s", p.ID) })
	if deliverPendingPeer("s", p) {
		t.Fatal("delivered over the limit")
	}
	if q := agents.PendingPeers("s"); len(q) != 1 || q[0].ID != p.ID {
		t.Fatalf("spool = %+v, want the message kept", q)
	}
	wantNoPlacesHeld(t)
}

// A runtime read as running can die before Resume starts it again: that is a start, judged like
// one. While it lives, its input is never refused, and it keeps its place until Resume is done.
func TestLiveManagedInputAtTheSessionLimit(t *testing.T) {
	c := newCarriedEnv(t, "")
	m := c.retiredStopped(t, carriedKinds[1])
	if err := clearRetired("s"); err != nil {
		t.Fatal(err)
	}
	m, _ = session.ReadMeta(m.Name)
	prev := managedAlive
	t.Cleanup(func() { managedAlive = prev })
	useQuota(t, 1, "other")
	for _, tc := range []struct {
		name  string
		looks []bool
		held  bool // another launch is refused during Resume
		dies  bool
	}{
		{name: "alive", looks: []bool{true, true}},
		{name: "died since it was read", looks: []bool{true, false}, dies: true},
	} {
		looks := tc.looks
		managedAlive = func(session.Meta) bool {
			v := looks[0]
			if len(looks) > 1 {
				looks = looks[1:]
			}
			return v
		}
		resumed := false
		useLockingDriver(t, session.KindCodex, &lockingDriver{onResume: func() {
			resumed = true
			sessionQuota.mu.Lock()
			defer sessionQuota.mu.Unlock()
			if sessionQuota.inflight["s"] != 1 {
				t.Errorf("%s: no place held during Resume: %v", tc.name, sessionQuota.inflight)
			}
		}})
		d, _ := driverOf(m)
		_, err := resumeManagedJudged(d, m, true, true, true)
		var ref *StartRefusalError
		if refused := errors.As(err, &ref) && ref.Ref.Code == errCodeQuotaSessions; refused != tc.dies || resumed == tc.dies {
			t.Errorf("%s: err=%v resumed=%v", tc.name, err, resumed)
		}
		wantNoPlacesHeld(t)
	}
}

// A switch or a recreate stops the session and starts it again: its place is held in between, so a
// start beside it cannot take it.
func TestRecreateHoldsTheSessionPlace(t *testing.T) {
	p := newCreateProbe(t)
	p.meta(session.Meta{Name: "old", Kind: session.KindClaude, Dir: p.repo, Origin: session.OriginUser})
	useQuota(t, 1)
	var during *SpawnRefusal
	launched := false
	launchTmuxFn = func(session.Meta, bool) error {
		launched = true
		c, ref := claimSessionPlace(session.KindClaude, "child", true)
		c.release()
		during = ref
		return errors.New("probe: launch refused")
	}
	rec := callHandler(HandleRecreateSession, http.MethodPost, "old", "")
	if !launched {
		t.Fatalf("recreate did not reach the launch: %d %s", rec.Code, rec.Body.String())
	}
	if during == nil || during.Code != errCodeQuotaSessions {
		t.Errorf("a start during the recreate = %+v, want quota_sessions", during)
	}
	wantNoPlacesHeld(t)
}

// What counts is what runs: a child its parent archived, and one the member restored but did not
// start, take no place.
func TestSessionPlaceSkipsArchivedAndStoppedSessions(t *testing.T) {
	p := newCreateProbe(t)
	p.meta(session.Meta{Name: "gone", Kind: session.KindClaude, Driver: session.DriverManaged, Archived: true})
	p.meta(session.Meta{Name: "restored", Kind: session.KindClaude, Driver: session.DriverManaged})
	p.meta(session.Meta{Name: "up", Kind: session.KindCodex, Driver: session.DriverManaged})
	prev := managedAlive
	t.Cleanup(func() { managedAlive = prev })
	managedAlive = func(m session.Meta) bool { return m.Name != "restored" }
	got := runningMeteredSessions()
	if !got["up"] || got["gone"] || got["restored"] {
		t.Errorf("running = %v, want only up of the three", got)
	}
}

// An automatic reviewer's verdict counts once the planner got it. A stopped planner at the session
// limit refuses the reply, and the review loop stays on for the reply to be sent again.
func TestRefusedReviewerReplyDoesNotEndTheReview(t *testing.T) {
	for _, tc := range []struct {
		name    string
		running []string
		refused bool
	}{
		{"at the limit", []string{"other"}, true},
		{"with a free place", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The limiter is package state: a send that arrived would make the same reply a duplicate for
			// a later test.
			prevRate := peerRate
			peerRate = &peerLimiter{sends: map[string][]time.Time{}, recent: map[string]time.Time{}}
			t.Cleanup(func() { peerRate = prevRate })
			c := newCarriedEnv(t, "")
			session.WriteMeta(session.Meta{Name: "rev", Kind: session.KindClaude, Dir: t.TempDir()})
			k := carriedKinds[1]
			session.WriteMeta(session.Meta{Name: "s", Kind: k.kind, Driver: k.driver, Dir: t.TempDir(),
				PlanReviewers: []session.PlanReviewer{{Path: "p.md", Reviewer: "rev", Auto: &session.PlanAuto{Enabled: true}}}})
			useQuota(t, 1, tc.running...)

			rec := postTo(t, HandleSessionInput, "s", "input",
				`{"prompt":"## Verdict\napprove\n","peer_from":"rev","peer_intent":"answer"}`)
			if got := strings.Contains(rec.Body.String(), errCodeQuotaSessions); got != tc.refused {
				t.Fatalf("refused=%v, want %v: %d %s", got, tc.refused, rec.Code, rec.Body.String())
			}
			if !tc.refused {
				select {
				case <-c.handle.got:
				case <-time.After(5 * time.Second):
					t.Fatal("nothing was delivered")
				}
			}
			m, _ := session.ReadMeta("s")
			if on := m.PlanReviewers[0].Auto.Enabled; on != tc.refused {
				t.Errorf("review loop on = %v, want %v", on, tc.refused)
			}
		})
	}
}

// claimCoordinator refuses after the place was taken, so it has to be given back there too.
func TestACreateRefusedAtTheCoordinatorClaimKeepsNoPlace(t *testing.T) {
	p := newCoordinatorProbe(t)
	p.coordinator(nil)
	useQuota(t, 10)
	status, out := p.coordinate(map[string]any{"coordinator_replaces": "someone-else"})
	if status != http.StatusConflict || errCode(out) != "coordinator_changed" {
		t.Fatalf("%d %v", status, out)
	}
	wantNoPlacesHeld(t)
}
