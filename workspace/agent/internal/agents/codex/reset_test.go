package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	agents.ResetBlock = func(string) (string, error) { return "[block]", nil }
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
