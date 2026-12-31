package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// presenting counts the attempts the reader started. One left behind by a test would read what the
// next one sets.
var presenting sync.WaitGroup

func init() { goPresent = func(f func()) { presenting.Go(f) } }

func withProjectBlock(t *testing.T, f func(string) (string, error)) {
	t.Helper()
	prev, pause := agents.ProjectBlock, projectRetry
	agents.ProjectBlock, projectRetry = f, time.Millisecond
	t.Cleanup(func() {
		presenting.Wait()
		agents.ProjectBlock, projectRetry = prev, pause
	})
}

func (m *mockCodexServer) methods() (out []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.calls {
		out = append(out, c.Method)
	}
	return out
}

func (m *mockCodexServer) compacted(thread string) {
	for _, step := range []string{"item/started", "item/completed"} {
		m.notify(step, map[string]any{"threadId": thread, "turnId": "t", "item": map[string]any{"type": "contextCompaction", "id": "c"}})
	}
}

func waitInjected(t *testing.T, m *mockCodexServer, n int) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); strings.Count(strings.Join(m.methods(), " "), "thread/inject_items") < n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("calls: %v", m.methods())
		}
	}
}

func TestACompactionPresentsTheProjectAgain(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock1")
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(name string) (string, error) {
		if name != "sblock1" {
			return "", nil
		}
		return "[block]" + projectClose + "[end]", nil
	})
	mock.compacted("another-thread")
	mock.compacted("thr_test")
	waitInjected(t, mock, 1)
	raw, _ := mock.lastCall("thread/inject_items")
	var p struct {
		ThreadID string `json:"threadId"`
		Items    []json.RawMessage
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.ThreadID != "thr_test" || len(p.Items) != 1 {
		t.Fatalf("injected %s, %v", raw, err)
	}
	if !strings.Contains(string(p.Items[0]), `"role":"user"`) || !strings.Contains(string(p.Items[0]), "[block]") {
		t.Errorf("the item is %s", p.Items[0])
	}
	// The log holds the item as a message of the user. It is none.
	if turn, _, ok := parseResponseItem(p.Items[0], "", 0, "", ""); ok {
		t.Errorf("the mirror shows %+v", turn)
	}
	// Twice in one turn is ordinary.
	mock.compacted("thr_test")
	waitInjected(t, mock, 2)
	if err := h.settleProject(cl); err != nil { // waits for the answer, which the worker still needs
		t.Fatal(err)
	}
}

// sent is the order of what reached the thread.
func (m *mockCodexServer) sent() string {
	var out []string
	for _, c := range m.methods() {
		switch c {
		case "turn/start", "turn/steer", "thread/inject_items":
			out = append(out, c)
		}
	}
	return strings.Join(out, " ")
}

// What did not get in is presented before the next turn, and the turn does not wait for ever.
func TestAnOwedProjectGoesAheadOfTheNextTurn(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	mock.autoComplete = true
	h := newCodexTestHandle(t, cl, "sblock2")
	registerCodexTestHandle(t, h)
	broken := errors.New("unreadable")
	asked := 0
	withProjectBlock(t, func(string) (string, error) { asked++; return "[block]", broken })
	h.project.compacted()
	h.presentProject(cl)
	if asked != 3 || mock.sent() != "" {
		t.Fatalf("asked %d times, calls %v", asked, mock.methods())
	}
	send := func(id string) {
		if err := h.Send(agents.TurnInput{Prompt: "go", ClientMessageID: id}); err != nil {
			t.Fatal(err)
		}
		waitPumpDone(t, h)
	}
	send("m1")
	if got := mock.sent(); got != "turn/start" {
		t.Fatalf("while it cannot be told: %s", got)
	}
	broken = nil
	send("m2")
	send("m3")
	if s := mock.sent(); s != "turn/start thread/inject_items turn/start turn/start" {
		t.Errorf("the order is %s", s)
	}
}

