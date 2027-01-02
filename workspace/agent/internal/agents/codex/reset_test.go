package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func saidLine(text string) string {
	return `{"timestamp":"2027-01-02T00:00:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}}`
}

// newResettable is a live handle of session name in thread thr_test, with something said in it, and a
// server that starts thr_new.
func newResettable(t *testing.T, name string) (*mockCodexServer, *threadHandle, session.Meta) {
	t.Helper()
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, name)
	m := session.Meta{Name: name, Kind: session.KindCodex, Driver: session.DriverManaged, Dir: h.dir}
	h.slotSid = session.UUID(m.Dir, m.Name)
	registerCodexTestHandle(t, h)
	mock.mu.Lock()
	mock.threadRPC = func(string) (map[string]any, string) {
		return map[string]any{"thread": map[string]string{"id": "thr_new"}}, ""
	}
	mock.mu.Unlock()
	sids.Write(h.slotSid, "thr_test")
	_, write := logOf(t, "thr_test")
	write(saidLine("before the reset"))
	prev := agents.ResetBlock
	agents.ResetBlock = func(string, string) (string, error) { return "[block]", nil }
	t.Cleanup(func() { agents.ResetBlock = prev })
	return mock, h, m
}

func texts(m session.Meta) (out []string) {
	td, _ := readTranscript(m)
	for _, turn := range (agentImpl{}).WithPast(m, td).Turns {
		switch {
		case turn.Reset:
			out = append(out, "--")
		case len(turn.Parts) > 0:
			out = append(out, turn.Parts[0].Text)
		}
	}
	return out
}

func TestAResetMovesTheSessionToANewThread(t *testing.T) {
	mock, h, m := newResettable(t, "reset1")
	a := agentImpl{}
	st, err := a.ResetState(m)
	if err != nil || st.Conversation != "thr_test" || st.Empty {
		t.Fatalf("state %+v, %v", st, err)
	}
	if err := a.ResetConversation(m, "thr_other"); !errors.Is(err, agents.ErrResetChanged) {
		t.Fatalf("another conversation: %v", err)
	}
	if got := mock.methods(); strings.Contains(strings.Join(got, " "), "thread/") {
		t.Fatalf("calls for a refused reset: %v", got)
	}
	if err := a.ResetConversation(m, st.Conversation); err != nil {
		t.Fatal(err)
	}
	h.beside.Wait()
	// The block is in the thread before the session is, so no turn can be ahead of it.
	if got := strings.Join(mock.methods(), " "); !strings.Contains(got, "thread/start thread/settings/update thread/inject_items thread/unsubscribe") {
		t.Errorf("calls: %s", got)
	}
	if raw, _ := mock.lastCall("thread/inject_items"); !strings.Contains(string(raw), "thr_new") || !strings.Contains(string(raw), "[block]") {
		t.Errorf("injected %s", raw)
	}
	if h.tid != "thr_new" || sids.Read(h.slotSid) != "thr_new" {
		t.Errorf("the session is in %s / %s", h.tid, sids.Read(h.slotSid))
	}
	if !h.project.paid() {
		t.Error("the block is owed again")
	}
	if got := strings.Join(texts(m), "|"); got != "before the reset|--" {
		t.Errorf("the mirror: %s", got)
	}
	// A press from another tab: nothing was said since.
	if st, err := a.ResetState(m); err != nil || !st.Empty {
		t.Errorf("after the reset %+v, %v", st, err)
	}
	_, write := logOf(t, "thr_new")
	write(saidLine("after it"))
	if got := strings.Join(texts(m), "|"); got != "before the reset|--|after it" {
		t.Errorf("the mirror: %s", got)
	}
	var said []string
	for _, turn := range a.UsageTurns(m) {
		said = append(said, turn.Parts[0].Text)
	}
	if got := strings.Join(said, "|"); got != "before the reset|after it" {
		t.Errorf("usage reads %s", got)
	}
	src, ok := a.UsageSource(m)
	turns, fresh := src.Turns()
	if !ok || !fresh || len(turns) != 2 {
		t.Errorf("the fold reads %d turns, %v %v", len(turns), ok, fresh)
	}
	td, _ := readTranscript(m)
	all := a.WithPast(m, td).Turns
	for i := 1; i < len(all); i++ {
		if all[i].Idx <= all[i-1].Idx {
			t.Errorf("the numbers do not go up: %d after %d", all[i].Idx, all[i-1].Idx)
		}
	}
}

