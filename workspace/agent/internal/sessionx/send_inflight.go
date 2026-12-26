package sessionx

import (
	"context"
	"strings"
	"sync"
	"time"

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
	// lone is open while a send of one Enter alone is between its look at the box and that Enter
	// (keySend.claimBox); nil otherwise.
	lone chan struct{}
}

// loneEnterWait bounds how long a send waits for another's lone Enter: the look at the box, and a
// key press. Past it the send goes on, and that Enter counts (keySend.alone). A test seam.
var loneEnterWait = finalLookTimeout + keyTimeout

// sendStateOf is name's state, made on first use. The caller holds sendsMu.
func sendStateOf(name string) *sendState {
	c := sends[name]
	if c == nil {
		c = &sendState{}
		sends[name] = c
	}
	return c
}

// keySend is one send whose keys are about to go in.
type keySend struct {
	name  string
	state *sendState
	begun uint64 // state.begun at this send's start
	// beside says another send was under way at the start.
	beside bool
	// freeBox ends claimBox; done does too.
	freeBox func()
	done    func()
}

// beginSend counts a send until its done is called. It first waits, for loneEnterWait at most, for
// a lone Enter that is on its way into a box read empty: text typed ahead of that Enter would be
// submitted by it. A caller that takes the terminal lock calls this before it, so that the wait
// does not eat into what a stop or the next send gives the lock.
func beginSend(name string) *keySend {
	deadline := time.Now().Add(loneEnterWait)
	sendsMu.Lock()
	defer sendsMu.Unlock()
	c := sendStateOf(name)
	for c.lone != nil && time.Now().Before(deadline) {
		lone := c.lone
		sendsMu.Unlock()
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-lone:
		case <-timer.C:
		}
		timer.Stop()
		sendsMu.Lock()
		c = sendStateOf(name)
	}
	s := &keySend{name: name, state: c, beside: c.inFlight > 0, freeBox: func() {}}
	c.inFlight++
	c.begun++
	s.begun = c.begun
	s.done = sync.OnceFunc(func() {
		s.freeBox()
		sendsMu.Lock()
		defer sendsMu.Unlock()
		c.inFlight--
	})
	return s
}

// claimBox keeps later sends out (beginSend) until freeBox or done, when the box can be believed:
// no other send ran beside s or began since, and none left anything in the box.
func (s *keySend) claimBox() bool {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	c := s.state
	if !s.aloneLocked() || c.unsent || c.lone != nil {
		return false
	}
	lone := make(chan struct{})
	c.lone = lone
	s.freeBox = sync.OnceFunc(func() {
		sendsMu.Lock()
		defer sendsMu.Unlock()
		c.lone = nil
		close(lone)
	})
	return true
}

// aloneLocked reports that no other send ran beside s or began since: the box holds nothing of
// another's. The caller holds sendsMu.
func (s *keySend) aloneLocked() bool { return !s.beside && s.state.begun == s.begun }

func (s *keySend) alone() bool {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	return s.aloneLocked()
}

// submitted records that this send's Enter and turn start took what was in the box. Called before
// done. Beside another send it clears nothing: that one's text may have gone in after the Enter.
func (s *keySend) submitted() {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	if s.aloneLocked() {
		s.state.unsent = false
	}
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

// submitMark is the submit mark of a batch of keys. It goes on ahead of the first key that can
// submit, not of the batch: a send that fails before it starts no turn.
type submitMark struct {
	name           string
	submitsNothing func() bool
	done           func()
	entered        bool // an Enter went out
}

func (m *submitMark) before(key string) {
	if m.done == nil && key == "Enter" && !m.submitsNothing() {
		m.done = beginSubmit(m.name)
	}
}

// sent notes a key that tmux took.
func (m *submitMark) sent(key string) { m.entered = m.entered || key == "Enter" }

// started reports that a turn can have started: an Enter went out that may have submitted
// something, whether or not the keys after it did.
func (m *submitMark) started() bool { return m.entered && !m.submitsNothing() }

// release lifts the mark, once the working mark is written or the send failed.
func (m *submitMark) release() {
	if m.done != nil {
		m.done()
		m.done = nil
	}
}

// promptMarks are the marks of a send that types a prompt and presses Enter.
type promptMarks struct {
	name, prompt string
	send         *keySend
	taken        bool
	submit       func()
}

// open counts the send (beginSend). Called before the terminal lock and the looks at the pane.
func (m *promptMarks) open() {
	if m.send == nil {
		m.send = beginSend(m.name)
	}
}

// take marks the send, for the last look before the text goes in. A slash command starts no turn,
// by the rule its working mark follows, so it is not told as one under way.
func (m *promptMarks) take() {
	if m.taken {
		return
	}
	m.open()
	m.taken = true
	noteUnsent(m.name)
	if !slashCmdRe.MatchString(strings.TrimSpace(m.prompt)) {
		m.submit = beginSubmit(m.name)
	}
}

// release lifts the marks, once the working mark is written or the send failed. It may run when
// nothing was taken.
func (m *promptMarks) release() {
	if m.send == nil {
		return
	}
	if m.submit != nil {
		m.submit()
	}
	m.send.done()
	m.send, m.submit, m.taken = nil, nil, false
}

// submitted is keySend.submitted, for a send whose Enter went.
func (m *promptMarks) submitted() {
	if m.taken {
		m.send.submitted()
	}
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

// noteUnsent records keys that may still sit in the box, drawn or not (keySend.submitted).
func noteUnsent(name string) {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	sendStateOf(name).unsent = true
}

// forgetSends drops a deleted session's state.
func forgetSends(name string) {
	sendsMu.Lock()
	defer sendsMu.Unlock()
	delete(sends, name)
}

// emptyEnter judges, before the keys go in, a send of one Enter alone into an empty composer over
// an idle record. It submits nothing, so no working is written: over idle that write is a turn
// start (status.noteTurnStart), and would cost a queue run the answer not read yet. The box is
// only believed after a send that recorded its submit: a CLI that is slow to draw shows an empty
// box over text or a recalled input it already has. From the look until send is done no other send
// types (claimBox). The returned check is read where the mark would be written, and answers false
// when one did after all, its wait over. When in doubt, false.
func emptyEnter(send *keySend, pane string, keys []string) (submitsNothing func() bool) {
	name := send.name
	counts := func() bool { return false }
	if len(keys) != 1 || keys[0] != "Enter" {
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
	if !send.claimBox() {
		return counts
	}
	ctx, cancel := context.WithTimeout(context.Background(), finalLookTimeout)
	defer cancel()
	frame, err := captureStyledPane(ctx, pane)
	if err != nil || !composer.ComposerEmpty(frame) {
		send.freeBox() // the Enter counts, whatever goes in ahead of it
		return counts
	}
	return send.alone
}
