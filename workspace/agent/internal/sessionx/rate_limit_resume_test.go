package sessionx

// The usage-limit episode state machine (docs/log/47 §4-4). Pane classification is covered by
// internal/tmuxx's golden corpus and the reset instant by internal/agents/claude, so what is
// checked here is the wiring: how many keys are sent, when a resume is booked, what the
// setting governs, and when an episode is retired. There is no tmux and no CP, so the side
// effects are replaced.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

// rateLimitFixture isolates the state store (which lives under HOME) and replaces the two
// side effects, returning counters for what the code tried to do.
type rateLimitFixture struct {
	dismissed   int
	scheduled   int
	deleted     []string
	dismissOK   bool
	scheduleAt  time.Time
	scheduleErr error
	dropErr     error // what the CP answers a delete (nil = confirmed)
	resetAt     time.Time
	resetOK     bool
	resetSource string // evidence for the instant (banner / banner+capture / capture)
	resetCalls  int    // claude's reset lookup (must stay untouched for codex)
	// codex managed's two answers: its handle's last turn error, and its own rate-limit
	// windows (docs/log/47 §4-12).
	codexLimited bool
	codexReset   time.Time
	codexResetOK bool
	// muse's: its handle's last turn error, and the instant that error named.
	museLimited bool
	museReset   time.Time
	museResetOK bool
}

func newRateLimitFixture(t *testing.T) *rateLimitFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	f := &rateLimitFixture{dismissOK: true, resetOK: true, resetSource: "banner"}
	origDismiss, origPut := dismissRateLimitModal, putRateLimitSchedule
	origDrop := dropRateLimitSchedule
	dismissRateLimitModal = func(string) bool { f.dismissed++; return f.dismissOK }
	putRateLimitSchedule = func(_ session.Meta, at time.Time) (string, error) {
		f.scheduled++
		f.scheduleAt = at
		if f.scheduleErr != nil {
			return "", f.scheduleErr
		}
		return "sch_test", nil
	}
	dropRateLimitSchedule = func(id string) error {
		f.deleted = append(f.deleted, id)
		return f.dropErr
	}
	editUsageLimitTraits(t, session.KindClaude, func(tr *agents.UsageLimitTraits) {
		tr.ResetAt = func(session.Meta, bool, time.Time) (time.Time, string, bool) {
			f.resetCalls++
			return f.resetAt, f.resetSource, f.resetOK
		}
	})
	editUsageLimitTraits(t, session.KindCodex, func(tr *agents.UsageLimitTraits) {
		tr.AtLimit = func(session.Meta) (agents.LimitKind, bool) { return agents.LimitWindow, f.codexLimited }
		tr.ResetAt = func(session.Meta, bool, time.Time) (time.Time, string, bool) {
			return f.codexReset, "codex:5h", f.codexResetOK
		}
	})
	editUsageLimitTraits(t, session.KindMuse, func(tr *agents.UsageLimitTraits) {
		tr.AtLimit = func(session.Meta) (agents.LimitKind, bool) { return agents.LimitWindow, f.museLimited }
		tr.ResetAt = func(session.Meta, bool, time.Time) (time.Time, string, bool) {
			return f.museReset, "error", f.museResetOK
		}
	})
	t.Cleanup(func() {
		dismissRateLimitModal, putRateLimitSchedule = origDismiss, origPut
		dropRateLimitSchedule = origDrop
	})
	return f
}

// rlCodexMeta is a managed codex session — the shape §4-12 added to the watch.
func rlCodexMeta() session.Meta {
	return session.Meta{Name: "rlcx1", Dir: "/tmp/rlcx1", Kind: session.KindCodex, Driver: session.DriverManaged}
}

func setRateLimitPref(t *testing.T, on bool) {
	t.Helper()
	p := uiprefs.Path()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"rateLimitAutoResume": on})
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func rlMeta() session.Meta {
	return session.Meta{Name: "rl1", Dir: "/tmp/rl1", Kind: session.KindClaude}
}

func TestRateLimitFailedProbeDoesNotSupersedeBooking(t *testing.T) {
	newRateLimitFixture(t)
	m := rlMeta()
	completed := false
	editUsageLimitTraits(t, session.KindClaude, func(tr *agents.UsageLimitTraits) {
		tr.RanTurnSince = func(session.Meta, time.Time) bool { return completed }
	})
	st := rateLimitState{At: time.Now().Add(-time.Minute).Format(time.RFC3339)}
	sid := session.UUID(m.Dir, m.Name)
	status.Persist(sid, "working")
	status.Persist(sid, "idle")
	if status.LastTurnStart(sid) == "" || claudeTurnAfterLimit(m, st) {
		t.Fatal("a failed attempt must leave the original booking eligible")
	}
	completed = true
	if !claudeTurnAfterLimit(m, st) {
		t.Fatal("a completed turn must supersede the original booking")
	}
}

func stateOf(t *testing.T, name string) rateLimitState {
	t.Helper()
	st, _ := RateLimitStates.Read(name)
	return st
}