func TestAResetThatFailsKeepsTheThread(t *testing.T) {
	mock, h, m := newResettable(t, "reset2")
	a := agentImpl{}
	keeps := func(what string, want error) {
		t.Helper()
		err := a.ResetConversation(m, "thr_test")
		if err == nil || (want != nil && !errors.Is(err, want)) {
			t.Errorf("%s: %v", what, err)
		}
		if h.tid != "thr_test" || sids.Read(h.slotSid) != "thr_test" || len(left(h.slotSid, "")) != 0 {
			t.Errorf("%s: moved to %s", what, h.tid)
		}
	}
	h.mu.Lock()
	h.running = true
	h.mu.Unlock()
	keeps("during a turn", agents.ErrResetBusy)
	h.mu.Lock()
	h.running, h.inter = false, &agents.Interaction{}
	h.mu.Unlock()
	keeps("with a question", agents.ErrResetAsking)
	h.mu.Lock()
	h.inter = nil
	h.mu.Unlock()

	prev := resetLockWait
	resetLockWait = 10 * time.Millisecond
	lease, err := lifegate.Enter(context.Background(), m.Name)
	if err != nil {
		t.Fatal(err)
	}
	keeps("while input goes in", agents.ErrResetBusy)
	lease.Release()
	resetLockWait = prev

	mock.mu.Lock()
	mock.onInject = func(id json.RawMessage) {
		mock.write(map[string]any{"id": id, "error": map[string]any{"code": -32603, "message": "no"}})
	}
	mock.mu.Unlock()
	keeps("without the block", nil)
	h.beside.Wait()
	if raw, _ := mock.lastCall("thread/unsubscribe"); !strings.Contains(string(raw), "thr_new") {
		t.Errorf("the unused thread was kept: %s", raw)
	}
}

// A thread with no turn has no log, and a restarted daemon cannot resume it. The one started in its
// place is owed the block, and is not a second fork of what the session was forked from.
func TestAResetThreadThatIsLostGetsTheBlockAgain(t *testing.T) {
	mock, h, m := newResettable(t, "reset3")
	if err := (agentImpl{}).ResetConversation(m, "thr_test"); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	mock.threadRPC = func(method string) (map[string]any, string) {
		if method == "thread/resume" {
			return nil, "no rollout found for thread"
		}
		return map[string]any{"thread": map[string]string{"id": "thr_again"}}, ""
	}
	mock.mu.Unlock()
	m.ForkFrom = "thr_source"
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	h.mu.Lock()
	h.tid, h.alive = "", false
	h.mu.Unlock()
	if _, err := (managedDriver{}).resumeThread(m, h.client, 2); err != nil {
		t.Fatal(err)
	}
	if h.tid != "thr_again" {
		t.Errorf("in %s", h.tid)
	}
	if err := h.settleProject(h.client); err != nil {
		t.Fatal(err)
	}
	if raw, _ := mock.lastCall("thread/inject_items"); !strings.Contains(string(raw), "thr_again") {
		t.Errorf("the block went to %s", raw)
	}
	if _, forked := mock.lastCall("thread/fork"); forked {
		t.Error("forked again")
	}
}

// What a fork inherited is in the model's context, whatever was said in the thread since.
func TestAForkWithNothingOfItsOwnIsNotEmpty(t *testing.T) {
	_, _, m := newResettable(t, "reset4")
	root := [][]byte{
		[]byte(`{"type":"session_meta","payload":{"id":"` + historyRoot + `"}}`),
		taskStarted("", "A"), userSays("", "inherited"), taskComplete("", "A"),
	}
	sids.Write(session.UUID(m.Dir, m.Name), historyChild)
	handleFor(m.Name).tid = historyChild
	writeSlotRollout(t, m, historyRoot, root...)
	writeSlotRollout(t, m, historyChild, historyHeader(historyChild, historyRoot, len(root), len(bytes.Join(root, []byte("\n")))+1))
	st, err := (agentImpl{}).ResetState(m)
	if err != nil || st.Empty {
		t.Errorf("state %+v, %v", st, err)
	}
}

// The usage reading is of one moment: a reset between the stamp and the turns, or between the two
// readings of UsageTurns, neither hides a thread nor counts one twice.
func TestTheReadingsAreOfOneMoment(t *testing.T) {
	_, h, m := newResettable(t, "reset5")
	a := agentImpl{}
	src, ok := a.UsageSource(m)
	td, _ := readTranscript(m) // as a poll of the mirror holds it
	if !ok {
		t.Fatal("no source")
	}
	if err := a.ResetConversation(m, "thr_test"); err != nil {
		t.Fatal(err)
	}
	h.beside.Wait()
	_, write := logOf(t, "thr_new")
	write(saidLine("after it"))
	turns, fresh := src.Turns()
	if !fresh || len(turns) != 1 || turns[0].Parts[0].Text != "before the reset" {
		t.Errorf("the turns of the old stamp: %+v", turns)
	}
	var got []string
	for _, turn := range a.WithPast(m, td).Turns {
		got = append(got, turn.Parts[0].Text)
	}
	if strings.Join(got, "|") != "before the reset" {
		t.Errorf("a transcript read before the reset: %v", got)
	}
}

