package sessionx

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// typedAgent is cursor with a source the test writes: the user rows it holds and its state.
type typedAgent struct {
	agents.Agent
	rows  *string // one character per user row
	state *string
	known *bool
}

func (a typedAgent) LiveStateTraits() agents.LiveStateTraits {
	return agents.LiveStateTraits{PolledTurnEnd: true, InputWindow: 30 * time.Second,
		State:    func(session.Meta) string { return *a.state },
		TurnMark: func(session.Meta) (string, bool) { return *a.rows, *a.known },
		InputSeen: func(_ session.Meta, mark string) (bool, bool) {
			known := *a.known && strings.HasPrefix(*a.rows, mark) // else a mark of another chat
			return known && len(*a.rows) > len(mark), known
		}}
}

func newTypedAgent(t *testing.T, name string) (m session.Meta, a typedAgent) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	rows, state, known := "u", "idle", true
	a = typedAgent{AgentOf(session.KindCursor), &rows, &state, &known}
	t.Cleanup(agentreg.SwapForTest(session.KindCursor, a))
	t.Cleanup(func() { forgetTypedInput(name); forgetSends(name) })
	m = session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCursor}
	session.WriteMeta(m)
	return m, a
}

func typedStart(t *testing.T, m session.Meta) time.Time {
	t.Helper()
	start, _ := latestTurnStart(m)
	if start == "" {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, start)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func ageTypedInput(name string, by time.Duration) {
	typedMu.Lock()
	defer typedMu.Unlock()
	in := *typedInputs[name]
	in.at = in.at.Add(-by)
	typedInputs[name] = &in
}

// Only an Enter whose input the source shows is a turn start, dated by the Enter.
func TestTypedInputNeedsTheSourceToShowIt(t *testing.T) {
	m, a := newTypedAgent(t, "typed-shown")
	NoteTerminalInput(m.Name, []byte("text"), false)
	*a.rows += "u"
	if at := typedStart(t, m); !at.IsZero() {
		t.Fatalf("a start with no Enter typed: %s", at)
	}
	before := time.Now()
	NoteTerminalInput(m.Name, []byte("\r"), false)
	entered := time.Now()
	if at := typedStart(t, m); !at.IsZero() {
		t.Fatalf("a start before the source shows the input: %s", at)
	}
	*a.rows += "u"
	if at := typedStart(t, m); at.Before(before) || at.After(entered) {
		t.Fatalf("start %s, want within %s and %s", at, before, entered)
	}
	// The list says the same, which the Control Plane compares the answer read with.
	if s := wireSession(m, false); s.LastTurnStartAt != status.LastTurnStart(session.UUID(m.Dir, m.Name)) || s.LastTurnStartAt == "" {
		t.Fatalf("listed %q", s.LastTurnStartAt)
	}
}

func TestTypedInputTheListSettles(t *testing.T) {
	m, a := newTypedAgent(t, "typed-listed")
	NoteTerminalInput(m.Name, []byte("go\r"), false)
	*a.rows += "u"
	if s := wireSession(m, false); s.LastTurnStartAt == "" {
		t.Fatal("the list shows no start for an input the source holds")
	}
}

// An Enter into a running turn or its dialog starts no turn: moving the start would drop a hand-back
// made in between.
func TestTypedInputIntoARunningTurnIsNoStart(t *testing.T) {
	for _, state := range []string{"working", "question", "permission", "plan"} {
		m, a := newTypedAgent(t, "typed-running-"+state)
		*a.state = state
		NoteTerminalInput(m.Name, []byte("steer\r"), false)
		*a.rows += "u"
		if at := typedStart(t, m); !at.IsZero() {
			t.Fatalf("%s: start %s", state, at)
		}
	}
}

// The first Enter's input can reach the source after a second Enter: a mark taken anew would count it.
func TestTypedInputKeepsTheOlderMark(t *testing.T) {
	m, a := newTypedAgent(t, "typed-twice")
	NoteTerminalInput(m.Name, []byte("one\r"), false)
	ageTypedInput(m.Name, 10*time.Second)
	// The first input lands right before the second look. A send under way keeps that look from
	// settling it, as an input landing just after the settle would.
	done := beginSubmit(m.Name)
	*a.rows += "u"
	second := time.Now()
	NoteTerminalInput(m.Name, []byte("\r"), false)
	done()
	typedMu.Lock()
	mark := typedInputs[m.Name].mark
	typedMu.Unlock()
	if at := typedStart(t, m); mark != "u" || at.Before(second) {
		t.Fatalf("mark %q, start %s", mark, at)
	}
}

// Past the input window the Enter submitted nothing; a late read still finds an input that did land.
func TestTypedInputExpires(t *testing.T) {
	m, a := newTypedAgent(t, "typed-old")
	NoteTerminalInput(m.Name, []byte("\r"), false)
	ageTypedInput(m.Name, time.Minute)
	if at := typedStart(t, m); !at.IsZero() {
		t.Fatalf("start %s", at)
	}
	*a.rows += "u" // of something else
	if at := typedStart(t, m); !at.IsZero() {
		t.Fatalf("an Enter given up on took a later input: %s", at)
	}
	NoteTerminalInput(m.Name, []byte("\r"), false)
	ageTypedInput(m.Name, time.Minute)
	*a.rows += "u"
	if typedStart(t, m).IsZero() {
		t.Fatal("an input nobody polled for in the window was dropped")
	}
}

// While a send is under way the input seen may be that send's, and a start recorded since the Enter stays.
func TestTypedInputGivesWayToASend(t *testing.T) {
	m, a := newTypedAgent(t, "typed-send")
	sid := session.UUID(m.Dir, m.Name)
	NoteTerminalInput(m.Name, []byte("\r"), false)
	done := beginSubmit(m.Name)
	*a.rows += "u"
	if start, sending := latestTurnStart(m); start != "" || !sending {
		t.Fatalf("start %q sending %v during the send", start, sending)
	}
	status.Persist(sid, "working")
	own := status.LastTurnStart(sid)
	done()
	if start, sending := latestTurnStart(m); start != own || sending || own == "" {
		t.Fatalf("start %q sending %v, want the send's own %q", start, sending, own)
	}
}

// A send's input takes a moment to reach the source, which reads idle until then. An Enter into the
// box in between must not take that input for its own and move the send's start.
func TestTypedInputBehindASendOnItsWay(t *testing.T) {
	m, a := newTypedAgent(t, "typed-behind-send")
	sid := session.UUID(m.Dir, m.Name)
	status.RecordTurnMark(sid, status.PersistInput(sid), *a.rows)
	own := status.LastTurnStart(sid)
	NoteTerminalInput(m.Name, []byte("\r"), false)
	*a.rows += "u"
	if start, _ := latestTurnStart(m); start != own || own == "" {
		t.Fatalf("start %q, want the send's %q", start, own)
	}
	// Its input shown and its turn over, the record still says working: a typed prompt is a turn.
	NoteTerminalInput(m.Name, []byte("next\r"), false)
	*a.rows += "u"
	if start, _ := latestTurnStart(m); start == own || start == "" {
		t.Fatalf("start %q after a typed prompt, want a new one", start)
	}
}

// Only a send whose input is surely missing holds the note back. A working record with no mark (an
// answered dialog, a batch of keys) or with one the source cannot place says nothing about it.
func TestTypedInputOverAWorkingRecordThatTellsNothing(t *testing.T) {
	for name, mark := range map[string]string{"no mark": "", "a mark of another chat": "other"} {
		t.Run(name, func(t *testing.T) {
			m, a := newTypedAgent(t, "typed-untold")
			sid := session.UUID(m.Dir, m.Name)
			status.RecordTurnMark(sid, status.PersistRev(sid, "working"), mark)
			if got, ok := status.TurnMarkOf(sid); got != mark || ok != (mark != "") {
				t.Fatalf("control: mark %q %v", got, ok)
			}
			own := status.LastTurnStart(sid)
			NoteTerminalInput(m.Name, []byte("next\r"), false)
			*a.rows += "u"
			if start, _ := latestTurnStart(m); start == own || start == "" {
				t.Fatalf("start %q after a typed prompt, want a new one", start)
			}
		})
	}
}

// A slow source must not hold the person's key, and what it tells too late is not used.
func TestTypedInputDoesNotWaitForASlowSource(t *testing.T) {
	m, a := newTypedAgent(t, "typed-slow")
	prev := typedLookWait
	typedLookWait = 50 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { typedLookWait = prev })
	slow := slowTyped{a, release}
	t.Cleanup(agentreg.SwapForTest(session.KindCursor, slow))
	NoteTerminalInput(m.Name, []byte("\r"), false) // returns although the source answers only below
	close(release)
	typedMu.Lock()
	defer typedMu.Unlock()
	if typedInputs[m.Name] != nil {
		t.Fatal("a mark taken after the key was kept")
	}
}

