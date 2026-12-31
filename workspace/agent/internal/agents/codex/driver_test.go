package codex

// Unit tests for the managed codex driver. The app-server is replaced by a minimal WebSocket
// JSON-RPC mock, so the state machine, native steer, interrupt, server-to-client questions and
// the ClientMessageID ledger are checked without spending a real turn.

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

type mockRPC struct {
	Method string
	Params json.RawMessage
}

type mockCodexServer struct {
	onSettings func()                   // runs before the answer to thread/settings/update
	onInject   func(id json.RawMessage) // answers thread/inject_items in place of the default, or does not
	t          *testing.T

	server *httptest.Server
	conn   *websocket.Conn
	wmu    sync.Mutex
	mu     sync.Mutex

	calls          []mockRPC
	turns          []string
	clientIDs      []string
	activeTurn     string
	nextTurn       int
	autoComplete   bool
	failNextSteer  bool
	steerReplyGate <-chan struct{}
	failNextStart  json.RawMessage // when set, turn/start answers with this JSON-RPC error instead of starting a turn
	// holdInterrupt answers turn/interrupt without completing the turn, so a test can read the
	// queue while the pump is still parked in the interrupted turn — after the completion the
	// pump may already have taken what the interrupt left, and an empty queue proves nothing.
	holdInterrupt  bool
	experimental   bool
	clientResponse chan rpcMsg
	// callSignal is closed and replaced every time a call is recorded, so a waiter can BLOCK
	// on the current one instead of polling the count. A 10ms poll against a fixed deadline is
	// a bet on getting CPU, and `go test ./... -p 2` is where that bet is lost: the whole
	// module compiles and runs beside this test, and the failure it produces
	// ("state = running, want completed") reads like a driver defect in an unrelated PR.
	callSignal chan struct{}

	// holdStart, when set, keeps turn/start unanswered until it is closed: the window in which
	// the client has sent the start but does not yet know the turn's id.
	holdStart chan struct{}

	// bgTerminals is what thread/backgroundTerminals/list answers with; bgUnknown answers it
	// the way a CLI without the method does.
	bgTerminals []map[string]any
	bgUnknown   bool
	threadRPC   func(string) (result map[string]any, errMessage string)
}

