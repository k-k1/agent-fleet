package acp

// Unit tests for the shared managed driver. The ACP server is stood in for by a fake over
// io.Pipe, and the tests cover the turn state machine (Send -> completed, queueing while
// running, interrupt -> cancelled, ledger idempotency) and the permission -> Interaction ->
// Respond round trip. The kinds' own tests cover what each kind wires in (its notifications,
// its transcript, its settings).

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// fakeACP is a scriptable ACP peer on the other end of the client's pipes.
type fakeACP struct {
	writes    *gatedWriter // the client's stdin, which a test can hold to keep a write in flight
	toClient  *io.PipeWriter
	mu        sync.Mutex
	prompts   []string // text of each session/prompt, in arrival order
	gotPrompt chan int64
	gotCancel chan struct{}
	gotResp   chan json.RawMessage
}

func newFakeACP(t *testing.T) (*Client, *fakeACP) {
	t.Helper()
	cIn, sOut := io.Pipe()
	sIn, cOut := io.Pipe()
	f := &fakeACP{toClient: sOut,
		gotPrompt: make(chan int64, 8),
		gotCancel: make(chan struct{}, 8),
		gotResp:   make(chan json.RawMessage, 8),
	}
	go f.serve(sIn)
	gw := &gatedWriter{w: cOut}
	f.writes = gw
	cl := testKind.NewClient(gw, cIn)
	t.Cleanup(func() { sOut.Close(); cOut.Close() })
	return cl, f
}

func (f *fakeACP) serve(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		if msg.Method == "" && len(msg.ID) > 0 {
			f.gotResp <- append(json.RawMessage(nil), sc.Bytes()...)
			continue
		}
		var id int64
		_ = json.Unmarshal(msg.ID, &id)
		switch msg.Method {
		case "session/prompt":
			var p struct {
				Prompt []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			text := ""
			for _, b := range p.Prompt {
				if b.Type == "text" {
					text = b.Text
					break
				}
			}
			f.mu.Lock()
			f.prompts = append(f.prompts, text)
			f.mu.Unlock()
			f.gotPrompt <- id
		case "session/cancel":
			f.gotCancel <- struct{}{}
		case "session/set_mode":
			f.reply(id, map[string]any{})
		default:
			if len(msg.ID) > 0 {
				f.reply(id, map[string]any{})
			}
		}
	}
}

// promptTexts is the text of each session/prompt received, in order.
func (f *fakeACP) promptTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.prompts...)
}

func (f *fakeACP) reply(id int64, result any) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	_, _ = f.toClient.Write(append(b, '\n'))
}

// send emits a server-initiated request or notification to the client.
func (f *fakeACP) send(v any) {
	b, _ := json.Marshal(v)
	_, _ = f.toClient.Write(append(b, '\n'))
}

