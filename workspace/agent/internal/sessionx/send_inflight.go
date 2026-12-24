package sessionx

import (
	"context"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// sends counts the typed sends per session name: the ones under way, all ever begun, and when the
// latest one ended. A Terminal send records its turn start only after the Enter, so in between the
// CLI can already hold the input, and even its answer, while the record still names the turn
// before.
var (
	sendsMu sync.Mutex
	sends   = map[string]*sendCount{}
)

type sendCount struct {
	inFlight int
	begun    uint64
	ended    time.Time
}

// sendSettle is how long after another send's keys the CLI may not have drawn them yet.
const sendSettle = time.Second

// beginSend marks a send under way until done is called. It is called as late before the keys as
// the send allows, since a queue run's answer is not decided while one is under way. done must run
// after the send's turn start is written: a reader that finds no send then finds the start
// (HandleSessionStatus).
func beginSend(name string) (done func()) {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	c := sends[name]
	if c == nil {
		c = &sendCount{}
		sends[name] = c
	}
	c.inFlight++
	c.begun++
	return sync.OnceFunc(func() {
		sendsMu.Lock()
		defer sendsMu.Unlock()
		c.inFlight--
		c.ended = time.Now()
	})
}

func sendInFlight(name string) bool {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	c := sends[name]
	return c != nil && c.inFlight > 0
}

// soleSend is for a send under way: how many sends name has begun, and whether this is the only
// one under way with no other just ended.
func soleSend(name string) (begun uint64, sole bool) {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	c := sends[name]
	if c == nil {
		return 0, false
	}
	return c.begun, c.inFlight == 1 && time.Since(c.ended) >= sendSettle
}

// emptyEnter judges, before the keys go in, a send of one Enter alone into an empty composer over
// an idle record. It submits nothing, so no working is written: over idle that write is a turn
// start (status.noteTurnStart), and would cost a queue run the answer not read yet. The returned
// check is read where the mark would be written, and answers false when another send came in
// between, since its text may be what the Enter submitted. When in doubt, false.
func emptyEnter(name, pane string, keys []string) (submitsNothing func() bool) {
	counts := func() bool { return false }
	if len(keys) != 1 || keys[0] != "Enter" {
		return counts
	}
	begun, sole := soleSend(name)
	if !sole {
		return counts
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		return counts
	}
	a, ok := RegisteredAgent(m.Kind)
	if !ok {
		return counts
	}
	composer, ok := a.(agents.EmptyComposerReader)
	if !ok {
		return counts
	}
	if st, has := status.Read(session.UUID(m.Dir, name)); has && st.State != "idle" {
		return counts // a dialog or a running turn: the Enter goes into it
	}
	ctx, cancel := context.WithTimeout(context.Background(), finalLookTimeout)
	defer cancel()
	frame, err := captureStyledPane(ctx, pane)
	if err != nil || !composer.ComposerEmpty(frame) {
		return counts
	}
	return func() bool {
		now, _ := soleSend(name)
		return now == begun
	}
}
