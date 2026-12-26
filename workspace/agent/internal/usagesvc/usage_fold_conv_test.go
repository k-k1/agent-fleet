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
	movesTo      string // the slot moves here right after its next reading (/new)
	reads        map[string]int
}

func (*switchingOpencode) KeyedCostRecorder() {}

func (s *switchingOpencode) reading() ([]transcript.Turn, bool) {
	if s.failed {
		return nil, false
	}
	out := s.stamped(s.on)
	if s.movesTo != "" {
		s.switchTo(s.movesTo)
		s.movesTo = ""
	}
	return out, true
}

func (s *switchingOpencode) stamped(id string) []transcript.Turn {
	var out []transcript.Turn
	for _, t := range s.convs[id].Turns {
		t.Conv, t.ConvRecorded = id, id == s.recorded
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
	t.Cleanup(func() { session.RemoveMeta("ocother-slot") })
	s.other = "A"
	// The other session's call is in the same second as the last one this slot saw.
	y := openCall("msg_y", 128, false, 9)
	y.ExactTS = "2026-10-04T00:00:09.7Z"
	later := append(append([]transcript.Turn{}, endedA...), openUser, y, openUser)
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

// What the reading was of is settled when it is taken, not when it is folded.
func TestFoldFollowsAConversationLeftWhileItsFirstReadingWasFolded(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("ocrace")
	s := &switchingOpencode{Agent: agentreg.Of(session.KindOpencode), reads: map[string]int{},
		convs: map[string]agents.ConversationUsage{"A": {Turns: heldA, Live: true, OK: true}, "B": {OK: true}}}
	s.switchTo("A")
	s.movesTo = "B"
	t.Cleanup(agentreg.SwapForTest(session.KindOpencode, s))
	if _, err := commitSessionUsageFold(m, false); err != nil {
		t.Fatal(err)
	}
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, OK: true}
	if _, err := commitSessionUsageFold(m, false); err != nil {
		t.Fatal(err)
	}
	wantCounted(t, countedCost(), 13)
}

// Nothing of a held conversation is appended before it is saved as one to follow.
func TestFoldRemembersAHeldConversationBeforeAppending(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("ocfirstsave")
	s := &switchingOpencode{Agent: agentreg.Of(session.KindOpencode), reads: map[string]int{},
		convs: map[string]agents.ConversationUsage{"A": {Turns: heldA, Live: true, OK: true}}}
	s.switchTo("A")
	t.Cleanup(agentreg.SwapForTest(session.KindOpencode, s))
	if err := os.MkdirAll(usageStatePath()+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := commitSessionUsageFold(m, false); err == nil {
		t.Fatal("the failed save was not reported")
	}
	if got := len(usagex.ReadRows()); got != 0 {
		t.Fatalf("appended %d rows of a conversation nothing remembers", got)
	}
}

// A fork of a conversation recorded once left, opened in the slot, carries the same calls: taken
// neither by the slot's own watermark nor, with a subagent running in it, by one of its own.
func TestFoldDoesNotRecordAForkOfALeftConversationAgain(t *testing.T) {
	closed := append(append([]transcript.Turn{}, endedA...), openUser)
	own := append(copiedByFork(closed), openCall("msg_f", 256, false, 40), openUser)
	for name, fork := range map[string][]transcript.Turn{
		"at rest":                   own,
		"with a subagent in it too": append(append([]transcript.Turn{}, own...), stillRunning(openTask)),
	} {
		t.Run(name, func(t *testing.T) {
			s, _, counted := switching(t)
			s.convs["B"] = agents.ConversationUsage{OK: true}
			s.switchTo("B")
			s.convs["A"] = agents.ConversationUsage{Turns: closed, OK: true}
			wantCounted(t, counted(), 13)
			// The next conversation moves the slot's watermark, short of A's later rows.
			s.convs["B"] = agents.ConversationUsage{Turns: []transcript.Turn{openUser, openCall("msg_b", 16, false, 3), openUser}, OK: true}
			wantCounted(t, counted(), 29)
			rows := len(usagex.ReadRows())
			s.convs["fork"] = agents.ConversationUsage{Turns: fork, OK: true}
			s.switchTo("fork")
			wantCounted(t, counted(), 285)
			if got := len(usagex.ReadRows()); got != rows+1 {
				t.Errorf("the fork appended %d rows, want its own one", got-rows)
			}
		})
	}
}

// copiedByFork is turns as a fork of their conversation shows them.
func copiedByFork(turns []transcript.Turn) []transcript.Turn {
	out := append([]transcript.Turn{}, turns...)
	for i := range out {
		if out[i].Role == "assistant" {
			out[i].Copied, out[i].CostUSD = true, 0
		}
	}
	return out
}

// A compaction run in a fork adds its cost to the copied answer's row: the copy is not recorded
// again, the cost is.
func TestFoldRecordsWhatAForkAddsToACopiedRow(t *testing.T) {
	s, _, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{OK: true}
	s.switchTo("B")
	s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, endedA...), openUser), OK: true}
	wantCounted(t, counted(), 13)
	tokens := func() (in int) {
		for _, r := range usagex.ReadRows() {
			in += r.In
		}
		return in
	}
	before := tokens()
	compaction := transcript.Turn{Role: "assistant", CostOnly: true, CostUSD: 512, AnchorID: "msg_compact", TS: "2026-10-04T00:00:39Z"}
	s.convs["fork"] = agents.ConversationUsage{Turns: append(copiedByFork(endedA), compaction, openUser), OK: true}
	s.switchTo("fork")
	wantCounted(t, counted(), 525)
	if got := tokens(); got != before {
		t.Errorf("copied tokens recorded again: %d, want %d", got, before)
	}
}