// The reader notes the compaction itself, so a turn's end read right after it finds the debt.
func TestInputWaitsForTheProject(t *testing.T) {
	for _, how := range []string{"queued", "steered"} {
		t.Run(how, func(t *testing.T) {
			mock, cl := newMockCodexServer(t)
			h := newCodexTestHandle(t, cl, "sblock3")
			registerCodexTestHandle(t, h)
			withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
			answer := make(chan struct{})
			mock.mu.Lock()
			mock.onInject = func(id json.RawMessage) { <-answer; mock.result(id, map[string]any{}) }
			mock.mu.Unlock()
			startLong(t, mock, h)
			want := "turn/start thread/inject_items turn/start"
			done := make(chan error, 1)
			if how == "queued" {
				if err := h.Send(memberInput("next", "af_next")); err != nil {
					t.Fatal(err)
				}
				mock.compacted("thr_test")
				completeTurn(t, mock, h, 1)
				done <- nil
			} else {
				want = "turn/start thread/inject_items turn/steer"
				mock.compacted("thr_test")
				waitInjected(t, mock, 1)
				go func() { done <- h.Steer(memberInput("more", "af_more")) }()
			}
			waitInjected(t, mock, 1)
			time.Sleep(50 * time.Millisecond) // for input that would not wait
			if got := mock.sent(); got != "turn/start thread/inject_items" {
				t.Errorf("before the block is in: %s", got)
			}
			close(answer)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(waitBackstop); mock.sent() != want; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("the order is %s", mock.sent())
				}
			}
			completeTurn(t, mock, h, map[string]int{"queued": 2, "steered": 1}[how])
			waitPumpDone(t, h)
		})
	}
}

func TestTheReaderNotesTheCompaction(t *testing.T) {
	_, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock4")
	registerCodexTestHandle(t, h)
	hold := make(chan struct{})
	withProjectBlock(t, func(string) (string, error) { <-hold; return "", nil })
	params, _ := json.Marshal(map[string]any{"threadId": "thr_test", "item": map[string]any{"type": "contextCompaction"}})
	dispatchNotification(cl, rpcMsg{Method: "item/completed", Params: params})
	if state, _ := h.project.read(); state != blockGone {
		t.Errorf("the state is %v", state)
	}
	close(hold)
	if err := h.settleProject(cl); err != nil {
		t.Fatal(err)
	}
}

// logOf gives the thread a log and returns what writes it.
func logOf(t *testing.T, tid string) (path string, write func(lines ...string)) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "31")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, "rollout-2026-12-31T00-00-00-"+tid+".jsonl")
	return path, func(lines ...string) {
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Error(err)
		}
	}
}

const (
	compactedLine = `{"type":"compacted","payload":{}}`
	injectedLine  = `{"type":"response_item","payload":{"role":"user","content":[{"text":"` + projectOpen + `"}]}}`
)

// A request that was sent is carried out or not, whatever happened to its answer.
func TestTheBlockIsNotSentBesideOneThatIsOut(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock5")
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	wait := projectTimeout
	projectTimeout = 50 * time.Millisecond
	t.Cleanup(func() { projectTimeout = wait })
	_, write := logOf(t, h.tid)
	write(compactedLine)
	ids := make(chan json.RawMessage, 4)
	mock.mu.Lock()
	mock.onInject = func(id json.RawMessage) { ids <- id }
	mock.mu.Unlock()

	h.project.compacted()
	h.presentProject(cl)
	if n := mock.callCount("thread/inject_items"); n != 1 {
		t.Fatalf("sent %d times without an answer", n)
	}
	mock.result(<-ids, map[string]any{})
	projectTimeout = wait
	if err := h.settleProject(cl); err != nil || mock.callCount("thread/inject_items") != 1 {
		t.Errorf("after the late answer: %v, %s", err, mock.sent())
	}

	// The connection goes with the answer. The block had got in.
	h.project.compacted()
	lost := make(chan error, 1)
	go func() { lost <- h.settleProject(cl) }()
	<-ids
	write(compactedLine, injectedLine)
	mock2, cl2 := newMockCodexServer(t)
	h.project.reconnected(cl2) // before the old request is known to have failed
	cl.close()
	if err := <-lost; err == nil {
		t.Error("the lost request counts as done")
	}
	if err := h.settleProject(cl2); err != nil || mock2.sent() != "" {
		t.Errorf("on the new connection: %v, %s", err, mock2.sent())
	}
}

