package codex

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

func withProjectBlock(t *testing.T, f func(string) (string, error)) {
	t.Helper()
	prev, pause := agents.ProjectBlock, projectRetry
	agents.ProjectBlock, projectRetry = f, time.Millisecond
	t.Cleanup(func() { agents.ProjectBlock, projectRetry = prev, pause })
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
	h.project.note(blockGone)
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

// An answer that got lost says nothing about the item, and neither does a log that cannot be read.
func TestALostAnswerIsLookedUpInTheLog(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock5")
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	wait := projectTimeout
	projectTimeout = 50 * time.Millisecond
	t.Cleanup(func() { projectTimeout = wait })
	dir := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "31")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "rollout-2026-12-31T00-00-00-thr_test.jsonl")
	write := func(s string) {
		if err := os.WriteFile(log, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const compacted = `{"type":"compacted","payload":{}}` + "\n"
	injected := `{"type":"response_item","payload":{"role":"user","content":[{"text":"` + projectOpen + `"}]}}` + "\n"

	mock.mu.Lock()
	mock.onInject = func(json.RawMessage) { write(compacted + injected) }
	mock.mu.Unlock()
	h.project.note(blockGone)
	h.presentProject(cl)
	if n := mock.callCount("thread/inject_items"); n != 1 {
		t.Errorf("sent %d times", n)
	}
	if state, _ := h.project.read(); state != blockThere {
		t.Errorf("the state is %v", state)
	}

	// Missed, and the log is not readable at first.
	mock.mu.Lock()
	mock.onInject = nil
	mock.mu.Unlock()
	if err := errors.Join(os.Remove(log), os.Mkdir(log, 0o755)); err != nil {
		t.Fatal(err)
	}
	h.project.note(blockUnsure)
	if err := h.settleProject(cl); err == nil {
		t.Error("a directory was read as the log")
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	write(compacted + injected + compacted)
	if err := h.settleProject(cl); err != nil || mock.callCount("thread/inject_items") != 2 {
		t.Errorf("after the log came back: %v, %s", err, mock.sent())
	}
}

// A compaction during an attempt can take what the attempt puts in.
func TestACompactionDuringAnAttemptIsStillOwed(t *testing.T) {
	var d projectDebt
	d.note(blockGone)
	_, seq := d.read()
	d.note(blockGone)
	d.settle(seq, blockThere)
	if state, _ := d.read(); state != blockGone {
		t.Errorf("the state is %v", state)
	}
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
		if got, err := compactedSinceProject(path); got != c.want || err != nil {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}