// A call of its own is not a copy, whatever it has in common with a recorded one.
func TestFoldRecordsAnIndependentCallThatMatchesALeftRow(t *testing.T) {
	s, _, counted := switching(t)
	s.convs["B"] = agents.ConversationUsage{OK: true}
	s.switchTo("B")
	s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, endedA...), openUser), OK: true}
	wantCounted(t, counted(), 13)
	rows := len(usagex.ReadRows())
	// The same second and the same token counts as A's msg_c.
	s.convs["B"] = agents.ConversationUsage{Turns: []transcript.Turn{openUser, openCall("msg_b", 4, false, 9), openUser}, OK: true}
	if _, err := commitSessionUsageFold(openMeta("ocswitch"), false); err != nil {
		t.Fatal(err)
	}
	if got := len(usagex.ReadRows()); got != rows+1 {
		t.Errorf("B's own call: %d rows appended, want 1", got-rows)
	}
}

// The bound of a takeover is remembered with the registration: what the other session adds before
// the save recovers stays its own.
func TestFoldKeepsTheTakeoverBoundOfAnUnsavedRegistration(t *testing.T) {
	for name, more := range map[string]bool{"seen at registration": false, "seen by a later unsaved pass": true} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			UseTempUsageDir(t)
			m := openMeta("octaken")
			s := &switchingOpencode{Agent: agentreg.Of(session.KindOpencode), reads: map[string]int{},
				convs: map[string]agents.ConversationUsage{"A": {Turns: heldA, Live: true, OK: true}}}
			s.switchTo("A")
			t.Cleanup(agentreg.SwapForTest(session.KindOpencode, s))
			blocker := usageStatePath() + ".tmp"
			if err := os.MkdirAll(blocker, 0o700); err != nil {
				t.Fatal(err)
			}
			fail := func() {
				t.Helper()
				if _, err := commitSessionUsageFold(m, false); err == nil {
					t.Fatal("the failed save was not reported")
				}
			}
			fail()
			seen, want := endedA, 125.0
			if more {
				// A further call of this slot's, seen while the state still cannot be written.
				s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, heldA...),
					openCall("msg_d", 256, false, 12), openUser), Live: true, OK: true}
				fail()
				seen = append(append([]transcript.Turn{}, endedA...), openUser, openCall("msg_d", 256, false, 12))
				want = 381
			}
			s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
			s.switchTo("B")
			session.WriteMeta(openMeta("ocother-slot"))
			t.Cleanup(func() { session.RemoveMeta("ocother-slot") })
			s.other = "A"
			s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, seen...),
				openUser, openCall("msg_y", 128, false, 30), openUser), OK: true}
			if err := os.Remove(blocker); err != nil {
				t.Fatal(err)
			}
			if _, err := commitSessionUsageFold(m, false); err != nil {
				t.Fatal(err)
			}
			wantCounted(t, countedCost(), want)
		})
	}
}

