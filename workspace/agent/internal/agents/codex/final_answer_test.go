package codex

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func taskAnswered(at, turn, text string) []byte {
	return []byte(`{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"task_complete","turn_id":"` + turn + `","last_agent_message":"` + text + `"}}`)
}

func TestRolloutFinalAnswer(t *testing.T) {
	const at, later = "2026-12-29T03:00:00.250Z", "2026-12-29T03:05:00Z"
	aborted := []byte(`{"timestamp":"` + later + `","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t2","reason":"interrupted"}}`)
	done := [][]byte{taskStarted(at, "t1"), taskAnswered(at, "t1", "All done.")}
	with := func(more ...[]byte) [][]byte { return append(append([][]byte(nil), done...), more...) }
	for _, c := range []struct {
		name  string
		lines [][]byte
		text  string
		ok    bool
	}{
		{"completed", with([]byte("")), "All done.", true},
		{"bookkeeping after the end", with([]byte(`{"timestamp":"` + later + `","type":"event_msg","payload":{"type":"token_count"}}`)), "All done.", true},
		{"the next turn runs", with(taskStarted(later, "t2")), "", true},
		{"the next turn was interrupted", with(taskStarted(later, "t2"), aborted), "", true},
		{"an interruption whose start is not on record", with(aborted), "", true},
		{"the next turn failed", with(taskStarted(later, "t2"), taskFailed(later, "t2", limitErrSnake)), "", true},
		{"failed after it had said something", [][]byte{[]byte(`{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","last_agent_message":"Half","error":` + limitErrSnake + `}}`)}, "", true},
		{"completed without a last message", with(taskStarted(later, "t2"), taskComplete(later, "t2")), "", true},
		{"a half-written line after the end", with([]byte(`{"timestamp":"2026-12-`)), "", false},
		{"no turn end in the window", [][]byte{userSays(at, "hi")}, "", false},
		{"nothing read", nil, "", false},
	} {
		ans, ok := rolloutFinalAnswer(c.lines)
		if ans.Text != c.text || ok != c.ok {
			t.Errorf("%s: %q, %v; want %q, %v", c.name, ans.Text, ok, c.text, c.ok)
		}
		if want, _ := time.Parse(time.RFC3339Nano, at); c.text != "" && !ans.At.Equal(want) {
			t.Errorf("%s: at %v", c.name, ans.At)
		}
	}
}

func TestFinalAnswerReadsTheSessionsRollout(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "sfinal", Dir: "/w", Driver: session.DriverManaged}
	if _, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Error("a session without a rollout was read")
	}
	const id = "01a2c045-0000-7000-8000-00000000f1a1"
	sids.Write(session.UUID(m.Dir, m.Name), id)
	dir := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "29")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := string(taskAnswered("2026-12-29T03:00:00Z", "t1", "All done.")) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-12-29T03-00-00-"+id+".jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "All done." {
		t.Errorf("%+v %v", ans, ok)
	}
	// The pane may show another thread by now, and nothing here says so.
	m.Driver = ""
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "" {
		t.Errorf("in a terminal: %+v %v", ans, ok)
	}
}