// update emits a session/update notification with the given update object.
func (f *fakeACP) update(u any) {
	f.send(map[string]any{"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{"sessionId": "sess-1", "update": u}})
}

func newTestHandle(t *testing.T) (*Handle, *fakeACP) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cl, f := newFakeACP(t)
	h := NewHandle(testKind, Hooks{}, "s1", t.TempDir(), "slot-1")
	h.sid, h.cl, h.alive, h.state = "sess-1", cl, true, agents.TurnCompleted
	h.cl.Start(h.callbacks())
	// t.Cleanup is LIFO, so this wait, pushed after the t.Setenv("HOME", …) above, runs before
	// HOME is restored (pushed before it, it would run after the restore, which is too late).
	t.Cleanup(func() { endTurnsBeforeHomeRestore(t, h) })
	return h, f
}

// waitPumpIdle blocks until the handle's turn goroutine has drained (no queue and no running
// turn). Isolating HOME only holds once this wait has happened: if a test returns with a turn
// still running, MarkTurnEnd -> status.Persist runs after `t.Setenv` has restored HOME and
// writes to the real `~/.config/agent-fleet` (measured: a slot-1.json was left in the user's
// session-status/). Failing is the safe direction — leaving without the wait pollutes the
// real environment, so it is reported as a failure.
func waitPumpIdle(t *testing.T, h *Handle) {
	t.Helper()
	if !pumpIdleWithin(h, 30*time.Second) {
		t.Error("a turn is still running after the test ended: restoring HOME now would write to the real ~/.config/agent-fleet")
	}
}

func pumpIdleWithin(h *Handle, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		busy := h.pumping || h.running
		h.mu.Unlock()
		if !busy {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// endTurnsBeforeHomeRestore is the handle's cleanup. A test that failed with a turn still held
// by the fake (a mutation run, a real regression) would otherwise leave that turn to end after
// HOME is restored — measured: slot-1 completion-key and session-status files landed in the
// real ~/.local/state/agent-fleet. So it ends the turn itself by closing the client, while HOME
// is still the test's.
func endTurnsBeforeHomeRestore(t *testing.T, h *Handle) {
	t.Helper()
	if pumpIdleWithin(h, 10*time.Second) {
		return
	}
	t.Error("a turn is still running after the test: ending it by closing the client")
	h.mu.Lock()
	cl := h.cl
	h.mu.Unlock()
	if cl != nil {
		cl.MarkClosed()
	}
	if !pumpIdleWithin(h, 10*time.Second) {
		t.Error("a turn is still running after the test ended: restoring HOME now would write to the real ~/.config/agent-fleet")
	}
}

func waitState(t *testing.T, h *Handle, want agents.TurnState) {
	t.Helper()
	for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); {
		if h.TurnState() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("state never reached %s (now %s)", want, h.TurnState())
}

func TestSendCompletesTurn(t *testing.T) {
	h, f := newTestHandle(t)
	if err := h.Send(agents.TurnInput{Prompt: "hi", ClientMessageID: "m1"}); err != nil {
		t.Fatal(err)
	}
	id := <-f.gotPrompt
	waitState(t, h, agents.TurnRunning)
	f.reply(id, map[string]any{"stopReason": "end_turn"})
	waitState(t, h, agents.TurnCompleted)
	// Ledger: resending the same ClientMessageID is a no-op (it starts no new turn).
	if err := h.Send(agents.TurnInput{Prompt: "hi", ClientMessageID: "m1"}); err != nil {
		t.Fatal(err)
	}
	expectNoPrompt(t, h, f) // a duplicate ClientMessageID must not start a turn
}

func TestPromptUsageFromResult(t *testing.T) {
	const meta = `{"modelId":"grok-4.7","inputTokens":12,"outputTokens":3,"usage":{"numTurns":1}}`
	for _, tc := range []struct {
		name, result string
		state        agents.TurnState
		wantMeta     string
	}{
		{"completed", `{"stopReason":"end_turn","_meta":` + meta + `}`, agents.TurnCompleted, meta},
		{"cancelled", `{"stopReason":"cancelled","_meta":` + meta + `}`, agents.TurnCancelled, meta},
		{"absent", `{"stopReason":"end_turn"}`, agents.TurnCompleted, ""},
		{"null", `{"stopReason":"end_turn","_meta":null}`, agents.TurnCompleted, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := newTestHandle(t)
			var gotSID string
			var usage []string
			h.hooks.OnPromptUsage = func(sid string, meta json.RawMessage) {
				gotSID = sid
				usage = append(usage, string(meta))
			}
			if err := h.Send(agents.TurnInput{Prompt: "hi", ClientMessageID: "m1"}); err != nil {
				t.Fatal(err)
			}
			id := expectPrompt(t, f, "hi")
			f.reply(id, json.RawMessage(tc.result))
			waitPumpIdle(t, h)
			if got := h.TurnState(); got != tc.state {
				t.Errorf("turn state = %s, want %s", got, tc.state)
			}
			if tc.wantMeta == "" {
				if len(usage) != 0 {
					t.Errorf("unexpected usage callback: %v", usage)
				}
			} else if gotSID != "sess-1" || len(usage) != 1 || usage[0] != tc.wantMeta {
				t.Errorf("usage for %q = %v, want %s for sess-1", gotSID, usage, tc.wantMeta)
			}
		})
	}
}

func TestSteerQueuesBehindRunning(t *testing.T) {
	h, f := newTestHandle(t)
	_ = h.Send(agents.TurnInput{Prompt: "one", ClientMessageID: "m1"})
	first := <-f.gotPrompt
	waitState(t, h, agents.TurnRunning)
	if err := h.Steer(agents.TurnInput{Prompt: "two", ClientMessageID: "m2"}); err != nil {
		t.Fatal(err)
	}
	if got := waitingTexts(h); len(got) != 1 || got[0] != "two" {
		t.Fatalf("queue wrong: %v", got)
	}
	f.reply(first, map[string]any{"stopReason": "end_turn"})
	second := <-f.gotPrompt
	f.reply(second, map[string]any{"stopReason": "end_turn"})
	waitState(t, h, agents.TurnCompleted)
}

func TestInterruptCancels(t *testing.T) {
	h, f := newTestHandle(t)
	_ = h.Send(agents.TurnInput{Prompt: "loop", ClientMessageID: "m1"})
	id := <-f.gotPrompt
	waitState(t, h, agents.TurnRunning)
	if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
		t.Fatal(err)
	}
	<-f.gotCancel
	f.reply(id, map[string]any{"stopReason": "cancelled"})
	waitState(t, h, agents.TurnCancelled)
}

// A peer message queued behind a stuck turn is what the stop is pressed to free: it starts as
// the next turn. The member's own queued follow-up continues too (ADR 0105 decision 1), and a
// second stop discards it and hands it back (decisions 2 and 4).
func TestStopFreesPeerInputAndKeepsOwnForSecondStop(t *testing.T) {
	h, f := newTestHandle(t)
	queued, err := h.SendQueued(member("m1", "stuck"))
	if err != nil {
		t.Fatal(err)
	}
	if queued {
		t.Fatal("input to an idle session was reported as queued")
	}
	first := <-f.gotPrompt
	waitState(t, h, agents.TurnRunning)
	queued, err = h.SendQueued(peer("m2", "from a peer"))
	if err != nil {
		t.Fatal(err)
	}
	if !queued {
		t.Fatal("input behind a running turn was not reported as queued")
	}
	if err := h.Steer(member("m3", "own follow-up")); err != nil {
		t.Fatal(err)
	}
	mustInterrupt(t, h, agents.InterruptOpts{}, agents.StopFirst)
	<-f.gotCancel
	f.reply(first, map[string]any{"stopReason": "cancelled"})
	var second int64
	select {
	case second = <-f.gotPrompt:
	case <-time.After(hangGuard):
		t.Fatal("the peer message did not start a turn after the stop")
	}
	// The continued turn is held by the fake, so the pump is parked in it: the own follow-up must
	// still be queued behind it.
	if got := waitingTexts(h); !equal(got, []string{"own follow-up"}) {
		t.Errorf("queue after the continued turn started = %v, want the own follow-up still queued", got)
	}
	if got := f.promptTexts(); len(got) != 2 || got[1] != "from a peer" {
		t.Errorf("prompts = %q, want the peer message as the turn after the stop", got)
	}
	res := mustInterrupt(t, h, agents.InterruptOpts{}, agents.StopSecond)
	if res.Discard == nil || !equal(ids(res.Discard.Items), []string{"m3"}) {
		t.Fatalf("second stop discarded %+v, want the own follow-up", res.Discard)
	}
	<-f.gotCancel
	f.reply(second, map[string]any{"stopReason": "cancelled"})
	expectNoPrompt(t, h, f)
	_, discards, _ := settled(t, h)
	if len(discards) != 1 || discards[0].Items[0].Text != "own follow-up" {
		t.Errorf("kept discards = %+v, want the own follow-up returned", discards)
	}
	waitState(t, h, agents.TurnCancelled)
}

// Agent shutdown interrupts through the teardown path (AbortManaged → Abort): anything queued
// would otherwise start on the way down.
func TestAbortDiscardsQueuedInput(t *testing.T) {
	h, f := newTestHandle(t)
	_ = h.Send(agents.TurnInput{Prompt: "long", ClientMessageID: "m1"})
	id := <-f.gotPrompt
	waitState(t, h, agents.TurnRunning)
	_ = h.Send(peer("m2", "from a peer"))
	h.Abort()
	<-f.gotCancel
	// The cancelled turn is still held by the fake, so the pump cannot have taken anything yet.
	if got := waitingTexts(h); len(got) != 0 {
		t.Errorf("queue after shutdown interrupt = %v", got)
	}
	f.reply(id, map[string]any{"stopReason": "cancelled"})
	expectNoPrompt(t, h, f)
	items, discards, ep := settled(t, h)
	if len(items) != 0 || len(discards) != 0 || ep {
		t.Errorf("after shutdown: items %v, discards %v, episode %v (teardown keeps nothing)", items, discards, ep)
	}
	waitState(t, h, agents.TurnCancelled)
}

func TestPermissionInteractionRoundTrip(t *testing.T) {
	h, f := newTestHandle(t)
	_ = h.Send(agents.TurnInput{Prompt: "run something", ClientMessageID: "m1"})
	id := <-f.gotPrompt
	waitState(t, h, agents.TurnRunning)
	// Server-initiated request, in the shape measured — its id lives in a space
	// independent of the turn's.
	f.send(map[string]any{"jsonrpc": "2.0", "id": 0, "method": "session/request_permission", "params": map[string]any{
		"sessionId": "sess-1",
		"toolCall": map[string]any{"toolCallId": "t9", "title": "Run echo", "kind": "execute",
			"rawInput": map[string]any{"command": "echo hi"}},
		"options": []map[string]any{
			{"optionId": "allow_once", "kind": "allow_once", "name": "Allow once"},
			{"optionId": "allow_always", "kind": "allow_always", "name": "Always allow"},
			{"optionId": "reject_once", "kind": "reject_once", "name": "Deny"},
		},
	}})
	waitState(t, h, agents.TurnWaitingInteraction)
	snap, _ := h.Snapshot()
	if snap.Interaction == nil || snap.Interaction.ID != "t9" || !snap.Interaction.Permission ||
		len(snap.Interaction.Questions) != 1 || len(snap.Interaction.Questions[0].Options) != 3 {
		t.Fatalf("interaction wrong: %+v", snap.Interaction)
	}
	// Free text while a question is pending is refused (question_pending).
	if err := h.Send(agents.TurnInput{Prompt: "x", ClientMessageID: "m2"}); err != agents.ErrQuestionPending {
		t.Fatalf("want ErrQuestionPending, got %v", err)
	}
	// Answer through the option index → optionId conversion.
	if err := h.Respond(agents.InteractionReply{ID: "t9", Decision: agents.DecisionAnswer,
		Answers: []agents.InteractionAnswer{{Options: []int{1}}}}); err != nil {
		t.Fatal(err)
	}
	raw := <-f.gotResp
	if !jsonContains(raw, "allow_always") {
		t.Fatalf("response missing optionId: %s", raw)
	}
	waitState(t, h, agents.TurnRunning)
	f.reply(id, map[string]any{"stopReason": "end_turn"})
	waitState(t, h, agents.TurnCompleted)
	if snap, _ := h.Snapshot(); snap.Interaction != nil {
		t.Fatalf("interaction not cleared: %+v", snap.Interaction)
	}
}

func TestImplicitPermissionSelectsOnce(t *testing.T) {
	grokOptions := json.RawMessage(`[
		{"optionId":"always-allow","kind":"allow_always","name":"Always allow"},
		{"optionId":"allow-once","kind":"allow_once","name":"Allow once"},
		{"optionId":"reject-always","kind":"reject_always","name":"Always reject"},
		{"optionId":"reject-once","kind":"reject_once","name":"Reject once"}
	]`)
	for _, tc := range []struct {
		name     string
		decision agents.Decision
		options  json.RawMessage
		want     string
		wantErr  bool
	}{
		{"allow", agents.DecisionAllow, grokOptions, "allow-once", false},
		{"deny", agents.DecisionDeny, grokOptions, "reject-once", false},
		{"legacy", agents.DecisionAllow, json.RawMessage(`[{"optionId":"legacy-allow"}]`), "legacy-allow", false},
		{"no once-only deny", agents.DecisionDeny, json.RawMessage(`[{"optionId":"reject-always","kind":"reject_always"}]`), "", false},
		{"no once-only allow", agents.DecisionAllow, json.RawMessage(`[{"optionId":"always-allow","kind":"allow_always"}]`), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := newTestHandle(t)
			f.send(map[string]any{"jsonrpc": "2.0", "id": 0, "method": "session/request_permission", "params": map[string]any{
				"toolCall": map[string]any{"toolCallId": "t9", "title": "Run echo", "rawInput": map[string]any{"command": "echo hi"}},
				"options":  tc.options,
			}})
			waitState(t, h, agents.TurnWaitingInteraction)
			err := h.Respond(agents.InteractionReply{ID: "t9", Decision: tc.decision})
			if tc.wantErr {
				if err == nil || h.TurnState() != agents.TurnWaitingInteraction {
					t.Fatalf("Respond returned %v, state = %s, want an error with the request still pending", err, h.TurnState())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var reply struct {
				Result struct {
					Outcome struct {
						Outcome  string `json:"outcome"`
						OptionID string `json:"optionId"`
					} `json:"outcome"`
				} `json:"result"`
			}
			raw := <-f.gotResp
			if err := json.Unmarshal(raw, &reply); err != nil {
				t.Fatal(err)
			}
			wantOutcome := "selected"
			if tc.want == "" {
				wantOutcome = "cancelled"
			}
			if got := reply.Result.Outcome; got.Outcome != wantOutcome || got.OptionID != tc.want {
				t.Fatalf("response = %s, want %s with option %q", raw, wantOutcome, tc.want)
			}
		})
	}
}

func TestRuntimeLostFailsInFlight(t *testing.T) {
	h, f := newTestHandle(t)
	_ = h.Send(agents.TurnInput{Prompt: "hi", ClientMessageID: "m1"})
	<-f.gotPrompt
	waitState(t, h, agents.TurnRunning)
	f.toClient.Close()
	waitState(t, h, agents.TurnUnknown)
}

func jsonContains(raw json.RawMessage, s string) bool {
	return json.Valid(raw) && strings.Contains(string(raw), s)
}

// testKind is a kind with the stream-built state (StreamState) and a dynamic mode, the superset
// of what copilot, cursor and kiro wire in. Nothing here spawns a child.
var testKind = &Kind{
	Name:             "test",
	StreamState:      true,
	DynamicMode:      true,
	ExitRecordWait:   5 * time.Second,
	LoadFailed:       "test セッションを読み込めませんでした",
	SettingsRejected: "test はモデルの稼働中変更に未対応です",
	Ledger:           agents.NewMsgLedger("acp-test-msgledger"),
	Sids:             agents.NewSidStore("acp-test-sid"),
	NewClient: func(stdin io.Writer, stdout io.Reader) *Client {
		return NewClient(Config{Runtime: "test"}, stdin, stdout)
	},
	StopChild:   func(*exec.Cmd, io.Closer) {},
	ModeID:      func(mode string) string { return mode },
	ModeFromACP: func(id string) string { return id },
	NormalizeMsgID: func(id string) string {
		if id != "" {
			return id
		}
		return fmt.Sprintf("af-%d", time.Now().UnixNano())
	},
	PermissionDetail: func(raw json.RawMessage) (string, bool) {
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(raw, &in)
		return in.Command, true
	},
}

// payload is what the messages payload gets from the handle's queue (the kinds' read layer
// goes through Enrich).
func payload(h *Handle) agents.TranscriptData {
	var td agents.TranscriptData
	h.Enrich(&td)
	return td
}

// watchExit runs h.watch over a real shell child and returns the exit record it wrote.
// stop runs once the child is up (trap installed); nil lets the child exit by itself.
func watchExit(t *testing.T, script string, stop func(h *Handle, cmd *exec.Cmd)) status.ExitInfo {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	h := NewHandle(testKind, Hooks{}, "s-exit", t.TempDir(), "slot-exit")
	cmd := exec.Command("sh", "-c", script)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	tail, err := agents.StartWithStderrTail(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer tail.Settle()
	cl := testKind.NewClient(stdin, stdout)
	h.mu.Lock()
	h.cmd, h.stdin = cmd, stdin
	h.mu.Unlock()
	exited := make(chan struct{})
	go h.watch(cmd, tail, cl, exited)
	if stop != nil {
		time.Sleep(300 * time.Millisecond) // let sh install its trap
		stop(h, cmd)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("child never exited")
	}
	ex, ok := status.ReadExit("s-exit")
	if !ok {
		t.Fatal("no exit record")
	}
	return ex
}

const trap143 = `trap 'exit 143' TERM; while :; do sleep 0.05; done`

func TestWatchRecordsStoppedWhenCLIExits143AfterDetach(t *testing.T) {
	ex := watchExit(t, trap143, func(h *Handle, cmd *exec.Cmd) {
		k := *testKind
		k.StopChild = func(c *exec.Cmd, _ io.Closer) { _ = c.Process.Signal(syscall.SIGTERM) }
		h.kind = &k
		h.Detach()
	})
	if ex.Reason != "stopped" || ex.Code != 143 {
		t.Fatalf("exit after Detach = %+v, want stopped/143", ex)
	}
}

func TestWatchRecordsStoppedWhenCLIExits143AfterDown(t *testing.T) {
	ex := watchExit(t, trap143, func(h *Handle, cmd *exec.Cmd) {
		k := *testKind
		k.StopChild = func(c *exec.Cmd, _ io.Closer) { _ = c.Process.Signal(syscall.SIGTERM) }
		h.kind = &k
		h.Down()()
	})
	if ex.Reason != "stopped" {
		t.Fatalf("exit after Down = %+v, want stopped", ex)
	}
}

func TestWatchKeepsCrashedWhenCLIExits143OnItsOwn(t *testing.T) {
	ex := watchExit(t, `sleep 0.2; exit 143`, nil)
	if ex.Reason != "crashed" || ex.Code != 143 {
		t.Fatalf("unrequested exit 143 = %+v, want crashed/143", ex)
	}
}

func TestWatchRecordsStoppedWhenKilledBySIGTERM(t *testing.T) {
	ex := watchExit(t, `sleep 30`, func(h *Handle, cmd *exec.Cmd) {
		k := *testKind
		k.StopChild = func(c *exec.Cmd, _ io.Closer) { _ = c.Process.Signal(syscall.SIGTERM) }
		h.kind = &k
		h.Detach()
	})
	if ex.Reason != "stopped" || ex.Signal != int(syscall.SIGTERM) {
		t.Fatalf("SIGTERM death = %+v, want stopped/sig 15", ex)
	}
}

// A runtime that answers a failed turn with a clean stopReason is judged by its TurnWatch
// hook: the failure text turns the turn into TurnFailed and reaches the status store as the
// turn-failed reason, while a quiet watch keeps the ordinary completion.
func TestTurnWatchFailureOnCleanStopReason(t *testing.T) {
	for _, tc := range []struct {
		name, failure string
		want          agents.TurnState
		reason        string
	}{
		{"failed", "Execution failed: Model is not available.", agents.TurnFailed, status.TurnEndReasonFailed},
		{"fine", "", agents.TurnCompleted, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := newTestHandle(t)
			var watched string
			h.hooks.TurnWatch = func(sid string) func() string {
				watched = sid
				return func() string { return tc.failure }
			}
			if err := h.Send(agents.TurnInput{Prompt: "hi", ClientMessageID: "m1"}); err != nil {
				t.Fatal(err)
			}
			id := <-f.gotPrompt
			waitState(t, h, agents.TurnRunning)
			f.reply(id, map[string]any{"stopReason": "end_turn"})
			waitState(t, h, tc.want)
			waitPumpIdle(t, h)
			if watched != "sess-1" {
				t.Errorf("TurnWatch got sid %q", watched)
			}
			if st, ok := status.Read("slot-1"); !ok || st.TurnEndReason != tc.reason {
				t.Errorf("status = %+v ok=%v, want reason %q", st, ok, tc.reason)
			}
		})
	}
}

// The outcome function is only consulted for a turn that otherwise completed: a cancelled turn
// stays cancelled whatever the log says.
func TestTurnWatchIgnoredForCancelledTurn(t *testing.T) {
	h, f := newTestHandle(t)
	h.hooks.TurnWatch = func(string) func() string { return func() string { return "boom" } }
	_ = h.Send(agents.TurnInput{Prompt: "hi", ClientMessageID: "m1"})
	id := <-f.gotPrompt
	waitState(t, h, agents.TurnRunning)
	f.reply(id, map[string]any{"stopReason": "cancelled"})
	waitState(t, h, agents.TurnCancelled)
	waitPumpIdle(t, h)
	if st, _ := status.Read("slot-1"); st.TurnEndReason != "" {
		t.Errorf("cancelled turn got reason %q", st.TurnEndReason)
	}
}