// TestRateLimitRecoverBooksThenDismisses: one detection gets all the way from booking to
// dismissal, and neither is repeated within the same episode. The point is that the booking
// happens first: once the dismissal clears the menu, this detection path never opens again.
func TestRateLimitRecoverBooksThenDismisses(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.resetAt = now.Add(3 * time.Hour)
	m := rlMeta()

	rateLimitRecover(m, stateOf(t, m.Name), now, true, agents.LimitWindow)
	st := stateOf(t, m.Name)
	if f.scheduled != 1 || st.ScheduleID != "sch_test" {
		t.Fatalf("bookings = %d / id=%q, want 1 / sch_test", f.scheduled, st.ScheduleID)
	}
	if !f.scheduleAt.Equal(f.resetAt) {
		t.Errorf("booked instant = %v, want %v", f.scheduleAt, f.resetAt)
	}
	if f.dismissed != 1 || !st.Dismissed {
		t.Fatalf("dismissals = %d / dismissed=%v, want 1 / true", f.dismissed, st.Dismissed)
	}
	// Another sweep while the menu is still visible (the dismissal has not landed yet) must
	// not fire either action again.
	rateLimitRecover(m, stateOf(t, m.Name), now.Add(rateLimitWatchInterval), true, agents.LimitWindow)
	if f.scheduled != 1 || f.dismissed != 1 {
		t.Errorf("second tick: bookings=%d dismissals=%d - repeating within one episode", f.scheduled, f.dismissed)
	}
}

// TestRateLimitRecoverDoesNotDependOnSessionOrigin: the usage-limit watch does not condition
// on a session's origin or on it being tied to an operator conversation. A standalone session
// launched straight from the Console (origin=user, empty originConv) gets the same booking and
// dismissal as one started by an assistant.
func TestRateLimitRecoverDoesNotDependOnSessionOrigin(t *testing.T) {
	for _, tc := range []struct {
		name       string
		origin     string
		originConv string
	}{
		{"launched straight from the Console", session.OriginUser, ""},
		{"started by an assistant", session.OriginOperator, "a1b2c3d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRateLimitFixture(t)
			now := time.Now()
			f.resetAt = now.Add(time.Hour)
			m := rlMeta()
			m.Name = "rl-" + tc.origin
			m.Origin = tc.origin
			m.OriginConv = tc.originConv

			rateLimitRecover(m, stateOf(t, m.Name), now, true, agents.LimitWindow)
			if f.scheduled != 1 || f.dismissed != 1 {
				t.Fatalf("origin=%q originConv=%q: bookings=%d dismissals=%d, want 1 / 1",
					m.Origin, m.OriginConv, f.scheduled, f.dismissed)
			}
		})
	}
}

// TestRateLimitNotificationsAreOnceAndDeliveryBased: "limit reached" is notified only on an
// episode's first detection, and "resumed" only after the internal prompt's delivery is
// confirmed - not at the once-schedule's instant. It also pins that a watcher re-sweep or a CP
// redelivery cannot multiply unread notices.
func TestRateLimitNotificationsAreOnceAndDeliveryBased(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.resetAt = now.Add(time.Hour)
	m := rlMeta()
	m.Title = "API 整理"
	session.WriteMeta(m)

	rateLimitRecover(m, stateOf(t, m.Name), now, true, agents.LimitWindow)
	got := notice.List()
	if len(got) != 1 || got[0].Kind != rateLimitNoticeReached || got[0].DisplayName != m.Title {
		t.Fatalf("first notice = %+v, want 1 reached", got)
	}
	// The watcher seeing the same menu again must not add another reached notice.
	rateLimitRecover(m, stateOf(t, m.Name), now.Add(rateLimitWatchInterval), true, agents.LimitWindow)
	if got = notice.List(); len(got) != 1 {
		t.Fatalf("notices after re-sweep = %+v, want still 1", got)
	}

	// A mere booking, a different prompt, or a manual firing must not claim "resumed".
	notifyRateLimitResumeDelivered(m.Name, rateLimitResumePromptFor("en"), TurnSourceScheduleManual, now)
	notifyRateLimitResumeDelivered(m.Name, "unrelated scheduled prompt", TurnSourceSchedule, now)
	if got = notice.List(); len(got) != 1 {
		t.Fatalf("a resume notice appeared without delivery: %+v", got)
	}

	deliveredAt := f.resetAt.Add(time.Minute)
	notifyRateLimitResumeDelivered(m.Name, rateLimitResumePromptFor("en"), TurnSourceSchedule, deliveredAt)
	notifyRateLimitResumeDelivered(m.Name, rateLimitResumePromptFor("en"), TurnSourceSchedule, deliveredAt.Add(time.Second))
	got = notice.List()
	if len(got) != 2 || got[1].Kind != rateLimitNoticeResumed {
		t.Fatalf("notices after delivery = %+v, want reached + resumed", got)
	}
	if got[1].Payload["resumeAt"] != stateOf(t, m.Name).ResumeAt {
		t.Errorf("resumeAt payload = %v, want %q", got[1].Payload["resumeAt"], stateOf(t, m.Name).ResumeAt)
	}
}

// TestRateLimitRecoverWithoutMenu: a limit without a menu (a per-model limit prints a one-line
// error and returns to the ordinary input box; measured 2026-08-05 s6no6jv) still opens an
// episode and notifies that the limit was reached. It also pins that no key is sent in this
// shape: with no menu up, an Enter press is simply the user's prompt being submitted.
func TestRateLimitRecoverWithoutMenu(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.resetAt = now.Add(time.Hour)
	m := rlMeta()
	m.Title = "読者レポート生成"
	session.WriteMeta(m)

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	if f.dismissed != 0 {
		t.Errorf("dismissals = %d, want 0 (Enter sent although no menu is up)", f.dismissed)
	}
	got := notice.List()
	if len(got) != 1 || got[0].Kind != rateLimitNoticeReached {
		t.Fatalf("notices = %+v, want 1 reached", got)
	}
	if st := stateOf(t, m.Name); st.At == "" || st.Menu {
		t.Errorf("state = %+v, want At set / Menu=false", st)
	}
	// However often the watcher sees the same limit, neither notices nor keys accumulate.
	rateLimitRecover(m, stateOf(t, m.Name), now.Add(rateLimitWatchInterval), false, agents.LimitWindow)
	if len(notice.List()) != 1 || f.dismissed != 0 {
		t.Errorf("re-sweep: notices=%d dismissals=%d - repeating within one episode", len(notice.List()), f.dismissed)
	}
}

