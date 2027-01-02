package sessionx

import (
	"errors"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

type resetEnv struct {
	t *testing.T
	p *projectProbe
	m session.Meta
	// typed is every command typed into the terminal; onType is what claude does with one.
	typed    []string
	onType   func() (bool, error)
	blocked  string
	stopped  bool
	resetSID int
}

// newResetEnv is a running coordinator with one thing said, its terminal faked.
func newResetEnv(t *testing.T) *resetEnv {
	t.Helper()
	e := &resetEnv{t: t, p: newCoordinatorProbe(t)}
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	e.m = e.p.coordinator(nil)
	slot := session.UUID(e.m.Dir, e.m.Name)
	writeLog(t, cfg, slot, "one")
	t.Setenv("AF_SESSION_NAME", e.m.Name)
	agents.NewSidStore("claude-reset-hook").Write(slot, "1")
	old, wait, poll := resetPane, resetConfirmWait, resetConfirmPoll
	t.Cleanup(func() { resetPane, resetConfirmWait, resetConfirmPoll = old, wait, poll })
	resetConfirmWait, resetConfirmPoll = 50*time.Millisecond, time.Millisecond
	// claude takes the command: a new id with an empty log, reported by its hook.
	e.onType = func() (bool, error) {
		e.resetSID++
		id := []string{clearedSID, "33333333-0000-4000-8000-00000000000c"}[e.resetSID-1]
		writeLog(t, cfg, id)
		claude.NormalizeHookStartSID(id, "clear")
		return true, nil
	}
	resetPane.alive = func(session.Meta) bool { return !e.stopped }
	resetPane.blocker = func(session.Meta) string { return e.blocked }
	resetPane.typeIn = func(_ session.Meta, command string) (bool, error) {
		e.typed = append(e.typed, command)
		return e.onType()
	}
	return e
}

func (e *resetEnv) press(check bool) (outcome, reason string) {
	e.t.Helper()
	status, out := e.p.signed(HandleProjectResetConversation, map[string]any{"session": e.m.Name, "check": check})
	if status != 200 {
		e.t.Fatalf("%d %v", status, out)
	}
	outcome, _ = out["outcome"].(string)
	reason, _ = out["reason"].(string)
	return outcome, reason
}

func (e *resetEnv) want(check bool, outcome, reason string, typed int) {
	e.t.Helper()
	o, r := e.press(check)
	if o != outcome || r != reason || len(e.typed) != typed {
		e.t.Fatalf("got %q %q, typed %q; want %q %q and %d typed", o, r, e.typed, outcome, reason, typed)
	}
}

func TestAResetTypesClearOnceAndWaitsForTheHook(t *testing.T) {
	e := newResetEnv(t)
	e.want(true, resetReady, "", 0)
	slot := session.UUID(e.m.Dir, e.m.Name)
	take := e.onType
	e.onType = func() (bool, error) {
		// Nothing else is typed into the session until the change is reported.
		if unlock, ok := lockTerminal(e.m.Name, 0); ok {
			unlock()
			t.Error("the terminal is free while the reset is typed")
		}
		return take()
	}
	e.want(false, resetDone, "", 1)
	if e.typed[0] != "/clear" || claude.LiveSID(slot) != clearedSID || !claude.HasReset(slot) {
		t.Errorf("typed %q, live %q", e.typed, claude.LiveSID(slot))
	}
	// A second press, another tab's too: the conversation is empty already.
	e.want(false, resetDone, "", 1)
}

func TestAnUnreportedResetIsNotTypedAgain(t *testing.T) {
	e := newResetEnv(t)
	take := e.onType
	e.onType = func() (bool, error) { return true, nil }
	e.want(false, resetUnconfirmed, "", 1)
	e.want(false, resetUnconfirmed, "", 1)
	e.want(true, resetUnconfirmed, "", 1)
	// The report arrives late: the conversation is the new one, and empty.
	take()
	e.want(false, resetDone, "", 1)
}

// An Enter whose fate is unknown counts as typed; keys that certainly did not go in do not.
func TestOnlyCertainlyUntypedKeysAreRefused(t *testing.T) {
	e := newResetEnv(t)
	e.onType = func() (bool, error) { return false, errors.New("no pane") }
	e.want(false, resetRefused, resetNotReady, 1)
	e.onType = func() (bool, error) { return true, errors.New("tmux died") }
	e.want(false, resetUnconfirmed, "", 2)
	e.want(false, resetUnconfirmed, "", 2)
}

func TestWhenAResetIsRefused(t *testing.T) {
	e := newResetEnv(t)
	for _, reason := range []string{resetBusy, resetAsking, resetDraft, resetNotReady} {
		e.blocked = reason
		e.want(false, resetRefused, reason, 0)
	}
	e.blocked = ""
	e.stopped = true
	e.want(false, resetRefused, resetStopped, 0)
	e.stopped = false
	agents.NewSidStore("claude-reset-hook").Remove(session.UUID(e.m.Dir, e.m.Name))
	e.want(false, resetRefused, resetOutdated, 0)

	codex := e.m
	codex.Kind, codex.Driver = session.KindCodex, session.DriverManaged
	if got := resetConversation(codex, false); got.Outcome != resetUnsupported || len(e.typed) != 0 {
		t.Errorf("codex: %+v", got)
	}
	other := session.Meta{Name: "plain", Kind: session.KindClaude, Dir: t.TempDir()}
	session.WriteMeta(other)
	e.m = other
	e.want(false, resetRefused, resetNotCoordinator, 0)
}

func TestTwoResetsAtOnceTypeOne(t *testing.T) {
	e := newResetEnv(t)
	take := e.onType
	var second conversationResetWire
	e.onType = func() (bool, error) {
		done := make(chan struct{})
		go func() { second = resetConversation(e.m, false); close(done) }()
		<-done
		return take()
	}
	e.want(false, resetDone, "", 1)
	if second.Outcome != resetRefused || second.Reason != resetBusy {
		t.Errorf("the second: %+v", second)
	}
}
