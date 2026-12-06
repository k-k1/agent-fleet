package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// seedForkSource writes a conversation for the fork source under cfg and returns its id.
func seedForkSource(t *testing.T, cfg string) string {
	t.Helper()
	const srcSid = "11111111-1111-4111-8111-111111111111"
	var buf strings.Builder
	for _, ln := range convo(t) {
		buf.Write(ln)
		buf.WriteByte('\n')
	}
	pdir := filepath.Join(cfg, "projects", "-tmp-x")
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, srcSid+".jsonl"), []byte(buf.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return srcSid
}

// A point fork whose launch is given up leaves nothing under its slot: not the truncated
// transcript, not the first-launch marker. The source's own conversation is untouched.
func TestDiscardForkLaunchRemovesTranscriptAndMarker(t *testing.T) {
	cfg := isolateSlot(t)
	dir := t.TempDir()
	srcSid := seedForkSource(t, cfg)
	m := session.Meta{Kind: session.KindClaude, Name: "pf-discard", Dir: dir, ForkFrom: srcSid, ForkAt: "u2"}
	if _, err := (agentImpl{}).BuildLaunch(m, agents.LaunchOpts{}); err != nil {
		t.Fatal(err)
	}
	sid := session.UUID(dir, m.Name)
	if !SessionJSONLExists(sid) || pointForkPending.Read(sid) == "" {
		t.Fatal("setup: the launch should have written the transcript and the marker")
	}

	if err := (agentImpl{}).DiscardForkLaunch(m); err != nil {
		t.Fatalf("DiscardForkLaunch: %v", err)
	}
	if SessionJSONLExists(sid) {
		t.Error("the fork's transcript was left behind")
	}
	if pointForkPending.Read(sid) != "" {
		t.Error("the fork's first-launch marker was left behind")
	}
	if !SessionJSONLExists(srcSid) {
		t.Error("discarding the fork removed the source's conversation")
	}
	// Asking again is not an error: the retry path may reach it with nothing left.
	if err := (agentImpl{}).DiscardForkLaunch(m); err != nil {
		t.Errorf("second discard: %v", err)
	}
}

// Only a point fork writes state of its own before the pane starts. A whole-conversation fork
// has none, so the discard must not touch the slot (it would be deleting a conversation that
// something else put there).
func TestDiscardForkLaunchLeavesAWholeForkSlotAlone(t *testing.T) {
	cfg := isolateSlot(t)
	dir := t.TempDir()
	srcSid := seedForkSource(t, cfg)
	m := session.Meta{Kind: session.KindClaude, Name: "wf-discard", Dir: dir, ForkFrom: srcSid}
	sid := session.UUID(dir, m.Name)
	writeSlotJSONL(t, cfg, "-tmp-x", sid)
	if err := (agentImpl{}).DiscardForkLaunch(m); err != nil {
		t.Fatal(err)
	}
	if !SessionJSONLExists(sid) {
		t.Error("a whole-conversation fork's slot transcript was removed")
	}
}
