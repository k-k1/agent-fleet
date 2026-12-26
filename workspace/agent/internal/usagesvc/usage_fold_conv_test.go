package usagesvc

// A slot that leaves a conversation with rows held back (opencode's /new while a subagent runs).

import (
	"os"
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
		return agents.ConversationUsage{}
	}
	c.Turns = s.stamped(id)
	// As a finished call's completion is, unless the test says otherwise.
	for _, t := range c.Turns {
		if at, err := time.Parse(time.RFC3339, t.TS); err == nil && c.LastActive.IsZero() {
			c.LastActive = at
		}
	}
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
// no next prompt, and a subagent's answer can wake it and add to that turn. The spell is counted
// from the newest record, not from when the turn began.
func TestFoldWaitsBeforeTakingTheLastTurnOfAConversationLeft(t *testing.T) {
	s, _, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, LastActive: time.Now(), OK: true}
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

// Once another session is on it, that session records what it adds. What this one had already
// seen is still taken: the other can leave again before it folds anything.
func TestFoldTakesWhatItSawOfAConversationAnotherSessionTookUp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, _, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	session.WriteMeta(openMeta("ocother-slot"))
	s.other = "A"
	later := append(append([]transcript.Turn{}, endedA...), openUser, openCall("msg_y", 128, false, 30), openUser)
	s.convs["A"] = agents.ConversationUsage{Turns: later, Live: true, Unsure: true, OK: true}
	wantCounted(t, counted(), 125)
	reads := s.reads["A"]
	wantCounted(t, counted(), 125)
	if s.reads["A"] != reads {
		t.Errorf("read again after it was handed over")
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

// The slot's server may write a store this process does not open, so "cannot be read" is never
// "gone".
func TestFoldKeepsFollowingAConversationThatCannotBeRead(t *testing.T) {
	s, _, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	delete(s.convs, "A")
	wantCounted(t, counted(), 113)
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, OK: true}
	wantCounted(t, counted(), 125)
}

// Without the list of what runs, an ordinary pass records nothing. A settle has no later one.
func TestFoldSettleTakesAWholeReadingWhoseStateIsUnknown(t *testing.T) {
	s, m, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, Unsure: true, OK: true}
	wantCounted(t, counted(), 113)
	FinalizeSessionUsage(m)
	wantCounted(t, countedCost(), 125)
}

// Nothing of a conversation could be recorded when it was first held, so its watermark gets its
// first time later. The slot's has to get it too, or the next conversation's first turn, numbered
// within the slot's count, is taken for an old one.
func TestFoldCountsTheNextConversationAfterOneHeldFromItsFirstAnswer(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("ocfirst")
	s := &switchingOpencode{Agent: agentreg.Of(session.KindOpencode), reads: map[string]int{},
		convs: map[string]agents.ConversationUsage{}}
	s.switchTo("A")
	t.Cleanup(agentreg.SwapForTest(session.KindOpencode, s))
	fold := func(turns []transcript.Turn) {
		t.Helper()
		s.convs[s.on] = agents.ConversationUsage{Turns: turns, OK: true}
		if _, err := commitSessionUsageFold(m, false); err != nil {
			t.Fatal(err)
		}
	}
	fold([]transcript.Turn{openUser, stillRunning(openCall("msg_a", 1, false, 1))})
	wantCounted(t, countedCost(), 0)
	fold([]transcript.Turn{openUser, openCall("msg_a", 1, false, 1), openUser})
	wantCounted(t, countedCost(), 1)
	s.switchTo("B")
	fold([]transcript.Turn{openUser, openCall("msg_b1", 16, false, 20), openUser})
	wantCounted(t, countedCost(), 17)
}

// A watermark that cannot be saved stops the append: the positional row would otherwise be read
// again, keyed, once the slot is elsewhere.
func TestFoldAppendsNothingOfAFollowedConversationUnsaved(t *testing.T) {
	s, m, counted := switching(t)
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, OK: true}
	blocker := usageStatePath() + ".tmp"
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	rows := len(usagex.ReadRows())
	if _, err := commitSessionUsageFold(m, false); err == nil {
		t.Fatal("the failed save was not reported")
	}
	if got := len(usagex.ReadRows()); got != rows {
		t.Fatalf("appended %d rows without a saved watermark", got-rows)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	wantCounted(t, counted(), 125)
}

// A batch saved and not appended is appended by the next pass, whatever the reading says then.
func TestFoldReplaysAFollowedConversationsUnappendedBatch(t *testing.T) {
	s, m, counted := switching(t)
	s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, endedA...), openUser), OK: true}
	raw := usagex.RawDir()
	if err := os.Rename(raw, raw+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(raw, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := commitSessionUsageFold(m, false); err == nil {
		t.Fatal("the failed append was not reported")
	}
	if err := os.Remove(raw); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(raw+".away", raw); err != nil {
		t.Fatal(err)
	}
	delete(s.convs, "A")
	wantCounted(t, counted(), 13)
}

// An archived session is still swept after its settle. Its keyed rows are outside the (ref, idx)
// high-water, so it must not be read from zero again.
func TestFoldDoesNotRecordAgainAfterSettlingAFollowedSlot(t *testing.T) {
	s, m, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{OK: true}
	s.switchTo("B")
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, Live: true, OK: true}
	wantCounted(t, counted(), 9) // keyed rows; the last turn can still grow
	s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, endedA...), openUser), OK: true}
	s.switchTo("A")
	wantCounted(t, counted(), 13)
	FinalizeSessionUsage(m)
	rows := len(usagex.ReadRows())
	wantCounted(t, counted(), 13)
	if got := len(usagex.ReadRows()); got != rows {
		t.Errorf("swept after the settle: %d rows appended", got-rows)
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
