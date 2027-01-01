package claude

import (
	"log"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A change of conversation that the ledger could not be written for. The Agent keeps it in memory
// and goes by it, and writes it again at every later hook, poll, stop and launch. Only an Agent
// restarted before one of them succeeded has lost it: the next start then takes the conversation
// before the change, and unsaved, written best effort, lets the mirror say so.

// HandOffSwitch gives the Agent a change that a hook process could not record, and reports whether
// it took it. Set by the package that holds the Agent's address.
var HandOffSwitch = func(name, live, source string, at time.Time) bool { return false }

var held struct {
	sync.Mutex
	chains map[string]conversationChain // by slot
}

// unsaved is slot → the id that was not recorded.
var unsaved = agents.NewSidStore("claude-unsaved")

const (
	// UnsavedPending: the Agent holds the change and is still trying.
	UnsavedPending = "pending"
	// UnsavedLost: the change is gone, and this is the conversation from before it.
	UnsavedLost = "lost"
)

func heldChain(slot string) (conversationChain, bool) {
	held.Lock()
	defer held.Unlock()
	c, ok := held.chains[slot]
	return c, ok
}

func hold(slot string, c conversationChain) {
	held.Lock()
	defer held.Unlock()
	if held.chains == nil {
		held.chains = map[string]conversationChain{}
	}
	held.chains[slot] = c
}

// saved drops what was held, now that c is on disk, and the note of the unsaved change if c has it.
// A hook process knows nothing of what the Agent holds, so its write leaves a note about another id.
func saved(slot string, c conversationChain) {
	held.Lock()
	delete(held.chains, slot)
	held.Unlock()
	if id := unsaved.Read(slot); id != "" && c.names(id) {
		unsaved.Remove(slot)
	}
}

// HoldSwitch is the Agent's side of HandOffSwitch: it records the change, or keeps it. It reports
// false when the change is late or is another session's.
func HoldSwitch(slot, live, source string, at time.Time) bool {
	r := moveConversationAt(slot, live, source, at, true)
	return r == moveTaken || r == moveHeld
}

// SaveUnsaved writes a held change again.
func SaveUnsaved(slot string) {
	if _, ok := heldChain(slot); !ok {
		return
	}
	unlock, err := fstore.Lock(chains.Path(slot) + ".lock")
	if err == nil {
		defer unlock()
	}
	saveHeld(slot)
}

// saveHeld is SaveUnsaved under the ledger's lock, or where it cannot be taken.
func saveHeld(slot string) {
	if _, ok := heldChain(slot); !ok {
		return
	}
	c, _ := readChain(slot) // what is on disk with the held change put in
	if err := writeChain(slot, c); err != nil {
		log.Printf("claude: conversation ledger of %s is still not saved: %v", slot, err)
		return
	}
	saveSID(slot, c.Current)
	saved(slot, c)
	forgetClaims()
}

// ConversationUnsaved says what the member has to know about slot's last change: "" when it is
// saved. Only the Agent's own process can answer "pending".
func ConversationUnsaved(slot string) string {
	if _, ok := heldChain(slot); ok {
		return UnsavedPending
	}
	if unsaved.Read(slot) != "" {
		return UnsavedLost
	}
	return ""
}

var _ agents.ConversationSaver = agentImpl{}

// SaveConversation implements agents.ConversationSaver.
func (agentImpl) SaveConversation(m session.Meta) string {
	slot := session.UUID(m.Dir, m.Name)
	SaveUnsaved(slot)
	return ConversationUnsaved(slot)
}

// HoldConversationSwitch implements agents.ConversationSaver.
func (agentImpl) HoldConversationSwitch(m session.Meta, live, source string, at time.Time) bool {
	return HoldSwitch(session.UUID(m.Dir, m.Name), live, source, at)
}
