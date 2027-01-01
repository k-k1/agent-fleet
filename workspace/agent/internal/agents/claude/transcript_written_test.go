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
