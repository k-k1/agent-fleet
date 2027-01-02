package sessionx

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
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
	// confirmed is the conversation the next confirmation names.
	confirmed string
	cfg       string
}

// newResetEnv is a running coordinator with one thing said, its terminal faked.
func newResetEnv(t *testing.T) *resetEnv {
	t.Helper()
	e := &resetEnv{t: t, p: newCoordinatorProbe(t)}
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	e.cfg = cfg
	e.m = e.p.coordinator(nil)
	slot := session.UUID(e.m.Dir, e.m.Name)
	writeLog(t, cfg, slot, "one")
	t.Setenv("AF_SESSION_NAME", e.m.Name)
	agents.NewSidStore("claude-reset-hook").Write(slot, "2")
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
	resetPane.typeIn = func(_ session.Meta, command string, _ func() bool, arm armFunc) (bool, error) {
		if _, err := arm(); err != nil {
			return false, err
		}
		e.typed = append(e.typed, command)
		return e.onType()
	}
	return e
}

func (e *resetEnv) press(check bool) (outcome, reason string) {
	e.t.Helper()
	if !check && e.confirmed == "" {
		e.confirmed = claude.LiveSID(session.UUID(e.m.Dir, e.m.Name))
	}
	body := map[string]any{"session": e.m.Name, "check": check, "conversation": e.confirmed}
	status, out := e.p.signed(HandleProjectResetConversation, body)
	if status != 200 {
		e.t.Fatalf("%d %v", status, out)
	}
	outcome, _ = out["outcome"].(string)
	reason, _ = out["reason"].(string)
	if c, ok := out["conversation"].(string); ok {
		e.confirmed = c
	}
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

	opencode := e.m
	opencode.Kind, opencode.Driver = session.KindOpencode, session.DriverManaged
	if got := resetConversation(opencode, false, "", ""); got.Outcome != resetUnsupported || len(e.typed) != 0 {
		t.Errorf("opencode: %+v", got)
	}
	// A Codex coordinator switched to the terminal is told the way back.
	codex := e.m
	codex.Kind, codex.Driver = session.KindCodex, ""
	if got := resetConversation(codex, false, "", ""); got.Reason != resetUseManaged || len(e.typed) != 0 {
		t.Errorf("codex in a terminal: %+v", got)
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
		go func() { second = resetConversation(e.m, false, "", ""); close(done) }()
		<-done
		return take()
	}
	e.want(false, resetDone, "", 1)
	if second.Outcome != resetRefused || second.Reason != resetBusy {
		t.Errorf("the second: %+v", second)
	}
}

// A dialog opened before a reset confirms nothing about the conversation after it.
func TestAnOldConfirmationDoesNotResetTheNewConversation(t *testing.T) {
	e := newResetEnv(t)
	e.want(true, resetReady, "", 0)
	old := e.confirmed
	e.want(false, resetDone, "", 1) // the other tab
	writeLog(t, e.cfg, clearedSID, "said since")
	e.confirmed = old
	e.want(false, resetRefused, resetChanged, 1)
}