// The new connection hears of the thread as soon as it is resumed, which is before the handle is
// ready. What it hears counts, also when the log cannot be read.
func TestACompactionDuringTheReconnectIsKept(t *testing.T) {
	mock, cl := stageManagedLaunch(t)
	h := newCodexTestHandle(t, cl, "sblock16")
	h.client, h.gen, h.alive = nil, 0, false
	h.project.reconnected(new(appClient)) // the connection it had
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	path, write := logOf(t, h.tid)
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	mock.threadRPC = func(string) (map[string]any, string) {
		mock.compacted("thr_test")
		return map[string]any{"thread": map[string]string{"id": "thr_test"}}, ""
	}
	mock.mu.Unlock()
	m := session.Meta{Name: h.name, Dir: t.TempDir(), Kind: session.KindCodex}
	if _, err := (managedDriver{}).resumeThread(m, cl, 1); err != nil {
		t.Fatal(err)
	}
	presenting.Wait()
	if n := mock.callCount("thread/inject_items"); n != 1 {
		t.Errorf("sent %d times", n)
	}
	// The log, once it can be read, brings no second one.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write(compactedLine, injectedLine)
	if err := h.settleProject(cl); err != nil || mock.callCount("thread/inject_items") != 1 || !h.project.paid() {
		t.Errorf("after the log came back: %v, %s", err, mock.sent())
	}
}

// A block the new connection answered for can still wait for the turn to take it, so that the log
// has the compaction alone.
func TestAnAnsweredBlockIsNotDoubted(t *testing.T) {
	mock, cl := stageManagedLaunch(t)
	h := newCodexTestHandle(t, cl, "sblock17")
	h.client, h.gen, h.alive = nil, 0, false
	h.project.reconnected(new(appClient)) // the connection it had
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	_, write := logOf(t, h.tid)
	write(compactedLine)
	mock.mu.Lock()
	mock.threadRPC = func(string) (map[string]any, string) {
		mock.compacted("thr_test")
		return map[string]any{"thread": map[string]string{"id": "thr_test"}}, ""
	}
	mock.onSettings = func() {
		for deadline := time.Now().Add(waitBackstop); !h.project.paid() && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
	}
	mock.mu.Unlock()
	m := session.Meta{Name: h.name, Dir: t.TempDir(), Kind: session.KindCodex}
	if _, err := (managedDriver{}).resumeThread(m, cl, 1); err != nil {
		t.Fatal(err)
	}
	if n := mock.callCount("thread/inject_items"); n != 1 || !h.project.paid() {
		t.Errorf("sent %d times, paid %v", n, h.project.paid())
	}
}

func TestSubscribingKeepsWhatIsKnown(t *testing.T) {
	for _, c := range []struct {
		before   blockState
		answered bool
		want     blockState
	}{
		{blockThere, false, blockUnsure}, {blockThere, true, blockThere},
		{blockUnsure, false, blockUnsure}, {blockGone, false, blockGone}, {blockGone, true, blockGone},
	} {
		d := projectDebt{state: c.before, answered: c.answered}
		if d.subscribed(); d.state != c.want {
			t.Errorf("%+v became %v", c, d.state)
		}
	}
	// What an earlier connection answered says nothing about the time since.
	d := projectDebt{answered: true}
	d.reconnected(nil)
	d.settle(d.seq, blockThere) // by the log
	if d.subscribed(); d.state != blockUnsure {
		t.Errorf("after a reconnect: %v", d.state)
	}
}

func TestALogIsNotReadPastTheLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte(compactedLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := compactedSinceProject(ctx, path); !errors.Is(err, context.Canceled) {
		t.Errorf("read on: %v", err)
	}
}

