package codex

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// asyncItem is the item as codex-cli 0.180.0 sends it.
func asyncItem(id string) map[string]any {
	return map[string]any{"type": "agentMessage", "id": id, "text": "Pick a letter\n- Letter A\n- Letter B",
		"phase": "final_answer", "delivery": "async",
		"questions": []map[string]any{{"title": "Pick a letter", "options": []string{"Letter A", "Letter B"}}}}
}

func userItem(id, text string) map[string]any {
	return map[string]any{"type": "userMessage", "id": id, "content": []map[string]any{{"type": "text", "text": text}}}
}

// askAsync sends the question the way the app-server does: once started, once completed.
func (m *mockCodexServer) askAsync(id string) {
	m.mu.Lock()
	turn := m.activeTurn
	m.mu.Unlock()
	for _, method := range []string{"item/started", "item/completed"} {
		m.notify(method, map[string]any{"threadId": "thr_test", "turnId": turn, "item": asyncItem(id)})
	}
}

func waitQuestion(t *testing.T, h *threadHandle, want string) {
	t.Helper()
	deadline := time.Now().Add(waitBackstop)
	for {
		snap, _ := h.Snapshot()
		got := ""
		if snap.Interaction != nil {
			got = snap.Interaction.ID
		}
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending question = %q, want %q", got, want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func startAsking(t *testing.T, name string) (*mockCodexServer, *threadHandle) {
	t.Helper()
	m, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, name)
	registerCodexTestHandle(t, h)
	if err := h.Send(agents.TurnInput{Prompt: "ask", ClientMessageID: "af_" + name}); err != nil {
		t.Fatal(err)
	}
	waitCodexState(t, h, agents.TurnRunning)
	m.askAsync("call_1")
	waitQuestion(t, h, "call_1")
	return m, h
}

func pick(id string, option int) agents.InteractionReply {
	return agents.InteractionReply{ID: id, Decision: agents.DecisionAnswer, Answers: []agents.InteractionAnswer{{Options: []int{option}}}}
}

const letterB = "<send_user_message_question_reply>\n" +
	`[{"answer":"Letter B","question":"Pick a letter","questionItemId":"[\"request_user_input_async\",\"call_1\",0]"}]` +
	"\n</send_user_message_question_reply>"

