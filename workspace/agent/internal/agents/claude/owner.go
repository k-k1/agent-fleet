package claude

import (
	"slices"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// ownsConversation is the one answer to "is this conversation this slot's own". Every use of an id
// that a ledger or a hook names goes through it: the hook that reports it, LiveSID and with it resume
// and reading, the backup, deleting and the history (TestEveryReaderOfALedgerIsListed).
//
// An id another session holds, now or in its ledger, is not ours. Where two ledgers name one (written
// before this check), nothing says whose it is: no slot resumes, moves or deletes it, except the one
// in which it is the live conversation while the others have retired it.
func ownsConversation(slot, id string) bool {
	if id == slot {
		return true
	}
	// A slot's id is a version 5 UUID (session.UUID), claude's own ids are version 4.
	if !conversationID.MatchString(id) || (len(id) == 36 && id[14] == '5') {
		return false
	}
	theirs, claimed := claims(slot)[id]
	if !claimed {
		return true
	}
	c, _ := readChain(slot)
	return !theirs.live && c.current(sids.Read(slot)) == id
}

// current is the id the ledgers of a slot say it is in, sid being the sid ledger's value.
func (c conversationChain) current(sid string) string {
	if c.Current != "" {
		return c.Current
	}
	return sid
}

func (c conversationChain) names(id string) bool {
	return c.Current == id || slices.Contains(c.Retired, id) ||
		slices.ContainsFunc(c.Left, func(l leftConversation) bool { return l.ID == id })
}

// claim is another slot's hold on an id: live when one of them is in it now.
type claim struct{ live bool }

// claimsTTL bounds how long the other sessions' records are taken as read: every LiveSID of a slot
// that has left its own id asks, and reading them all each time is a read per session each.
var claimsTTL = 3 * time.Second

var claimsMemo struct {
	sync.Mutex
	key string
	at  time.Time
	all map[string]map[string]claim // id → claiming slot → claim
}

func forgetClaims() {
	claimsMemo.Lock()
	defer claimsMemo.Unlock()
	claimsMemo.all = nil
}

// claims are the holds of the claude sessions other than slot, by id.
func claims(slot string) map[string]claim {
	claimsMemo.Lock()
	defer claimsMemo.Unlock()
	key := paths.AgentStateDir() + "\x00" + session.MetaDir()
	if claimsMemo.all == nil || claimsMemo.key != key || time.Since(claimsMemo.at) >= claimsTTL {
		all := map[string]map[string]claim{}
		for _, m := range session.ListMetas() {
			if m.Kind != session.KindClaude {
				continue
			}
			other := session.UUID(m.Dir, m.Name)
			c, _ := readChain(other)
			sid := sids.Read(other)
			ids := append([]string{sid, c.Current}, c.Retired...)
			for _, l := range c.Left {
				ids = append(ids, l.ID)
			}
			for _, id := range ids {
				if id == "" {
					continue
				}
				if all[id] == nil {
					all[id] = map[string]claim{}
				}
				all[id][other] = claim{live: c.current(sid) == id}
			}
		}
		claimsMemo.key, claimsMemo.at, claimsMemo.all = key, time.Now(), all
	}
	out := map[string]claim{}
	for id, by := range claimsMemo.all {
		for who, c := range by {
			if who != slot {
				out[id] = claim{live: out[id].live || c.live}
			}
		}
	}
	return out
}