// TestRateLimitDismissRetriesAreBounded: when the dismissal does not take, it is retried only
// a few times with a gap, then given up (neither a moved selection nor a changed TUI shape is
// fixed by hammering the key).
func TestRateLimitDismissRetriesAreBounded(t *testing.T) {
	f := newRateLimitFixture(t)
	f.dismissOK = false
	now := time.Now()
	f.resetAt = now.Add(time.Hour)
	m := rlMeta()

	for i := 0; i < maxRateLimitDismissTries+3; i++ {
		rateLimitRecover(m, stateOf(t, m.Name), now.Add(time.Duration(i)*rateLimitWatchInterval), true, agents.LimitWindow)
	}
	if f.dismissed != maxRateLimitDismissTries {
		t.Fatalf("dismissal attempts = %d, want capped at %d", f.dismissed, maxRateLimitDismissTries)
	}
	if st := stateOf(t, m.Name); st.Dismissed {
		t.Error("dismissed = true although the menu was never dismissed")
	}
	// The booking stays at one: a failed dismissal must not rebook the resume.
	if f.scheduled != 1 {
		t.Errorf("bookings = %d, want 1", f.scheduled)
	}
}

// TestRateLimitDismissRunsWithSettingOff: the setting governs only the resume booking; the
// menu is dismissed even when it is off, because until someone touches it the session accepts
// nothing.
func TestRateLimitDismissRunsWithSettingOff(t *testing.T) {
	f := newRateLimitFixture(t)
	setRateLimitPref(t, false)
	now := time.Now()
	f.resetAt = now.Add(time.Hour)
	m := rlMeta()

	rateLimitRecover(m, stateOf(t, m.Name), now, true, agents.LimitWindow)
	if f.dismissed != 1 {
		t.Errorf("dismissals = %d, want 1 (dismissal happens even with the setting off)", f.dismissed)
	}
	if f.scheduled != 0 {
		t.Errorf("bookings = %d, want 0 (setting off)", f.scheduled)
	}
	if st := stateOf(t, m.Name); st.ResumeAt != "" {
		t.Errorf("ResumeAt = %q, want empty", st.ResumeAt)
	}
}

// TestRateLimitPastResetResumesSoon: a menu left sitting until the reset instant has already
// passed is booked for the soonest slot (now + lead), not for an instant in the past.
func TestRateLimitPastResetResumesSoon(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.resetAt = now.Add(-16 * time.Hour)
	m := rlMeta()

	rateLimitRecover(m, stateOf(t, m.Name), now, true, agents.LimitWindow)
	if f.scheduled != 1 {
		t.Fatalf("bookings = %d, want 1", f.scheduled)
	}
	if want := now.Add(rateLimitResumeLead); !f.scheduleAt.Equal(want) {
		t.Errorf("booked instant = %v, want %v (a reset already past runs as soon as possible)", f.scheduleAt, want)
	}
}

// TestRateLimitNoResetTimeNoSchedule: with no instant to be had, nothing is booked - waking on
// a guess just hits the limit again and brings the same menu back. The dismissal still runs.
func TestRateLimitNoResetTimeNoSchedule(t *testing.T) {
	f := newRateLimitFixture(t)
	f.resetOK = false
	m := rlMeta()

	rateLimitRecover(m, stateOf(t, m.Name), time.Now(), true, agents.LimitWindow)
	if f.scheduled != 0 {
		t.Errorf("bookings = %d, want 0", f.scheduled)
	}
	if f.dismissed != 1 {
		t.Errorf("dismissals = %d, want 1", f.dismissed)
	}
}

// TestRateLimitFollowUpRetriesRegistration: once the menu is gone the detection path no longer
// opens, so an episode whose registration failed is retried by a later tick from the state
// file - a bounded number of times.
func TestRateLimitFollowUpRetriesRegistration(t *testing.T) {
	f := newRateLimitFixture(t)
	f.scheduleErr = errTest{}
	now := time.Now()
	f.resetAt = now.Add(2 * time.Hour)
	m := rlMeta()

	rateLimitRecover(m, stateOf(t, m.Name), now, true, agents.LimitWindow)
	if f.scheduled != 1 || stateOf(t, m.Name).ScheduleID != "" {
		t.Fatalf("premise broken: bookings=%d id=%q", f.scheduled, stateOf(t, m.Name).ScheduleID)
	}
	f.scheduleErr = nil
	rateLimitFollowUp(m, stateOf(t, m.Name), now.Add(rateLimitWatchInterval), true)
	if f.scheduled != 2 || stateOf(t, m.Name).ScheduleID != "sch_test" {
		t.Fatalf("not retried: bookings=%d id=%q", f.scheduled, stateOf(t, m.Name).ScheduleID)
	}
	// Repeated failures must not lead to unbounded attempts.
	f.scheduleErr = errTest{}
	RateLimitStates.Write(m.Name, rateLimitState{At: now.Format(time.RFC3339), ScheduleTries: maxRateLimitScheduleTries})
	rateLimitFollowUp(m, stateOf(t, m.Name), now.Add(2*rateLimitWatchInterval), true)
	if f.scheduled != 2 {
		t.Errorf("registration attempted past the try limit (bookings = %d)", f.scheduled)
	}
}

