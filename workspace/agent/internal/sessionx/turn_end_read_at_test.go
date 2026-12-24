package sessionx

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

func readAt(t *testing.T, m session.Meta) time.Time {
	t.Helper()
	s := wireSession(m, true)
	if s.TurnEndReadAt == "" {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, s.TurnEndReadAt)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// The row says where a polled turn ended only when the source placed the end after the turn's own
// input, on every idle read of it, before and after the notification route settles it.
func TestTurnEndReadAtOfAnExactEnd(t *testing.T) {
	m, sid, turnEnded := polledTurnEndFixture(t, "copilot_readat")
	turnEnded()
	startTurn(m)
	if at := readAt(t, m); !at.IsZero() {
		t.Fatalf("the previous turn's idle: read at %v", at)
	}
	appendEvents(t, m, `{"type":"user.message"}`)
	if at := readAt(t, m); !at.IsZero() {
		t.Fatalf("a running turn: read at %v", at)
	}
	// The first read to see the end may have begun before the turn's own input landed (a whole turn
	// inside one read), so only the next one tells.
	appendEvents(t, m, `{"type":"assistant.turn_end"}`)
	if at := readAt(t, m); !at.IsZero() {
		t.Fatalf("the read that first saw the end: read at %v", at)
	}
	before := time.Now()
	first := readAt(t, m)
	if first.Before(before) || first.After(time.Now()) {
		t.Fatalf("read at %v, want the instant of this read (after %v)", first, before)
	}
	start, _ := time.Parse(time.RFC3339Nano, status.LastTurnStart(sid))
	if !start.Before(first) {
		t.Fatalf("the turn started at %v, not before %v", start, first)
	}
	DriveState(m, true, false)
	if st, _ := status.Read(sid); st.State != "idle" || !st.TurnEnd || !st.TurnEndExact {
		t.Fatalf("control: not settled as exact: %+v", st)
	}
	if again := readAt(t, m); !again.After(first) {
		t.Fatalf("settled: read at %v, want after %v", again, first)
	}

	// More work with no new input (agy's follow-up turn, the next model call): not idle now, and
	// the next idle read moves past it.
	appendEvents(t, m, `{"type":"assistant.turn_start"}`)
	if at := readAt(t, m); !at.IsZero() {
		t.Fatalf("working again: read at %v", at)
	}
	appendEvents(t, m, `{"type":"assistant.turn_end"}`)
	resumed := time.Now()
	if at := readAt(t, m); at.Before(resumed) {
		t.Fatalf("read at %v, want after the later work (%v)", at, resumed)
	}
}

// DriveState can be the first to see the end; what it settles is as exact as what the list records.
func TestTurnEndReadAtWhenTheNotificationRouteIsFirst(t *testing.T) {
	m, sid, turnEnded := polledTurnEndFixture(t, "copilot_readat_drive")
	turnEnded()
	startTurn(m)
	appendEvents(t, m, `{"type":"user.message"}`, `{"type":"assistant.turn_end"}`)
	DriveState(m, true, false)
	if st, _ := status.Read(sid); !st.TurnEnd {
		t.Fatalf("control: not settled: %+v", st)
	}
	if readAt(t, m).IsZero() {
		t.Fatal("an exact end settled by DriveState is not told")
	}
}

// An end taken on elapsed time alone (no mark, the settle window is off in tests) keeps its
// lastTurnEndAt and is never told as exact, by either route.
func TestTurnEndReadAtNeedsATurnIdentity(t *testing.T) {
	m, sid, turnEnded := polledTurnEndFixture(t, "copilot_readat_nomark")
	turnEnded()
	status.Persist(sid, "working")
	for _, route := range []string{"list", "settled"} {
		s := wireSession(m, true)
		if s.LastTurnEndAt == "" || s.TurnEndReadAt != "" {
			t.Fatalf("%s: end %q, read at %q", route, s.LastTurnEndAt, s.TurnEndReadAt)
		}
		DriveState(m, true, false)
	}
}

// What the source or the record says after the read began is not covered by its instant: the same
// run's next model call, or a new input. Only the settling of the same end is.
func TestTurnEndReadAtGivesWayToWhatCameSince(t *testing.T) {
	for _, tc := range []struct {
		name  string
		since func(t *testing.T, m session.Meta)
		told  bool
	}{
		{"nothing", func(*testing.T, session.Meta) {}, true},
		{"the same end settled", func(t *testing.T, m session.Meta) { DriveState(m, true, false) }, true},
		{"another model call", func(t *testing.T, m session.Meta) {
			appendEvents(t, m, `{"type":"assistant.turn_start"}`, `{"type":"assistant.turn_end"}`)
		}, false},
		{"a new input", func(_ *testing.T, m session.Meta) { startTurn(m) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, sid, turnEnded := polledTurnEndFixture(t, "copilot_readat_since")
			turnEnded()
			startTurn(m)
			appendEvents(t, m, `{"type":"user.message"}`, `{"type":"assistant.turn_end"}`)
			wireSession(m, true)
			known := status.LatestTurnEndExact(sid)
			read := beginPolledRead(m)
			tc.since(t, m)
			if got := read.turnEndReadAt("idle", status.LatestTurnEndExact(sid)); (got != "") != tc.told {
				t.Fatalf("read at %q, want told=%v", got, tc.told)
			}
			if got := read.turnEndReadAt("working", known); got != "" {
				t.Fatalf("a working row is told %q", got)
			}
		})
	}
}

// A managed driver tells its own ends, kiro's included; a kind whose hook does has no such key.
func TestTurnEndReadAtOfToldEnds(t *testing.T) {
	withTempHome(t)
	for kind, want := range map[string]bool{session.KindKiro: true, session.KindClaude: false} {
		m := session.Meta{Name: "told_" + kind, Kind: kind, Dir: t.TempDir()}
		sid := session.UUID(m.Dir, m.Name)
		agents.MarkTurnStart(sid)
		read := beginPolledRead(m)
		if got := read.turnEndReadAt("idle", status.LatestTurnEndExact(sid)); got != "" {
			t.Fatalf("%s: mid-turn read at %q", kind, got)
		}
		agents.MarkTurnEnd(sid, agents.TurnCompleted)
		read = beginPolledRead(m)
		if got := read.turnEndReadAt("idle", status.LatestTurnEndExact(sid)); (got != "") != want {
			t.Fatalf("%s: read at %q, want told=%v", kind, got, want)
		}
		// A whole turn while the row was read: its end is another one, and its input may lie past
		// the instant.
		read = beginPolledRead(m)
		agents.MarkTurnStart(sid)
		agents.MarkTurnEnd(sid, agents.TurnCompleted)
		if got := read.turnEndReadAt("idle", status.LatestTurnEndExact(sid)); got != "" {
			t.Fatalf("%s: another turn's end is told as read at %q", kind, got)
		}
	}
}

// The slim turns carry the time as exact as the kind records it.
func TestSlimTurnsServeTheExactTime(t *testing.T) {
	got := slimTurns([]transcript.Turn{
		{Role: "user", TS: "2026-12-24T10:00:00Z", ExactTS: "2026-12-24T10:00:00.25Z", Text: "a"},
		{Role: "user", TS: "2026-12-24T10:00:01Z", Text: "b"},
	})
	if got[0].TS != "2026-12-24T10:00:00.25Z" || got[1].TS != "2026-12-24T10:00:01Z" {
		t.Fatalf("%q, %q", got[0].TS, got[1].TS)
	}
}

// An end taken on elapsed time alone because the source could not be read for a moment becomes
// exact on the list alone, with the time it was first given: nobody may ever open the session.
func TestInferredEndBecomesExactOnTheList(t *testing.T) {
	m, sid, turnEnded := polledTurnEndFixture(t, "copilot_readat_upgrade")
	turnEnded()
	rev := startTurn(m)
	status.RecordTurnEndSeen(sid, rev, status.TurnEndSeen{})
	seen := status.LatestTurnEndExact(sid)
	if seen.At == "" || seen.Exact {
		t.Fatalf("control: %+v", seen)
	}
	wireSession(m, true) // the source still shows the previous turn's idle
	if got := status.LatestTurnEndExact(sid); got != seen {
		t.Fatalf("a stale idle changed the end: %+v, was %+v", got, seen)
	}
	appendEvents(t, m, `{"type":"user.message"}`, `{"type":"assistant.turn_end"}`)
	wireSession(m, true)
	if got := status.LatestTurnEndExact(sid); got.At != seen.At || !got.Exact {
		t.Fatalf("%+v, want the end of %s made exact", got, seen.At)
	}
	if readAt(t, m).IsZero() {
		t.Fatal("an end made exact is not told")
	}
}

// The end of a turn read before the next input must not settle that input's record, nor be told.
func TestPolledEndGivesWayToANewInput(t *testing.T) {
	m, sid, _ := polledTurnEndFixture(t, "copilot_readat_race")
	fired := make(chan string, 8) // the notifier runs on its own goroutine
	agents.SetStateNotifier(func(_, _, state, _ string) { fired <- state })
	t.Cleanup(func() { agents.SetStateNotifier(nil) })
	old := startTurn(m)
	status.RecordTurnEndSeen(sid, old, status.TurnEndSeen{Exact: true})
	next := startTurn(m)
	agents.MarkPolledTurnCompleted(sid, old, true)
	if st, _ := status.Read(sid); st.State != "working" || st.Rev != next {
		t.Fatalf("the new input's record is %+v", st)
	}
	if end := status.LatestTurnEndExact(sid); end.At != "" {
		t.Fatalf("the new turn has the old one's end: %+v", end)
	}
	select {
	case state := <-fired:
		t.Fatalf("%q was notified for a turn that did not end", state)
	case <-time.After(100 * time.Millisecond):
	}
	agents.MarkPolledTurnCompleted(sid, next, false)
	if st, _ := status.Read(sid); st.State != "idle" || !st.TurnEnd || st.TurnEndExact {
		t.Fatalf("control: %+v, want a settled, inferred end", st)
	}
	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("control: the settled end was not notified")
	}
}

