package sessionx

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

type afMissingSend struct {
	to, text string
	origin   agents.Origin
	poll     int // which look sent it
}

// afMissingStage drives tellAFServerMissing look by look: each poll runs the step hook, which
// stages what the next look sees (metas written, sessions up or down, first turns started).
type afMissingStage struct {
	alive   map[string]bool
	started map[string]bool
	sent    []afMissingSend
	polls   int
	step    func(poll int)
}

func stageAFMissing(t *testing.T, fail error) *afMissingStage {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	st := &afMissingStage{alive: map[string]bool{}, started: map[string]bool{}}
	oi, oa, ot, os, op, ow := afMissingInject, afMissingAlive, afMissingTurnStarted, afMissingSleep, afMissingPoll, afMissingWait
	afMissingInject = func(name, prompt string, origin agents.Origin) error {
		if fail != nil {
			return fail
		}
		st.sent = append(st.sent, afMissingSend{name, prompt, origin, st.polls})
		return nil
	}
	afMissingAlive = func(m session.Meta) bool { return st.alive[m.Name] }
	afMissingTurnStarted = func(m session.Meta) bool { return st.started[m.Name] }
	afMissingPoll, afMissingWait = time.Second, 60*time.Second
	afMissingSleep = func(time.Duration) {
		st.polls++
		if st.step != nil {
			st.step(st.polls)
		}
	}
	t.Cleanup(func() {
		afMissingInject, afMissingAlive, afMissingTurnStarted, afMissingSleep, afMissingPoll, afMissingWait = oi, oa, ot, os, op, ow
	})
	return st
}

func writeAFMissingMeta(name, parent string) {
	m := session.Meta{Name: name, Kind: session.KindCodex, Driver: session.DriverManaged, Dir: "/tmp", OriginSession: parent}
	if parent != "" {
		m.Origin = session.OriginSession
	}
	session.WriteMeta(m)
}

func (st *afMissingStage) targets() string {
	var to []string
	for _, s := range st.sent {
		to = append(to, s.to)
	}
	return strings.Join(to, ",")
}

// The driver's report must reach sessionx: without the seam filled, a failure is a log line only.
func TestAFServerFailedSeamIsWired(t *testing.T) {
	if codex.AFServerFailed == nil {
		t.Fatal("codex.AFServerFailed is nil: a codex thread that loses its af server stays silent (#5803)")
	}
}

// The failure reaches sessionx while the child is still being created: no meta yet, then a meta
// but no turn. The parent is told as soon as the meta names it; the child only once its launch
// task's turn has started, so the notice queues behind that task instead of running first.
func TestAFMissingWaitsForTheMetaAndTheFirstTurn(t *testing.T) {
	st := stageAFMissing(t, nil)
	st.alive["parent01"], st.alive["child01"] = true, true
	writeAFMissingMeta("parent01", "")
	st.step = func(poll int) {
		switch poll {
		case 2:
			writeAFMissingMeta("child01", "parent01")
		case 4:
			st.started["child01"] = true
		}
	}

	tellAFServerMissing("child01", "af_0123abcd", "MCP client for `af_0123abcd` timed out\nafter 30 seconds")

	if st.targets() != "parent01,child01" {
		t.Fatalf("told %q, want the parent and then the child", st.targets())
	}
	parent, self := st.sent[0], st.sent[1]
	if parent.poll != 2 {
		t.Fatalf("parent told on look %d, want 2 (the first look that reads the meta)", parent.poll)
	}
	if self.poll != 4 {
		t.Fatalf("child told on look %d, want 4 (the first look after its first turn started)", self.poll)
	}
	for _, s := range st.sent {
		if s.origin.Kind != agents.OriginNotice {
			t.Fatalf("origin = %q, want an Agent notice (it is not the user typing)", s.origin.Kind)
		}
		if !strings.HasPrefix(s.text, "[agent-fleet:notice kind=af-mcp-missing reply=none] ") {
			t.Fatalf("notice opens with %q", s.text)
		}
		if !strings.Contains(s.text, "af_0123abcd") || !strings.Contains(s.text, "timed out after 30 seconds") {
			t.Fatalf("notice does not name the server and the reason on one line: %q", s.text)
		}
	}
	if !strings.Contains(parent.text, "get_session_output(child01)") {
		t.Fatalf("parent notice does not say how to read the child: %q", parent.text)
	}
}

