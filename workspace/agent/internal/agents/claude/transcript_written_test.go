package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The list poll reads a log only when this says it may hold something new, so an old log must
// answer false and a missing one must not answer true.
func TestTranscriptWrittenSince(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	now := time.Now()
	if TranscriptWrittenSince("no-log", now.Add(-time.Hour)) {
		t.Fatal("a session with no log")
	}
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "since.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, now, now); err != nil {
		t.Fatal(err)
	}
	if !TranscriptWrittenSince("since", now.Add(-time.Second)) {
		t.Error("a log written later reads as unchanged")
	}
	if TranscriptWrittenSince("since", now.Add(time.Second)) {
		t.Error("a log written earlier reads as changed")
	}
}

func TestToolResultSince(t *testing.T) {
	at := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	rec := func(id, text string, after time.Duration) []byte {
		return []byte(`{"type":"user","timestamp":"` + at.Add(after).Format(time.RFC3339Nano) +
			`","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true,"content":"` + text + `"}]}}`)
	}
	lines := [][]byte{
		rec("old", "x", -time.Hour),
		[]byte("not json"),
		rec("denied", safetyDenial+" by a built-in check", 2*time.Minute),
		rec("failed", "exit status 1", 3*time.Minute),
		// Written out of order: its stamp is from just before the prompt.
		rec("late", "x", -time.Second),
		[]byte(`{"type":"mode","mode":"x"}`),
	}
	for id, want := range map[string][2]bool{
		"denied": {true, true}, "failed": {false, true}, "late": {}, "old": {}, "absent": {}, "": {},
	} {
		if denied, found := ToolResultSince(lines, id, at); denied != want[0] || found != want[1] {
			t.Errorf("%q: denied=%v found=%v, want %v", id, denied, found, want)
		}
	}
}
