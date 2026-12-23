package sessionx

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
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
	appendEvents(t, m, `{"type":"assistant.turn_end"}`)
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

// A record written since the read began may be a new input the source did not show.
func TestTurnEndReadAtGivesWayToANewerRecord(t *testing.T) {
	r := polledRead{at: time.Now(), rev: "a"}
	end := status.TurnEndRead{Rev: "a", At: "2026-12-24T00:00:00Z", Exact: true}
	if r.turnEndReadAt("idle", end) == "" {
		t.Fatal("control: nothing told")
	}
	moved, inferred, none := end, end, end
	moved.Rev, inferred.Exact, none.At = "b", false, ""
	for name, got := range map[string]string{
		"newer record": r.turnEndReadAt("idle", moved), "inferred": r.turnEndReadAt("idle", inferred), "no end": r.turnEndReadAt("idle", none),
		"working": r.turnEndReadAt("working", end), "another kind": polledRead{}.turnEndReadAt("idle", status.TurnEndRead{At: end.At, Exact: true}),
	} {
		if got != "" {
			t.Errorf("%s: %q", name, got)
		}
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
