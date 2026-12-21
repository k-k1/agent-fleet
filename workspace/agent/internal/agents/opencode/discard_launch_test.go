package opencode

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A launch that was refused or failed before its meta was published leaves its conversation in
// opencode's database and the slot's pointer to it; DiscardUnpublishedLaunch removes both (#6306).

func discardMeta(t *testing.T, name string) session.Meta {
	t.Helper()
	return session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindOpencode, Driver: session.DriverManaged}
}

func TestDiscardUnpublishedLaunchDeletesTheSlotsConversation(t *testing.T) {
	d := newSharedDaemon(t)
	m := discardMeta(t, "discnew")
	sid := session.UUID(m.Dir, m.Name)
	d.sessions["ses_a"] = sharedMetadata(sid, m.Name)
	d.sessions["ses_other"] = sharedMetadata("other", "other")
	sids.Write(sid, "ses_a")
	t.Cleanup(func() { sids.Remove(sid) })

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	_, left := d.sessions["ses_a"]
	_, other := d.sessions["ses_other"]
	d.mu.Unlock()
	if left || !other {
		t.Errorf("conversation left=%v, another slot's conversation kept=%v", left, other)
	}
	if got := sids.Read(sid); got != "" {
		t.Errorf("the pointer to the deleted conversation stayed: %q", got)
	}
}

// A fork's copy carries its source's tags until the launch names it for its shell, and its claim
// record names it; the source stays.
func TestDiscardUnpublishedLaunchDeletesAForkCopyAndNotItsSource(t *testing.T) {
	d := newSharedDaemon(t)
	m := discardMeta(t, "discfork")
	m.ForkFrom = "ses_src"
	sid := session.UUID(m.Dir, m.Name)
	d.sessions["ses_src"] = sharedMetadata("srcsid", "srcname")
	d.sessions["ses_copy"] = sharedMetadata("srcsid", "srcname")
	sids.Write(sid, "ses_copy")
	t.Cleanup(func() { sids.Remove(sid) })
	claim := filepath.Join(paths.AgentStateDir(), "opencode-claim", url.PathEscape("ses_copy"))
	if err := os.MkdirAll(filepath.Dir(claim), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim, []byte(sid), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	_, copyLeft := d.sessions["ses_copy"]
	_, srcLeft := d.sessions["ses_src"]
	d.mu.Unlock()
	if copyLeft || !srcLeft {
		t.Errorf("copy left=%v, source kept=%v", copyLeft, srcLeft)
	}
	if _, err := os.Stat(claim); !os.IsNotExist(err) {
		t.Errorf("the claim record of the deleted copy stayed: %v", err)
	}
}

func TestDiscardUnpublishedLaunchNeverDeletesTheForkSource(t *testing.T) {
	d := newSharedDaemon(t)
	m := discardMeta(t, "discsrc")
	m.ForkFrom = "ses_src"
	sid := session.UUID(m.Dir, m.Name)
	d.sessions["ses_src"] = sharedMetadata("srcsid", "srcname")
	sids.Write(sid, "ses_src")
	t.Cleanup(func() { sids.Remove(sid) })

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	_, srcLeft := d.sessions["ses_src"]
	d.mu.Unlock()
	if !srcLeft {
		t.Error("the source of the fork was deleted")
	}
}

func TestDiscardUnpublishedLaunchWithoutAConversationDoesNothing(t *testing.T) {
	d := newSharedDaemon(t)
	if err := (agentImpl{}).DiscardUnpublishedLaunch(discardMeta(t, "discnone")); err != nil {
		t.Fatal(err)
	}
	if got := d.callsMatching("DELETE"); len(got) != 0 {
		t.Errorf("calls = %v, want none", got)
	}
}

// A conversation that is gone already is not a failure, and the pointer still goes.
func TestDiscardUnpublishedLaunchToleratesAGoneConversation(t *testing.T) {
	newSharedDaemon(t)
	m := discardMeta(t, "discgone")
	sid := session.UUID(m.Dir, m.Name)
	sids.Write(sid, "ses_missing")
	t.Cleanup(func() { sids.Remove(sid) })
	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	if got := sids.Read(sid); got != "" {
		t.Errorf("the pointer stayed: %q", got)
	}
}

// With the serve down the conversation cannot be deleted, and the pointer that names it stays.
func TestDiscardUnpublishedLaunchKeepsThePointerWhenTheServerCannotBeReached(t *testing.T) {
	d := newSharedDaemon(t)
	m := discardMeta(t, "discdown")
	sid := session.UUID(m.Dir, m.Name)
	d.sessions["ses_a"] = sharedMetadata(sid, m.Name)
	sids.Write(sid, "ses_a")
	t.Cleanup(func() { sids.Remove(sid) })
	d.srv.Close()

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err == nil {
		t.Fatal("an unreachable server was reported as a discard")
	}
	if got := sids.Read(sid); got != "ses_a" {
		t.Errorf("the pointer = %q, want it kept", got)
	}
}