// A session nobody started has no parent to tell; a stopped parent is not woken for this.
func TestAFMissingSkipsAMissingOrStoppedParent(t *testing.T) {
	st := stageAFMissing(t, nil)
	st.alive["solo01"], st.alive["child02"] = true, true
	st.started["solo01"], st.started["child02"] = true, true
	writeAFMissingMeta("solo01", "")
	writeAFMissingMeta("parent02", "")
	writeAFMissingMeta("child02", "parent02")

	tellAFServerMissing("solo01", "af_0123abcd", "x")
	tellAFServerMissing("child02", "af_0123abcd", "x")

	if st.targets() != "solo01,child02" {
		t.Fatalf("told %q, want only the two live sessions themselves", st.targets())
	}
}

// A session found down is not proof: the codex resume reports the failure before it marks the
// handle alive, and may still wait up to 10 s on thread/settings/update. A session that comes up
// within that is told; one that stays down for afMissingDownFor was stopped and is left alone.
func TestAFMissingToleratesAResumeButNotAStop(t *testing.T) {
	st := stageAFMissing(t, nil)
	st.started["blip01"], st.started["gone01"] = true, true
	writeAFMissingMeta("blip01", "")
	writeAFMissingMeta("gone01", "")
	upAt := 11 // a resume whose settings RPC took its full 10 s and a bit
	st.step = func(poll int) {
		if poll == upAt {
			st.alive["blip01"] = true
		}
	}

	tellAFServerMissing("blip01", "af_0123abcd", "x")
	if st.targets() != "blip01" || st.sent[0].poll != upAt {
		t.Fatalf("told %q (look %v) after the session came up %d s in, want blip01 on look %d",
			st.targets(), st.sent, upAt, upAt)
	}

	st.sent, st.polls, st.step = nil, 0, nil
	tellAFServerMissing("gone01", "af_0123abcd", "x")
	if want := int(afMissingDownFor / afMissingPoll); len(st.sent) != 0 || st.polls != want {
		t.Fatalf("a stopped session: told %q after %d looks, want nothing after %d", st.targets(), st.polls, want)
	}
}

// A session that never starts a turn is not waited on for ever, and a refused send does not block.
func TestAFMissingGivesUpAndSurvivesARefusal(t *testing.T) {
	st := stageAFMissing(t, nil)
	st.alive["idle01"] = true
	writeAFMissingMeta("idle01", "")
	tellAFServerMissing("idle01", "af_0123abcd", "x")
	if len(st.sent) != 0 || st.polls != int(afMissingWait/afMissingPoll) {
		t.Fatalf("told %q after %d looks, want nothing after %d", st.targets(), st.polls, int(afMissingWait/afMissingPoll))
	}

	st2 := stageAFMissing(t, errors.New("question pending"))
	st2.alive["parent03"], st2.alive["child03"], st2.started["child03"] = true, true, true
	writeAFMissingMeta("parent03", "")
	writeAFMissingMeta("child03", "parent03")
	tellAFServerMissing("child03", "af_0123abcd", "x") // must return, not retry or block
}

// A target whose folder is being deleted is tried again: the delete may give up and leave it
// running. Parent and child are each told once.
func TestAFMissingIsRetriedWhileTheFolderIsBeingDeleted(t *testing.T) {
	st := stageAFMissing(t, nil)
	send := afMissingInject
	refusals := map[string]int{"parent04": 2, "child04": 3}
	afMissingInject = func(name, prompt string, origin agents.Origin) error {
		if refusals[name] > 0 {
			refusals[name]--
			return &StartRefusalError{&SpawnRefusal{Code: gitx.ErrCodeDeleteInProgress()}}
		}
		return send(name, prompt, origin)
	}
	st.alive["parent04"], st.alive["child04"], st.started["child04"] = true, true, true
	writeAFMissingMeta("parent04", "")
	writeAFMissingMeta("child04", "parent04")
	tellAFServerMissing("child04", "af_0123abcd", "x")
	if st.targets() != "parent04,child04" || st.sent[0].poll != 2 || st.sent[1].poll != 3 {
		t.Fatalf("sent %+v, want the parent on look 2 and the child on look 3", st.sent)
	}
}

