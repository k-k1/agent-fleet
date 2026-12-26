package usagesvc

// A slot that leaves a conversation with rows held back (opencode's /new while a subagent runs).

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// switchingOpencode is a slot on conversation "on", recorded as "recorded", over convs.
type switchingOpencode struct {
	agents.Agent
	on, recorded string
	other        string // what the session "ocother-slot" records
	convs        map[string]agents.ConversationUsage
	failed       bool
	reads        map[string]int
}

func (*switchingOpencode) KeyedCostRecorder() {}

func (s *switchingOpencode) reading() ([]transcript.Turn, bool) {
	if s.failed {
		return nil, false
	}
	return s.stamped(s.on), true
}

func (s *switchingOpencode) stamped(id string) []transcript.Turn {
	var out []transcript.Turn
	for _, t := range s.convs[id].Turns {
		t.Conv = id
		out = append(out, t)
	}
	return out
}

func (s *switchingOpencode) UsageSource(session.Meta) (agents.UsageSource, bool) {
	return agents.UsageSource{Turns: s.reading}, true
}

func (s *switchingOpencode) SettleUsage(session.Meta) ([]transcript.Turn, bool) { return s.reading() }

func (s *switchingOpencode) RecordedConversation(m session.Meta) string {
	if m.Name == "ocother-slot" {
		return s.other
	}
	return s.recorded
}

func (s *switchingOpencode) ConversationUsage(_ session.Meta, id string) agents.ConversationUsage {
	s.reads[id]++
	c, ok := s.convs[id]
	if !ok {
		return agents.ConversationUsage{Gone: true}
	}
	c.Turns = s.stamped(id)
	return c
}

func (s *switchingOpencode) switchTo(id string) { s.on, s.recorded = id, id }

var (
	// heldA is conversation A with its subagent running: only msg_a can be recorded.
	heldA = []transcript.Turn{openUser, openCall("msg_a", 1, false, 1), openUser, stillRunning(openTask),
		openCall("msg_c", 4, false, 9), openUser}
	// endedA is A once the subagent answered: msg_s sorts ahead of msg_c.
	endedA = []transcript.Turn{openUser, openCall("msg_a", 1, false, 1), openUser, openTask,
		openCall("msg_s", 8, true, 5), openCall("msg_c", 4, false, 9)}
	// longB has more turns than A has had recorded, all later than A's.
	longB = []transcript.Turn{openUser, openCall("msg_b1", 16, false, 20), openUser,
		openCall("msg_b2", 32, false, 21), openUser, openCall("msg_b3", 64, false, 22), openUser}
)

// switching sets up a slot that has folded heldA once, and returns what the ledger's reader counts
// after another fold.
func switching(t *testing.T) (*switchingOpencode, session.Meta, func() float64) {
	t.Helper()
	UseTempUsageDir(t)
	m := openMeta("ocswitch")
	s := &switchingOpencode{Agent: agentreg.Of(session.KindOpencode), reads: map[string]int{},
		convs: map[string]agents.ConversationUsage{"A": {Turns: heldA, Live: true, OK: true}}}
	s.switchTo("A")
	t.Cleanup(agentreg.SwapForTest(session.KindOpencode, s))
	counted := func() (sum float64) {
		t.Helper()
		if _, err := commitSessionUsageFold(m, false); err != nil {
			t.Fatal(err)
		}
		return countedCost()
	}
	if got := counted(); got != 1 {
		t.Fatalf("while the subagent runs: $%v, want $1", got)
	}
	return s, m, counted
}

// countedCost is what a reader of the ledger sums: replays are dropped.
func countedCost() (sum float64) {
	seen := usageDedupIndex{}
	for _, r := range usagex.ReadRows() {
		at, _ := time.Parse(time.RFC3339Nano, r.TS)
		if seen.accept(r, at) {
			sum += r.CostUSD
		}
	}
	return sum
}

func wantCounted(t *testing.T, got, want float64) {
	t.Helper()
	if got != want {
		t.Fatalf("ledger = $%v, want $%v (rows %+v)", got, want, usagex.ReadRows())
	}
}

func TestFoldReadsAConversationTheSlotLeftWithRowsHeld(t *testing.T) {
	s, _, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	wantCounted(t, counted(), 1+16+32+64) // A is still held

	// A failed reading is not taken, and neither is what it says of A.
	s.convs["A"] = agents.ConversationUsage{Turns: endedA}
	wantCounted(t, counted(), 113)

	// A has ended: its rows are numbered below B's, and its last one has no next prompt.
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, OK: true}
	wantCounted(t, counted(), 125)
	reads := s.reads["A"]
	wantCounted(t, counted(), 125)
	if s.reads["A"] != reads {
		t.Errorf("a finished conversation, quiet for longer than %v, was read again", usageAgentQuiet)
	}
}

