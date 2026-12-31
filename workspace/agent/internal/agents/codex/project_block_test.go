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

// What did not get in is presented before the next turn, and the turn does not wait for ever.
func TestAnOwedProjectGoesAheadOfTheNextTurn(t *testing.T) {
	mock, cl := newMockCodexServer(t)
	mock.autoComplete = true
	h := newCodexTestHandle(t, cl, "sblock2")
	registerCodexTestHandle(t, h)
	broken := errors.New("unreadable")
	asked := make(chan struct{}, 8)
	withProjectBlock(t, func(string) (string, error) { asked <- struct{}{}; return "[block]", broken })
	h.presentProject(cl)
	if len(asked) != 3 || len(mock.methods()) != 0 {
		t.Fatalf("asked %d times, calls %v", len(asked), mock.methods())
	}
	send := func(id string) {
		if err := h.Send(agents.TurnInput{Prompt: "go", ClientMessageID: id}); err != nil {
			t.Fatal(err)
		}
		waitPumpDone(t, h)
	}
	send("m1")
	if got := strings.Join(mock.methods(), " "); strings.Contains(got, "inject") || !strings.Contains(got, "turn/start") {
		t.Fatalf("while it cannot be told: %s", got)
	}
	broken = nil
	send("m2")
	send("m3")
	got := mock.methods()
	var order []string
	for _, c := range got {
		if c == "turn/start" || c == "thread/inject_items" {
			order = append(order, c)
		}
	}
	if s := strings.Join(order, " "); s != "turn/start thread/inject_items turn/start turn/start" {
		t.Errorf("the order is %s", s)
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
		if got := compactedSinceProject(path); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if compactedSinceProject("") || compactedSinceProject(filepath.Join(t.TempDir(), "none")) {
		t.Error("a log that is not there was compacted")
	}
}
