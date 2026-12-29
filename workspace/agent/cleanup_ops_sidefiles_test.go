package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// Deleting a session drops the files that hold its text: the kiro ACP recorder (the whole ACP
// traffic) and the stored first prompt of a project.
func TestRemoveSessionSideFilesDropsItsText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	files := []string{
		filepath.Join(paths.AgentStateDir(), "kiro-acp", "sdel1.jsonl"),
		filepath.Join(paths.AgentStateDir(), "session-project-prompt", "sdel1.json"),
	}
	for _, p := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeSessionSideFiles("sdel1")
	for _, p := range files {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived the deletion, stat err=%v", filepath.Base(filepath.Dir(p)), err)
		}
	}
}