// What the slot goes back to is folded against its own watermark, once.
func TestFoldGoesBackToAConversation(t *testing.T) {
	s, _, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	wantCounted(t, counted(), 113)
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, OK: true}
	wantCounted(t, counted(), 125)

	s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, endedA...),
		openUser, openCall("msg_d", 128, false, 30), openUser), OK: true}
	s.switchTo("A")
	wantCounted(t, counted(), 253)
	wantCounted(t, counted(), 253)
}

// With nothing left running, the last turn still waits out the quiet spell: the conversation gets
// no next prompt, and a subagent's answer can wake it and add to that turn.
func TestFoldWaitsBeforeTakingTheLastTurnOfAConversationLeft(t *testing.T) {
	s, _, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	recent := append([]transcript.Turn{}, endedA...)
	recent[len(recent)-1].TS = time.Now().UTC().Format(time.RFC3339)
	s.convs["A"] = agents.ConversationUsage{Turns: recent, OK: true}
	wantCounted(t, counted(), 121)
	wantCounted(t, counted(), 121)

	quiet := usageAgentQuiet
	usageAgentQuiet = 0
	t.Cleanup(func() { usageAgentQuiet = quiet })
	wantCounted(t, counted(), 125)
}

// A conversation with a watermark of its own still moves the slot's: a fork of it in the same slot
// is a copy, not spend.
func TestFoldDoesNotRecordACopyOfATrackedConversation(t *testing.T) {
	s, _, counted := switching(t)
	closed := append(append([]transcript.Turn{}, endedA...), openUser)
	s.convs["A"] = agents.ConversationUsage{Turns: closed, OK: true}
	wantCounted(t, counted(), 13)
	rows := len(usagex.ReadRows())
	s.convs["fork"] = agents.ConversationUsage{Turns: closed, OK: true}
	s.switchTo("fork")
	wantCounted(t, counted(), 13)
	// The ledger's dedup would hide a second append, so count what was written.
	if got := len(usagex.ReadRows()); got != rows {
		t.Errorf("the copy appended %d rows", got-rows)
	}
}

// A conversation the slot left is not finished while it can still be written.
func TestFoldKeepsReadingALiveConversation(t *testing.T) {
	s, _, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	running := append([]transcript.Turn{}, endedA...)
	s.convs["A"] = agents.ConversationUsage{Turns: running, Live: true, OK: true}
	wantCounted(t, counted(), 121) // msg_c, the last turn, can still grow
	s.convs["A"] = agents.ConversationUsage{Turns: running, OK: true}
	wantCounted(t, counted(), 125)
}

// Once another session is on it, that session records it.
func TestFoldLeavesAConversationToTheSessionThatTookItUp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, m, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	session.WriteMeta(openMeta("ocother-slot"))
	s.other = "A"
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, OK: true}
	wantCounted(t, counted(), 113)
	if c := readUsageFoldState().Sessions[m.Name].Convs; len(c) != 0 {
		t.Errorf("still followed: %+v", c)
	}
}

// A settle takes what a conversation the slot left still holds, live or not.
func TestFoldSettleTakesTheConversationsTheSlotLeft(t *testing.T) {
	s, m, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	wantCounted(t, counted(), 113)
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, Live: true, OK: true}
	FinalizeSessionUsage(m)
	wantCounted(t, countedCost(), 125)
}

// A settle has no later pass, so a failed reading of the current conversation does not stop it.
func TestFoldSettleTakesTheLeftConversationsBehindAFailedReading(t *testing.T) {
	s, m, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	s.failed = true
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, OK: true}
	wantCounted(t, counted(), 1) // nor does an ordinary pass read A, which may be the current one
	FinalizeSessionUsage(m)
	wantCounted(t, countedCost(), 13)
}

func TestFoldForgetsAConversationThatIsGone(t *testing.T) {
	s, m, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	delete(s.convs, "A")
	wantCounted(t, counted(), 113)
	if c := readUsageFoldState().Sessions[m.Name].Convs; len(c) != 0 {
		t.Errorf("a deleted conversation is still followed: %+v", c)
	}
}

// A reading of a conversation that is not recorded as the slot's can be another slot's.
func TestFoldDoesNotFollowAConversationThatIsNotTheSlots(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("ocother")
	s := &switchingOpencode{Agent: agentreg.Of(session.KindOpencode), reads: map[string]int{}, on: "A",
		convs: map[string]agents.ConversationUsage{"A": {Turns: heldA, Live: true, OK: true}}}
	t.Cleanup(agentreg.SwapForTest(session.KindOpencode, s))
	if _, err := commitSessionUsageFold(m, false); err != nil {
		t.Fatal(err)
	}
	if c := readUsageFoldState().Sessions[m.Name].Convs; len(c) != 0 {
		t.Errorf("followed a conversation the slot does not record: %+v", c)
	}
}