// A lost log is counted, so that cursors of before are not trusted.
func TestAGoneLogIsCounted(t *testing.T) {
	_, h, m := newResettable(t, "reset6")
	if err := (agentImpl{}).ResetConversation(m, "thr_test"); err != nil {
		t.Fatal(err)
	}
	h.beside.Wait()
	if err := os.Remove(rolloutPath("thr_test")); err != nil {
		t.Fatal(err)
	}
	rolloutPaths.forget("thr_test")
	td, _ := readTranscript(m)
	if got := (agentImpl{}).WithPast(m, td); got.Numbering == 0 || len(got.Turns) != 1 || !got.Turns[0].ResetGone {
		t.Errorf("numbering %d, %+v", got.Numbering, got.Turns)
	}
}

// The Control Plane gives up on a request after 30s: a move that cannot be made in time is not made.
func TestASlowResetDoesNotMoveLate(t *testing.T) {
	mock, h, m := newResettable(t, "reset7")
	prev := resetBudget
	t.Cleanup(func() { resetBudget = prev })
	slow := func(d time.Duration) {
		mock.mu.Lock()
		mock.threadRPC = func(string) (map[string]any, string) {
			time.Sleep(d)
			return map[string]any{"thread": map[string]string{"id": "thr_new"}}, ""
		}
		mock.mu.Unlock()
	}
	resetBudget = 100 * time.Millisecond
	slow(300 * time.Millisecond)
	if err := (agentImpl{}).ResetConversation(m, "thr_test"); err == nil {
		t.Fatal("moved after its time")
	}
	if h.tid != "thr_test" || sids.Read(h.slotSid) != "thr_test" {
		t.Errorf("in %s", h.tid)
	}
	resetBudget = prev
	slow(50 * time.Millisecond)
	if err := (agentImpl{}).ResetConversation(m, "thr_test"); err != nil {
		t.Fatal(err)
	}
}

// The ledger is written before the session's record of its thread. When that second write does not
// happen, the session was not reset: a lost fork is forked again.
func TestAResetThatCouldNotBeRecordedDidNotHappen(t *testing.T) {
	_, h, m := newResettable(t, "reset8")
	dir := filepath.Dir(sids.Path(h.slotSid))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	err := (agentImpl{}).ResetConversation(m, "thr_test")
	if cerr := os.Chmod(dir, 0o700); cerr != nil {
		t.Fatal(cerr)
	}
	if err == nil || len(left(h.slotSid, "")) != 0 {
		t.Fatalf("%v, ledger %+v", err, left(h.slotSid, ""))
	}
	// A stop between the two writes leaves the entry.
	if err := leftThreads.Write(h.slotSid, []leftThread{{ID: "thr_test"}}); err != nil {
		t.Fatal(err)
	}
	if got := left(h.slotSid, sids.Read(h.slotSid)); len(got) != 0 {
		t.Errorf("reads as reset: %+v", got)
	}
}

// One log gone or another is not the same numbering, though as many are missing.
func TestTheNumberingNamesWhichLogIsGone(t *testing.T) {
	_, h, m := newResettable(t, "reset9")
	_, first := logOf(t, "thr_a")
	first(saidLine("one"))
	_, second := logOf(t, "thr_b")
	second(saidLine("two"), saidLine("three"))
	if err := leftThreads.Write(h.slotSid, []leftThread{{ID: "thr_a", Span: 5}, {ID: "thr_b", Span: 5}}); err != nil {
		t.Fatal(err)
	}
	numbering := func() int {
		rolloutPaths.forget("thr_a")
		rolloutPaths.forget("thr_b")
		td, _ := readTranscript(m)
		return (agentImpl{}).WithPast(m, td).Numbering
	}
	if n := numbering(); n != 0 {
		t.Fatalf("all read: %d", n)
	}
	a, b := rolloutPath("thr_a"), rolloutPath("thr_b")
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	move(a, a+".away")
	withoutA := numbering()
	move(a+".away", a)
	move(b, b+".away")
	if withoutB := numbering(); withoutA == 0 || withoutB == 0 || withoutA == withoutB {
		t.Errorf("without a %d, without b %d", withoutA, withoutB)
	}
}

