package sessionx

import (
	"bytes"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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

// NotePersonKeys is called with the bytes a person typed into name's terminal, before they are written
// and after: the pane can have a part of them while the rest is still being written, and can get the
// last ones later still (agents.PersonEnterWindow).
//
// A line break is taken as a prompt also when it answers a dialog or is part of a paste, which submits
// in a program without bracketed paste: with somebody at the terminal, the stop of a scheduled run
// (setRunStopArm) is better left out than put on their turn.
func NotePersonKeys(name string, b []byte) {
	if bytes.ContainsAny(b, "\r\n") {
		agents.NotePersonEnter(name)
	}
}

// typedBoxes holds, per session, what the member typed into the terminal and no Enter has sent, as
// far as the bytes tell. The frames of one paste and of one line arrive apart.
var typedBoxes = map[string]*typedBox{} // under typedMu

type typedBox struct {
	text  []rune
	paste bool // inside a bracketed paste
}

// typedBoxCap bounds what is remembered of one line; past it a long run of Backspace reads as an
// empty box, which is the safe side.
const typedBoxCap = 64 << 10

var terminalSequence = regexp.MustCompile("\x1b(\\[[0-?]*[ -/]*[@-~]|[\\]P^_][^\x07\x1b]*(\x07|\x1b\\\\)?|O.|(?s:.))")

// NoteMemberTyped is called with the bytes the member typed into name's terminal, after they were
// written. An Enter that sends typed text is the member writing to the session (memberWrote); an
// Enter alone, keys that answer a menu and the terminal's own replies are not. A line break inside
// a bracketed paste sends nothing, and Alt-Enter is a line break in the box. Backspace takes the
// last character back; a key that deletes more, or ahead of the cursor, empties what is remembered,
// so that a doubt does not count as a message.
func NoteMemberTyped(name string, b []byte) {
	typedMu.Lock()
	box := typedBoxes[name]
	if box == nil {
		box = &typedBox{}
		typedBoxes[name] = box
	}
	sent := false
	for s := string(b); s != ""; {
		if loc := terminalSequence.FindStringIndex(s); loc != nil && loc[0] == 0 {
			switch s[:loc[1]] {
			case "\x1b[200~":
				box.paste = true
			case "\x1b[201~":
				box.paste = false
			case "\x1b[3~", "\x1b\x7f", "\x1b\x1b": // Delete, Alt-Backspace, Esc Esc
				box.text = nil
			}
			s = s[loc[1]:]
			continue
		}
		c, n := utf8.DecodeRuneInString(s)
		s = s[n:]
		switch {
		case c == '\r' || c == '\n':
			if !box.paste && strings.TrimSpace(string(box.text)) != "" {
				sent, box.text = true, nil
			}
		case c == 0x7f || c == 0x08:
			if len(box.text) > 0 {
				box.text = box.text[:len(box.text)-1]
			}
		case c == 0x03 || c == 0x0b || c == 0x15 || c == 0x17: // Ctrl-C, -K, -U, -W
			box.text = nil
		case c >= ' ' && len(box.text) < typedBoxCap:
			box.text = append(box.text, c)
		}
	}
	if len(box.text) == 0 && !box.paste {
		delete(typedBoxes, name)
	}
	typedMu.Unlock()
	if sent {
		memberWrote(name)
	}
}

// forgetTypedBox drops what was typed and not sent: the process that held the line is gone.
func forgetTypedBox(name string) {
	typedMu.Lock()
	defer typedMu.Unlock()
	delete(typedBoxes, name)
}

// NoteTerminalInput is called with the bytes a person typed into name's terminal, before they are
// written to it.
func NoteTerminalInput(name string, b []byte) {
	if !bytes.ContainsAny(b, "\r\n") {
		return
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
	delete(typedBoxes, name)
}

// latestTurnStart is when m's latest turn started, "" when none was seen, and whether a send is
// under way whose turn start is not written yet. Read after the transcript, it covers every input
// the transcript showed: that input's start is written, or its send still counts here.
func latestTurnStart(m session.Meta) (start string, sending bool) {
	settleTypedInput(m)
	sending = submitInFlight(m.Name) // before the start: a send no longer under way has written it
	return status.LastTurnStart(session.UUID(m.Dir, m.Name)), sending
}