// TestRateLimitEpisodeRetired: an episode past its booked instant is retired and its spent
// once-schedule deleted. Leaving them behind piles dead rows into the Console's list, and the
// state file would suppress detection of the next episode.
func TestRateLimitEpisodeRetired(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.resetAt = now.Add(time.Hour)
	m := rlMeta()
	rateLimitRecover(m, stateOf(t, m.Name), now, true, agents.LimitWindow)

	after := now.Add(time.Hour + rateLimitCleanupGrace + time.Minute)
	rateLimitFollowUp(m, stateOf(t, m.Name), after, true)
	if len(f.deleted) != 1 || f.deleted[0] != "sch_test" {
		t.Errorf("deleted spent schedules = %v, want [sch_test]", f.deleted)
	}
	if _, ok := RateLimitStates.Read(m.Name); ok {
		t.Error("the episode's state file is still there - the next limit would not get booked")
	}
	// The next limit is treated as a new episode.
	f.resetAt = after.Add(2 * time.Hour)
	rateLimitRecover(m, stateOf(t, m.Name), after, true, agents.LimitWindow)
	if f.scheduled != 2 {
		t.Errorf("bookings = %d, want 2 (a new episode)", f.scheduled)
	}
}

// TestRateLimitSpendLimitNeverSchedules: a spend/balance limit (docs/log/47 §4-10) is not put
// through the machinery for limits that waiting clears. Booking would wake the session for a
// reset that never comes, and notifying would make the user wait - both only delay the billing
// move (raise the limit, or add credits) that is the actual fix.
func TestRateLimitSpendLimitNeverSchedules(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.resetAt = now.Add(time.Hour) // resolvable, but unused: this is not a question of timing
	m := rlMeta()

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitSpend)
	if f.scheduled != 0 {
		t.Errorf("bookings = %d, want 0 (waking the session for a reset that never comes)", f.scheduled)
	}
	if f.dismissed != 0 {
		t.Errorf("dismissals = %d, want 0 (no menu is up)", f.dismissed)
	}
	if got := notice.List(); len(got) != 0 {
		t.Errorf("notices = %+v, want 0 (the \"usage limit reached\" wording assumes waiting clears it)", got)
	}
	st := stateOf(t, m.Name)
	if !st.Spend || st.At == "" || st.ResumeAt != "" {
		t.Errorf("state = %+v, want Spend=true / At set / ResumeAt empty", st)
	}
}

// TestRateLimitSpendEpisodeEndsWithTheTranscript: a spend episode is never retired on time.
// Dropping it at the 12-hour TTL would remove the fact from the screen (the chip falls back to
// "waiting for input") while the limit is still in force until someone raises it. It may be
// retired only once a live session's transcript is no longer at the limit.
func TestRateLimitSpendEpisodeEndsWithTheTranscript(t *testing.T) {
	newRateLimitFixture(t)
	now := time.Now()
	m := rlMeta()
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitSpend)

	// Far past the TTL, still not retired.
	late := now.Add(rateLimitEpisodeTTL + 6*time.Hour)
	if episodeStale(stateOf(t, m.Name), late) {
		t.Error("spend episode retired on time - the chip disappears before the limit is raised")
	}
	// A merely stopped session keeps its episode: it may come back still at the same limit.
	rateLimitFollowUp(m, stateOf(t, m.Name), late, false)
	if _, ok := RateLimitStates.Read(m.Name); !ok {
		t.Error("episode deleted for a stopped session")
	}
	// Reaching here on a live session means the transcript tail is no longer at the limit,
	// i.e. the limit was raised.
	rateLimitFollowUp(m, stateOf(t, m.Name), late, true)
	if _, ok := RateLimitStates.Read(m.Name); ok {
		t.Error("episode still present after the limit cleared - it suppresses detection of the next one")
	}
}

// TestRateLimitResumeNoteOnFailedReport: a turn stopped by the limit is reported as turn-failed
// (i.e. resending changes nothing), so without a note the conversation stalls on "let's discuss
// what to do" and the later resume looks to the user like it happened on its own. The report
// body must carry the fact that a resume is already booked.
func TestRateLimitResumeNoteOnFailedReport(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.resetAt = now.Add(90 * time.Minute)
	m := rlMeta()
	rateLimitRecover(m, stateOf(t, m.Name), now, true, agents.LimitWindow)

	body := reportBodyForTest("表示名", m.Name, chatx.ReportKindAnswerReady, chatx.ReportReasonTurnFailed)
	if !strings.Contains(body, "利用上限による停止です") ||
		!strings.Contains(body, f.resetAt.Local().Format("1月2日 15:04")) {
		t.Errorf("the report body does not mention the booked auto-resume:\n%s", body)
	}
	// Not added for a session with no booking (an ordinary failure).
	if other := reportBodyForTest("表示名", "rl-none", chatx.ReportKindAnswerReady, chatx.ReportReasonTurnFailed); strings.Contains(other, "利用上限による停止です") {
		t.Errorf("failure report for a session with no booking carries the limit note:\n%s", other)
	}
	// Not added to a completion report.
	if done := reportBodyForTest("表示名", m.Name, chatx.ReportKindAnswerReady, ""); strings.Contains(done, "利用上限による停止です") {
		t.Errorf("completion report carries the limit note:\n%s", done)
	}
}