func inputText(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var p struct {
		Input []struct{ Text string } `json:"input"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Input) != 1 {
		t.Fatalf("input = %s (%v)", raw, err)
	}
	return p.Input[0].Text
}

func TestAsyncQuestionWhileTheTurnRuns(t *testing.T) {
	m, h := startAsking(t, "codex-async-running")
	meta := session.Meta{Name: h.name, Dir: h.dir, Kind: session.KindCodex, Driver: session.DriverManaged}

	snap, _ := h.Snapshot()
	if q := snap.Interaction.Questions; len(q) != 1 || q[0].Question != "Pick a letter" || len(q[0].Options) != 2 || q[0].Options[1].Label != "Letter B" {
		t.Fatalf("questions = %+v", q)
	}
	if snap.TurnState != agents.TurnWaitingInteraction {
		t.Errorf("turn state = %s", snap.TurnState)
	}
	if st := (agentImpl{}).LiveStateTraits().State(meta); st != "question" {
		t.Errorf("live state = %q, want question", st)
	}
	if id := PendingQuestionID(meta); id != "call_1" {
		t.Errorf("notification id = %q", id)
	}
	td := agents.TranscriptData{}
	managedEnrich(meta, &td)
	if td.PendingID != "call_1" || len(td.Pending) != 1 || td.Pending[0].ID != "call_1" {
		t.Errorf("transcript pending = %q %+v", td.PendingID, td.Pending)
	}

	if err := h.Respond(pick("call_1", 1)); err != nil {
		t.Fatal(err)
	}
	raw, ok := m.lastCall("turn/steer")
	if !ok || inputText(t, raw) != letterB {
		t.Fatalf("steer = %s, want %s", raw, letterB)
	}
	if m.callCount("turn/start") != 1 {
		t.Error("the answer of a running turn started another one")
	}
	if err := h.Respond(pick("call_1", 0)); !errors.Is(err, agents.ErrInteractionNotPending) {
		t.Errorf("second reply = %v", err)
	}
	m.askAsync("call_1") // a replay
	m.askAsync("call_2")
	waitQuestion(t, h, "call_2")
	if st := (agentImpl{}).LiveStateTraits().State(session.Meta{Name: h.name, Kind: session.KindCodex}); st != "" {
		t.Errorf("a Terminal session of the name reads %q", st)
	}
}

func TestAsyncQuestionOutlivesItsTurn(t *testing.T) {
	m, h := startAsking(t, "codex-async-ended")
	m.complete("completed")
	waitCodexState(t, h, agents.TurnCompleted)
	waitQuestion(t, h, "call_1")
	if err := h.Respond(pick("call_1", 1)); err != nil {
		t.Fatal(err)
	}
	waitCodexCalls(t, m, "turn/start", 2)
	raw, _ := m.lastCall("turn/start")
	if inputText(t, raw) != letterB {
		t.Fatalf("turn/start = %s", raw)
	}
	if m.callCount("turn/steer") != 0 {
		t.Error("steered a turn that had ended")
	}
	waitQuestion(t, h, "")
}

// The turn can end between the look at it and the steer.
func TestAsyncAnswerStartsATurnWhenTheSteerIsRefused(t *testing.T) {
	m, h := startAsking(t, "codex-async-race")
	m.mu.Lock()
	m.failNextSteer = true
	m.mu.Unlock()
	if err := h.Respond(pick("call_1", 1)); err != nil {
		t.Fatal(err)
	}
	m.complete("completed")
	waitCodexCalls(t, m, "turn/start", 2)
	raw, _ := m.lastCall("turn/start")
	if inputText(t, raw) != letterB {
		t.Fatalf("turn/start = %s", raw)
	}
	waitQuestion(t, h, "")
}

func TestAsyncAnswerThatDidNotArriveKeepsTheQuestion(t *testing.T) {
	t.Run("turn/start refused", func(t *testing.T) {
		m, h := startAsking(t, "codex-async-refused")
		m.complete("completed")
		waitCodexState(t, h, agents.TurnCompleted)
		m.mu.Lock()
		m.failNextStart = json.RawMessage(`{"code":-32000,"message":"usage limit"}`)
		m.mu.Unlock()
		if err := h.Respond(pick("call_1", 1)); err != nil {
			t.Fatal(err)
		}
		waitCodexState(t, h, agents.TurnFailed)
		waitQuestion(t, h, "call_1")
	})
	t.Run("connection gone", func(t *testing.T) {
		_, h := startAsking(t, "codex-async-gone")
		h.client.mu.Lock()
		h.client.closed = true
		h.client.mu.Unlock()
		if err := h.Respond(pick("call_1", 1)); !errors.Is(err, agents.ErrReplyNotTaken) {
			t.Fatalf("reply = %v, want not taken", err)
		}
		waitQuestion(t, h, "call_1")
		// Unless the thread shows that it did arrive.
		h.noteItem(h.client, "turn_1", wireItem{Type: "userMessage", Content: []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{{Type: "text", Text: letterB}}})
		waitQuestion(t, h, "")
	})
	t.Run("taken back from the queue", func(t *testing.T) {
		m, h := startAsking(t, "codex-async-unqueue")
		m.mu.Lock()
		m.failNextSteer = true
		m.mu.Unlock()
		if err := h.Respond(pick("call_1", 1)); err != nil {
			t.Fatal(err)
		}
		td := agents.TranscriptData{}
		managedEnrich(session.Meta{Name: h.name, Kind: session.KindCodex, Driver: session.DriverManaged}, &td)
		if len(td.QueuedItems) != 1 || td.QueuedItems[0].Text != "> Pick a letter\n\nLetter B" || len(td.Queued) != 1 || td.Queued[0] != td.QueuedItems[0].Text {
			t.Fatalf("queued = %+v %q", td.QueuedItems, td.Queued)
		}
		if _, err := h.RemoveQueued(td.QueuedItems[0].ID); err != nil {
			t.Fatal(err)
		}
		waitQuestion(t, h, "call_1")
	})
}

func TestOneReplyForOneAsyncQuestion(t *testing.T) {
	m, h := startAsking(t, "codex-async-once")
	var took atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := h.Respond(pick("call_1", 1)); err == nil {
				took.Add(1)
			} else if !errors.Is(err, agents.ErrInteractionNotPending) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if took.Load() != 1 || m.callCount("turn/steer") != 1 {
		t.Errorf("%d replies taken, %d sent", took.Load(), m.callCount("turn/steer"))
	}
}

func TestAsyncQuestionIsWithdrawn(t *testing.T) {
	t.Run("the member writes while the turn runs", func(t *testing.T) {
		m, h := startAsking(t, "codex-async-write")
		if err := h.Send(agents.TurnInput{Prompt: "peer", Origin: agents.Origin{Kind: agents.OriginPeer, From: "x"}}); !errorsIsQuestionPending(err) {
			t.Fatalf("a peer's message = %v, want question pending", err)
		}
		if queued, err := h.SendQueued(memberInput("never mind", "af_nm")); err != nil || queued {
			t.Fatalf("queued=%v err=%v", queued, err)
		}
		// Queued, it would wait until the model's sleep ends.
		raw, ok := m.lastCall("turn/steer")
		if !ok || inputText(t, raw) != "never mind" {
			t.Fatalf("steer = %s", raw)
		}
		waitQuestion(t, h, "")
	})
	t.Run("the member writes after the turn", func(t *testing.T) {
		m, h := startAsking(t, "codex-async-write2")
		m.complete("completed")
		waitCodexState(t, h, agents.TurnCompleted)
		if err := h.Steer(memberInput("something else", "af_se")); err != nil {
			t.Fatal(err)
		}
		waitCodexCalls(t, m, "turn/start", 2)
		waitQuestion(t, h, "")
	})
	for _, end := range []string{"failed", "interrupted"} {
		t.Run("the turn is "+end, func(t *testing.T) {
			m, h := startAsking(t, "codex-async-"+end)
			m.complete(end)
			waitQuestion(t, h, "")
		})
	}
	t.Run("cancel stops the turn that asked", func(t *testing.T) {
		m, h := startAsking(t, "codex-async-cancel")
		if err := h.Respond(agents.InteractionReply{ID: "call_1", Decision: agents.DecisionCancel}); err != nil {
			t.Fatal(err)
		}
		waitCodexState(t, h, agents.TurnCancelled)
		waitQuestion(t, h, "")
		if m.callCount("turn/interrupt") != 1 {
			t.Error("the sleeping turn was left running")
		}
	})
	t.Run("cancel leaves a later turn alone", func(t *testing.T) {
		m, h := startAsking(t, "codex-async-cancel2")
		h.mu.Lock()
		h.asks[0].turnID = "turn_0"
		h.mu.Unlock()
		if err := h.Respond(agents.InteractionReply{ID: "call_1", Decision: agents.DecisionCancel}); err != nil {
			t.Fatal(err)
		}
		waitQuestion(t, h, "")
		if m.callCount("turn/interrupt") != 0 || !h.Busy() {
			t.Error("a turn that did not ask was stopped")
		}
	})
	t.Run("a stop after the turn", func(t *testing.T) {
		m, h := startAsking(t, "codex-async-stop")
		m.complete("completed")
		waitCodexState(t, h, agents.TurnCompleted)
		if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
			t.Fatal(err)
		}
		waitQuestion(t, h, "")
		if got := askMarks.Read(h.slotSid); got != "call_1" {
			t.Errorf("mark = %q: the question would come back when the thread is resumed", got)
		}
	})
}

func TestAsyncReplyEnvelope(t *testing.T) {
	inter := &agents.Interaction{ID: "call_9"}
	it := wireItem{Type: "agentMessage", Delivery: "async", ID: "call_9"}
	if err := json.Unmarshal([]byte(`{"type":"agentMessage","delivery":"async","id":"call_9","questions":[
		{"title":"Run $deploy for @ops?\nNow","options":["<yes>","no"]},{"title":"Why?","options":null}]}`), &it); err != nil {
		t.Fatal(err)
	}
	inter, _ = it.question()
	got := asyncReply(inter, [][]string{{"<yes>"}, {"ask $me \"now\""}})
	want := replyOpen + "\n[" +
		`{"answer":"<yes>","question":"Run \u0024deploy for \u0040ops? Now","questionItemId":"[\"request_user_input_async\",\"call_9\",0]"},` +
		`{"answer":"ask $me \"now\"","question":"Why?","questionItemId":"[\"request_user_input_async\",\"call_9\",1]"}` +
		"]\n" + replyClose
	if got != want {
		t.Fatalf("envelope:\n%s\nwant:\n%s", got, want)
	}
	if ids := repliedAsks(got); !reflect.DeepEqual(ids, []string{"call_9"}) {
		t.Errorf("ids = %v", ids)
	}
	if r := readableReply(got); r != "> Run $deploy for @ops? Now\n\n<yes>\n\n> Why?\n\nask $me \"now\"" {
		t.Errorf("readable = %q", r)
	}
	for _, s := range []string{"hello", replyOpen, replyOpen + " x " + replyClose, replyOpen + "{}" + replyClose, "see " + got} {
		if readableReply(s) != s || repliedAsks(s) != nil {
			t.Errorf("%q was read as a reply", s)
		}
	}
	inter.Questions = inter.Questions[:1]
	inter.Questions[0].Question = strings.Repeat("a", 511) + "é"
	if r := parseReply(asyncReply(inter, [][]string{{"x"}})); len(r) != 1 || r[0].Question != strings.Repeat("a", 511) {
		t.Errorf("a long question was not cut at a character: %+v", r)
	}
	inter.ID = strings.Repeat("i", 600)
	if s := asyncReply(inter, [][]string{{"x"}}); strings.Contains(s, replyOpen) || !strings.HasSuffix(s, "\n\nx") {
		t.Errorf("an oversized id = %q", s)
	}
}

func TestRolloutShowsAnAsyncReplyReadably(t *testing.T) {
	line, _ := json.Marshal(map[string]any{"timestamp": "2026-12-29T00:00:00Z", "type": "response_item", "payload": map[string]any{
		"type": "message", "role": "user", "content": []map[string]any{{"type": "input_text", "text": letterB}}}})
	turns, _ := parseRollout([][]byte{line})
	if len(turns) != 1 || turns[0].Text != "> Pick a letter\n\nLetter B" {
		t.Fatalf("turns = %+v", turns)
	}
}

func TestAsyncQuestionsComeBackWithTheThread(t *testing.T) {
	turn := func(id, st string, items ...any) map[string]any {
		return map[string]any{"id": id, "status": st, "items": items}
	}
	// A list of strings under a key the question types use for objects.
	reasoning := map[string]any{"type": "reasoning", "id": "rs", "content": []string{"x"}, "summary": []string{}}
	for _, tc := range []struct {
		name    string
		turns   []any
		mark    string
		carried string
		want    string
	}{
		{name: "asleep", turns: []any{turn("t1", "inProgress", userItem("u1", "go"), reasoning, asyncItem("a"))}, want: "a"},
		{name: "ended", turns: []any{turn("t1", "completed", userItem("u1", "go"), asyncItem("a"))}, want: "a"},
		{name: "answered", turns: []any{turn("t1", "completed", asyncItem("call_1"), userItem("u2", letterB))}},
		{name: "one of two answered", turns: []any{turn("t1", "completed", asyncItem("call_1"), asyncItem("b"), userItem("u2", letterB))}, want: "b"},
		{name: "written past", turns: []any{turn("t1", "completed", asyncItem("a")), turn("t2", "completed", userItem("u2", "no"))}},
		{name: "interrupted", turns: []any{turn("t1", "interrupted", asyncItem("a"))}},
		{name: "one cancelled, the next answered", turns: []any{turn("t1", "completed", asyncItem("a"), asyncItem("call_1")), turn("t2", "completed", userItem("u2", letterB))}, mark: "a"},
		{name: "two withdrawn", turns: []any{turn("t1", "completed", asyncItem("a"), asyncItem("b"), asyncItem("c"))}, mark: "a\nc", want: "b"},
		{name: "withdrawn", turns: []any{turn("t1", "completed", asyncItem("a"))}, mark: "a"},
		{name: "asked after a withdrawn one", turns: []any{turn("t1", "completed", asyncItem("a"), asyncItem("b"))}, mark: "a", want: "b"},
		{name: "carried over", turns: []any{turn("t1", "completed", asyncItem("a"))}, carried: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock, client := stageManagedLaunch(t)
			mock.mu.Lock()
			mock.threadRPC = func(string) (map[string]any, string) {
				return map[string]any{"thread": map[string]any{"id": "thr-async", "turns": tc.turns}}, ""
			}
			mock.mu.Unlock()
			m := session.Meta{Name: "asyncres01", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
			dropTestHandle(t, m.Name)
			sid := session.UUID(m.Dir, m.Name)
			sids.Write(sid, "thr-async")
			t.Cleanup(func() { agentImpl{}.ClearResume(sid); status.RemoveCarried(sid) })
			if tc.mark != "" {
				askMarks.Write(sid, tc.mark)
			}
			if tc.carried != "" && !status.PutCarried(sid, status.Carried{Kind: "question", AskID: tc.carried, Questions: json.RawMessage(`[{}]`)}, "stopped") {
				t.Fatal("no carried question")
			}
			h, err := (managedDriver{}).resumeThread(m, client, 1)
			if err != nil {
				t.Fatal(err)
			}
			waitQuestion(t, h.(*threadHandle), tc.want)
		})
	}
}

// What the new connection delivered while the response was read stays; what only an older one
// delivered, and an answer still in the queue, do not come back.
func TestRestoreAsksKeepsWhatIsNewer(t *testing.T) {
	_, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-async-restore")
	ask := func(id string, cl *appClient) *asyncAsk {
		return &asyncAsk{inter: &agents.Interaction{ID: id}, cl: cl}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.running = true
	in := memberInput("the answer", "af_x")
	h.tq().Accept(in)
	h.asks = []*asyncAsk{ask("old", nil), ask("new", cl)}
	h.answering = map[string]*asyncAsk{"af_x": ask("queued", nil), "af_lost": ask("open", nil), "af_landed": ask("landed", nil)}
	h.restoreAsks(cl, []*asyncAsk{ask("queued", nil), ask("open", nil)})
	var got []string
	for _, a := range h.asks {
		got = append(got, a.inter.ID)
	}
	if !reflect.DeepEqual(got, []string{"open", "new"}) {
		t.Fatalf("asks = %v", got)
	}
	// The calls of the old connection fail only now.
	h.reopenAsk("af_lost")
	h.reopenAsk("af_landed")
	if len(h.asks) != 2 || len(h.answering) != 1 {
		t.Fatalf("a late failure changed the questions: %d waiting, %d on their way", len(h.asks), len(h.answering))
	}
}

// holdAnswer sends an answer whose steer stays unanswered until release is called.
func holdAnswer(t *testing.T, m *mockCodexServer, h *threadHandle) (release func(), result <-chan error) {
	t.Helper()
	gate := make(chan struct{})
	m.mu.Lock()
	m.steerReplyGate = gate
	m.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- h.Respond(pick("call_1", 1)) }()
	waitCodexCalls(t, m, "turn/steer", 1)
	return sync.OnceFunc(func() { close(gate) }), done
}

// The question's own completion can arrive while its answer is on the way.
func TestAsyncQuestionIsNotAskedAgainWhileItsAnswerIsOut(t *testing.T) {
	m, h := startAsking(t, "codex-async-out")
	release, result := holdAnswer(t, m, h)
	defer release()
	dispatchNotification(h.client, rpcMsg{Method: "item/completed", Params: json.RawMessage(
		`{"threadId":"thr_test","turnId":"turn_1","item":{"type":"agentMessage","id":"call_1","delivery":"async","questions":[{"title":"q"}]}}`)})
	if err := h.Respond(pick("call_1", 0)); !errors.Is(err, agents.ErrInteractionNotPending) {
		t.Fatalf("second reply = %v", err)
	}
	release()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	waitQuestion(t, h, "")
}

func TestAsyncAnswerRefusedAfterAStopIsNotReportedTaken(t *testing.T) {
	m, h := startAsking(t, "codex-async-stopped")
	m.mu.Lock()
	m.failNextSteer = true
	m.mu.Unlock()
	release, result := holdAnswer(t, m, h)
	h.mu.Lock() // what DropHandle does first; its own calls would wait behind the held steer
	h.alive, h.dropped = false, true
	h.mu.Unlock()
	release()
	if err := <-result; !errors.Is(err, agents.ErrReplyNotTaken) {
		t.Fatalf("reply = %v, want not taken: the answer went nowhere", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := h.tq().Len(); n != 0 {
		t.Errorf("%d inputs queued on a stopped handle", n)
	}
}

func TestStopThatDiscardsAnAsyncAnswerWithdrawsItsQuestion(t *testing.T) {
	m, h := startAsking(t, "codex-async-discard")
	m.mu.Lock()
	m.failNextSteer = true
	m.mu.Unlock()
	if err := h.Respond(pick("call_1", 1)); err != nil {
		t.Fatal(err)
	}
	res, err := h.Interrupt(agents.InterruptOpts{DiscardQueue: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Discard == nil || len(res.Discard.Items) != 1 || res.Discard.Items[0].Text != "> Pick a letter\n\nLetter B" {
		t.Fatalf("discard = %+v", res.Discard)
	}
	if got := askMarks.Read(h.slotSid); got != "call_1" {
		t.Errorf("marks = %q: the question would come back when the thread is resumed", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.answering) != 0 {
		t.Error("the discarded answer is still taken to be on its way")
	}
}

func TestDropHandleSettlesTheAsyncQuestion(t *testing.T) {
	m, h := startAsking(t, "codex-async-drop")
	h.mu.Lock()
	h.asks[0].turnID = "turn_0" // an earlier turn's, so its cancel stops nothing
	h.mu.Unlock()
	m.askAsync("call_2")
	if err := h.Respond(agents.InteractionReply{ID: "call_1", Decision: agents.DecisionCancel}); err != nil {
		t.Fatal(err)
	}
	waitQuestion(t, h, "call_2")
	DropHandle(h.name)
	if got := askMarks.Read(h.slotSid); got != "call_1\ncall_2" {
		t.Fatalf("mark = %q: the carried question would also wait on the resumed thread", got)
	}
	if err := h.Respond(pick("call_1", 0)); !errors.Is(err, agents.ErrInteractionNotPending) {
		t.Fatalf("reply after the stop = %v", err)
	}
}

// Idle stop reads a "question" row as a wait on the member unless the row also says that work goes on.
func TestManagedAsyncQuestionKeepsItsRunningTurnBusy(t *testing.T) {
	_, h := startAsking(t, "codex-async-busy")
	meta := session.Meta{Kind: session.KindCodex, Name: h.name, Dir: h.dir, Driver: session.DriverManaged}
	check := func(when, stored string, busy bool) {
		t.Helper()
		status.Persist(session.UUID(meta.Dir, meta.Name), stored)
		if li := New().WireLive(meta, true); li.State != "question" || li.BackgroundBusy != busy {
			t.Errorf("%s: state %q busy %v, want question and busy %v", when, li.State, li.BackgroundBusy, busy)
		}
	}
	check("turn running", "working", true)
	check("turn ended", "idle", false)
	h.mu.Lock()
	h.inter = &agents.Interaction{ID: "item_q", Kind: agents.InteractionQuestion}
	h.mu.Unlock()
	check("a question that holds the turn", "working", false)
}

// The notifier runs beside the event loop: by the time it reads, the next turn may have asked.
func TestQuestionLeftByTurnIsTheEndedTurns(t *testing.T) {
	metaOf := func(h *threadHandle) session.Meta {
		return session.Meta{Kind: session.KindCodex, Name: h.name, Dir: h.dir, Driver: session.DriverManaged}
	}
	// completeAndRead ends the turn and reads what it left after meanwhile has run.
	completeAndRead := func(t *testing.T, m *mockCodexServer, h *threadHandle, end string, meanwhile func()) (string, json.RawMessage) {
		t.Helper()
		told, release := make(chan struct{}, 4), make(chan struct{})
		type left struct {
			id        string
			questions json.RawMessage
		}
		got := make(chan left, 4)
		agents.SetStateNotifier(func(sid, _, _, _ string) {
			if sid != h.slotSid {
				return
			}
			told <- struct{}{}
			<-release
			id, questions := QuestionLeftByTurn(metaOf(h))
			got <- left{id, questions}
		})
		t.Cleanup(func() { agents.SetStateNotifier(nil) })
		m.complete(end)
		select {
		case <-told:
		case <-time.After(waitBackstop):
			t.Fatal("the turn's end was not told")
		}
		meanwhile()
		close(release)
		l := <-got
		return l.id, l.questions
	}

	t.Run("the turn left one", func(t *testing.T) {
		m, h := startAsking(t, "codex-left-one")
		id, questions := completeAndRead(t, m, h, "completed", func() { m.askAsync("call_2") })
		if id != "call_1" || !strings.Contains(string(questions), "Letter A") {
			t.Errorf("left %q %s, want call_1 with its options", id, questions)
		}
	})
	t.Run("the next turn asked", func(t *testing.T) {
		m, cl := newMockCodexServer(t)
		h := newCodexTestHandle(t, cl, "codex-left-none")
		registerCodexTestHandle(t, h)
		if err := h.Send(agents.TurnInput{Prompt: "one", ClientMessageID: "af_one"}); err != nil {
			t.Fatal(err)
		}
		waitCodexState(t, h, agents.TurnRunning)
		id, _ := completeAndRead(t, m, h, "completed", func() {
			waitCodexState(t, h, agents.TurnCompleted)
			if err := h.Send(agents.TurnInput{Prompt: "two", ClientMessageID: "af_two"}); err != nil {
				t.Fatal(err)
			}
			waitCodexState(t, h, agents.TurnRunning)
			m.askAsync("call_1")
			waitQuestion(t, h, "call_1")
		})
		if id != "" {
			t.Errorf("left %q, want none: the turn that ended asked nothing", id)
		}
	})
	t.Run("the turn was stopped", func(t *testing.T) {
		m, h := startAsking(t, "codex-left-stopped")
		if id, _ := completeAndRead(t, m, h, "interrupted", func() {}); id != "" {
			t.Errorf("left %q, want none", id)
		}
	})
}
