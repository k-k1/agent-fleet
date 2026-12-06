package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The working-copy restore runs under the deletion gate and the cleanup lock, so the wait for its
// sessions' gates is one budget for the whole folder, not one per session: six sessions whose gates
// stay held cost about one budget, and a session after them whose gate is free still comes back.
func TestWorktreeRestoreSharesOneGateWaitAcrossSessions(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	dir := filepath.Join(home, "repos", "app@wt")
	revisions := map[string]string{}
	var names []string
	shelve := func(name string) {
		session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude,
			Archived: true, ArchivedAt: "2026-12-01T00:00:00Z", ShelfRevision: "rev-" + name})
		revisions[name] = "rev-" + name
		names = append(names, name)
	}
	for _, n := range []string{"held01", "held02", "held03", "held04", "held05", "held06"} {
		shelve(n)
		l, err := lifegate.Enter(context.Background(), n)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Release)
	}
	shelve("free01")

	start := time.Now()
	err := restoreShelvedRevisions(dir, names, revisions)
	took := time.Since(start)
	if err == nil {
		t.Fatal("sessions whose gates stayed held were reported restored")
	}
	// The budget is 2 s (sessionx.ShelvedRestoreBudget); one per session would be 12 s.
	if took > 6*time.Second {
		t.Fatalf("the restore took %v: the gate wait grew with the sessions", took)
	}
	for _, n := range names[:6] {
		if m, _ := session.ReadMeta(n); !m.Archived {
			t.Fatalf("%s was restored while its gate was held", n)
		}
	}
	if m, _ := session.ReadMeta("free01"); m.Archived {
		t.Fatal("a session whose gate was free was not restored once the budget ran out")
	}
}