// TestDismissRateLimitModalLive drives the real key path against a real tmux pane: a program
// draws the menu frame and waits for one line of input, switching to the waiting frame once
// Enter arrives. Whether the press-then-reread round trip really works can only be checked
// here; the pure classification is covered by the golden corpus.
func TestDismissRateLimitModalLive(t *testing.T) {
	isolateAgentState(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	name := "ratelimit-live"
	tn := session.TmuxName(name)
	// On Enter, clear the screen and swap in the waiting frame - the same "the confirmation
	// footer disappears" change claude makes when it closes the menu.
	script := `cat ../tmuxx/testdata/footers/modal_rate_limit.txt; read x; ` +
		`printf '\033[2J\033[H'; cat ../tmuxx/testdata/footers/idle_bypass_hint.txt; sleep 60`
	if out, err := tmuxx.Cmd("new-session", "-d", "-s", tn, "-x", "200", "-y", "50", "sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v\n%s", err, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !tmuxx.AtRateLimitModal(name) {
		time.Sleep(50 * time.Millisecond)
	}
	if !tmuxx.AtRateLimitModal(name) {
		t.Fatal("the menu frame was never drawn (premise broken)")
	}
	if !tmuxx.DismissRateLimitModal(name) {
		t.Fatal("DismissRateLimitModal = false - either Enter never arrived, or the menu could not be confirmed gone")
	}
	if tmuxx.AtRateLimitModal(name) {
		t.Error("the menu is still detected after the dismissal")
	}
}

type errTest struct{}

func (errTest) Error() string { return "CP unreachable (test)" }

// TestRateLimitCodexManagedBooksWithoutAMenu (docs/log/47 §4-12): a managed codex whose turn
// was refused with usageLimitExceeded gets the same booking a claude does. The two things that
// differ are pinned here — no key is ever sent (there is no menu to confirm), and the instant
// comes from codex's own rate-limit windows, never from claude's transcript lookup.
func TestRateLimitCodexManagedBooksWithoutAMenu(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexLimited, f.codexResetOK = true, true
	f.codexReset = now.Add(3 * time.Hour)
	m := rlCodexMeta()
	session.WriteMeta(m)

	if kind, at := atUsageLimit(m); !at || kind != agents.LimitWindow {
		t.Fatalf("atUsageLimit = %q / %v, want window / true (the handle's turn error is the evidence)", kind, at)
	}
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)

	st := stateOf(t, m.Name)
	if f.scheduled != 1 || st.ScheduleID != "sch_test" {
		t.Fatalf("bookings = %d / id=%q, want 1 / sch_test", f.scheduled, st.ScheduleID)
	}
	if !f.scheduleAt.Equal(f.codexReset) || st.Source != "codex:5h" {
		t.Errorf("booked %v (%s), want %v (codex:5h)", f.scheduleAt, st.Source, f.codexReset)
	}
	if f.resetCalls != 0 {
		t.Errorf("claude's reset lookup was called %d times for a codex session", f.resetCalls)
	}
	if f.dismissed != 0 {
		t.Errorf("dismissals = %d, want 0 (codex has no menu; a key press is a stray prompt)", f.dismissed)
	}
	if got := notice.List(); len(got) != 1 || got[0].Kind != rateLimitNoticeReached {
		t.Fatalf("notices = %+v, want 1 reached", got)
	}
	// Still at the limit on the next sweep: one episode, one booking.
	rateLimitRecover(m, stateOf(t, m.Name), now.Add(rateLimitWatchInterval), false, agents.LimitWindow)
	if f.scheduled != 1 || len(notice.List()) != 1 {
		t.Errorf("second tick: bookings=%d notices=%d - repeating within one episode", f.scheduled, len(notice.List()))
	}
}

// TestRateLimitMuseBooksAtTheErrorInstant (#1766): a muse turn that failed on the subscription
// quota gets the codex treatment — a booking at the instant its error named, no key press, and
// neither claude's nor codex's reset lookup consulted.
func TestRateLimitMuseBooksAtTheErrorInstant(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.museLimited, f.museResetOK = true, true
	f.museReset = now.Add(40 * time.Minute)
	m := session.Meta{Name: "rlmuse1", Dir: "/tmp/rlmuse1", Kind: session.KindMuse, Driver: session.DriverManaged}
	session.WriteMeta(m)

	if kind, at := atUsageLimit(m); !at || kind != agents.LimitWindow {
		t.Fatalf("atUsageLimit = %q / %v, want window / true", kind, at)
	}
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)

	st := stateOf(t, m.Name)
	if f.scheduled != 1 || st.ScheduleID != "sch_test" {
		t.Fatalf("bookings = %d / id=%q, want 1 / sch_test", f.scheduled, st.ScheduleID)
	}
	if !f.scheduleAt.Equal(f.museReset) || st.Source != "error" {
		t.Errorf("booked %v (%s), want %v (error)", f.scheduleAt, st.Source, f.museReset)
	}
	if f.resetCalls != 0 || f.dismissed != 0 {
		t.Errorf("claude reset lookups = %d, dismissals = %d, want 0 / 0", f.resetCalls, f.dismissed)
	}
	if got := notice.List(); len(got) != 1 || got[0].Kind != rateLimitNoticeReached {
		t.Fatalf("notices = %+v, want 1 reached", got)
	}

	f.museLimited = false
	if _, at := atUsageLimit(m); at {
		t.Error("atUsageLimit stayed true after the handle cleared its limit")
	}
}

// TestRateLimitCodexWithoutAResetInstantBooksNothing: codex records no usable window (a login
// with no reading yet, or one whose windows have already reset). Waking on a guess only hits
// the same limit, so the episode opens and notifies but reserves nothing.
func TestRateLimitCodexWithoutAResetInstantBooksNothing(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexLimited, f.codexResetOK = true, false
	m := rlCodexMeta()
	session.WriteMeta(m)

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	st := stateOf(t, m.Name)
	if f.scheduled != 0 || st.ResumeAt != "" {
		t.Errorf("bookings = %d / ResumeAt = %q, want 0 / empty", f.scheduled, st.ResumeAt)
	}
	if st.At == "" || st.ScheduleTries != 1 {
		t.Errorf("state = %+v, want an open episode with the attempt counted", st)
	}
}