// The registration is saved and what the slot reads afterwards is not: another session taking the
// conversation up then does not cut off what this slot had read.
func TestFoldKeepsTheTakeoverBoundAFailedSaveLeftBehind(t *testing.T) {
	for name, tc := range map[string]struct{ left, restarted bool }{
		"read while on it":                   {},
		"read once left":                     {left: true},
		"read on it by a later process":      {restarted: true},
		"read once left, by a later process": {left: true, restarted: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			s, m, counted := switching(t)
			s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
			if tc.left {
				s.switchTo("B")
				wantCounted(t, counted(), 113)
			}
			if tc.restarted {
				clear(usageRegistered)
			}
			bound := readUsageFoldState().Sessions[m.Name].Convs["A"].Seen

			// A further call of this slot's, seen while the state cannot be written.
			s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, heldA...),
				openCall("msg_d", 256, false, 12), openUser), Live: true, OK: true}
			blocker := usageStatePath() + ".tmp"
			if err := os.Mkdir(blocker, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := commitSessionUsageFold(m, false); err == nil {
				t.Fatal("the failed save was not reported")
			}
			if err := os.Remove(blocker); err != nil {
				t.Fatal(err)
			}
			if got := readUsageFoldState().Sessions[m.Name].Convs["A"].Seen; got != bound {
				t.Fatalf("the saved bound moved to %q; the save did not fail", got)
			}

			s.switchTo("B")
			session.WriteMeta(openMeta("ocother-slot"))
			t.Cleanup(func() { session.RemoveMeta("ocother-slot") })
			s.other = "A"
			s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, endedA...),
				openUser, openCall("msg_d", 256, false, 12),
				openUser, openCall("msg_y", 128, false, 30), openUser), OK: true}
			wantCounted(t, counted(), 381) // all but msg_y, which is the other session's
			wantCounted(t, counted(), 381)
		})
	}
}