// While the initial prompt is being typed its input may be in without a working write, so another
// sender's mark could lie before it.
func TestSenderTakesNoMarkDuringTheInitialPrompt(t *testing.T) {
	m, _, turnEnded := polledTurnEndFixture(t, "copilot_readat_initial")
	turnEnded()
	if !captureSenderTurnMark(m.Name).ok {
		t.Fatal("control: no mark")
	}
	m.InitialPromptState = session.InitialPromptPending
	session.WriteMeta(m)
	owner := raiseInitialPrompt(m.Name)
	if pre := initialTurnMark(m.Name, owner, captureInitialTurnMark(m.Name, owner)); !pre.ok {
		t.Fatal("control: the initial prompt has no mark with nobody else typing")
	}
	if pre := captureSenderTurnMark(m.Name); pre.ok {
		t.Fatalf("mark %q", pre.mark)
	}
	// The sender's keys may have gone in first, so the initial prompt keeps none either.
	if pre := initialTurnMark(m.Name, owner, captureInitialTurnMark(m.Name, owner)); pre.ok {
		t.Fatalf("the initial prompt kept mark %q", pre.mark)
	}
}

// The state stays pending while the kind's source is checked, so a send can note itself after the
// delivery took its mark. The note goes with the raise, delivered or not: left behind, it would cost
// a later initial prompt under the same name its mark.
func TestSenderNoteGoesWhenTheInitialPromptSettles(t *testing.T) {
	for _, state := range []string{session.InitialPromptDelivered, session.InitialPromptFailed} {
		t.Run(state, func(t *testing.T) {
			m, _, turnEnded := polledTurnEndFixture(t, "copilot_readat_note_"+state)
			turnEnded()
			pend := func() initialRaise {
				m.InitialPromptState = session.InitialPromptPending
				session.WriteMeta(m)
				return raiseInitialPrompt(m.Name)
			}
			noted := func() bool {
				sessionLockMu.Lock()
				defer sessionLockMu.Unlock()
				_, ok := sentDuringInitial[m.Name]
				return ok
			}
			first := pend()
			if pre := initialTurnMark(m.Name, first, captureInitialTurnMark(m.Name, first)); !pre.ok {
				t.Fatal("control: no mark")
			}
			captureSenderTurnMark(m.Name)
			if !noted() {
				t.Fatal("control: the send left no note")
			}
			settleInitialPrompt(m.Name, first, state)
			if noted() {
				t.Fatal("the note outlived its delivery")
			}
			second := pend()
			if pre := initialTurnMark(m.Name, second, captureInitialTurnMark(m.Name, second)); !pre.ok {
				t.Fatal("the next initial prompt lost its mark")
			}
		})
	}
}

