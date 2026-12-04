package sessionx

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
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
	afMissingPoll, afMissingWait = time.Second, 20*time.Second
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

// One look that finds the session down is not proof (a resume holds the handle short of alive
// until it finishes); a session that stays down was stopped and is left alone.
func TestAFMissingToleratesABriefDownButNotAStop(t *testing.T) {
	st := stageAFMissing(t, nil)
	st.started["blip01"], st.started["gone01"] = true, true
	writeAFMissingMeta("blip01", "")
	writeAFMissingMeta("gone01", "")
	st.step = func(poll int) { st.alive["blip01"] = true }

	tellAFServerMissing("blip01", "af_0123abcd", "x")
	if st.targets() != "blip01" {
		t.Fatalf("told %q after a session came up on the second look, want blip01", st.targets())
	}

	st.sent, st.polls, st.step = nil, 0, nil
	tellAFServerMissing("gone01", "af_0123abcd", "x")
	if len(st.sent) != 0 || st.polls >= afMissingDownPolls {
		t.Fatalf("a stopped session: told %q after %d looks, want nothing and fewer than %d waits",
			st.targets(), st.polls, afMissingDownPolls)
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