// A parent's notice held back by a delete outlives the child: it is told once the delete gives up,
// although the child has stopped, or is gone, by then.
func TestAFMissingParentIsToldAfterTheChildStopped(t *testing.T) {
	for _, gone := range []bool{false, true} {
		st := stageAFMissing(t, nil)
		send := afMissingInject
		upAt := int(afMissingDownFor/afMissingPoll) + 5 // later than the child is given up on
		afMissingInject = func(name, prompt string, origin agents.Origin) error {
			if st.polls < upAt {
				return &StartRefusalError{&SpawnRefusal{Code: gitx.ErrCodeDeleteInProgress()}}
			}
			return send(name, prompt, origin)
		}
		st.alive["parent05"], st.alive["child05"] = true, true
		writeAFMissingMeta("parent05", "")
		writeAFMissingMeta("child05", "parent05")
		st.step = func(poll int) {
			if poll == 1 {
				st.alive["child05"] = false
				if gone {
					_ = os.Remove(session.MetaPath("child05"))
				}
			}
		}
		tellAFServerMissing("child05", "af_0123abcd", "x")
		if st.targets() != "parent05" || st.sent[0].poll != upAt {
			t.Fatalf("gone %v: sent %+v, want the parent alone on look %d", gone, st.sent, upAt)
		}
	}
}

// The live-only delivery never starts a Managed session: a session whose handle is gone (stopped
// after the caller looked) refuses instead of being resumed by the notice.
func TestInjectLiveSessionPromptDoesNotResume(t *testing.T) {
	h, _ := useOriginFake(t, "live_only01")
	err := injectLiveSessionPrompt("live_only01", "[agent-fleet:notice kind=af-mcp-missing reply=none] x", noticeOrigin)
	if !errors.Is(err, errInjectNotRunning) {
		t.Fatalf("inject = %v, want errInjectNotRunning", err)
	}
	select {
	case in := <-h.got:
		t.Fatalf("the stopped session was resumed and sent %q", in.Prompt)
	default:
	}
	// The same fake is reached by the ordinary path, so the refusal above is the live-only rule.
	if err := injectSessionPrompt("live_only01", "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("ordinary inject = %v", err)
	}
	if got := h.next(t).Prompt; got != "a watch fired" {
		t.Fatalf("ordinary inject sent %q", got)
	}
}

// liveOnlyDriver hands out a live handle without starting anything, and counts starts.
type liveOnlyDriver struct{ *lockingDriver }

func (liveOnlyDriver) LiveHandle(session.Meta) (agents.ThreadHandle, bool) {
	return &lockingHandle{}, true
}

// The live-only delivery is input to a live runtime like any other: refused on a route the policy
// forbids (with the policy's code) and for an archived session, handed the live handle on an
// allowed route, and never a start.
func TestLiveOnlyInputIsJudgedLikeAnyLiveInput(t *testing.T) {
	home := writebackEnv(t)
	usePolicy(t, noSubscriptions)
	m := session.Meta{Name: "liveonly1", Dir: home, Kind: session.KindCodex, Driver: session.DriverManaged,
		LaunchRoute: &routes.Launch{Route: routes.RouteChatGPTSubscription, Binding: "chatgpt-subscription@a"}}
	session.WriteMeta(m)
	resumed := 0
	d := liveOnlyDriver{&lockingDriver{onResume: func() { resumed++ }}}
	launch := &routes.Launch{Route: routes.RouteOpenAIAPI, Binding: "OPENAI_API_KEY@k"}
	t.Cleanup(agentreg.SwapForTest(session.KindCodex, liveAgent{oneRouteAgent{Agent: AgentOf(session.KindCodex), launch: launch}}))

	_, err := liveManagedHandle(d, m)
	var re *StartRefusalError
	if !errors.As(err, &re) || re.Ref.Code != routes.CodePolicyForbidden {
		t.Fatalf("live-only input on a forbidden route: %v, want %s", err, routes.CodePolicyForbidden)
	}
	m.LaunchRoute = launch
	session.WriteMeta(m)
	if h, err := liveManagedHandle(d, m); err != nil || h == nil {
		t.Fatalf("live-only input on an allowed route: %v", err)
	}
	m.Archived = true
	session.WriteMeta(m)
	if _, err := liveManagedHandle(d, m); !errors.Is(err, errSessionArchived) {
		t.Fatalf("live-only input to an archived session: %v, want errSessionArchived", err)
	}
	if resumed != 0 {
		t.Fatalf("the live-only path started the runtime %d times", resumed)
	}
}