// Nothing is typed when the note that keeps it from being typed twice cannot be written or read, or
// when the conversation cannot be read.
func TestAResetThatCannotBeSureTypesNothing(t *testing.T) {
	e := newResetEnv(t)
	slot := session.UUID(e.m.Dir, e.m.Name)
	note := agents.NewSidStore("claude-reset-typed").Path(slot)
	if err := os.MkdirAll(filepath.Join(note, "in-the-way"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.want(false, resetRefused, resetNotReady, 0)
	if err := os.RemoveAll(note); err != nil {
		t.Fatal(err)
	}
	writeLog(t, e.cfg, slot, "one")
	path := filepath.Join(e.cfg, "projects", "-tmp-repo", slot+".jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","mess`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.want(false, resetRefused, resetNotReady, 0)
}

// The real typing over a fake pane: Enter goes only into a box that holds the command alone, and the
// member's keys wait until then.
func TestTheEnterOfAResetNeedsTheCommandAlone(t *testing.T) {
	box := func(draft string) string {
		rule := strings.Repeat("\u2500", 40)
		return rule + "\n\u276f " + draft + "\n" + rule + "\n  \u23f5\u23f5 bypass permissions on (shift+tab to cycle)\n"
	}
	m := session.Meta{Name: "typing", Kind: session.KindClaude, Dir: t.TempDir()}
	old := resetKeys
	t.Cleanup(func() { resetKeys = old })
	var screen, state string
	var read bool
	var did []string
	resetKeys.pane = func(string) string { return "%1" }
	resetKeys.blocker = func(session.Meta, string) string { return "" }
	resetKeys.state = func(session.Meta) string { return state }
	resetKeys.pause = func(string) {}
	resetKeys.screen = func(string) (string, bool) {
		if typingGate(m.Name).TryRLock() {
			t.Error("the terminal takes keys while the command is in the box")
		}
		return screen, read
	}
	resetKeys.text = func(string, string) error { did = append(did, "text"); return nil }
	resetKeys.enter = func(string) error { did = append(did, "enter"); return nil }
	resetKeys.erase = func(string) error { did = append(did, "erase"); return nil }
	for _, tc := range []struct {
		name, screen, state string
		read                bool
		want                []string
	}{
		{"alone", box("/clear"), "idle", true, []string{"text", "enter"}},
		{"unreadable", "", "idle", false, []string{"text"}},
		{"more in the box", box("/clear and this"), "idle", true, []string{"text"}},
		{"a dialog instead of the box", "Do you want to proceed?\n\u276f 1. Yes\n", "idle", true, []string{"text"}},
		{"a permission asked", box("/clear"), "permission", true, []string{"text"}},
	} {
		screen, state, read, did = tc.screen, tc.state, tc.read, nil
		typed, _ := typeReset(m, "/clear", func() bool { return true }, noArm)
		if !slices.Equal(did, tc.want) || typed != slices.Contains(tc.want, "enter") {
			t.Errorf("%s: did %q, typed %v", tc.name, did, typed)
		}
		release := HoldTyping(m.Name) // free again
		release()
	}
}

// A command typed by hand is reported while the member's confirmation is being carried out: the
// conversation confirmed is gone, and nothing is typed into the next one.
func TestAReportThatArrivesMeanwhileStopsTheReset(t *testing.T) {
	e := newResetEnv(t)
	e.want(true, resetReady, "", 0)
	take := e.onType
	resetPane.blocker = func(session.Meta) string {
		take()
		writeLog(t, e.cfg, clearedSID, "said since")
		return ""
	}
	e.want(false, resetRefused, resetChanged, 0)
}

// The pane is chosen once the keys are held out, and the conversation is read again before the text
// and before the Enter.
func TestTheTypingOfAResetHoldsToOnePaneAndOneConversation(t *testing.T) {
	rule := strings.Repeat("\u2500", 40)
	composer := rule + "\n\u276f /clear\n" + rule + "\n  \u23f5\u23f5 bypass permissions on (shift+tab to cycle)\n"
	m := session.Meta{Name: "typing2", Kind: session.KindClaude, Dir: t.TempDir()}
	old := resetKeys
	t.Cleanup(func() { resetKeys = old })
	active := "%1"
	var did []string
	note := func(s string) { did = append(did, s) }
	resetKeys.pane = func(string) string { return active }
	resetKeys.blocker = func(_ session.Meta, pane string) string { note("look " + pane); return "" }
	resetKeys.state = func(session.Meta) string { return "idle" }
	resetKeys.pause = func(string) {}
	resetKeys.screen = func(pane string) (string, bool) { note("read " + pane); return composer, true }
	resetKeys.text = func(pane, _ string) error { note("text " + pane); return nil }
	resetKeys.enter = func(pane string) error { note("enter " + pane); return nil }
	resetKeys.erase = func(pane string) error { note("erase " + pane); return nil }

	// The member's keys are being written; the active pane changes before the reset gets its turn.
	release := HoldTyping(m.Name)
	done := make(chan struct{})
	go func() {
		_, _ = typeReset(m, "/clear", func() bool { return true }, noArm)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	active = "%2"
	release()
	<-done
	if want := []string{"look %2", "text %2", "read %2", "read %2", "enter %2"}; !slices.Equal(did, want) {
		t.Errorf("did %q", did)
	}

	for _, tc := range []struct {
		changesAfter int
		want         []string
	}{
		{0, []string{"look %2"}},
		{1, []string{"look %2", "text %2", "read %2", "erase %2"}},
	} {
		did = nil
		asked := 0
		_, err := typeReset(m, "/clear", func() bool { asked++; return asked <= tc.changesAfter }, noArm)
		if !errors.Is(err, errResetChanged) || !slices.Equal(did, tc.want) {
			t.Errorf("changed after %d looks: %v, did %q", tc.changesAfter, err, did)
		}
	}
}

type fakeManagedReset struct {
	state agents.ResetState
	err   error
	from  []string
}

func (f *fakeManagedReset) HasLeft(session.Meta, string) bool                  { return false }
func (f *fakeManagedReset) Unstarted(session.Meta) bool                        { return false }
func (f *fakeManagedReset) SendIfIdle(session.Meta, string, string) error      { return nil }
func (f *fakeManagedReset) ResetState(session.Meta) (agents.ResetState, error) { return f.state, f.err }
func (f *fakeManagedReset) ResetConversation(_ session.Meta, from string) error {
	f.from = append(f.from, from)
	return f.err
}

// A Managed session answers in the words of the Terminal one, so the Console needs no branch.
func TestTheAnswersOfAManagedReset(t *testing.T) {
	m := session.Meta{Name: "managed-reset", Kind: session.KindCodex, Driver: session.DriverManaged}
	for _, tc := range []struct {
		name, confirmed string
		check           bool
		agent           fakeManagedReset
		outcome, reason string
		did             bool
	}{
		{"check", "", true, fakeManagedReset{state: agents.ResetState{Conversation: "a"}}, resetReady, "", false},
		{"confirmed", "a", false, fakeManagedReset{state: agents.ResetState{Conversation: "a"}}, resetDone, "", true},
		{"an old confirmation", "a", false, fakeManagedReset{state: agents.ResetState{Conversation: "b"}}, resetRefused, resetChanged, false},
		{"already done", "a", false, fakeManagedReset{state: agents.ResetState{Conversation: "b", Empty: true}}, resetDone, "", false},
		{"busy", "a", false, fakeManagedReset{err: agents.ErrResetBusy}, resetRefused, resetBusy, false},
		{"asking", "", true, fakeManagedReset{err: agents.ErrResetAsking}, resetRefused, resetAsking, false},
		{"unreadable", "a", false, fakeManagedReset{err: errors.New("x")}, resetRefused, resetNotReady, false},
	} {
		res := resetManaged(m, &tc.agent, tc.check, tc.confirmed, "")
		if res.Outcome != tc.outcome || res.Reason != tc.reason || res.Typed != tc.did || (len(tc.agent.from) == 1) != tc.did {
			t.Errorf("%s: %+v, asked %v", tc.name, res, tc.agent.from)
		}
	}
}

// The block composed for a new thread counts once a reset took the session out of the old one: one
// that failed changes nothing, whatever replaces the thread later, and one that took holds for what
// replaces the new thread.
func TestTheBlockOfAResetThatFailedIsNotPresented(t *testing.T) {
	p := newCoordinatorProbe(t)
	m := p.coordinator(nil)
	m.Kind, m.Driver = session.KindCodex, session.DriverManaged
	session.WriteMeta(m)
	slot := session.UUID(m.Dir, m.Name)
	codex.RememberSid(slot, "old")
	stored, ok := projectPrompts.Read(m.Name)
	if !ok {
		t.Fatal("no stored prompt")
	}
	stored.Reset = &resetPromptBlock{From: "old", Block: "composed later"}
	if err := projectPrompts.Write(m.Name, stored); err != nil {
		t.Fatal(err)
	}
	given := func() bool {
		t.Helper()
		b, err := blockAfterCompaction(m.Name)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(b, "composed later")
	}
	codex.RememberSid(slot, "replaced for another reason")
	if given() {
		t.Error("presented after a reset that did not take")
	}
	ledger := filepath.Join(paths.AgentStateDir(), "codex-conversations")
	if err := os.MkdirAll(ledger, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ledger, slot+".json"), []byte(`[{"id":"old"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	codex.RememberSid(slot, "new")
	if !given() {
		t.Error("not presented to the new thread")
	}
	codex.RememberSid(slot, "in place of the new one")
	if !given() {
		t.Error("lost with the new thread")
	}
}

var noArm armFunc = func() (func(), error) { return func() {}, nil }

// arm can wait on a lock or a disk: what changed meanwhile is seen before the Enter, and what was
// kept is taken back.
func TestWhatChangesWhileTheNoteIsKeptStopsTheEnter(t *testing.T) {
	old := resetKeys
	t.Cleanup(func() { resetKeys = old })
	for name, change := range map[string]func(state *string, moved *bool){
		"a dialog opened":          func(state *string, _ *bool) { *state = "permission" },
		"the conversation changed": func(_ *string, moved *bool) { *moved = true },
	} {
		rule := strings.Repeat("\u2500", 40)
		state, moved, disarmed := "idle", false, false
		var did []string
		resetKeys.pane = func(string) string { return "%1" }
		resetKeys.blocker = func(session.Meta, string) string { return "" }
		resetKeys.state = func(session.Meta) string { return state }
		resetKeys.pause = func(string) {}
		resetKeys.screen = func(string) (string, bool) {
			return rule + "\n\u276f /clear\n" + rule + "\n  \u23f5\u23f5 bypass permissions on (shift+tab to cycle)\n", true
		}
		resetKeys.text = func(string, string) error { return nil }
		resetKeys.enter = func(string) error { did = append(did, "enter"); return nil }
		resetKeys.erase = func(string) error { did = append(did, "erase"); return nil }
		// A keep that fails presses no key into a dialog either.
		if _, err := typeReset(session.Meta{Name: "arm"}, "/clear", func() bool { return !moved }, func() (func(), error) {
			change(&state, &moved)
			return nil, errors.New("disk full")
		}); err == nil || slices.Contains(did, "enter") || state != "idle" && slices.Contains(did, "erase") {
			t.Errorf("%s with a failed keep: err %v, keys %q", name, err, did)
		}
		state, moved, did = "idle", false, nil
		typed, err := typeReset(session.Meta{Name: "arm"}, "/clear", func() bool { return !moved }, func() (func(), error) {
			change(&state, &moved)
			return func() { disarmed = true }, nil
		})
		if typed || err == nil || !disarmed || slices.Contains(did, "enter") || state != "idle" && len(did) != 0 {
			t.Errorf("%s: typed %v, err %v, disarmed %v, keys %q", name, typed, err, disarmed, did)
		}
	}
}
