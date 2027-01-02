package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The conversations a reset left are deleted with the session and come back with its restore.
func TestTrashCarriesTheConversationsAResetLeft(t *testing.T) {
	home := handoverEnv(t)
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	m := session.Meta{Name: "cleared2", Kind: session.KindClaude, Dir: home}
	session.WriteMeta(m)
	t.Setenv("AF_SESSION_NAME", m.Name)
	slot := session.UUID(m.Dir, m.Name)
	const next = "55555555-0000-4000-8000-00000000000b"
	dir := filepath.Join(cfg, "projects", "-tmp-repo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var logs []string
	for _, id := range []string{slot, next} {
		p := filepath.Join(dir, id+".jsonl")
		if err := os.WriteFile(p, []byte(`{"type":"user","message":{"role":"user","content":"hi"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		logs = append(logs, p)
	}
	claude.NormalizeHookStartSID(next, "clear")

	arch, _, err := trashSession(m, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range logs {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there after the delete (%v)", filepath.Base(p), err)
		}
	}
	if _, err := restoreCleanupArchive(arch); err != nil {
		t.Fatal(err)
	}
	for _, p := range logs {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s did not come back: %v", filepath.Base(p), err)
		}
	}
	if got := claude.ConversationLogs(slot); len(got) != 1 || got[0] != logs[0] {
		t.Errorf("left conversations after the restore: %v", got)
	}
}