func TestALogThatCannotBeReadIsReadAgain(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock6")
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	path, write := logOf(t, h.tid)
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	h.project.reconnected(cl)
	if err := h.settleProject(cl); err == nil {
		t.Error("a directory was read as the log")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write(compactedLine, injectedLine, compactedLine)
	if err := h.settleProject(cl); err != nil || mock.callCount("thread/inject_items") != 1 {
		t.Errorf("after the log came back: %v, %s", err, mock.sent())
	}
}

// A compaction during an attempt can take what the attempt puts in, so input waits for the next one.
func TestASecondCompactionGoesAheadOfTheInputToo(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock7")
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	startLong(t, mock, h)
	first := true
	mock.mu.Lock()
	mock.onInject = func(id json.RawMessage) { // the calls come one after the other
		if first {
			first = false
			h.project.compacted()
		}
		mock.result(id, map[string]any{})
	}
	mock.mu.Unlock()
	h.project.compacted()
	if err := h.Steer(memberInput("more", "af_more")); err != nil {
		t.Fatal(err)
	}
	if got := mock.sent(); got != "turn/start thread/inject_items thread/inject_items turn/steer" {
		t.Errorf("the order is %s", got)
	}
	completeTurn(t, mock, h, 1)
	waitPumpDone(t, h)
}

// Input that waits for the connection's other writers can be overtaken by a compaction.
func TestInputAtTheWriterIsHeldBack(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock9")
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	startLong(t, mock, h)
	cl.wmu.Lock()
	done := make(chan error, 1)
	go func() { done <- h.Steer(memberInput("more", "af_more")) }()
	waitAtTheWriter(t, cl)
	h.project.compacted()
	cl.wmu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := mock.sent(); got != "turn/start thread/inject_items turn/steer" {
		t.Errorf("the order is %s", got)
	}
	completeTurn(t, mock, h, 1)
	waitPumpDone(t, h)
}

// waitAtTheWriter waits until one call is registered, which is right before it waits for wmu.
func waitAtTheWriter(t *testing.T, cl *appClient) {
	t.Helper()
	for deadline := time.Now().Add(waitBackstop); ; time.Sleep(time.Millisecond) {
		cl.mu.Lock()
		n := len(cl.pending)
		cl.mu.Unlock()
		if n == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d calls wait", n)
		}
	}
}

// Between the lookup and the write the session can lose the role, or the thread its connection.
func TestABlockAtTheWriterCanBecomeVoid(t *testing.T) {
	for _, what := range []string{"role", "connection"} {
		t.Run(what, func(t *testing.T) {
			mock, cl := newMockCodexServer(t)
			h := newCodexTestHandle(t, cl, "sblock13")
			var mu sync.Mutex
			block := "[block]"
			withProjectBlock(t, func(string) (string, error) { mu.Lock(); defer mu.Unlock(); return block, nil })
			h.project.reconnected(cl)
			h.project.compacted()
			cl.wmu.Lock()
			done := make(chan error, 1)
			go func() { done <- h.settleProject(cl) }()
			waitAtTheWriter(t, cl)
			if what == "role" {
				mu.Lock()
				block = ""
				mu.Unlock()
			} else {
				h.project.reconnected(new(appClient))
			}
			h.project.compacted()
			cl.wmu.Unlock()
			err := <-done
			if n := mock.callCount("thread/inject_items"); n != 0 {
				t.Errorf("sent %d times", n)
			}
			if state, _ := h.project.read(); what == "role" && (err != nil || state != blockThere) ||
				what == "connection" && (err == nil || state != blockGone) {
				t.Errorf("the state is %v, %v", state, err)
			}
		})
	}
}

// The role can end, and the thread be compacted again, while the block is being looked up.
func TestALookupDoesNotAnswerForALaterCompaction(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock14")
	asked := 0
	withProjectBlock(t, func(string) (string, error) {
		if asked++; asked == 1 {
			h.project.compacted() // after the session was found to have the role, which it then lost
			return "[block]", nil
		}
		return "", nil
	})
	h.project.compacted()
	if err := h.settleProject(cl); err != nil || mock.sent() != "" || !h.project.paid() {
		t.Errorf("%v, sent %q", err, mock.sent())
	}
}

// The writer is shared by every Managed session, so it is not held while the storage is asked.
func TestTheWriterIsFreeDuringTheLookup(t *testing.T) {
	_, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock15")
	withProjectBlock(t, func(string) (string, error) {
		if !cl.wmu.TryLock() {
			t.Error("the lookup runs with the writer held")
			return "", nil
		}
		cl.wmu.Unlock()
		return "[block]", nil
	})
	h.project.compacted()
	if err := h.settleProject(cl); err != nil {
		t.Fatal(err)
	}
}

