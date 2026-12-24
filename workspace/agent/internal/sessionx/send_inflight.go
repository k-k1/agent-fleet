package sessionx

import (
	"context"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// sends holds what the Terminal sends of each session name are doing. A send records its turn
// start only after the Enter, so in between the CLI can already hold the input, and even its
// answer, while the record still names the turn before.
var (
	sendsMu sync.Mutex
	sends   = map[string]*sendState{}
)

type sendState struct {
	inFlight   int    // key sends under way
	submitting int    // sends whose keys can start a turn, from those keys until the start is written
	begun      uint64 // every key send so far
	unsent     bool   // keys went in that no recorded submit followed: the box can hold them unseen
}

// sendStateOf is name's state, made on first use. The caller holds sendsMu.
func sendStateOf(name string) *sendState {
	c := sends[name]
	if c == nil {
		c = &sendState{}
		sends[name] = c
	}
	return c
}

// beginSend counts a send whose keys are about to go in, for emptyEnter, until done is called.
func beginSend(name string) (done func()) {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	c := sendStateOf(name)
	c.inFlight++
	c.begun++
	return sync.OnceFunc(func() {
		sendsMu.Lock()
		defer sendsMu.Unlock()
		c.inFlight--
	})
}

// beginSubmit marks a send that can start a turn until done is called. A queue run's answer is
// not decided meanwhile, so it is called as late before the keys as the send allows, and not for
// keys that start nothing. done must run after the turn start is written: a reader that finds no
// submit under way then finds the start (HandleSessionStatus).
func beginSubmit(name string) (done func()) {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	c := sendStateOf(name)
	c.submitting++
	return sync.OnceFunc(func() {
		sendsMu.Lock()
		defer sendsMu.Unlock()
		c.submitting--
	})
}

// promptMarks are the marks of a send that types a prompt and presses Enter. take is for the last
// look before the text goes in; release lifts them, and may run when nothing was taken.
func promptMarks(name string) (take, release func()) {
	var send, submit func()
	take = func() {
		if send == nil {
			send, submit = beginSend(name), beginSubmit(name)
			noteUnsent(name)
		}
	}
	release = func() {
		if send != nil {
			submit()
			send()
			send, submit = nil, nil
		}
	}
	return take, release
}

// lastLookThen is guard followed, when it passes, by take.
func lastLookThen(guard func() error, take func()) func() error {
	return func() error {
		if guard != nil {
			if err := guard(); err != nil {
				return err
			}
		}
		take()
		return nil
	}
}

func submitInFlight(name string) bool {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	c := sends[name]
	return c != nil && c.submitting > 0
}

// noteUnsent records keys that may still sit in the box, drawn or not; noteSubmitted that a
// recorded turn start has taken them.
func noteUnsent(name string)    { setUnsent(name, true) }
func noteSubmitted(name string) { setUnsent(name, false) }

func setUnsent(name string, v bool) {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	sendStateOf(name).unsent = v
}

// forgetSends drops a deleted session's state.
func forgetSends(name string) {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	delete(sends, name)
}

// soleSend is for a send under way: how many key sends name has begun, and whether this is the
// only one under way with nothing left in the box by an earlier one.
func soleSend(name string) (begun uint64, sole bool) {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	c := sendStateOf(name)
	return c.begun, c.inFlight == 1 && !c.unsent
}

// emptyEnter judges, before the keys go in, a send of one Enter alone into an empty composer over
// an idle record. It submits nothing, so no working is written: over idle that write is a turn
// start (status.noteTurnStart), and would cost a queue run the answer not read yet. The box is
// only believed after a send that recorded its submit: a CLI that is slow to draw shows an empty
// box over text or a recalled input it already has. The returned check is read where the mark
// would be written, and answers false when another send came in between. When in doubt, false.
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
	// No record is what a stop leaves, and a stop can put its prompt back into the box.
	if st, has := status.Read(session.UUID(m.Dir, name)); !has || st.State != "idle" {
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
