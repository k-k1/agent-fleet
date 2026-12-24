package sessionx

import (
	"slices"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// sendsInFlight counts the typed sends under way per session name. A Terminal send records its turn
// start only after the Enter, so in between the CLI can already hold the input, and even its
// answer, while the record still names the turn before.
var (
	sendsInFlightMu sync.Mutex
	sendsInFlight   = map[string]int{}
)

// beginSend marks a send under way until done is called. done must run after the send's turn start
// is written: a reader that finds no send then finds the start (HandleSessionStatus).
func beginSend(name string) (done func()) {
	sendsInFlightMu.Lock()
	defer sendsInFlightMu.Unlock()
	sendsInFlight[name]++
	return sync.OnceFunc(func() {
		sendsInFlightMu.Lock()
		defer sendsInFlightMu.Unlock()
		if sendsInFlight[name]--; sendsInFlight[name] <= 0 {
			delete(sendsInFlight, name)
		}
	})
}

func sendInFlight(name string) bool {
	sendsInFlightMu.Lock()
	defer sendsInFlightMu.Unlock()
	return sendsInFlight[name] > 0
}

// enterSubmitsNothing reports a key batch of Enters alone going to an empty composer over an idle
// record. It submits nothing, so no working is written: over idle that write is a turn start
// (status.noteTurnStart), and would cost a queue run the answer not read yet. When in doubt, false.
func enterSubmitsNothing(name, pane string, keys []string) bool {
	if len(keys) == 0 || slices.ContainsFunc(keys, func(k string) bool { return k != "Enter" }) {
		return false
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		return false
	}
	a, ok := RegisteredAgent(m.Kind)
	if !ok {
		return false
	}
	composer, ok := a.(agents.EmptyComposerReader)
	if !ok {
		return false
	}
	if st, has := status.Read(session.UUID(m.Dir, name)); has && st.State != "idle" {
		return false // a dialog or a running turn: the Enter goes into it
	}
	frame, ok := gatePane(pane)
	return ok && composer.ComposerEmpty(frame)
}