// TestRateLimitWatchedKinds pins the population of the watch itself — the gate that decided,
// before §4-12, that only claude was ever looked at. A kind that slips out of this list stops
// being recovered without anything going red.
func TestRateLimitWatchedKinds(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    session.Meta
		want bool
	}{
		{"claude tui", session.Meta{Kind: session.KindClaude}, true},
		{"claude managed", session.Meta{Kind: session.KindClaude, Driver: session.DriverManaged}, true},
		// An old meta written before kinds were recorded is a claude (NormalizeKind).
		{"empty kind", session.Meta{}, true},
		{"codex managed", session.Meta{Kind: session.KindCodex, Driver: session.DriverManaged}, true},
		// The TUI codex has no signal saying THIS session's turn died on the limit.
		{"codex tui", session.Meta{Kind: session.KindCodex}, false},
		{"muse", session.Meta{Kind: session.KindMuse, Driver: session.DriverManaged}, true},
		{"opencode managed", session.Meta{Kind: session.KindOpencode, Driver: session.DriverManaged}, false},
		{"copilot managed", session.Meta{Kind: session.KindCopilot, Driver: session.DriverManaged}, false},
	} {
		if got := rateLimitWatched(tc.m); got != tc.want {
			t.Errorf("rateLimitWatched(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestRateLimitScheduleBodyNamesTheSessionsKind: the reservation sent to the CP has to describe
// the session it is for. agent_kind used to be the constant "claude", which would have put a
// codex resume on the scheduled-execution list under the wrong agent.
func TestRateLimitScheduleBodyNamesTheSessionsKind(t *testing.T) {
	for _, tc := range []struct {
		m    session.Meta
		want string
	}{
		{rlMeta(), session.KindClaude},
		{rlCodexMeta(), session.KindCodex},
	} {
		b, err := rateLimitScheduleBody(tc.m, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if got["agent_kind"] != tc.want {
			t.Errorf("agent_kind = %v, want %q", got["agent_kind"], tc.want)
		}
		// The CP builds the rest of the row; a body that named policy fields would be the
		// caller choosing what the CP is meant to fix (#5212).
		if got["session"] != tc.m.Name || got["resume_at"] == "" || len(got) != 5 {
			t.Errorf("body = %v, want exactly session, resume_at, agent_kind, locale, tz for %s", got, tc.m.Name)
		}
	}
}

// TestRateLimitResumeNoticeCoversCodexManaged: the "resumed automatically" notice is raised for
// whatever kind the watch books for, not for claude alone. Its gate used to be the kind check,
// so a codex resume would have landed silently even once the booking existed (§4-12).
func TestRateLimitResumeNoticeCoversCodexManaged(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexLimited, f.codexResetOK = true, true
	f.codexReset = now.Add(time.Hour)
	m := rlCodexMeta()
	session.WriteMeta(m)
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow) // 1 notice: reached

	notifyRateLimitResumeDelivered(m.Name, rateLimitResumePrompt(), TurnSourceSchedule, now.Add(time.Hour))
	got := notice.List()
	if len(got) != 2 {
		t.Fatalf("notices = %+v, want reached + resumed", got)
	}
	if got[1].Kind != rateLimitNoticeResumed || got[1].SessionKind != session.KindCodex {
		t.Fatalf("second notice = %+v, want a resumed one for a codex session", got[1])
	}
	// A redelivery of the same schedule adds no second resumed notice.
	notifyRateLimitResumeDelivered(m.Name, rateLimitResumePrompt(), TurnSourceSchedule, now.Add(time.Hour))
	if got = notice.List(); len(got) != 2 {
		t.Errorf("notices after a redelivery = %d, want 2", len(got))
	}
}

// TestRateLimitRebooksAfterAFiredResume (docs/log/47 §4-13, measured on scpigmc): the booked
// resume fired, the session took a turn and was refused by the SAME limit again. Before this,
// the spent episode stayed current for the whole cleanup grace and scheduleRateLimitResume
// declines while it holds a ScheduleID, so nothing was booked for half an hour and the row went
// on showing an instant that had already gone by.
func TestRateLimitRebooksAfterAFiredResume(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	fired := now.Add(-rateLimitRebookSettle - time.Minute) // the resume went out and settled
	next := now.Add(4 * time.Hour)
	f.codexLimited, f.codexResetOK, f.codexReset = true, true, next
	m := rlCodexMeta()
	session.WriteMeta(m)
	if err := RateLimitStates.Write(m.Name, rateLimitState{
		At: fired.Add(-time.Hour).Format(time.RFC3339), ResumeAt: fired.Format(time.RFC3339),
		ScheduleID: "sch_spent", ScheduleTries: maxRateLimitScheduleTries,
	}); err != nil {
		t.Fatal(err)
	}

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)

	st := stateOf(t, m.Name)
	if f.scheduled != 1 || st.ScheduleID != "sch_test" {
		t.Fatalf("bookings = %d / id=%q, want 1 / sch_test — the spent episode swallowed the new limit",
			f.scheduled, st.ScheduleID)
	}
	if !f.scheduleAt.Equal(next) || st.ResumeAt != next.Format(time.RFC3339) {
		t.Errorf("booked %v (state %q), want %v", f.scheduleAt, st.ResumeAt, next)
	}
	// The spent once-schedule is deleted, not left behind: its id is about to be forgotten and
	// a dead row would sit in the Console's scheduled-execution list forever.
	if len(f.deleted) != 1 || f.deleted[0] != "sch_spent" {
		t.Errorf("deleted = %v, want [sch_spent]", f.deleted)
	}
	// A new episode, so the attempt budget starts over (the old one was exhausted above).
	if st.ScheduleTries != 1 || st.At == "" {
		t.Errorf("state = %+v, want a fresh episode with one attempt spent", st)
	}
}

// TestRateLimitDoesNotRebookWhileTheResumeIsInFlight: the booking fired seconds ago and the
// evidence has not caught up yet (the resumed turn has to reach the CLI and write a record
// before "at the limit" turns false). Rolling over here would book against the very limit the
// resume was already sent for.
func TestRateLimitDoesNotRebookWhileTheResumeIsInFlight(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	justFired := now.Add(-30 * time.Second)
	f.codexLimited, f.codexResetOK, f.codexReset = true, true, now.Add(4*time.Hour)
	m := rlCodexMeta()
	session.WriteMeta(m)
	if err := RateLimitStates.Write(m.Name, rateLimitState{
		At: now.Add(-time.Hour).Format(time.RFC3339), ResumeAt: justFired.Format(time.RFC3339),
		ScheduleID: "sch_inflight", ScheduleTries: 1,
	}); err != nil {
		t.Fatal(err)
	}

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)

	if f.scheduled != 0 || len(f.deleted) != 0 {
		t.Errorf("bookings = %d / deleted = %v, want 0 / none while the resume is still landing",
			f.scheduled, f.deleted)
	}
	if st := stateOf(t, m.Name); st.ScheduleID != "sch_inflight" {
		t.Errorf("scheduleId = %q, want the in-flight booking kept", st.ScheduleID)
	}
}

// TestRateLimitChipDropsAPastResumeTime: while the next booking is being worked out, the chip
// must not go on naming an instant that has passed. "Waiting for the limit" with no time is
// still true; "waiting until 10:25" at 10:41 is what the user reported as wrong.
func TestRateLimitChipDropsAPastResumeTime(t *testing.T) {
	newRateLimitFixture(t)
	now := time.Now()
	m := rlCodexMeta()
	session.WriteMeta(m)
	for _, tc := range []struct {
		name     string
		resumeAt time.Time
		want     bool // the instant reaches the row
	}{
		{"still ahead", now.Add(2 * time.Hour), true},
		{"already gone", now.Add(-2 * time.Minute), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRateLimitFixture(t)
			f.codexLimited = true
			session.WriteMeta(m)
			iso := tc.resumeAt.Format(time.RFC3339)
			if err := RateLimitStates.Write(m.Name, rateLimitState{
				At: now.Add(-time.Hour).Format(time.RFC3339), ResumeAt: iso, ScheduleID: "sch_x",
			}); err != nil {
				t.Fatal(err)
			}
			state, at, ok := rateLimitWaiting(m, now)
			if !ok || state != agents.StateLimited {
				t.Fatalf("rateLimitWaiting = %q / ok=%v, want the limit wait", state, ok)
			}
			if got := at == iso; got != tc.want {
				t.Errorf("resumeAt = %q (want carried=%v)", at, tc.want)
			}
		})
	}
}