// With the first turn's end seen by the list alone the record still says working; the next input
// is a turn start all the same, which is all that tells it on a kind that records no times.
func TestInputAfterAnEndOnlyTheListSawIsATurnStart(t *testing.T) {
	m, sid, turnEnded := polledTurnEndFixture(t, "copilot_readat_nextstart")
	turnEnded()
	startTurn(m)
	start := status.LastTurnStart(sid)
	startTurn(m)
	if got := status.LastTurnStart(sid); start == "" || got != start {
		t.Fatalf("control: an input into a running turn moved its start from %q to %q", start, got)
	}
	appendEvents(t, m, `{"type":"user.message"}`, `{"type":"assistant.turn_end"}`)
	wireSession(m, true)
	if st, _ := status.Read(sid); st.State != "working" || !status.LatestTurnEndExact(sid).Exact {
		t.Fatalf("control: %+v", st)
	}
	// An Enter on an empty composer writes working as well, and starts nothing.
	markSessionWorking(m.Name)
	if got := status.LastTurnStart(sid); got != start {
		t.Fatalf("a key press moved the turn start from %s to %s", start, got)
	}
	status.RecordTurnEndSeen(sid, status.LatestTurnEndExact(sid).Rev, status.TurnEndSeen{Exact: true})
	startTurn(m)
	if got := status.LastTurnStart(sid); got == start {
		t.Fatalf("the next input is not a turn start: still %s", got)
	}
}