type slowTyped struct {
	typedAgent
	release chan struct{}
}

func (a slowTyped) LiveStateTraits() agents.LiveStateTraits {
	t := a.typedAgent.LiveStateTraits()
	mark := t.TurnMark
	t.TurnMark = func(m session.Meta) (string, bool) { <-a.release; return mark(m) }
	return t
}

// answer-turns always carries the turn, a send under way included: its absence is what tells an older Agent.
func TestAnswerTurnsCarryTheTurn(t *testing.T) {
	m, _ := newTypedAgent(t, "typed-reply")
	read := func() map[string]any {
		t.Helper()
		code, body := getAnswerTurns(t, m.Name, "tail=1")
		var reply struct {
			Turn map[string]any `json:"turn"`
		}
		if code != http.StatusOK || json.Unmarshal(body, &reply) != nil || reply.Turn == nil {
			t.Fatalf("%d %s", code, body)
		}
		return reply.Turn
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("turn %v, want none known", got)
	}
	done := beginSubmit(m.Name)
	if got := read(); got["sending"] != true {
		t.Fatalf("turn %v during a send", got)
	}
	status.Persist(session.UUID(m.Dir, m.Name), "working")
	done()
	if got := read(); got["sending"] != nil || got["startAt"] == nil {
		t.Fatalf("turn %v after the send", got)
	}
}