// A compaction before the block is written needs no second block.
func TestABlockSettlesWhatWasNotedBeforeIt(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock10")
	asked := 0
	withProjectBlock(t, func(string) (string, error) {
		if asked++; asked == 1 {
			h.project.compacted()
		}
		return "[block]", nil
	})
	h.project.compacted()
	if err := h.settleProject(cl); err != nil || mock.callCount("thread/inject_items") != 1 {
		t.Errorf("%v, %s", err, mock.sent())
	}
}

// Codex can take the item and fail afterwards. Only a refused request certainly did nothing.
func TestAFailedRequestIsLookedUpUnlessItWasRefused(t *testing.T) {
	for code, want := range map[int]int{-32603: 1, -32600: 2} {
		mock, cl := newMockCodexServer(t)
		h := newCodexTestHandle(t, cl, "sblock11")
		withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
		_, write := logOf(t, h.tid)
		first := true
		mock.mu.Lock()
		mock.onInject = func(id json.RawMessage) {
			if !first {
				mock.result(id, map[string]any{})
				return
			}
			first = false
			write(compactedLine, injectedLine)
			mock.write(map[string]any{"id": id, "error": map[string]any{"code": code, "message": "failed"}})
		}
		mock.mu.Unlock()
		h.project.compacted()
		h.presentProject(cl)
		if n := mock.callCount("thread/inject_items"); n != want || !h.project.paid() {
			t.Errorf("after %d: sent %d times, want %d", code, n, want)
		}
	}
}

// The limit holds for the whole wait, that for another attempt included.
func TestInputDoesNotWaitLongerThanTheLimit(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock12")
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	startLong(t, mock, h)
	mock.mu.Lock()
	mock.onInject = func(json.RawMessage) {}
	mock.mu.Unlock()
	wait := projectTimeout
	t.Cleanup(func() { projectTimeout = wait })
	h.project.compacted()
	h.project.slot() <- struct{}{} // an attempt that does not end
	projectTimeout = 100 * time.Millisecond
	if err := h.Steer(memberInput("more", "af_more")); err != nil {
		t.Fatal(err)
	}
	if got := mock.sent(); got != "turn/start turn/steer" || h.project.paid() {
		t.Errorf("sent %s", got)
	}
	completeTurn(t, mock, h, 1)
	waitPumpDone(t, h)
}

// The answer to a question the turn waits on resumes it, like any input.
func TestABlockingAnswerWaitsForTheProject(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock8")
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	startLong(t, mock, h)
	mock.ask()
	waitCodexState(t, h, agents.TurnWaitingInteraction)
	snap, _ := h.Snapshot()
	ids := make(chan json.RawMessage, 1)
	mock.mu.Lock()
	mock.onInject = func(id json.RawMessage) { ids <- id }
	mock.mu.Unlock()
	h.project.compacted()
	done := make(chan error, 1)
	go func() {
		done <- h.Respond(agents.InteractionReply{ID: snap.Interaction.ID, Decision: agents.DecisionAnswer,
			Answers: []agents.InteractionAnswer{{Options: []int{0}}}})
	}()
	id := <-ids
	select {
	case <-mock.clientResponse:
		t.Error("the answer went ahead of the block")
	case <-time.After(50 * time.Millisecond):
	}
	mock.result(id, map[string]any{})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-mock.clientResponse
	completeTurn(t, mock, h, 1)
	waitPumpDone(t, h)
}

func TestACompactionWithoutTheProjectIsFoundInTheLog(t *testing.T) {
	compacted := `{"type":"compacted","payload":{"message":"","replacement_history":[{"type":"message","role":"user","content":[{"type":"input_text","text":"` + projectOpen + `old"}]}]}}`
	injected := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + projectOpen + `x"}]}}`
	quoted := `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + projectOpen + ` \"compacted\""}]}}`
	for name, c := range map[string]struct {
		lines []string
		want  bool
	}{
		"never compacted": {[]string{quoted}, false},
		"missed":          {[]string{injected, compacted, quoted}, true},
		"presented":       {[]string{compacted, injected, quoted}, false},
		"second missed":   {[]string{compacted, injected, compacted}, true},
	} {
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(c.lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := compactedSinceProject(t.Context(), path); got != c.want || err != nil {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}