// An end that could not be written is not notified; the poll after it settles and notifies once.
func TestPolledEndNotWrittenIsNotNotified(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	m, sid, turnEnded := polledTurnEndFixture(t, "copilot_readat_diskfull")
	turnEnded()
	startTurn(m)
	appendEvents(t, m, `{"type":"user.message"}`, `{"type":"assistant.turn_end"}`)
	fired := make(chan string, 8) // the notifier runs on its own goroutine
	agents.SetStateNotifier(func(_, _, state, _ string) { fired <- state })
	t.Cleanup(func() { agents.SetStateNotifier(nil) })
	dir := filepath.Join(paths.AgentStateDir(), "session-status")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	DriveState(m, true, false)
	select {
	case state := <-fired:
		t.Fatalf("%q notified with the record unwritten", state)
	case <-time.After(100 * time.Millisecond):
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	DriveState(m, true, false)
	DriveState(m, true, false)
	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("the retry did not notify")
	}
	select {
	case state := <-fired:
		t.Fatalf("%q notified twice", state)
	case <-time.After(100 * time.Millisecond):
	}
	if st, _ := status.Read(sid); st.State != "idle" || !st.TurnEnd {
		t.Fatalf("after the retry: %+v", st)
	}
}

// A when_ready input runs the initial prompt's own code without being it. Delivered while the
// initial prompt still is, it takes no mark, and costs the initial prompt its own.
func TestWhenReadyDuringTheInitialPromptTakesNoMark(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(fmt.Sprintf("pending=%v", pending), func(t *testing.T) {
			p, m := nudgedPane(t, fmt.Sprintf("copilot-whenready-%v", pending), func(m session.Meta) { copilotUserMessage(t, m, heldPrompt) })
			sid := session.UUID(m.Dir, m.Name)
			owner := raiseInitialPrompt(p.name) // the pane's session is pending already
			if !pending {
				settleInitialPrompt(p.name, owner, session.InitialPromptDelivered)
			}
			typeInitialPromptInPlace(p.name, heldPrompt, 0)
			if _, marked := status.TurnMarkOf(sid); marked == pending {
				t.Fatalf("marked=%v", marked)
			}
			if pending && initialTurnMark(p.name, owner, captureInitialTurnMark(p.name, owner)).ok {
				t.Fatal("the initial prompt kept its mark")
			}
		})
	}
}

// A slash command sent with when_ready starts no turn while the record still says working, unlike a
// prompt on that route. After a settled end it counts as one: it can be a project's own command that
// runs a turn, and a missed start would let that turn's answer be kept as the run's.
func TestWhenReadyCommandAsATurnStart(t *testing.T) {
	for _, tc := range []struct {
		name, prompt    string
		settled, starts bool // settled: the end is in the record, not only seen by the list
	}{
		{"command", "/model", false, false}, {"prompt", heldPrompt, false, true},
		{"command-settled", "/review-notes", true, true}, {"prompt-settled", heldPrompt, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, m := nudgedPane(t, "copilot-whenready-"+tc.name, func(m session.Meta) { copilotUserMessage(t, m, tc.prompt) })
			sid := session.UUID(m.Dir, m.Name)
			status.RecordTurnEndSeen(sid, status.PersistInput(sid), status.TurnEndSeen{Exact: true}) // over, as only the list saw
			if tc.settled {
				agents.MarkPolledTurnCompleted(sid, status.LatestTurnEndExact(sid).Rev, true)
				if st, _ := status.Read(sid); st.State != "idle" || !st.TurnEndExact {
					t.Fatalf("control: %+v", st)
				}
			}
			before, start := status.LatestTurnEndExact(sid).Rev, status.LastTurnStart(sid)
			typeInitialPromptInPlace(p.name, tc.prompt, 0)
			if st, _ := status.Read(sid); st.State != "working" || st.Rev == before {
				t.Fatalf("control: the delivery wrote no working: %+v", st)
			}
			if got := status.LastTurnStart(sid); start == "" || (got != start) != tc.starts {
				t.Fatalf("turn start %q -> %q, want a new one: %v", start, got, tc.starts)
			}
		})
	}
}

// A failure that could not be written is not told either; the next poll settles it.
func TestObservedFailureNotWrittenIsNotTold(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	t.Setenv("HOME", t.TempDir())
	const sid = "failure-diskfull"
	rev := status.PersistRev(sid, "working")
	status.RecordTurnEndFailure(sid, rev, "executor failure")
	dir := filepath.Join(paths.AgentStateDir(), "session-status")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if at, failure := status.SettleObservedFailure(sid, rev); at != "" || failure != "" {
		t.Fatalf("told %q at %q with the record unwritten", failure, at)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if at, failure := status.SettleObservedFailure(sid, rev); at == "" || failure != "executor failure" {
		t.Fatalf("the retry told %q at %q", failure, at)
	}
}