func newMockCodexServer(t *testing.T) (*mockCodexServer, *appClient) {
	t.Helper()
	m := &mockCodexServer{t: t, clientResponse: make(chan rpcMsg, 8), callSignal: make(chan struct{})}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		m.conn = conn
		m.serve(conn)
	}))
	t.Cleanup(m.server.Close)

	cl, err := newAppClient("ws" + strings.TrimPrefix(m.server.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	mockReadLoops.Store(cl, done)
	go func() {
		defer close(done)
		cl.readLoop()
	}()
	// For a client made after the HOME, this wait is what comes before the directory's removal.
	t.Cleanup(func() { closeMockClient(t, cl) })
	return m, cl
}

// mockReadLoops maps each mock server's client to the channel closed when its read loop returns.
var mockReadLoops sync.Map // *appClient -> chan struct{}

func closeMockClient(t *testing.T, cl *appClient) {
	t.Helper()
	done, ok := mockReadLoops.Load(cl)
	if !ok {
		return
	}
	cl.close()
	select {
	case <-done.(chan struct{}):
	case <-time.After(waitBackstop):
		t.Error("the mock client's read loop did not return")
	}
}

// settleCodexTestHandle ends what still runs for h and waits for it: the client's read loop and
// the pump record a turn's end under the test's HOME, and a write that lands while that directory
// is removed fails the test. Register it after the HOME is taken, so that it runs before the
// removal (Cleanup is last in, first out).
func settleCodexTestHandle(t *testing.T, h *threadHandle, cl *appClient) {
	t.Helper()
	h.mu.Lock()
	current := h.client // a test may have moved the handle to another connection
	h.mu.Unlock()
	// The read loop first: nothing is dispatched to the handle after it returns.
	closeMockClient(t, cl)
	closeMockClient(t, current)

	// As DropHandle leaves it: no further turn, and the pump's wait for this one is over.
	h.mu.Lock()
	h.alive, h.dropped = false, true
	if h.turnEnd != nil {
		select {
		case h.turnEnd <- agents.TurnCancelled:
		default:
		}
	}
	h.mu.Unlock()
	recorded := make(chan struct{})
	go func() { h.beside.Wait(); close(recorded) }()
	select {
	case <-recorded:
	case <-time.After(waitBackstop):
		t.Error("a turn's record outlived the test")
	}
	deadline := time.Now().Add(waitBackstop)
	for {
		h.mu.Lock()
		pumping := h.pumping
		h.mu.Unlock()
		if !pumping {
			return
		}
		if time.Now().After(deadline) {
			t.Error("the pump outlived the test (a test that sets pumping itself must clear it)")
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func (m *mockCodexServer) serve(conn *websocket.Conn) {
	defer conn.Close()
	for {
		var msg rpcMsg
		if err := conn.ReadJSON(&msg); err != nil {
			return
		}
		if msg.Method == "initialize" {
			var p struct {
				Capabilities struct {
					Experimental bool `json:"experimentalApi"`
				} `json:"capabilities"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			m.mu.Lock()
			m.experimental = p.Capabilities.Experimental
			m.mu.Unlock()
			m.write(map[string]any{"id": json.RawMessage(msg.ID), "result": map[string]any{}})
			continue
		}
		if msg.Method == "initialized" {
			continue
		}
		if msg.Method == "" && len(msg.ID) > 0 {
			m.clientResponse <- msg
			continue
		}
		m.mu.Lock()
		m.calls = append(m.calls, mockRPC{Method: msg.Method, Params: append(json.RawMessage(nil), msg.Params...)})
		signal := m.callSignal
		m.callSignal = make(chan struct{})
		m.mu.Unlock()
		close(signal)
		switch msg.Method {
		case "thread/start", "thread/resume", "thread/fork":
			m.mu.Lock()
			handle := m.threadRPC
			m.mu.Unlock()
			if handle == nil {
				m.result(msg.ID, map[string]any{})
				continue
			}
			result, errMessage := handle(msg.Method)
			if errMessage != "" {
				m.write(map[string]any{"id": json.RawMessage(msg.ID), "error": map[string]any{"code": -32600, "message": errMessage}})
				continue
			}
			m.result(msg.ID, result)
		case "turn/start":
			m.mu.Lock()
			failErr := m.failNextStart
			m.failNextStart = nil
			hold := m.holdStart
			m.mu.Unlock()
			if hold != nil {
				<-hold
			}
			if failErr != nil {
				m.write(map[string]any{"id": json.RawMessage(msg.ID), "error": json.RawMessage(failErr)})
				continue
			}
			var p struct {
				Input []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"input"`
				ClientID string `json:"clientUserMessageId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			text := ""
			for _, in := range p.Input {
				if in.Type == "text" {
					text = in.Text
				}
			}
			m.mu.Lock()
			m.nextTurn++
			turnID := "turn_" + string(rune('0'+m.nextTurn))
			m.activeTurn = turnID
			m.turns = append(m.turns, text)
			m.clientIDs = append(m.clientIDs, p.ClientID)
			auto := m.autoComplete
			m.mu.Unlock()
			m.result(msg.ID, map[string]any{"turn": map[string]any{"id": turnID}})
			m.notify("turn/started", map[string]any{"threadId": "thr_test", "turn": map[string]any{"id": turnID}})
			if auto {
				go func() {
					time.Sleep(20 * time.Millisecond)
					m.complete("completed")
				}()
			}
		case "turn/steer":
			m.mu.Lock()
			fail := m.failNextSteer
			m.failNextSteer = false
			gate := m.steerReplyGate
			m.mu.Unlock()
			if gate != nil {
				<-gate
			}
			if fail {
				m.write(map[string]any{"id": json.RawMessage(msg.ID), "error": map[string]any{"code": -32600, "message": "turn ended"}})
			} else {
				m.result(msg.ID, map[string]any{})
			}
		case "thread/backgroundTerminals/list":
			m.mu.Lock()
			data, unknown := append([]map[string]any{}, m.bgTerminals...), m.bgUnknown
			m.mu.Unlock()
			if unknown {
				m.write(map[string]any{"id": json.RawMessage(msg.ID), "error": map[string]any{
					"code": -32600, "message": "Invalid request: unknown variant `thread/backgroundTerminals/list`, expected one of `initialize`"}})
				continue
			}
			m.result(msg.ID, map[string]any{"data": data, "nextCursor": nil})
		case "thread/settings/update":
			m.mu.Lock()
			held := m.onSettings
			m.mu.Unlock()
			go func() { // the other calls are read meanwhile
				if held != nil {
					held()
				}
				m.result(msg.ID, map[string]any{})
			}()
		case "thread/inject_items":
			m.mu.Lock()
			reply := m.onInject
			m.mu.Unlock()
			if reply == nil {
				m.result(msg.ID, map[string]any{})
				continue
			}
			go reply(msg.ID)
		case "turn/interrupt":
			m.result(msg.ID, map[string]any{})
			m.mu.Lock()
			hold := m.holdInterrupt
			m.mu.Unlock()
			if !hold {
				m.complete("interrupted")
			}
		default:
			m.result(msg.ID, map[string]any{})
		}
	}
}

func (m *mockCodexServer) write(v any) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if err := m.conn.WriteJSON(v); err != nil {
		// Cleanup races with the server goroutine; a closed connection is expected.
		if !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
			m.t.Logf("mock websocket write: %v", err)
		}
	}
}

func (m *mockCodexServer) result(id json.RawMessage, result any) {
	m.write(map[string]any{"id": json.RawMessage(id), "result": result})
}

func (m *mockCodexServer) notify(method string, params any) {
	m.write(map[string]any{"method": method, "params": params})
}

func (m *mockCodexServer) complete(status string) {
	m.mu.Lock()
	turnID := m.activeTurn
	m.mu.Unlock()
	if turnID != "" {
		m.notify("turn/completed", map[string]any{
			"threadId": "thr_test", "turn": map[string]any{"id": turnID, "status": status},
		})
	}
}

func (m *mockCodexServer) ask() {
	m.write(map[string]any{
		"id": 900, "method": "item/tool/requestUserInput", "params": map[string]any{
			"threadId": "thr_test", "turnId": m.activeTurn, "itemId": "item_q1",
			"questions": []map[string]any{{
				"id": "color", "header": "Color", "question": "Which color?", "isOther": true,
				"options": []map[string]any{{"label": "red", "description": "r"}, {"label": "blue", "description": "b"}},
			}},
		},
	})
}

func (m *mockCodexServer) callCount(method string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

func (m *mockCodexServer) lastCall(method string) (json.RawMessage, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.calls) - 1; i >= 0; i-- {
		if m.calls[i].Method == method {
			return append(json.RawMessage(nil), m.calls[i].Params...), true
		}
	}
	return nil, false
}

func newCodexTestHandle(t *testing.T, cl *appClient, name string) *threadHandle {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ledger.Remove(name)
	h := &threadHandle{
		name: name, dir: t.TempDir(), slotSid: "sid-" + name,
		client: cl, gen: 1, tid: "thr_test", alive: true,
		events: make(chan agents.Event, 64),
	}
	t.Cleanup(func() { ledger.Remove(name) })
	t.Cleanup(func() { settleCodexTestHandle(t, h, cl) })
	return h
}

// A test that ends mid-turn must leave nothing behind that writes. The client belongs to the parent
// test here, so only the handle's own cleanup can have closed it.
func TestCodexTestHandleCleanupEndsWhatATurnLeftRunning(t *testing.T) {
	_, cl := newMockCodexServer(t)
	var h *threadHandle
	t.Run("ends mid-turn", func(t *testing.T) {
		h = newCodexTestHandle(t, cl, "codex-left-running")
		registerCodexTestHandle(t, h)
		if err := h.Send(agents.TurnInput{Prompt: "long", ClientMessageID: "af_long"}); err != nil {
			t.Fatal(err)
		}
		waitCodexState(t, h, agents.TurnRunning)
	})
	done, _ := mockReadLoops.Load(cl)
	select {
	case <-done.(chan struct{}):
	default:
		t.Error("the client's read loop still runs")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pumping || h.running {
		t.Errorf("pumping=%v running=%v after the test ended", h.pumping, h.running)
	}
}

func registerCodexTestHandle(t *testing.T, h *threadHandle) {
	t.Helper()
	handlesMu.Lock()
	handles[h.name] = h
	handlesMu.Unlock()
	t.Cleanup(func() {
		handlesMu.Lock()
		delete(handles, h.name)
		handlesMu.Unlock()
	})
}

// waitCodexState blocks until the handle reaches `want`.
//
// 🔴 It waits on the EVENT the transition emits (setState -> emit), not on a poll: the state is
// read first, because the transition can land before this call, and after that every wake-up is
// a real transition rather than a 10ms tick. The old shape — poll every 10ms until a 3s
// deadline — made the assertion a statement about how much CPU this process got, and under
// `go test ./... -p 2` it lost: an unrelated PR went red with `state = running, want completed`
// while the driver was working correctly.
//
// The deadline that remains is a HANG guard, not the mechanism, which is why it is long: a test
// that blocks for ever is worse than one that fails, but nothing here should ever approach it.
func waitCodexState(t *testing.T, h *threadHandle, want agents.TurnState) {
	t.Helper()
	deadline := time.After(waitBackstop)
	for {
		h.mu.Lock()
		got := h.state
		h.mu.Unlock()
		if got == want {
			return
		}
		select {
		case <-h.events:
			// A transition happened; the authoritative value is the handle's own field, so the
			// loop re-reads it rather than trusting the event's payload (events are advisory
			// and are dropped on overflow — driver.go's emit).
		case <-deadline:
			h.mu.Lock()
			defer h.mu.Unlock()
			t.Fatalf("state = %s, want %s", h.state, want)
		}
	}
}

// waitBackstop bounds every wait in this file. It is deliberately far larger than any of them
// needs: the waits are event-driven, so this only decides how long a genuinely stuck test takes
// to name itself.
const waitBackstop = 30 * time.Second

// waitCodexCalls blocks until the mock has recorded at least n calls of `method`, on the same
// principle as waitCodexState: the mock signals, the waiter re-reads the count.
func waitCodexCalls(t *testing.T, m *mockCodexServer, method string, n int) {
	t.Helper()
	deadline := time.After(waitBackstop)
	for {
		m.mu.Lock()
		got := 0
		for _, c := range m.calls {
			if c.Method == method {
				got++
			}
		}
		signal := m.callSignal
		m.mu.Unlock()
		if got >= n {
			return
		}
		select {
		case <-signal:
		case <-deadline:
			t.Fatalf("%s called %d times, want %d", method, got, n)
		}
	}
}

func TestAppClientEnablesExperimentalAPI(t *testing.T) {
	m, _ := newMockCodexServer(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.experimental {
		t.Fatal("initialize must advertise capabilities.experimentalApi=true")
	}
}

// TestCallReturnsStructuredRPCError pins appclient.go's call() contract that errors.go's
// codexErrorFromRPC depends on: a decodable JSON-RPC error ({code,message,data}) must
// come back as an *rpcError (via errors.As), not just a flattened string, so the message
// and any structured data survive instead of being baked into opaque text.
func TestCallReturnsStructuredRPCError(t *testing.T) {
	m, cl := newMockCodexServer(t)
	m.failNextStart, _ = json.Marshal(map[string]any{
		"code": -32000, "message": "usage limit exceeded",
		"data": map[string]any{"message": "inner", "codexErrorInfo": "usageLimitExceeded"},
	})
	_, err := cl.call("turn/start", map[string]any{"threadId": "thr_test", "input": []any{}}, 3*time.Second)
	if err == nil {
		t.Fatal("call() = nil error, want the mocked rejection")
	}
	var re *rpcError
	if !errors.As(err, &re) {
		t.Fatalf("call() error = %T (%v), want *rpcError", err, err)
	}
	if re.Code != -32000 || re.Message != "usage limit exceeded" {
		t.Fatalf("decoded = %+v", re)
	}
	if !strings.Contains(string(re.Data), "usageLimitExceeded") {
		t.Fatalf("Data = %s, want it to carry codexErrorInfo", re.Data)
	}
}

func TestAppClientAutoApprovalShapes(t *testing.T) {
	m, cl := newMockCodexServer(t)
	tests := []struct {
		method string
		params json.RawMessage
		want   string
	}{
		{"execCommandApproval", nil, `"approved"`},
		{"item/commandExecution/requestApproval", nil, `"accept"`},
		{"item/permissions/requestApproval", json.RawMessage(`{"permissions":{"network":{"enabled":true}}}`), `"permissions"`},
	}
	for i, tc := range tests {
		cl.handleServerRequest(rpcMsg{ID: json.RawMessage(string(rune('1' + i))), Method: tc.method, Params: tc.params})
		select {
		case res := <-m.clientResponse:
			if !strings.Contains(string(res.Result), tc.want) {
				t.Fatalf("%s result = %s, want %s", tc.method, res.Result, tc.want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s response not received", tc.method)
		}
	}
}

func TestSendCompletesTurn(t *testing.T) {
	m, cl := newMockCodexServer(t)
	m.autoComplete = true
	h := newCodexTestHandle(t, cl, "codex-send")
	registerCodexTestHandle(t, h)
	if err := h.Send(agents.TurnInput{Prompt: "hello", ClientMessageID: "af_one"}); err != nil {
		t.Fatal(err)
	}
	waitCodexState(t, h, agents.TurnCompleted)
	if status.LastConfirmedTurnStart(h.slotSid) == "" || status.LastCompletedTurnStart(h.slotSid) == "" {
		t.Fatal("the runtime accepted and completed the turn without recording the evidence")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.turns) != 1 || m.turns[0] != "hello" || m.clientIDs[0] != "af_one" {
		t.Fatalf("turns=%v clientIDs=%v", m.turns, m.clientIDs)
	}
}

func TestPersistentLedgerDedupesResend(t *testing.T) {
	m, cl := newMockCodexServer(t)
	m.autoComplete = true
	h := newCodexTestHandle(t, cl, "codex-dedupe")
	registerCodexTestHandle(t, h)
	for i := 0; i < 3; i++ {
		if err := h.Send(agents.TurnInput{Prompt: "once", ClientMessageID: "af_dup"}); err != nil {
			t.Fatal(err)
		}
	}
	waitCodexState(t, h, agents.TurnCompleted)
	// Even with a fresh handle the on-disk ledger still stops the same id (as after an Agent restart).
	h2 := newCodexTestHandleWithoutLedgerReset(t, cl, h.name)
	if err := h2.Send(agents.TurnInput{Prompt: "once", ClientMessageID: "af_dup"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	if got := m.callCount("turn/start"); got != 1 {
		t.Fatalf("turn/start count = %d, want 1", got)
	}
}

func newCodexTestHandleWithoutLedgerReset(t *testing.T, cl *appClient, name string) *threadHandle {
	h := &threadHandle{
		name: name, dir: t.TempDir(), slotSid: "sid-" + name,
		client: cl, gen: 1, tid: "thr_test", alive: true,
		events: make(chan agents.Event, 64),
	}
	t.Cleanup(func() { settleCodexTestHandle(t, h, cl) })
	return h
}

func TestSteerUsesNativeInjectionAndQueuesOnRace(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-steer")
	registerCodexTestHandle(t, h)
	if err := h.Send(agents.TurnInput{Prompt: "first", ClientMessageID: "af_first"}); err != nil {
		t.Fatal(err)
	}
	waitCodexState(t, h, agents.TurnRunning)
	if err := h.Steer(agents.TurnInput{Prompt: "native", ClientMessageID: "af_native"}); err != nil {
		t.Fatal(err)
	}
	if got := m.callCount("turn/steer"); got != 1 {
		t.Fatalf("native turn/steer count = %d, want 1", got)
	}

	m.mu.Lock()
	m.failNextSteer = true
	m.mu.Unlock()
	if err := h.Steer(agents.TurnInput{Prompt: "queued", ClientMessageID: "af_queued"}); err != nil {
		t.Fatal(err)
	}
	if got := h.queuedPrompts(); len(got) != 1 || got[0] != "queued" {
		t.Fatalf("queuedPrompts = %v", got)
	}
	m.mu.Lock()
	m.autoComplete = true // queued turn is completed automatically once it starts
	m.mu.Unlock()
	m.complete("completed")
	waitCodexCalls(t, m, "turn/start", 2)
	waitCodexState(t, h, agents.TurnCompleted)
	if got := m.callCount("turn/start"); got != 2 {
		t.Fatalf("turn/start count = %d, want queued fallback as second turn", got)
	}
}

func TestResumedActiveTurnQueuesUntilCompletion(t *testing.T) {
	m, cl := newMockCodexServer(t)
	m.autoComplete = true
	h := newCodexTestHandle(t, cl, "codex-resumed-active")
	registerCodexTestHandle(t, h)
	h.mu.Lock()
	h.running = true // a turn carried over from the Resume snapshot after an Agent restart
	h.turnID = "turn_external"
	h.state = agents.TurnRunning
	h.mu.Unlock()

	if err := h.Send(agents.TurnInput{Prompt: "after resume", ClientMessageID: "af_after_resume"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := m.callCount("turn/start"); got != 0 {
		t.Fatalf("queued input started alongside resumed active turn: %d calls", got)
	}
	dispatchNotification(nil, rpcMsg{Method: "turn/completed", Params: json.RawMessage(
		`{"threadId":"thr_test","turn":{"id":"turn_external","status":"completed"}}`)})
	waitCodexCalls(t, m, "turn/start", 1)
	if got := m.callCount("turn/start"); got != 1 {
		t.Fatalf("queued input did not start after external completion: %d calls", got)
	}
	waitCodexState(t, h, agents.TurnCompleted)
}

// Agent shutdown interrupts through the teardown path: the whole queue goes, peer input
// included, and nothing is kept for return (ADR 0105 decision 8).
func TestAbortManagedDiscardsTheQueue(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-abort-kept")
	registerCodexTestHandle(t, h)
	if err := h.Send(agents.TurnInput{Prompt: "long", ClientMessageID: "af_long"}); err != nil {
		t.Fatal(err)
	}
	waitCodexState(t, h, agents.TurnRunning)
	if err := h.Send(peerInput("from a peer", "af_peer")); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.holdInterrupt = true
	m.mu.Unlock()
	AbortManaged()
	if got := h.queuedPrompts(); len(got) != 0 {
		t.Fatalf("queue after shutdown interrupt = %v", got)
	}
	h.mu.Lock()
	kept := h.tq().Discards()
	h.mu.Unlock()
	if len(kept) != 0 {
		t.Fatalf("teardown kept %d discards for return, want none (decision 8)", len(kept))
	}
	m.complete("interrupted")
	waitCodexState(t, h, agents.TurnCancelled)
	if got := m.callCount("turn/start"); got != 1 {
		t.Fatalf("turn/start count = %d, want no turn started after the shutdown interrupt", got)
	}
}

func TestUpdateSettingsAndNotification(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-settings")
	registerCodexTestHandle(t, h)
	if err := h.UpdateSettings(agents.ThreadSettings{Model: "gpt-test", Effort: "high", Mode: "plan"}); err != nil {
		t.Fatal(err)
	}
	raw, ok := m.lastCall("thread/settings/update")
	if !ok || !strings.Contains(string(raw), `"collaborationMode":{"mode":"plan"`) ||
		!strings.Contains(string(raw), `"reasoning_effort":"high"`) {
		t.Fatalf("settings params = %s", raw)
	}
	snap, _ := h.Snapshot()
	if snap.Settings.Model != "gpt-test" || snap.Settings.Effort != "high" || snap.Settings.Mode != "plan" {
		t.Fatalf("settings snapshot = %+v", snap.Settings)
	}

	dispatchNotification(nil, rpcMsg{Method: "thread/settings/updated", Params: json.RawMessage(
		`{"threadId":"thr_test","threadSettings":{"model":"gpt-next","effort":"low","collaborationMode":{"mode":"default"}}}`)})
	snap, _ = h.Snapshot()
	if snap.Settings.Model != "gpt-next" || snap.Settings.Effort != "low" || snap.Settings.Mode != "normal" {
		t.Fatalf("notification settings snapshot = %+v", snap.Settings)
	}

	if err := h.UpdateSettings(agents.ThreadSettings{ClearModel: true, ClearEffort: true}); err != nil {
		t.Fatal(err)
	}
	raw, ok = m.lastCall("thread/settings/update")
	if !ok || !strings.Contains(string(raw), `"model":null`) || !strings.Contains(string(raw), `"effort":null`) {
		t.Fatalf("clear settings params = %s", raw)
	}
	snap, _ = h.Snapshot()
	if snap.Settings.Model != "" || snap.Settings.Effort != "" || snap.Settings.Mode != "normal" {
		t.Fatalf("cleared settings snapshot = %+v", snap.Settings)
	}
}

func TestQuestionFlowAndCancel(t *testing.T) {
	t.Run("answer", func(t *testing.T) {
		m, cl := newMockCodexServer(t)
		h := newCodexTestHandle(t, cl, "codex-question-answer")
		registerCodexTestHandle(t, h)
		if err := h.Send(agents.TurnInput{Prompt: "ask", ClientMessageID: "af_ask"}); err != nil {
			t.Fatal(err)
		}
		waitCodexState(t, h, agents.TurnRunning)
		m.ask()
		waitCodexState(t, h, agents.TurnWaitingInteraction)
		if err := h.Send(agents.TurnInput{Prompt: "stray", ClientMessageID: "af_stray"}); !errorsIsQuestionPending(err) {
			t.Fatalf("send while waiting = %v", err)
		}
		snap, _ := h.Snapshot()
		if snap.Interaction == nil || snap.Interaction.ID != "item_q1" || len(snap.Interaction.Questions) != 1 {
			t.Fatalf("interaction = %+v", snap.Interaction)
		}
		if err := h.Respond(agents.InteractionReply{ID: "item_q1", Decision: agents.DecisionAnswer,
			Answers: []agents.InteractionAnswer{{Options: []int{1}}}}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-m.clientResponse:
			if string(res.ID) != "900" || !strings.Contains(string(res.Result), `"blue"`) {
				t.Fatalf("question response = id:%s result:%s", res.ID, res.Result)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("question response not received")
		}
		waitCodexState(t, h, agents.TurnRunning)
		m.complete("completed")
		waitCodexState(t, h, agents.TurnCompleted)
	})

	t.Run("one reply for one request", func(t *testing.T) {
		m, cl := newMockCodexServer(t)
		h := newCodexTestHandle(t, cl, "codex-question-once")
		registerCodexTestHandle(t, h)
		if err := h.Send(agents.TurnInput{Prompt: "ask", ClientMessageID: "af_once"}); err != nil {
			t.Fatal(err)
		}
		waitCodexState(t, h, agents.TurnRunning)
		m.ask()
		waitCodexState(t, h, agents.TurnWaitingInteraction)
		reply := agents.InteractionReply{ID: "item_q1", Decision: agents.DecisionAnswer, Answers: []agents.InteractionAnswer{{Options: []int{0}}}}
		h.mu.Lock()
		h.dropped = true // a stop between the look at the question and the reply
		h.mu.Unlock()
		if err := h.Respond(reply); !errors.Is(err, agents.ErrInteractionNotPending) {
			t.Fatalf("after a stop: %v", err)
		}
		h.mu.Lock()
		h.dropped = false
		h.mu.Unlock()
		// Another caller's reply is on its way out.
		h.mu.Lock()
		h.interSent = h.inter
		h.mu.Unlock()
		if err := h.Respond(reply); !errors.Is(err, agents.ErrInteractionNotPending) {
			t.Fatalf("beside another reply: %v", err)
		}
		h.mu.Lock()
		h.interSent = nil
		h.mu.Unlock()
		var took atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if err := h.Respond(reply); err == nil {
					took.Add(1)
				} else if !errors.Is(err, agents.ErrInteractionNotPending) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if took.Load() != 1 {
			t.Errorf("%d replies were taken", took.Load())
		}
	})

	t.Run("cancel interrupts", func(t *testing.T) {
		m, cl := newMockCodexServer(t)
		h := newCodexTestHandle(t, cl, "codex-question-cancel")
		registerCodexTestHandle(t, h)
		if err := h.Send(agents.TurnInput{Prompt: "ask", ClientMessageID: "af_cancel"}); err != nil {
			t.Fatal(err)
		}
		waitCodexState(t, h, agents.TurnRunning)
		m.ask()
		waitCodexState(t, h, agents.TurnWaitingInteraction)
		if err := h.Respond(agents.InteractionReply{ID: "item_q1", Decision: agents.DecisionCancel}); err != nil {
			t.Fatal(err)
		}
		waitCodexState(t, h, agents.TurnCancelled)
		if got := m.callCount("turn/interrupt"); got != 1 {
			t.Fatalf("cancel must map to turn/interrupt, got %d calls", got)
		}
	})
}

func errorsIsQuestionPending(err error) bool { return err == agents.ErrQuestionPending }

func TestManagedEnrich(t *testing.T) {
	_, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-enrich")
	registerCodexTestHandle(t, h)
	h.mu.Lock()
	h.inter = &agents.Interaction{ID: "item_q9", Kind: "question",
		Questions: []transcript.Question{{Question: "q1"}, {Question: "q2"}}}
	h.tq().Accept(agents.TurnInput{Prompt: "queued one", ClientMessageID: "af_q1", Origin: agents.Origin{Kind: agents.OriginMember}})
	h.settings.Mode = "plan"
	h.mu.Unlock()

	td := agents.TranscriptData{Pending: []transcript.Question{{Question: "old"}}, Queued: []string{"rollout queue"}, Mode: "normal"}
	m := session.Meta{Name: h.name, Dir: h.dir, Kind: session.KindCodex, Driver: session.DriverManaged}
	managedEnrich(m, &td)
	if len(td.Pending) != 2 || td.Pending[0].ID != "item_q9" || td.Pending[1].ID != "item_q9" {
		t.Fatalf("Pending = %+v", td.Pending)
	}
	if len(td.Queued) != 2 || td.Queued[1] != "queued one" || td.Mode != "plan" {
		t.Fatalf("Queued=%v Mode=%q", td.Queued, td.Mode)
	}
	if len(td.QueuedItems) != 1 || td.QueuedItems[0].ID != "af_q1" || td.QueuedItems[0].State != agents.EntryQueued {
		t.Fatalf("QueuedItems = %+v", td.QueuedItems)
	}

	td2 := agents.TranscriptData{Mode: "normal"}
	managedEnrich(session.Meta{Name: h.name, Kind: session.KindCodex}, &td2)
	if td2.Mode != "normal" || td2.Pending != nil {
		t.Fatalf("tui meta changed: %+v", td2)
	}
}

// Regression test that the completion of a managed session reaches the state-notification seam
// (agents.SetStateNotifier -> recordSessionNotification in package main). The docs/log/30 report
// was wired only into the hook route, and the managed driver wrote status directly without
// telling anyone, so a session report could structurally never be sent on completion. This runs a
// real turn against the mock app-server and checks end to end that the driver goes through the
// seam.
func TestManagedTurnNotifiesCompletion(t *testing.T) {
	m, cl := newMockCodexServer(t)
	m.autoComplete = true
	h := newCodexTestHandle(t, cl, "codex-report")
	registerCodexTestHandle(t, h)

	got := make(chan [3]string, 8)
	agents.SetStateNotifier(func(sid, previous, state, excerpt string) {
		got <- [3]string{sid, previous, state}
	})
	t.Cleanup(func() { agents.SetStateNotifier(nil) })

	if err := h.Send(agents.TurnInput{Prompt: "hello", ClientMessageID: "af_report"}); err != nil {
		t.Fatal(err)
	}
	waitCodexState(t, h, agents.TurnCompleted)

	select {
	case tr := <-got:
		if tr[0] != h.slotSid || tr[2] != "idle" {
			t.Fatalf("transition = %v, want %s …→idle", tr, h.slotSid)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("turn completed without notifying the state seam — no report would be sent")
	}
}

// TestManagedTurnFailedSurfacesReason pins the fix for the codex-specific bug where the failure
// reason never surfaced:
// a turn/completed(status:"failed") carries turn.error (TurnError{message,
// codexErrorInfo}), which the driver used to discard entirely — MarkTurnEnd (no reason)
// meant the operator report/chat bridge got a bare "failed" with nothing to explain it,
// and the Console had no error turn to show. It must now reach both the notifier's
// excerpt and h.turnError() (managedEnrich's source for the synthetic error turn).
func TestManagedTurnFailedSurfacesReason(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-turn-failed")
	registerCodexTestHandle(t, h)

	got := make(chan [4]string, 8)
	agents.SetStateNotifier(func(sid, previous, state, excerpt string) {
		got <- [4]string{sid, previous, state, excerpt}
	})
	t.Cleanup(func() { agents.SetStateNotifier(nil) })

	if err := h.Send(agents.TurnInput{Prompt: "hello", ClientMessageID: "af_turnfail"}); err != nil {
		t.Fatal(err)
	}
	// Wait for turn/start to land, then answer with a failed completion carrying error detail.
	waitCodexCalls(t, m, "turn/start", 1)
	m.mu.Lock()
	turnID := m.activeTurn
	m.mu.Unlock()
	m.notify("turn/completed", map[string]any{
		"threadId": "thr_test",
		"turn": map[string]any{
			"id": turnID, "status": "failed",
			"error": map[string]any{"message": "You've hit your usage limit.", "codexErrorInfo": "usageLimitExceeded"},
		},
	})
	waitCodexState(t, h, agents.TurnFailed)

	select {
	case tr := <-got:
		if tr[0] != h.slotSid || tr[2] != agents.StateFailed {
			t.Fatalf("transition = %v, want %s …→%s", tr, h.slotSid, agents.StateFailed)
		}
		if !strings.Contains(tr[3], "usageLimitExceeded") || !strings.Contains(tr[3], "usage limit") {
			t.Fatalf("excerpt = %q, want it to carry the codexErrorInfo label and message", tr[3])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("turn failed without notifying the state seam with a reason")
	}

	ce := h.turnError()
	if ce == nil || ce.label != "usageLimitExceeded" || ce.message != "You've hit your usage limit." {
		t.Fatalf("h.turnError() = %+v, want the decoded TurnError", ce)
	}
}

// TestTurnStartRejectionSurfacesReason covers the OTHER failure shape: codex rejects
// turn/start itself with a JSON-RPC error before ever creating a Turn (the field case —
// a usage-limit-exhausted session — where nothing, not even the user's prompt, reaches
// the rollout). The driver must still surface a reason and set h.turnError() so
// managedEnrich can synthesize something for the mirror to show.
func TestTurnStartRejectionSurfacesReason(t *testing.T) {
	m, cl := newMockCodexServer(t)
	m.failNextStart, _ = json.Marshal(map[string]any{"code": -32000, "message": "usage limit exceeded"})
	h := newCodexTestHandle(t, cl, "codex-start-rejected")
	registerCodexTestHandle(t, h)

	got := make(chan [4]string, 8)
	agents.SetStateNotifier(func(sid, previous, state, excerpt string) {
		got <- [4]string{sid, previous, state, excerpt}
	})
	t.Cleanup(func() { agents.SetStateNotifier(nil) })

	if err := h.Send(agents.TurnInput{Prompt: "hello", ClientMessageID: "af_startrej"}); err != nil {
		t.Fatal(err)
	}
	waitCodexState(t, h, agents.TurnFailed)

	if status.LastTurnStart(h.slotSid) == "" || status.LastConfirmedTurnStart(h.slotSid) != "" {
		t.Fatal("the rejected RPC should leave only an optimistic start")
	}
	select {
	case tr := <-got:
		if tr[0] != h.slotSid || tr[2] != agents.StateFailed {
			t.Fatalf("transition = %v, want %s …→%s", tr, h.slotSid, agents.StateFailed)
		}
		if !strings.Contains(tr[3], "usage limit exceeded") {
			t.Fatalf("excerpt = %q, want the rejected turn/start's message", tr[3])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("rejected turn/start did not notify the state seam with a reason")
	}

	if ce := h.turnError(); ce == nil || ce.message != "usage limit exceeded" {
		t.Fatalf("h.turnError() = %+v, want the rejected call's message", ce)
	}
	// The Control Plane takes an error stamped past the run's turn end for a later turn's
	// (memoafter.PinnedAnswer), so the run's own refusal must not be stamped after its end.
	turns := withLastError(nil, h.turnError())
	refused, err := time.Parse(time.RFC3339Nano, turns[0].TS)
	if err != nil {
		t.Fatal(err)
	}
	endAt, _ := status.LatestTurnEnd(h.slotSid)
	if end, err := time.Parse(time.RFC3339Nano, endAt); err != nil || refused.After(end) {
		t.Fatalf("refused at %q, turn end %q (%v): want the refusal first", turns[0].TS, endAt, err)
	}
}

// TestManagedEnrichAppendsErrorTurn pins the mirror-visibility half of the fix:
// managedEnrich must append the pending turn error as a trailing synthetic turn (so the
// Console's ErrorBlock has something to render and the pending-echo reconciliation has a
// post-cutoff turn to land against), and the NEXT turn starting must clear it so it never
// lingers past a successful retry.
func TestManagedEnrichAppendsErrorTurn(t *testing.T) {
	_, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-enrich-error")
	registerCodexTestHandle(t, h)
	h.setLastError(codexError{message: "You've hit your usage limit.", label: "usageLimitExceeded"})

	m := session.Meta{Name: h.name, Dir: h.dir, Kind: session.KindCodex, Driver: session.DriverManaged}
	td := agents.TranscriptData{Turns: []transcript.Turn{{Role: "user", Idx: 5}, {Role: "assistant", Idx: 6}}}
	managedEnrich(m, &td)
	if len(td.Turns) != 3 {
		t.Fatalf("Turns = %+v, want 3 (2 real + 1 synthetic error)", td.Turns)
	}
	tail := td.Turns[2]
	if tail.Idx != 7 || tail.Role != "assistant" || len(tail.Parts) != 1 || tail.Parts[0].Kind != "error" {
		t.Fatalf("synthetic turn = %+v, want idx=7 role=assistant kind=error", tail)
	}
	if tail.Parts[0].Text != "You've hit your usage limit." {
		t.Fatalf("Parts[0].Text = %q", tail.Parts[0].Text)
	}

	h.clearLastError()
	td2 := agents.TranscriptData{Turns: []transcript.Turn{{Role: "user", Idx: 5}}}
	managedEnrich(m, &td2)
	if len(td2.Turns) != 1 {
		t.Fatalf("Turns = %+v, want the synthetic turn cleared", td2.Turns)
	}
}

// TestManagedUsageLimitBlockedBadge verifies that WireLive reports StateLimited
// when the last managed turn failed with usageLimitExceeded, so the Console shows
// "Waiting for limit reset" instead of an indistinguishable "Ready".
func TestManagedUsageLimitBlockedBadge(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-limit-badge")
	registerCodexTestHandle(t, h)

	if err := h.Send(agents.TurnInput{Prompt: "hello", ClientMessageID: "af_limitbadge"}); err != nil {
		t.Fatal(err)
	}
	waitCodexCalls(t, m, "turn/start", 1)
	m.mu.Lock()
	turnID := m.activeTurn
	m.mu.Unlock()
	m.notify("turn/completed", map[string]any{
		"threadId": "thr_test",
		"turn": map[string]any{
			"id": turnID, "status": "failed",
			"error": map[string]any{"message": "You've hit your usage limit.", "codexErrorInfo": "usageLimitExceeded"},
		},
	})
	waitCodexState(t, h, agents.TurnFailed)

	impl := agentImpl{}
	meta := session.Meta{Name: h.name, Dir: h.dir, Kind: session.KindCodex, Driver: session.DriverManaged}
	li := impl.WireLive(meta, true)
	if li.State != agents.StateLimited {
		t.Fatalf("WireLive state = %q, want %q", li.State, agents.StateLimited)
	}

	// A non-usage-limit error must NOT become "Waiting for limit reset".
	h2 := newCodexTestHandle(t, cl, "codex-auth-badge")
	registerCodexTestHandle(t, h2)
	h2.setLastError(codexError{message: "auth failed", label: "authError"})
	meta2 := session.Meta{Name: h2.name, Dir: h2.dir, Kind: session.KindCodex, Driver: session.DriverManaged}
	li2 := impl.WireLive(meta2, true)
	if li2.State != "idle" {
		t.Fatalf("WireLive state for auth error = %q, want idle", li2.State)
	}
}

// TestPendingInteraction pins the send-side contract for managed button rendering
// (docs/log/37): the peek reads the live handle's questions without resuming, and its
// bytes are exactly json.Marshal(inter.Questions) — the same shape bridge_answer
// fingerprints from Snapshot, so the send/answer fingerprints match.
func TestPendingInteraction(t *testing.T) {
	h := newCodexTestHandle(t, nil, "peek1")
	registerCodexTestHandle(t, h)

	// No pending interaction → not ok.
	if _, ok := PendingInteraction("peek1"); ok {
		t.Fatal("no interaction should return ok=false")
	}
	// Unknown session → not ok.
	if _, ok := PendingInteraction("nope"); ok {
		t.Fatal("unknown session should return ok=false")
	}

	inter := &agents.Interaction{ID: "i1", Kind: "question", Questions: []transcript.Question{
		{Header: "H", Question: "q?", Options: []transcript.Option{{Label: "x"}, {Label: "y"}}},
	}}
	h.mu.Lock()
	h.inter = inter
	h.mu.Unlock()

	got, ok := PendingInteraction("peek1")
	if !ok {
		t.Fatal("pending interaction should return ok=true")
	}
	want, _ := json.Marshal(inter.Questions)
	if string(got) != string(want) {
		t.Fatalf("peek bytes=%s, want %s", got, want)
	}
}
