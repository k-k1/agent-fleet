package opencode

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Only a conversation that certainly holds no message is refused: opencode forks one with a single
// message of any type, and a read that fails says nothing about it.
func TestCheckForkSourceOnTheServe(t *testing.T) {
	d := newSharedDaemon(t)
	d.sessions["ses_empty"] = sharedMetadata("sid", "src")
	d.sessions["ses_used"] = sharedMetadata("sid", "src")
	d.messageIDs = map[string][]string{"ses_used": {"msg_1"}}
	m := terminalMeta(t, "forkempty-serve")
	m.Driver = session.DriverManaged
	a := agentImpl{}
	if err := a.CheckForkSource(m, "ses_empty"); !errors.Is(err, agents.ErrNoConversationToFork) {
		t.Fatalf("empty conversation: %v; want ErrNoConversationToFork", err)
	}
	for _, src := range []string{"ses_used", "ses_unreadable"} {
		if err := a.CheckForkSource(m, src); err != nil {
			t.Fatalf("%s: %v; want no refusal", src, err)
		}
	}
}

// A --standalone pane has no serve to ask: the store answers the same question.
func TestCheckForkSourceOnTheStore(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	db := openTestStore(t)
	m := terminalMeta(t, "forkempty-store")
	addStoreSession(t, db, "ses_empty", "", 1, 2)
	addStoreSession(t, db, "ses_used", "", 1, 2)
	addStoreMessages(t, db, "ses_used", []json.RawMessage{json.RawMessage(`{"id":"msg_1","type":"model-switched"}`)})
	addStoreSession(t, db, "ses_torn", "", 1, 2)
	// A row that does not parse is left out of the reading, so "no messages" is not established.
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('msg_torn', 'ses_torn', 'user', 1, 0, 0, '{')`); err != nil {
		t.Fatal(err)
	}
	markSlotMode(session.UUID(m.Dir, m.Name), modeStandalone)
	t.Cleanup(func() { slotModes.Remove(session.UUID(m.Dir, m.Name)) })
	if !v2TargetFor(m).offline {
		t.Fatal("the slot is not read from the store; this test proves nothing")
	}
	a := agentImpl{}
	if err := a.CheckForkSource(m, "ses_empty"); !errors.Is(err, agents.ErrNoConversationToFork) {
		t.Fatalf("empty conversation: %v; want ErrNoConversationToFork", err)
	}
	for _, src := range []string{"ses_used", "ses_torn"} {
		if err := a.CheckForkSource(m, src); err != nil {
			t.Fatalf("%s: %v; want no refusal", src, err)
		}
	}
}