// The merged bound is saved even when the pass has nothing else to save, and only once. A reading
// that raises nothing leaves nothing behind in the process.
func TestFoldSavesTheRememberedBoundOnce(t *testing.T) {
	for name, left := range map[string]bool{"on it": false, "left": true} {
		t.Run(name, func(t *testing.T) {
			s, m, counted := switching(t)
			if left {
				s.convs["B"] = agents.ConversationUsage{OK: true}
				s.switchTo("B")
				counted()
			}
			s.convs["A"] = agents.ConversationUsage{Turns: append(append([]transcript.Turn{}, heldA...),
				openCall("msg_d", 256, false, 12), openUser), Live: true, OK: true}
			blocker := usageStatePath() + ".tmp"
			if err := os.Mkdir(blocker, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := commitSessionUsageFold(m, false); err == nil {
				t.Fatal("the failed save was not reported")
			}
			if err := os.Remove(blocker); err != nil {
				t.Fatal(err)
			}
			wantCounted(t, counted(), 1)
			if got := readUsageFoldState().Sessions[m.Name].Convs["A"].Seen; got != "2026-10-04T00:00:12Z" {
				t.Fatalf("saved bound = %q, want the one read during the failed save", got)
			}
			saved, err := os.Stat(usageStatePath())
			if err != nil {
				t.Fatal(err)
			}
			clear(usageRegistered)
			counted()
			// A save renames a new file into place.
			if now, err := os.Stat(usageStatePath()); err != nil || !os.SameFile(saved, now) {
				t.Errorf("a pass that changes nothing saved the state again (%v)", err)
			}
			if len(usageRegistered) != 0 {
				t.Errorf("a pass that raised no bound remembered %d conversations", len(usageRegistered))
			}
		})
	}
}

// The remembered bound only ever raises the saved one, and brings nothing else of the entry back.
func TestRestoreRegisteredConvsRaisesOnlySeenOfAHeldEntry(t *testing.T) {
	const older, newer = "2026-10-04T00:00:09Z", "2026-10-04T00:00:12Z"
	for name, tc := range map[string]struct {
		held, remembered, want string
	}{
		"newer":           {older, newer, newer},
		"older":           {newer, older, newer},
		"same":            {older, older, older},
		"none saved":      {"", newer, newer},
		"none remembered": {older, "", older},
	} {
		t.Run(name, func(t *testing.T) {
			UseTempUsageDir(t)
			m := openMeta("ocheld")
			usageRegistered[usageRegisteredKey(m)+"A"] = usageConvMark{Mark: usageFoldMark{Groups: 1}, Seen: tc.remembered}
			st := &usageFoldState{Sessions: map[string]usageFoldMark{m.Name: {Convs: map[string]usageConvMark{
				"A": {Mark: usageFoldMark{Groups: 5}, Left: true, Quiet: true, Seen: tc.held}}}}}
			if changed := restoreRegisteredConvs(m, st); changed != (tc.want != tc.held) {
				t.Errorf("changed = %v", changed)
			}
			c := st.Sessions[m.Name].Convs["A"]
			if c.Seen != tc.want || c.Mark.Groups != 5 || !c.Left || !c.Quiet {
				t.Errorf("entry = %+v, want Seen %q and the rest as saved", c, tc.want)
			}
		})
	}
}

// The first save fails and the slot moves on before the next one: the process still knows where
// it was.
func TestFoldFollowsAConversationWhoseRegistrationWasNotSaved(t *testing.T) {
	UseTempUsageDir(t)
	m := openMeta("ocunsaved")
	s := &switchingOpencode{Agent: agentreg.Of(session.KindOpencode), reads: map[string]int{},
		convs: map[string]agents.ConversationUsage{"A": {Turns: heldA, Live: true, OK: true}}}
	s.switchTo("A")
	t.Cleanup(agentreg.SwapForTest(session.KindOpencode, s))
	blocker := usageStatePath() + ".tmp"
	if err := os.MkdirAll(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := commitSessionUsageFold(m, false); err == nil {
		t.Fatal("the failed save was not reported")
	}
	s.convs["B"] = agents.ConversationUsage{Turns: longB, OK: true}
	s.switchTo("B")
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, OK: true}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if _, err := commitSessionUsageFold(m, false); err != nil {
		t.Fatal(err)
	}
	wantCounted(t, countedCost(), 125)
}

// A deleted session has no fold of its own left; the pass still appends what its settle saved.
func TestFoldAppendsADeletedSessionsSavedBatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, m, _ := switching(t)
	s.convs["A"] = agents.ConversationUsage{Turns: endedA, OK: true}
	raw := usagex.RawDir()
	if err := os.Rename(raw, raw+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(raw, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	FinalizeSessionUsage(m)
	if err := os.Remove(raw); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(raw+".away", raw); err != nil {
		t.Fatal(err)
	}
	foldAllSessions(true) // m has no metadata: the pass lists no such session
	wantCounted(t, countedCost(), 13)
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
