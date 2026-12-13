package sessionx

// A session stopped by a usage limit must read as waiting for the limit to reset
// (agents.StateLimited), not as waiting for input (docs/log/47 §4-9). The blocked state of the
// limit modal (nothing moves until a human chooses in the pane) is covered by another test, so
// what is pinned here is the picture after that: the menu has been dismissed automatically, or
// never appeared, and the pane is back at the idle prompt.
//
// False positives (claiming the reset wait when the limit is not, or no longer, in force) are
// pinned just as hard. A row that says "waiting" is one the user leaves alone, so a lie there
// turns into "broken and impossible to notice".

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func TestStatusReportsPendingLimitResumeID(t *testing.T) {
	isolateAgentState(t)
	now := time.Now().UTC()
	state := rateLimitState{At: now.Add(-time.Hour).Format(time.RFC3339), ResumeAt: now.Add(-time.Minute).Format(time.RFC3339), ScheduleID: "sch_pending"}
	m := limitedMeta(t, "rlstatus", state)
	read := func(t *testing.T, query string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/sessions/"+m.Name+"/status"+query, nil)
		req.SetPathValue("name", m.Name)
		w := httptest.NewRecorder()
		HandleSessionStatus(w, req)
		var out struct {
			ID string `json:"pendingLimitResumeId"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		return out.ID
	}
	if got := read(t, "?limit_resume=1"); got != state.ScheduleID {
		t.Fatalf("pending ID = %q, want %q", got, state.ScheduleID)
	}
	if got := read(t, ""); got != "" {
		t.Fatalf("ordinary status read reported pending ID %q", got)
	}
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *rateLimitState, *session.Meta)
	}{
		{"expired", func(_ *testing.T, st *rateLimitState, _ *session.Meta) {
			st.ResumeAt = now.Add(-time.Hour).Format(time.RFC3339)
		}},
		{"spend limit", func(_ *testing.T, st *rateLimitState, _ *session.Meta) {
			st.Spend = true
		}},
		{"resume did not land", func(_ *testing.T, st *rateLimitState, _ *session.Meta) {
			st.Unlanded = now.Format(time.RFC3339)
		}},
		{"fired during move", func(_ *testing.T, st *rateLimitState, _ *session.Meta) {
			st.FiredDuringMove = st.ScheduleID
		}},
		{"completed turn after episode opened", func(_ *testing.T, _ *rateLimitState, m *session.Meta) {
			m.Kind, m.Driver = session.KindCodex, session.DriverManaged
			recordTurnStart(*m)
			status.PersistManagedTurnCompleted(session.UUID(m.Dir, m.Name))
		}},
		{"archived", func(_ *testing.T, _ *rateLimitState, m *session.Meta) {
			m.Archived = true
		}},
		{"retired", func(_ *testing.T, _ *rateLimitState, m *session.Meta) {
			m.RetiredAt = now.Format(time.RFC3339)
		}},
		{"moving", func(_ *testing.T, _ *rateLimitState, m *session.Meta) {
			m.Moving = "destination"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changedState, changedMeta := state, m
			tc.change(t, &changedState, &changedMeta)
			session.WriteMeta(changedMeta)
			if err := RateLimitStates.Write(m.Name, changedState); err != nil {
				t.Fatal(err)
			}
			if got := read(t, "?limit_resume=1"); got != "" {
				t.Fatalf("status reported pending ID %q", got)
			}
		})
	}
}

// atLimitProbe replaces the transcript probe and counts the calls: this is the list-polling
// path, so the count is what lets a test confirm "no transcript read for a session without an
// episode". An empty kind means "not at the limit".
func atLimitProbe(t *testing.T, kind agents.LimitKind) *int {
	t.Helper()
	n := 0
	editUsageLimitTraits(t, session.KindClaude, func(tr *agents.UsageLimitTraits) {
		tr.AtLimit = func(session.Meta) (agents.LimitKind, bool) { n++; return kind, kind != "" }
	})
	return &n
}

// limitedMeta writes a claude meta and opens a usage-limit episode for it.
func limitedMeta(t *testing.T, name string, st rateLimitState) session.Meta {
	t.Helper()
	m := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude}
	session.WriteMeta(m)
	if err := RateLimitStates.Write(name, st); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestWireSessionShowsRateLimitWait: with a scheduled episode, and a transcript whose tail is
// still the turn cut off by the limit, both the list and the chat show the reset wait plus the
// scheduled resume time.
func TestWireSessionShowsRateLimitWait(t *testing.T) {
	isolateAgentState(t)
	calls := atLimitProbe(t, agents.LimitWindow)
	now := time.Now()
	resume := now.Add(2 * time.Hour).Format(time.RFC3339)
	m := limitedMeta(t, "rlwire1", rateLimitState{
		At: now.Format(time.RFC3339), Menu: true, Dismissed: true, ResumeAt: resume, ScheduleID: "sch_x",
	})

	s := wireSession(m, true)
	if s.State != agents.StateLimited {
		t.Fatalf("wireSession state = %q, want %q (a limit wait looks the same as waiting for input)", s.State, agents.StateLimited)
	}
	if s.RateLimitResumeAt != resume {
		t.Errorf("rateLimitResumeAt = %q, want %q (cannot say when it will move again)", s.RateLimitResumeAt, resume)
	}
	// The list badge and the chat/mirror chip must claim the same state.
	if got := DriveState(m, true, false); got != agents.StateLimited {
		t.Errorf("DriveState = %q, want %q (the chip disagrees between the list and the body)", got, agents.StateLimited)
	}
	if *calls == 0 {
		t.Error("the transcript was never read — the wait is claimed from the episode file alone")
	}
}

// TestWireSessionShowsSpendLimit: a spend or balance limit (docs/log/47 §4-10) gets its own
// state, not the reset wait. It is the same 429, but waiting never clears it, so a display that
// reads as "wait" leaves the user waiting for a reset that never comes. There is no scheduled
// resume time (nothing is scheduled), so it stays empty.
func TestWireSessionShowsSpendLimit(t *testing.T) {
	isolateAgentState(t)
	atLimitProbe(t, agents.LimitSpend)
	now := time.Now()
	m := limitedMeta(t, "rlwire6", rateLimitState{At: now.Format(time.RFC3339), Spend: true})

	s := wireSession(m, true)
	if s.State != agents.StateSpendLimit {
		t.Fatalf("wireSession state = %q, want %q", s.State, agents.StateSpendLimit)
	}
	if s.RateLimitResumeAt != "" {
		t.Errorf("rateLimitResumeAt = %q, want empty (showing a resume time that will never come)", s.RateLimitResumeAt)
	}
	if got := DriveState(m, true, false); got != agents.StateSpendLimit {
		t.Errorf("DriveState = %q, want %q (the chip disagrees between the list and the body)", got, agents.StateSpendLimit)
	}
}

// TestWireSessionSpendKindComesFromTranscript: the kind is re-derived from the transcript right
// now, not read off the episode file. That way the display follows transitions such as "the
// budget was raised and now the window limit is the one being hit".
func TestWireSessionSpendKindComesFromTranscript(t *testing.T) {
	isolateAgentState(t)
	atLimitProbe(t, agents.LimitWindow)
	now := time.Now()
	m := limitedMeta(t, "rlwire7", rateLimitState{
		At: now.Format(time.RFC3339), Spend: true, // the old record still says spend
		ResumeAt: now.Add(time.Hour).Format(time.RFC3339),
	})

	if s := wireSession(m, true); s.State != agents.StateLimited {
		t.Errorf("state = %q, want %q (the transcript points at the window limit)", s.State, agents.StateLimited)
	}
}

// TestWireSessionRateLimitClearedByTranscript: even with the episode still open, the wait is not
// claimed once the transcript tail is no longer a limit record (the user switched model, or
// another turn ran). Going by the file's lifetime alone (scheduled time plus grace, or the
// 12-hour TTL) would produce a lie here.
func TestWireSessionRateLimitClearedByTranscript(t *testing.T) {
	isolateAgentState(t)
	atLimitProbe(t, "")
	now := time.Now()
	m := limitedMeta(t, "rlwire2", rateLimitState{
		At: now.Format(time.RFC3339), ResumeAt: now.Add(time.Hour).Format(time.RFC3339),
	})

	if s := wireSession(m, true); s.State == agents.StateLimited {
		t.Errorf("state = %q — stuck on the reset wait after the limit cleared", s.State)
	}
	if got := DriveState(m, true, false); got == agents.StateLimited {
		t.Errorf("DriveState = %q — same as above", got)
	}
}

// TestWireSessionRateLimitEpisodeExpired: an episode past its scheduled time plus grace (about
// to be folded away) does not claim the wait. A reset wait pointing at a time already gone
// cannot be read as "wait and it will fix itself".
func TestWireSessionRateLimitEpisodeExpired(t *testing.T) {
	isolateAgentState(t)
	calls := atLimitProbe(t, agents.LimitWindow)
	now := time.Now()
	m := limitedMeta(t, "rlwire3", rateLimitState{
		At:       now.Add(-6 * time.Hour).Format(time.RFC3339),
		ResumeAt: now.Add(-rateLimitCleanupGrace - time.Hour).Format(time.RFC3339),
	})

	if s := wireSession(m, true); s.State == agents.StateLimited {
		t.Errorf("state = %q — claiming the wait on a finished episode", s.State)
	}
	if *calls != 0 {
		t.Error("read the transcript for a finished episode (prune on the state file first)")
	}
}

// TestWireSessionWithoutEpisodeSkipsTranscript: an ordinary session that has not hit a limit
// gets neither a changed state nor a transcript read. List polling sweeps every claude session
// each round, so reading the transcript here would turn "detecting something that rarely
// happens" into a permanent cost of polling.
func TestWireSessionWithoutEpisodeSkipsTranscript(t *testing.T) {
	isolateAgentState(t)
	calls := atLimitProbe(t, agents.LimitWindow)
	m := session.Meta{Name: "rlwire4", Dir: t.TempDir(), Kind: session.KindClaude}
	session.WriteMeta(m)

	if s := wireSession(m, true); s.State == agents.StateLimited {
		t.Errorf("state = %q — claiming the wait with no episode at all", s.State)
	}
	if *calls != 0 {
		t.Errorf("read the transcript %d times — a session without an episode must not be read", *calls)
	}
}

// TestWireSessionRateLimitOnlyWhileAlive: a stopped session stays stopped. A limit episode is a
// state of a live session and must not overwrite what the row means.
func TestWireSessionRateLimitOnlyWhileAlive(t *testing.T) {
	isolateAgentState(t)
	atLimitProbe(t, agents.LimitWindow)
	now := time.Now()
	m := limitedMeta(t, "rlwire5", rateLimitState{
		At: now.Format(time.RFC3339), ResumeAt: now.Add(time.Hour).Format(time.RFC3339),
	})

	if s := wireSession(m, false); s.State == agents.StateLimited || s.RateLimitResumeAt != "" {
		t.Errorf("stopped session: state = %q / resumeAt = %q, want empty", s.State, s.RateLimitResumeAt)
	}
}

// codexLimitProbe replaces the managed handle's "last turn was refused on the usage limit"
// answer and counts the calls.
func codexLimitProbe(t *testing.T, limited bool) *int {
	t.Helper()
	n := 0
	editUsageLimitTraits(t, session.KindCodex, func(tr *agents.UsageLimitTraits) {
		tr.AtLimit = func(session.Meta) (agents.LimitKind, bool) { n++; return agents.LimitWindow, limited }
	})
	return &n
}

// TestWireSessionCodexRateLimitCarriesTheResumeTime (docs/log/47 §4-12): a managed codex names
// itself limited through its own turn error, so the row already read "waiting for the limit"
// before there was anything to wait FOR. What the episode adds is the booked instant — without
// it the chip can only say "waiting", which is what the user sees as "no schedule exists".
func TestWireSessionCodexRateLimitCarriesTheResumeTime(t *testing.T) {
	isolateAgentState(t)
	claudeCalls := atLimitProbe(t, agents.LimitWindow) // must stay untouched for a codex row
	codexLimitProbe(t, true)
	now := time.Now()
	resume := now.Add(2 * time.Hour).Format(time.RFC3339)
	m := session.Meta{Name: "rlwirecx1", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
	session.WriteMeta(m)
	if err := RateLimitStates.Write(m.Name, rateLimitState{
		At: now.Format(time.RFC3339), ResumeAt: resume, ScheduleID: "sch_x",
	}); err != nil {
		t.Fatal(err)
	}

	s := wireSession(m, true)
	if s.State != agents.StateLimited {
		t.Fatalf("state = %q, want %q", s.State, agents.StateLimited)
	}
	if s.RateLimitResumeAt != resume {
		t.Errorf("rateLimitResumeAt = %q, want %q (the row cannot say when it moves again)", s.RateLimitResumeAt, resume)
	}
	if *claudeCalls != 0 {
		t.Errorf("claude's transcript was read %d times for a codex session", *claudeCalls)
	}
}

// TestWireSessionCodexRateLimitClearedByTheHandle: the episode file alone never claims the
// wait. Once the next turn starts, codex clears the turn error, and the row must follow — the
// same property the transcript gives the claude side.
func TestWireSessionCodexRateLimitClearedByTheHandle(t *testing.T) {
	isolateAgentState(t)
	codexLimitProbe(t, false)
	now := time.Now()
	m := session.Meta{Name: "rlwirecx2", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
	session.WriteMeta(m)
	if err := RateLimitStates.Write(m.Name, rateLimitState{
		At: now.Format(time.RFC3339), ResumeAt: now.Add(time.Hour).Format(time.RFC3339), ScheduleID: "sch_x",
	}); err != nil {
		t.Fatal(err)
	}

	if s := wireSession(m, true); s.State == agents.StateLimited || s.RateLimitResumeAt != "" {
		t.Errorf("state = %q / resumeAt = %q — stuck on the reset wait after the limit cleared",
			s.State, s.RateLimitResumeAt)
	}
}

// TestWireSessionCodexTuiIsNotWatched: a codex driven through its TUI has no signal saying THIS
// session's turn died on the limit, so nothing about it is claimed — not even with an episode
// file left over from a managed run of the same name.
func TestWireSessionCodexTuiIsNotWatched(t *testing.T) {
	isolateAgentState(t)
	calls := codexLimitProbe(t, true)
	now := time.Now()
	m := session.Meta{Name: "rlwirecx3", Dir: t.TempDir(), Kind: session.KindCodex}
	session.WriteMeta(m)
	if err := RateLimitStates.Write(m.Name, rateLimitState{
		At: now.Format(time.RFC3339), ResumeAt: now.Add(time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	if s := wireSession(m, true); s.RateLimitResumeAt != "" {
		t.Errorf("rateLimitResumeAt = %q, want empty for a tui codex", s.RateLimitResumeAt)
	}
	if *calls != 0 {
		t.Errorf("the managed handle was probed %d times for a tui codex", *calls)
	}
}

// TestWireSessionMuseRateLimit (#1766): a muse whose last turn failed on the quota reads
// "limited" in the list (with the booked instant) and in the mirror/chat chip, and reads idle
// again once the handle clears the mark.
func TestWireSessionMuseRateLimit(t *testing.T) {
	isolateAgentState(t)
	claudeCalls := atLimitProbe(t, agents.LimitWindow) // must stay untouched for a muse row
	limited := true
	editUsageLimitTraits(t, session.KindMuse, func(tr *agents.UsageLimitTraits) {
		tr.AtLimit = func(session.Meta) (agents.LimitKind, bool) { return agents.LimitWindow, limited }
	})
	// DriveState reads the same verdict through muse's live-state traits.
	editLiveStateTraits(t, session.KindMuse, func(tr *agents.LiveStateTraits) {
		tr.RateLimited = func(string) bool { return limited }
	})
	now := time.Now()
	resume := now.Add(30 * time.Minute).Format(time.RFC3339)
	m := session.Meta{Name: "rlwiremuse1", Dir: t.TempDir(), Kind: session.KindMuse, Driver: session.DriverManaged}
	session.WriteMeta(m)
	status.Persist(session.UUID(m.Dir, m.Name), "idle")
	if err := RateLimitStates.Write(m.Name, rateLimitState{
		At: now.Format(time.RFC3339), ResumeAt: resume, ScheduleID: "sch_x",
	}); err != nil {
		t.Fatal(err)
	}

	s := wireSession(m, true)
	if s.State != agents.StateLimited || s.RateLimitResumeAt != resume {
		t.Errorf("wireSession = %q / %q, want %q / %q", s.State, s.RateLimitResumeAt, agents.StateLimited, resume)
	}
	if got := DriveState(m, true, false); got != agents.StateLimited {
		t.Errorf("DriveState = %q, want %q", got, agents.StateLimited)
	}
	if *claudeCalls != 0 {
		t.Errorf("claude's transcript was read %d times for a muse session", *claudeCalls)
	}

	limited = false
	if s := wireSession(m, true); s.State == agents.StateLimited || s.RateLimitResumeAt != "" {
		t.Errorf("after the limit cleared: state = %q / resumeAt = %q", s.State, s.RateLimitResumeAt)
	}
	if got := DriveState(m, true, false); got == agents.StateLimited {
		t.Error("DriveState stayed limited after the limit cleared")
	}
}

// A booked auto-resume outlives a stop (the episode file and the CP schedule are both still
// there), so a stopped row carries its instant - and stays "stopped": the reaper and idle logic
// read State, so it must never turn limited/busy.
func TestWireSessionStoppedKeepsBookedResume(t *testing.T) {
	isolateAgentState(t)
	atLimitProbe(t, agents.LimitWindow)
	now := time.Now()
	resume := now.Add(2 * time.Hour).Format(time.RFC3339)
	m := limitedMeta(t, "rlwire-stop", rateLimitState{At: now.Format(time.RFC3339), ResumeAt: resume, ScheduleID: "sch_x"})

	s := wireSession(m, false)
	if s.RateLimitResumeAt != resume {
		t.Errorf("rateLimitResumeAt = %q, want %q on a stopped row", s.RateLimitResumeAt, resume)
	}
	if s.State != "" || s.Alive || s.StoppedLimit != agents.StateLimited {
		t.Errorf("state = %q, alive = %t, stoppedLimit = %q; want empty, false, limited", s.State, s.Alive, s.StoppedLimit)
	}
}

func TestWireSessionStoppedLimitWithoutBooking(t *testing.T) {
	now := time.Now()
	future := now.Add(2 * time.Hour).Format(time.RFC3339)
	for _, c := range []struct {
		name string
		kind agents.LimitKind
		st   rateLimitState
		want string
	}{
		{"no schedule id", agents.LimitWindow, rateLimitState{At: now.Format(time.RFC3339), ResumeAt: future}, agents.StateLimited},
		{"instant already past", agents.LimitWindow, rateLimitState{At: now.Format(time.RFC3339), ResumeAt: now.Add(-time.Minute).Format(time.RFC3339), ScheduleID: "s"}, agents.StateLimited},
		{"limit no longer in force", "", rateLimitState{At: now.Format(time.RFC3339), ResumeAt: future, ScheduleID: "s"}, ""},
		{"spend limit", agents.LimitSpend, rateLimitState{At: now.Format(time.RFC3339), ResumeAt: future, ScheduleID: "s", Spend: true}, agents.StateSpendLimit},
		{"no episode", agents.LimitWindow, rateLimitState{}, ""},
		{"expired episode", agents.LimitWindow, rateLimitState{At: now.Format(time.RFC3339), ResumeAt: now.Add(-24 * time.Hour).Format(time.RFC3339)}, ""},
	} {
		isolateAgentState(t)
		atLimitProbe(t, c.kind)
		m := limitedMeta(t, "rlwire-stop2", c.st)
		s := wireSession(m, false)
		if s.RateLimitResumeAt != "" || s.StoppedLimit != c.want || s.Alive || s.State != "" {
			t.Errorf("%s: state = %q, alive = %t, stoppedLimit = %q, rateLimitResumeAt = %q; want empty, false, %q, empty",
				c.name, s.State, s.Alive, s.StoppedLimit, s.RateLimitResumeAt, c.want)
		}
	}
}

func TestWireSessionStoppedCodexReadsRolloutLimit(t *testing.T) {
	isolateAgentState(t)
	m := session.Meta{Name: "rlwire-cx-stopped", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
	const thread = "01a0ee31-0000-7000-8000-00000000005a"
	codex.RememberSid(session.UUID(m.Dir, m.Name), thread)
	const failed = `{"type":"event_msg","payload":{"type":"task_complete","error":{"message":"You've hit your usage limit.","codex_error_info":"usage_limit_exceeded"}}}`
	writeCodexRollout(t, thread, failed)
	if err := RateLimitStates.Write(m.Name, rateLimitState{At: time.Now().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if s := wireSession(m, false); s.StoppedLimit != agents.StateLimited || s.RateLimitResumeAt != "" || s.Alive {
		t.Errorf("stoppedLimit = %q, rateLimitResumeAt = %q, alive = %t; want limited, empty, false",
			s.StoppedLimit, s.RateLimitResumeAt, s.Alive)
	}
	writeCodexRollout(t, thread, failed, `{"type":"event_msg","payload":{"type":"task_started"}}`)
	if s := wireSession(m, false); s.StoppedLimit != "" {
		t.Errorf("stoppedLimit = %q after a newer turn started, want empty", s.StoppedLimit)
	}
}

// TestWireSessionQueueRunProbeKeepsTheLimitKind: an idle claude queue run with no episode yet is
// probed (ListProbe) so the queue does not close it as finished, and the probe keeps the kind: a
// spend limit reads spend, not a wait that never ends.
func TestWireSessionQueueRunProbeKeepsTheLimitKind(t *testing.T) {
	for _, tc := range []struct {
		kind agents.LimitKind
		want string
	}{
		{agents.LimitWindow, agents.StateLimited},
		{agents.LimitSpend, agents.StateSpendLimit},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			isolateAgentState(t)
			atLimitProbe(t, tc.kind)
			m := session.Meta{Name: "rlwireq" + string(tc.kind), Dir: t.TempDir(), Kind: session.KindClaude, QueueDelivery: "d1"}
			session.WriteMeta(m)
			if s := wireSession(m, true); s.State != tc.want {
				t.Fatalf("state = %q, want %q", s.State, tc.want)
			}
		})
	}
}