// The observer's connection can be stuck in a write. The move is answered, and input is let in.
func TestAStuckObserverDoesNotHoldTheReset(t *testing.T) {
	_, h, m := newResettable(t, "reset10")
	stuck, released := make(chan struct{}), make(chan struct{})
	prev := ReleaseObservedThread
	ReleaseObservedThread = func(string) { <-stuck; close(released) }
	t.Cleanup(func() { ReleaseObservedThread = prev })
	done := make(chan error, 1)
	go func() { done <- (agentImpl{}).ResetConversation(m, "thr_test") }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		lease, err := lifegate.Enter(ctx, m.Name)
		if err != nil {
			t.Fatal(err)
		}
		lease.Release()
	case <-time.After(10 * time.Second):
		t.Error("the answer waits for the observer")
	}
	close(stuck)
	<-released
	h.beside.Wait()
}

// The first reset of a session stops between its two writes, and its thread is then lost: nothing
// was reset, whatever the session is recorded in afterwards.
func TestAnUnfinishedFirstResetStaysUndone(t *testing.T) {
	mock, h, m := newResettable(t, "reset11")
	if err := leftThreads.Write(h.slotSid, []leftThread{{ID: "thr_test"}}); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	mock.threadRPC = func(method string) (map[string]any, string) {
		if method == "thread/resume" {
			return nil, "no rollout found for thread"
		}
		return map[string]any{"thread": map[string]string{"id": "thr_again"}}, ""
	}
	mock.mu.Unlock()
	h.mu.Lock()
	h.tid, h.alive = "", false
	h.mu.Unlock()
	if _, err := (managedDriver{}).resumeThread(m, h.client, 2); err != nil {
		t.Fatal(err)
	}
	if sids.Read(h.slotSid) != "thr_again" || (agentImpl{}).HasLeft(m, "thr_test") {
		t.Errorf("in %s, reads as reset", sids.Read(h.slotSid))
	}
}

// The ledger is read once: a read that fails after the first must not have it written away.
func TestUndoingAResetReadsTheLedgerOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const slot = "sid-once"
	want := []leftThread{{ID: "thr_a"}, {ID: "thr_b"}}
	if err := leftThreads.Write(slot, want); err != nil {
		t.Fatal(err)
	}
	sids.Write(slot, "thr_b") // thr_b's reset did not finish
	prev, reads := loadLeft, 0
	t.Cleanup(func() { loadLeft = prev })
	loadLeft = func(s string) ([]leftThread, bool, error) {
		if reads++; reads > 1 {
			return nil, false, errors.New("cannot be read")
		}
		return prev(s)
	}
	if err := dropUnfinishedReset(slot); err != nil {
		t.Fatal(err)
	}
	loadLeft = prev
	if got, _ := leftThreads.Read(slot); !slices.Equal(got, want[:1]) {
		t.Errorf("the ledger is %+v", got)
	}
}

// A thread that already holds the handover note is not given it again, and a request for one goes
// only into the idle thread it was meant for.
func TestWhoIsGivenTheNoteAndAskedForOne(t *testing.T) {
	mock, h, m := newResettable(t, "note")
	sids.Write(h.slotSid, "thr_note")
	_, write := logOf(t, "thr_note")
	write(`{"timestamp":"2026-06-29T00:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<agent_fleet_project_context>p</agent_fleet_project_context>"}]}}`)
	if !(agentImpl{}).Unstarted(m) {
		t.Error("a thread with the block alone")
	}
	write(`{"timestamp":"2026-06-29T00:00:02Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<agent_fleet_project_context><handover-note-text>n</handover-note-text></agent_fleet_project_context>"}]}}`)
	if (agentImpl{}).Unstarted(m) {
		t.Error("a thread that holds the note")
	}
	if err := (agentImpl{}).SendIfIdle(m, "thr_other", "write it"); !errors.Is(err, agents.ErrResetChanged) {
		t.Errorf("another thread: %v", err)
	}
	h.mu.Lock()
	h.running = true
	h.mu.Unlock()
	if err := (agentImpl{}).SendIfIdle(m, h.tid, "write it"); !errors.Is(err, agents.ErrResetBusy) {
		t.Errorf("during a turn: %v", err)
	}
	if got := strings.Join(mock.methods(), " "); strings.Contains(got, "turn/start") {
		t.Errorf("sent %s", got)
	}
}