// TestRateLimitResumePromptCoversUnansweredRequest pins the clause that makes a resumed agent
// carry out a request the limit refused before it began. Without it the "say so instead of
// starting something new" clause is all an agent with nothing to continue has to go on, and it
// declines the very instruction it never answered. The clause has to stay limited to a request
// nothing was done for: a turn that ran tools and was then cut off would otherwise redo them.
func TestRateLimitResumePromptCoversUnansweredRequest(t *testing.T) {
	for locale, clauses := range map[string][]string{
		"en": {
			"before you started it and you have done none of it yet",
			"carry it out from the beginning",
			"if you had done part of it, continue from there instead",
			"from where it stopped",
		},
		"ja": {
			"着手前に上限で断られ、まだ何も実行していない場合は",
			"その依頼を最初から実行してください",
			"途中まで実行していた場合は、その続きから再開してください",
			"止まったところから続けてください",
		},
	} {
		p := rateLimitResumePromptFor(locale)
		for _, c := range clauses {
			if !strings.Contains(p, c) {
				t.Errorf("%s prompt lacks %q: %s", locale, c, p)
			}
		}
	}
}

// TestIsRateLimitResumePromptAcceptsBookedWordings: a schedule carries the prompt from booking
// time, so a resume booked by an older Agent arrives in the old words after an upgrade and must
// still be recognised, or its "resumed" notice is dropped. The old wordings are spelled out here
// rather than read from legacyRateLimitResumePrompts, so an edit to that list cannot pass along
// with it.
func TestIsRateLimitResumePromptAcceptsBookedWordings(t *testing.T) {
	booked := []string{
		rateLimitResumePromptFor("ja"),
		rateLimitResumePromptFor("en"),
		"The usage limit has reset. Continue the work that was cut off, from where it stopped. " +
			"This is an automatic resume — there is no new instruction. " +
			"If you cannot tell where it stopped, say so instead of starting something new.",
		"利用上限がリセットされました。上限で中断した作業を、止まったところから続けてください。" +
			"これは自動再開なので新しい指示はありません。" +
			"どこで止まったか分からない場合は、新しい作業を始めずにその旨を伝えてください。",
	}
	for _, p := range booked {
		if !isRateLimitResumePrompt(p) || !isRateLimitResumePrompt("  "+p+"\n") {
			t.Errorf("not recognised as a resume prompt: %q", p)
		}
	}
	if isRateLimitResumePrompt("利用上限がリセットされました。続けてください。") {
		t.Error("an unrelated scheduled prompt was taken for the resume prompt")
	}
}

