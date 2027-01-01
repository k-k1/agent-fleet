package claude

import (
	"math"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// ownsConversation is the one answer to "is this conversation this slot's own". Every use of an id
// that a ledger or a hook names goes through it: the hook that reports it, LiveSID and with it resume
// and reading, the backup, deleting and the history (TestEveryReaderOfALedgerIsListed).
//
// An id another session holds, now or in its ledger, is not ours. One that both ledgers name (a
// ledger written before this check) is the earlier claimant's.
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
	recorded := c.names(id) || sids.Read(slot) == id
	if !recorded {
		return false
	}
	mine := claim{rank(c.MovedAt), slot}
	return mine.before(theirs)
}

func (c conversationChain) names(id string) bool {
	if c.Current == id {
		return true
	}
	for _, l := range c.Left {
		if l.ID == id {
			return true
		}
	}
	for _, r := range c.Retired {
		if r == id {
			return true
		}
	}
	return false
}

type claim struct {
	at   int64
	slot string
}

func (a claim) before(b claim) bool { return a.at < b.at || (a.at == b.at && a.slot < b.slot) }

// rank is when a ledger claimed its ids. Without a time (the sid ledger alone) it comes after any.
func rank(movedAt int64) int64 {
	if movedAt > 0 {
		return movedAt
	}
	return math.MaxInt64
}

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

// claims are the ids the claude sessions other than slot write or have written, each with its
// earliest claimant.
func claims(slot string) map[string]claim {
	claimsMemo.Lock()
	defer claimsMemo.Unlock()
	key := paths.AgentStateDir() + "\x00" + session.MetaDir()
	if claimsMemo.all == nil || claimsMemo.key != key || time.Since(claimsMemo.at) >= claimsTTL {
		all := map[string]map[string]claim{}
		add := func(id string, c claim) {
			if id == "" {
				return
			}
			if all[id] == nil {
				all[id] = map[string]claim{}
			}
			all[id][c.slot] = c
		}
		for _, m := range session.ListMetas() {
			if m.Kind != session.KindClaude {
				continue
			}
			other := session.UUID(m.Dir, m.Name)
			c, _ := readChain(other)
			by := claim{rank(c.MovedAt), other}
			add(sids.Read(other), by)
			add(c.Current, by)
			for _, l := range c.Left {
				add(l.ID, by)
			}
			for _, r := range c.Retired {
				add(r, by)
			}
		}
		claimsMemo.key, claimsMemo.at, claimsMemo.all = key, time.Now(), all
	}
	out := map[string]claim{}
	for id, by := range claimsMemo.all {
		for who, c := range by {
			if who == slot {
				continue
			}
			if first, ok := out[id]; !ok || c.before(first) {
				out[id] = c
			}
		}
	}
	return out
}
