package sessionx

import (
	"bytes"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// Input a person types straight into the terminal goes through no send, so nothing marks the turn it
// starts. The kinds whose turns are only polled have no hook that records it either (cursor,
// copilot), or one that leaves a record still "working" alone (agy). The turn start would stay the
// turn before's, and a queue run's answer read would take the person's answer for the run's.
//
// So the Enter is noted here with where the kind's source stood before it, and the turn start is
// written once the source shows a user input after that. An Enter alone proves nothing: it may go
// into an empty box, a menu or a line break.

// typedInput is an Enter typed into the terminal whose input the source has not shown yet.
type typedInput struct {
	at   time.Time // before the Enter went in
	mark string    // LiveStateTraits.TurnMark before it
}

var (
	typedMu     sync.Mutex
	typedInputs = map[string]*typedInput{}
)

// typedLookWait bounds how long an Enter waits for the look at the source ahead of it, which takes
// milliseconds. Past it the Enter goes in unnoted. A test seam.
var typedLookWait = 500 * time.Millisecond

// typedTraits are the traits a typed input is found with, ok=false for a kind or driver that needs
// none or cannot tell.
func typedTraits(m session.Meta) (agents.LiveStateTraits, bool) {
	t := liveStateTraits(m.Kind)
	return t, m.DriverKind() != session.DriverManaged && t.PolledTurnEnd && t.State != nil && t.TurnMark != nil && t.InputSeen != nil
}

// NoteTerminalInput is called with the bytes a person typed into name's terminal, before they are
// written to it. pasted: they came as a paste, whose line breaks are part of the text.
func NoteTerminalInput(name string, b []byte, pasted bool) {
	if !bytes.ContainsAny(b, "\r\n") {
		return
	}
	if !pasted && pressesEnter(b) {
		// Taken as a prompt also when it answers a dialog: with somebody at the terminal, the stop of a
		// scheduled run (setRunStopArm) is better left out than put on their turn.
		agents.NotePrompt(name, time.Time{})
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		return
	}
	if _, ok := typedTraits(m); !ok {
		return
	}
	at := time.Now()
	looked := make(chan *typedInput, 1)
	go func() { looked <- lookBeforeTyped(m, at) }()
	timer := time.NewTimer(typedLookWait)
	defer timer.Stop()
	select {
	case in := <-looked:
		if in != nil {
			typedMu.Lock()
			typedInputs[name] = in
			typedMu.Unlock()
		}
	case <-timer.C: // a mark taken from here on may already count the input
	}
}

// pressesEnter says whether b has an Enter outside a bracketed paste.
func pressesEnter(b []byte) bool {
	for {
		typed, rest, paste := bytes.Cut(b, []byte("\x1b[200~"))
		if bytes.IndexByte(typed, '\r') >= 0 {
			return true
		}
		if !paste {
			return false
		}
		_, b, _ = bytes.Cut(rest, []byte("\x1b[201~"))
	}
}

// lookBeforeTyped is the note of an Enter about to go in, nil when it starts no turn of its own (a
// running turn or its dialog takes it) or the source cannot be read.
func lookBeforeTyped(m session.Meta, at time.Time) *typedInput {
	t, _ := typedTraits(m)
	settleTypedInput(m)
	if sentInputPending(m, t) {
		return nil // the next input the source shows is that send's, whose start is written
	}
	typedMu.Lock()
	prev := typedInputs[m.Name]
	typedMu.Unlock()
	if prev != nil {
		// The input of the Enter before may still be on its way: a mark taken now could count it.
		if _, known := t.InputSeen(m, prev.mark); known {
			return &typedInput{at: at, mark: prev.mark}
		}
	}
	if st := t.State(m); st != "idle" && st != "" {
		return nil
	}
	mark, ok := t.TurnMark(m)
	if !ok {
		return nil
	}
	return &typedInput{at: at, mark: mark}
}

// sentInputPending reports that the last send went in and wrote its turn start, but the source surely
// does not show its input yet: the state still reads idle then, as over an ended turn.
func sentInputPending(m session.Meta, t agents.LiveStateTraits) bool {
	sid := session.UUID(m.Dir, m.Name)
	if st, ok := status.Read(sid); !ok || st.State != "working" {
		return false
	}
	mark, ok := status.TurnMarkOf(sid)
	if !ok {
		return false
	}
	seen, known := t.InputSeen(m, mark)
	return known && !seen
}

// settleTypedInput writes the turn start of the last typed Enter once the source shows its input.
// Whoever reads the turn start calls it first, and after what it read of the transcript or the
// state: an input those showed is then in the source this looks at. An Enter whose input is not
// there after the kind's InputWindow submitted nothing.
func settleTypedInput(m session.Meta) {
	typedMu.Lock()
	in := typedInputs[m.Name]
	typedMu.Unlock()
	if in == nil {
		return
	}
	t, ok := typedTraits(m)
	if ok {
		if submitInFlight(m.Name) {
			return // the input seen may be that send's, which writes its own start
		}
		aged := time.Since(in.at) > t.InputWindow
		seen, known := t.InputSeen(m, in.mark)
		if seen && known {
			if !status.NoteTypedTurnStart(session.UUID(m.Dir, m.Name), in.at) {
				return // not written: the next read tries again
			}
		} else if !aged {
			return
		}
	}
	typedMu.Lock()
	defer typedMu.Unlock()
	if typedInputs[m.Name] == in {
		delete(typedInputs, m.Name)
	}
}

// forgetTypedInput drops a deleted session's note.
func forgetTypedInput(name string) {
	typedMu.Lock()
	defer typedMu.Unlock()
	delete(typedInputs, name)
}

// latestTurnStart is when m's latest turn started, "" when none was seen, and whether a send is
// under way whose turn start is not written yet. Read after the transcript, it covers every input
// the transcript showed: that input's start is written, or its send still counts here.
func latestTurnStart(m session.Meta) (start string, sending bool) {
	settleTypedInput(m)
	sending = submitInFlight(m.Name) // before the start: a send no longer under way has written it
	return status.LastTurnStart(session.UUID(m.Dir, m.Name)), sending
}