// TestRateLimitResumePromptsMatchTheCP: the CP books the resume prompt itself (#5212) from its own
// copy of the wording, and this Agent recognises its resume by the exact text. A copy that drifts
// would drop the "resumed" notice, so every wording is looked for in the CP's source.
func TestRateLimitResumePromptsMatchTheCP(t *testing.T) {
	src, err := os.ReadFile("../../../../control-plane/internal/schedlimit/schedlimit.go")
	if err != nil {
		t.Skipf("control-plane source not beside the agent: %v", err)
	}
	for _, p := range append([]string{rateLimitResumePromptFor("ja"), rateLimitResumePromptFor("en")}, legacyRateLimitResumePrompts...) {
		if !cpSourceHasPrompt(string(src), p) {
			t.Errorf("control-plane/internal/schedlimit/schedlimit.go lacks the prompt %q", p)
		}
	}
}

// cpSourceHasPrompt joins the CP's string-literal pieces (a literal per source line, "+" between)
// back into prompts and looks for p among them.
func cpSourceHasPrompt(src, p string) bool {
	var cur strings.Builder
	var all []string
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "\"") {
			if cur.Len() > 0 {
				all = append(all, cur.String())
				cur.Reset()
			}
			continue
		}
		end := strings.LastIndex(line, "\"")
		if end > 0 {
			cur.WriteString(line[1:end])
		}
		if !strings.HasSuffix(line, "+") {
			all = append(all, cur.String())
			cur.Reset()
		}
	}
	return slices.Contains(all, p)
}

// TestRateLimitSameStopIsBookedOnce (#5691): a kind that names its stop (claude's wrap-up) is
// booked again after a failed registration, but once a booking has fired and the session still
// shows the same stop, the resume did not land and no new booking is made — whatever instant the
// reset lookup answers next (the shared capture can swap between windows). A new stop books again.
func TestRateLimitSameStopIsBookedOnce(t *testing.T) {
	f := newRateLimitFixture(t)
	stop := "wrapup:1"
	editUsageLimitTraits(t, session.KindClaude, func(tr *agents.UsageLimitTraits) {
		tr.StopID = func(session.Meta) string { return stop }
	})
	m := rlMeta()
	now := time.Now()
	f.resetAt = now.Add(-time.Hour) // the first sweep found the stop after its reset

	f.scheduleErr = errTest{}
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	if st := stateOf(t, m.Name); f.scheduled != 1 || st.ScheduleID != "" || st.Stop != stop {
		t.Fatalf("premise: bookings=%d id=%q stop=%q", f.scheduled, st.ScheduleID, st.Stop)
	}
	f.scheduleErr = nil
	rateLimitRecover(m, stateOf(t, m.Name), now.Add(rateLimitWatchInterval), false, agents.LimitWindow)
	if f.scheduled != 2 || stateOf(t, m.Name).ScheduleID != "sch_test" {
		t.Fatalf("a failed registration was not retried: bookings=%d", f.scheduled)
	}

	// The booking fired and the session still shows the same stop.
	fired, _ := time.Parse(time.RFC3339, stateOf(t, m.Name).ResumeAt)
	for i, reset := range []time.Time{f.resetAt, now.Add(-50 * time.Minute), f.resetAt} {
		f.resetAt = reset
		at := fired.Add(rateLimitRebookSettle + time.Duration(i+1)*rateLimitWatchInterval)
		rateLimitRecover(m, stateOf(t, m.Name), at, false, agents.LimitWindow)
	}
	if f.scheduled != 2 {
		t.Fatalf("the same stop was booked again (bookings = %d)", f.scheduled)
	}
	if st := stateOf(t, m.Name); !st.StopSpent || st.ScheduleID != "" || len(f.deleted) != 1 {
		t.Fatalf("spent booking not settled: %+v deleted=%v", st, f.deleted)
	}
	// Past the episode's cleanup grace it still does not come back.
	rateLimitRecover(m, stateOf(t, m.Name), fired.Add(rateLimitCleanupGrace+time.Hour), false, agents.LimitWindow)
	if f.scheduled != 2 {
		t.Fatalf("the same stop was booked again after the grace (bookings = %d)", f.scheduled)
	}

	stop = "wrapup:2"
	rateLimitRecover(m, stateOf(t, m.Name), fired.Add(2*time.Hour), false, agents.LimitWindow)
	if f.scheduled != 3 {
		t.Fatalf("a new stop was not booked (bookings = %d)", f.scheduled)
	}
}

// TestRateLimitUnnamedStopRebooksAsBefore: without a stop identity (the API-error shapes) a spent
// episode is followed by a fresh booking, as docs/log/47 §4-13 has it.
func TestRateLimitUnnamedStopRebooksAsBefore(t *testing.T) {
	f := newRateLimitFixture(t)
	m := rlMeta()
	now := time.Now()
	f.resetAt = now.Add(time.Hour)
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	fired, _ := time.Parse(time.RFC3339, stateOf(t, m.Name).ResumeAt)
	rateLimitRecover(m, stateOf(t, m.Name), fired.Add(rateLimitRebookSettle+time.Minute), false, agents.LimitWindow)
	if f.scheduled != 2 {
		t.Fatalf("bookings = %d, want a rebooking", f.scheduled)
	}
}
