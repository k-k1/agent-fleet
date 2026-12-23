package agy

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

const (
	quotaLine  = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h39m46s."
	idleChrome = "\n─────────────\n> \n─────────────\n? for shortcuts      Gemini · high\n"
)

func TestQuotaBannerInFrame(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
		want        bool
	}{
		{"refusal after a tool call and partial output",
			"> do it\nrunning ls\nPartial answer so" + "\n" + quotaLine + idleChrome, true},
		{"refusal wrapped over two lines",
			"Individual quota reached. Please upgrade your subscription to\nincrease your limits. Resets in 1h39m46s." + idleChrome, true},
		{"no countdown",
			"Individual quota reached. Please upgrade your subscription to increase your limits." + idleChrome, true},
		{"newer successful turn below an old refusal",
			quotaLine + "\n> next\nDone, here is the answer." + idleChrome, false},
		{"newer one-line reply right below the refusal",
			quotaLine + "\nOK" + idleChrome, false},
		{"newer turn still running",
			quotaLine + "\n> next\nthinking\n─────\n> \n─────\n  esc to cancel      Gemini · high\n", false},
		{"no banner", "hello\nworld" + idleChrome, false},
		{"echo of the next prompt below an old refusal",
			quotaLine + "\n> next\n> \n─────\n? for shortcuts      Gemini · high\n", false},
		{"model quoting the phrase",
			"The error is called Individual quota reached." + idleChrome, false},
		{"model quoting the phrase with the hint",
			"Sure: the message says Individual quota reached. Please upgrade your subscription to increase your limits." + idleChrome, false},
		{"error label and glyph before the banner",
			"✗ error: " + quotaLine + idleChrome, true},
		{"wrap splits a number",
			"Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h3\n9m46s." + idleChrome, true},
		{"wrap between Individual and quota",
			"Individual\nquota reached. Please upgrade your subscription to increase your limits." + idleChrome, true},
		{"bulleted quote of the full text",
			"- " + quotaLine + idleChrome, false},
		{"markdown quote of the full text above the composer",
			"> " + quotaLine + idleChrome, false},
		{"line before ends with individual",
			"A message about an individual\nquota reached. Please upgrade your subscription to increase your limits." + idleChrome, false},
		{"phrase then an ordinary reply (no panic)",
			"Individual quota reached\nHere is the explanation." + idleChrome, false},
		{"wrap inside the phrase and inside a number",
			"Individual quota\nreached. Please upgrade your subscription to increase your\nlimits. Resets in 1h3\n9m46s." + idleChrome, true},
		{"older refusal then a newer refusal",
			quotaLine + "\n> again\n" + quotaLine + idleChrome, true},
	} {
		if _, got := quotaBannerInFrame(tc.frame); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

// The countdown read off the banner is the one the caller turns into a reset instant.
func TestQuotaBannerCarriesTheCountdown(t *testing.T) {
	text, ok := quotaBannerInFrame("x\n" + quotaLine + idleChrome)
	if !ok {
		t.Fatal("banner not found")
	}
	base := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	at, ok := LimitInMessage(text, base)
	if want := base.Add(time.Hour + 39*time.Minute + 46*time.Second); !ok || !at.Equal(want) {
		t.Fatalf("reset %v ok=%v, want %v", at, ok, want)
	}
}

// agy is a usage-limit kind for Terminal sessions too: the sweep must not skip it.
func TestAgyUsageLimitTraitsAreWired(t *testing.T) {
	a := agentImpl{}
	tr := a.UsageLimitTraits()
	if tr.AtLimit == nil || tr.ResetAt == nil || tr.RanTurnSince == nil || tr.ManagedOnly {
		t.Fatalf("traits not wired for Terminal: %+v", tr)
	}
}

// Only the newest banner is read: an older countdown on screen never leaks into the reset.
func TestQuotaBannerIsOnlyTheNewestOne(t *testing.T) {
	old := "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 25m."
	text, ok := quotaBannerInFrame(old + "\n> again\npartial\n" + quotaLine + idleChrome)
	if !ok || text != quotaLine {
		t.Fatalf("got %q ok=%v, want only the newest banner", text, ok)
	}
	noCountdown := "Individual quota reached. Please upgrade your subscription to increase your limits."
	text, ok = quotaBannerInFrame(old + "\n> again\n" + noCountdown + idleChrome)
	if _, found := LimitInMessage(text, time.Now()); !ok || !found {
		t.Fatalf("banner %q ok=%v", text, ok)
	}
	if at, _ := LimitInMessage(text, time.Now()); !at.IsZero() {
		t.Fatalf("the older 25m countdown was read: %v", at)
	}
}

// The reset counts from the banner's first sighting, and stays put while the same banner stays.
func TestQuotaResetCountsFromFirstSighting(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	capturePaneFrame = func(string) string { return "x\n" + quotaLine + idleChrome }
	m := endedTurnFixture(t, "qr1")
	defer forgetQuota(m.Name)
	t0 := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	clock := t0
	oldNow := quotaNow
	defer func() { quotaNow = oldNow }()
	quotaNow = func() time.Time { return clock }
	at, src, ok := quotaResetAt(m, false, t0.Add(-time.Hour)) // the sweep's own start time is not the base
	want := t0.Add(time.Hour + 39*time.Minute + 46*time.Second)
	if !ok || !at.Equal(want) || src != quotaRefusalSource {
		t.Fatalf("got %v %q %v, want %v", at, src, ok, want)
	}
	clock = t0.Add(10 * time.Minute)
	if at2, _, _ := quotaResetAt(m, false, time.Time{}); !at2.Equal(want) {
		t.Fatalf("second poll moved the reset to %v", at2)
	}
	// The banner leaves the tail, then a new refusal with the same text counts from its own sighting.
	capturePaneFrame = func(string) string { return "ok" + idleChrome }
	if _, atLimit := atQuotaLimit(m); atLimit {
		t.Fatal("still at limit without a banner")
	}
	capturePaneFrame = func(string) string { return "x\n" + quotaLine + idleChrome }
	t1 := t0.Add(3 * time.Hour)
	clock = t1
	if at3, _, _ := quotaResetAt(m, false, time.Time{}); !at3.Equal(t1.Add(time.Hour + 39*time.Minute + 46*time.Second)) {
		t.Fatalf("new refusal reset %v", at3)
	}
}

func idleFrame() string { return "done" + idleChrome }

// A booking is cancelled only by a newer turn that COMPLETED: an input that landed, a turn still
// running, an interrupted run and a bare DB write keep it.
func TestRanTurnSinceNeedsACompletedRun(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	user, model := 14, 15
	rows := [][3]any{{user, stepStatusDone, []byte("x")}, {model, stepStatusDone, []byte("x")}}
	for _, tc := range []struct {
		name  string
		turns [][]byte
		frame string
		want  bool
	}{
		{"completed run, idle", [][]byte{executorRow(4, 1)}, idleFrame(), true},
		{"completed run but the screen is generating", [][]byte{executorRow(4, 1)}, "x\nesc to cancel\n", false},
		{"run interrupted by Esc", [][]byte{executorRow(2, 1)}, idleFrame(), false},
		{"newest run ended before the last step", [][]byte{executorRow(4, 0)}, idleFrame(), false},
		{"no run recorded", nil, idleFrame(), false},
		{"pane gone", [][]byte{executorRow(4, 1)}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, now := staleFixture(t, "slot-ran", rows, tc.turns, time.Minute)
			capturePaneFrame = func(string) string { return tc.frame }
			if got := ranTurnSince(m, now.Add(-time.Hour)); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
	// The write predates the episode: nothing newer ran.
	m, now := staleFixture(t, "slot-ran-old", rows, [][]byte{executorRow(4, 1)}, 2*time.Hour)
	capturePaneFrame = func(string) string { return idleFrame() }
	if ranTurnSince(m, now.Add(-time.Hour)) {
		t.Fatal("a write older than the episode counted as a newer turn")
	}
}

// Any wrap the TUI makes reads whole, and the reset comes out of the same text that was detected.
func TestQuotaBannerWrapsAreReadWhole(t *testing.T) {
	for _, tc := range []struct{ name, banner string }{
		{"width 40, break inside a word", "Individual quota reached. Please upgrade\nyour subscription to increase your limi\nts. Resets in 1h39m46s."},
		{"break inside the phrase and a word", "Individual quota\nreached. Please upgrade your subscript\nion to increase your limits. Resets in 1h39m46s."},
		{"break inside the number", "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h3\n9m46s."},
	} {
		text, ok := quotaBannerInFrame(tc.banner + idleChrome)
		if !ok {
			t.Errorf("%s: not detected", tc.name)
			continue
		}
		if d, ok := quotaResetIn(text); !ok || d != time.Hour+39*time.Minute+46*time.Second {
			t.Errorf("%s: reset %v ok=%v", tc.name, d, ok)
		}
	}
}

// The same refusal keeps its first sighting through a re-wrap and through one failed capture; only
// an idle frame without the banner forgets it.
func TestQuotaFirstSightingSurvivesRewrapAndAFailedCapture(t *testing.T) {
	old, oldNow := capturePaneFrame, quotaNow
	defer func() { capturePaneFrame, quotaNow = old, oldNow }()
	m := endedTurnFixture(t, "qr3")
	defer forgetQuota(m.Name)
	t0 := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	clock := t0
	quotaNow = func() time.Time { return clock }
	capturePaneFrame = func(string) string { return quotaLine + idleChrome }
	want, _, ok := quotaResetAt(m, false, time.Time{})
	if !ok {
		t.Fatal("no reset")
	}
	clock = t0.Add(5 * time.Minute)
	// resized: the same banner wrapped inside "limits"
	capturePaneFrame = func(string) string {
		return "Individual quota reached. Please upgrade your subscription to increase your limi\nts. Resets in 1h39m46s." + idleChrome
	}
	if got, _, _ := quotaResetAt(m, false, time.Time{}); !got.Equal(want) {
		t.Fatalf("re-wrap moved the reset: %v vs %v", got, want)
	}
	// one failed capture and one unpainted frame
	for _, f := range []string{"", "x\nesc to cancel\n"} {
		capturePaneFrame = func(string) string { return f }
		if _, at := atQuotaLimit(m); at {
			t.Fatal("limit read from a bad frame")
		}
	}
	clock = t0.Add(6 * time.Minute)
	capturePaneFrame = func(string) string { return quotaLine + idleChrome }
	if got, _, _ := quotaResetAt(m, false, time.Time{}); !got.Equal(want) {
		t.Fatalf("a failed capture moved the reset: %v vs %v", got, want)
	}
}

// A run that completed 500 ms after the episode opened counts (no 2 s floor).
func TestRanTurnSinceCountsAShortTurnRightAfterTheEpisode(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	rows := [][3]any{{14, stepStatusDone, []byte("x")}, {15, stepStatusDone, []byte("x")}}
	m, now := staleFixture(t, "slot-short", rows, [][]byte{executorRow(4, 1)}, time.Minute)
	capturePaneFrame = func(string) string { return idleFrame() }
	at := now.Add(-time.Minute).Add(-500 * time.Millisecond)
	if !ranTurnSince(m, at) {
		t.Fatal("a turn completed 500ms after the episode was ignored")
	}
}

// A later turn that ends in an executor error is a failed turn: it must not cancel the booking.
func TestRanTurnSinceIgnoresAFailedRun(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	rows := [][3]any{{14, stepStatusDone, []byte("x")}, {stepTypeError, stepStatusDone, []byte("x")}}
	m, now := staleFixture(t, "slot-failed-run", rows, [][]byte{executorRow(4, 1)}, time.Minute)
	capturePaneFrame = func(string) string { return idleFrame() }
	if ranTurnSince(m, now.Add(-time.Hour)) {
		t.Fatal("an executor-error turn counted as a successful one")
	}
}

// A new input that reached the conversation before the pane repainted leaves the previous turn's
// refusal on screen: that is not a limit of the new turn.
func TestAtQuotaLimitWaitsForTheStateSourceToAgree(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	capturePaneFrame = func(string) string { return quotaLine + idleChrome }
	// ended: user, model, run ended at 1
	ended := [][3]any{{14, stepStatusDone, []byte("x")}, {15, stepStatusDone, []byte("x")}}
	m, _ := staleFixture(t, "slot-lag-ended", ended, [][]byte{executorRow(4, 1)}, time.Minute)
	defer forgetQuota(m.Name)
	if _, at := atQuotaLimit(m); !at {
		t.Fatal("control: the ended refusal was not read")
	}
	// the next input landed (user step 2) and no run ended after it
	inflight := append(append([][3]any{}, ended...), [3]any{14, stepStatusDone, []byte("x")})
	m2, _ := staleFixture(t, "slot-lag-new", inflight, [][]byte{executorRow(4, 1)}, time.Minute)
	if _, at := atQuotaLimit(m2); at {
		t.Fatal("the previous turn's refusal was read as the new turn's limit")
	}
}

// endedTurnFixture is a session whose newest turn has ended (user, model, run completed at 1).
func endedTurnFixture(t *testing.T, slot string) session.Meta {
	t.Helper()
	rows := [][3]any{{14, stepStatusDone, []byte("x")}, {15, stepStatusDone, []byte("x")}}
	m, _ := staleFixture(t, slot, rows, [][]byte{executorRow(4, 1)}, time.Minute)
	return m
}

// ResetAt gives way to the same newest-turn condition as AtLimit: a rejected frame books nothing.
func TestQuotaResetAtIsNotBookedFromARejectedFrame(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	capturePaneFrame = func(string) string { return quotaLine + idleChrome }
	rows := [][3]any{{14, stepStatusDone, []byte("x")}, {15, stepStatusDone, []byte("x")}, {14, stepStatusDone, []byte("x")}}
	m, _ := staleFixture(t, "slot-reset-lag", rows, [][]byte{executorRow(4, 1)}, time.Minute)
	defer forgetQuota(m.Name)
	if _, _, ok := quotaResetAt(m, false, time.Time{}); ok {
		t.Fatal("a reset was booked from a frame the newest turn rejected")
	}
}

// The conversation's own executor error for the newest turn wins over a banner a lagging pane
// still shows from the turn before.
func TestAtQuotaLimitDefersToANewerExecutorError(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	capturePaneFrame = func(string) string { return quotaLine + idleChrome }
	failed := [][3]any{{14, stepStatusDone, []byte("x")}, {stepTypeError, stepStatusDone, failurePayload(canceledStepFailure)}}
	m, _ := staleFixture(t, "slot-err-wins", failed, [][]byte{executorRow(4, 1)}, time.Minute)
	defer forgetQuota(m.Name)
	if _, at := atQuotaLimit(m); at {
		t.Fatal("an older banner overrode the newest turn's executor error")
	}
}

// The run outcome and its end position are one read: an interrupted newest run is not a success.
func TestLastRunCompletedReadsOneRow(t *testing.T) {
	rows := [][3]any{{14, stepStatusDone, []byte("x")}, {15, stepStatusDone, []byte("x")}}
	m, _ := staleFixture(t, "slot-onerow", rows, [][]byte{executorRow(4, 1), executorRow(2, 1)}, time.Minute)
	if lastRunCompleted(m, sids.Read(session.UUID(m.Dir, m.Name)), -1) {
		t.Fatal("an older success was mixed with a newer interrupted run")
	}
}

// The same for a failure only the Stop hook reports (no error step in the conversation).
func TestAtQuotaLimitDefersToAStopHookFailure(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	capturePaneFrame = func(string) string { return quotaLine + idleChrome }
	m, sid := hookFixture(t, "quota-hook-failure")
	defer forgetQuota(m.Name)
	conv := "conv-quota-hook"
	sids.Write(sid, conv)
	mkConvDBWithTurns(t, conv, [][3]any{
		{stepTypeUser, stepStatusDone, []byte("first")},
		{15, stepStatusDone, []byte("answer")},
		{stepTypeUser, stepStatusDone, []byte("next")},
		{21, stepStatusDone, []byte("tool succeeded")},
	}, [][]byte{executorRow(4, 3)})
	status.Persist(sid, "working")
	if _, at := atQuotaLimit(m); !at {
		t.Fatal("control: an ended turn with the banner was not read")
	}
	recordGen(m.Name, "Stop", hookInput{ConversationID: conv, FullyIdle: ptr(true), TerminationReason: "error", Error: canceledStepFailure}, time.Now())
	if _, at := atQuotaLimit(m); at {
		t.Fatal("a Stop-hook failure of the newest turn was overridden by an older banner")
	}
	if _, _, ok := quotaResetAt(m, false, time.Time{}); ok {
		t.Fatal("a reset was booked from it")
	}
	// ...and the same failure must not count as a successful later turn that cancels a booking.
	if ranTurnSince(m, time.Now().Add(-time.Hour)) {
		t.Fatal("a Stop-hook failure cancelled the existing booking")
	}
}

// An error step main does not recognise as a failure (a quota refusal recorded as an error step)
// leaves the banner in charge: the limit is read and a reset booked.
func TestAtQuotaLimitKeepsTheBannerForAQuotaErrorStep(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	capturePaneFrame = func(string) string { return quotaLine + idleChrome }
	rows := [][3]any{{14, stepStatusDone, []byte("x")}, {stepTypeError, stepStatusDone, failurePayload("RESOURCE_EXHAUSTED: Individual quota reached. Resets in 1h39m46s.")}}
	m, _ := staleFixture(t, "slot-quota-errstep", rows, [][]byte{executorRow(4, 1)}, time.Minute)
	defer forgetQuota(m.Name)
	if _, at := atQuotaLimit(m); !at {
		t.Fatal("a quota error step hid the banner")
	}
	if _, _, ok := quotaResetAt(m, false, time.Time{}); !ok {
		t.Fatal("no reset booked for it")
	}
}

// realQuotaFrame is the tail of a real agy Terminal pane that a quota refusal ended, the banner
// wrapped at the pane's width with the "Error ID" line agy draws under it (the ID is made up).
const realQuotaFrame = "● Ran (grep -rn \"requestState\\|inputResponses\" /home/dev/repos/agent-fleet/workspace/ || true)\n" +
	"● Explored 1 file (relay_elicit.go) (ctrl+o to expand)\n" +
	"\n" +
	"⚠  Individual quota reached. Please upgrade your subscription to increase your limits. Resets in\n" +
	"90h39m41s.\n" +
	"Error ID: 0f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0-88\n" +
	"\n" +
	"────────────────────────────────────────────────────────────────────────────────\n" +
	">\n" +
	"────────────────────────────────────────────────────────────────────────────────\n" +
	"? for shortcuts                                                         auto · Gemini 4 Carbon · medium\n"

// The banner with its Error ID line is a refusal, and the countdown reads through any wrap of it.
func TestQuotaBannerWithErrorID(t *testing.T) {
	const id = "Error ID: 0f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0-88"
	want := 90*time.Hour + 39*time.Minute + 41*time.Second
	for _, tc := range []struct {
		name, frame string
		ok          bool
	}{
		{"real frame", realQuotaFrame, true},
		{"width 40, the ID wrapped too",
			"Individual quota reached. Please upgrade\nyour subscription to increase your limi\nts. Resets in 90h39m41s.\nError ID: 0f1e2d3c-4b5a-4968-8776-a5b4c\n3d2e1f0-88" + idleChrome, true},
		{"no period before the ID",
			"Individual quota reached. Resets in 90h39m41s\n" + id + idleChrome, true},
		{"a reply below the ID",
			"Individual quota reached. Resets in 90h39m41s.\n" + id + "\nDone." + idleChrome, false},
		{"an ID that is not hex",
			"Individual quota reached. Resets in 90h39m41s.\nError ID: see the log" + idleChrome, false},
	} {
		text, ok := quotaBannerInFrame(tc.frame)
		if ok != tc.ok {
			t.Errorf("%s: detected %v want %v (text %q)", tc.name, ok, tc.ok, text)
			continue
		}
		if !ok {
			continue
		}
		if d, ok := quotaResetIn(text); !ok || d != want {
			t.Errorf("%s: reset %v ok=%v, want %v", tc.name, d, ok, want)
		}
	}
}

// noticeQuotaFrame is the tail of a real agy 1.5.20 pane relaunched with --conversation after a
// stop: the refusal of the turn before, then the dismissable notice agy draws above the composer
// (the ID is made up).
const noticeQuotaFrame = "  > Live check (agy quota refusal in a queue run). Reply with a token only.\n" +
	"  Use no tools and make no changes.\n" +
	"⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 81h5m42s.\n" +
	"Error ID: 0f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0-1\n" +
	"\n" +
	"\n" +
	" ┃ Gemini 4 Carbon now available!\n" +
	" ┃ Both Carbon and Argon are now included as part of the entire Gemini entitlement, so you can use them for\n" +
	" ┃ much longer.\n" +
	" ┃ esc to dismiss\n" +
	"─────────────────────────────────────────────────────────────────────────────────────────────────────────────\n" +
	"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)\n" +
	"─────────────────────────────────────────────────────────────────────────────────────────────────────────────\n" +
	"? for shortcuts                                                                 auto · Gemini 3.8 Flash · low\n" +
	"\n\n\n"

// A dismissable notice above the composer is not transcript content: the refusal above it is still
// the newest turn's outcome. A bar block that is not such a notice, a reply, or a notice that
// touches the line above it still hides it.
func TestQuotaBannerUnderADismissableNotice(t *testing.T) {
	const banner = "Individual quota reached. Resets in 81h5m42s.\nError ID: 0f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0-1\n"
	const notice = " ┃ Gemini 4 Carbon now available!\n ┃ esc to dismiss\n"
	for _, tc := range []struct {
		name, frame string
		ok          bool
	}{
		{"real frame", noticeQuotaFrame, true},
		{"two notices", banner + "\n" + notice + "\n" + notice + idleChrome, true},
		{"a notice touching the banner", banner + notice + idleChrome, false},
		{"a bar reply set off from the notice", banner + "\n ┃ Done.\n\n" + notice + idleChrome, false},
		{"a reply between the banner and the notice", banner + "Done.\n\n" + notice + idleChrome, false},
		{"a bar block that is not dismissable", banner + " ┃ quoted text\n ┃ more\n" + idleChrome, false},
		{"a prompt echo between the banner and the notice", banner + "> next prompt\n\n" + notice + idleChrome, false},
	} {
		text, ok := quotaBannerInFrame(tc.frame)
		if ok != tc.ok {
			t.Errorf("%s: detected %v want %v (text %q)", tc.name, ok, tc.ok, text)
			continue
		}
		if !ok {
			continue
		}
		if d, ok := quotaResetIn(text); !ok || d != 81*time.Hour+5*time.Minute+42*time.Second {
			t.Errorf("%s: reset %v ok=%v", tc.name, d, ok)
		}
	}
}

// A reply drawn with the notice's bar just above it is skipped with the notice, so the frame alone
// cannot tell it from the notice: the banner it reaches counts only when the conversation's newest
// step is that same refusal. A banner with no notice under it is not asked about.
func TestQuotaBannerUnderANoticeNeedsTheRefusalStep(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	const banner = "Individual quota reached. Resets in 81h5m42s.\n"
	underNotice := banner + "\n ┃ Done.\n ┃ Gemini 4 Carbon now available!\n ┃ esc to dismiss\n" + idleChrome
	if _, doubtful, ok := quotaBannerSeen(underNotice); !ok || !doubtful {
		t.Fatalf("control: the frame alone reads ok=%v doubtful=%v", ok, doubtful)
	}
	const user, model = 14, 15
	refusal := func(msg string) [3]any {
		return [3]any{stepTypeError, stepStatusDone, failurePayload("RESOURCE_EXHAUSTED (code 429): " + msg)}
	}
	refused := refusal("Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 81h5m42s.")
	for _, tc := range []struct {
		name  string
		rows  [][3]any
		turns [][]byte
		frame string
		want  bool
	}{
		{"the refusal is the newest step, run unfinished", [][3]any{{user, stepStatusDone, []byte("x")}, refused}, [][]byte{executorRow(1, 1)}, underNotice, true},
		{"the refusal is the newest step, run completed", [][3]any{{user, stepStatusDone, []byte("x")}, refused}, [][]byte{executorRow(4, 1)}, underNotice, true},
		{"a reply after the refusal, completed", [][3]any{{user, stepStatusDone, []byte("x")}, refused, {user, stepStatusDone, []byte("x")}, {model, stepStatusDone, []byte("Done.")}}, [][]byte{executorRow(1, 1), executorRow(4, 3)}, underNotice, false},
		{"a reply after the refusal, cancelled by Esc", [][3]any{{user, stepStatusDone, []byte("x")}, refused, {user, stepStatusDone, []byte("x")}, {model, stepStatusDone, []byte("Done.")}}, [][]byte{executorRow(1, 1), executorRow(2, 3)}, underNotice, false},
		{"an older refusal with another countdown", [][3]any{{user, stepStatusDone, []byte("x")}, refusal("Individual quota reached. Resets in 81h5m4s.")}, [][]byte{executorRow(1, 1)}, underNotice, false},
		{"another error step", [][3]any{{user, stepStatusDone, []byte("x")}, refusal("invalid tool call")}, [][]byte{executorRow(1, 1)}, underNotice, false},
		{"no notice, a completed reply", [][3]any{{user, stepStatusDone, []byte("x")}, {model, stepStatusDone, []byte("x")}}, [][]byte{executorRow(4, 1)}, banner + idleChrome, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := staleFixture(t, "slot-notice", tc.rows, tc.turns, time.Minute)
			defer forgetQuota(m.Name)
			capturePaneFrame = func(string) string { return tc.frame }
			_, at := atQuotaLimit(m)
			_, _, booked := quotaResetAt(m, false, time.Time{})
			if at != tc.want || booked != tc.want {
				t.Errorf("at limit %v, booked %v, want %v", at, booked, tc.want)
			}
		})
	}
	// A conversation that cannot be read, or none at all: when in doubt, the banner is not read.
	t.Run("unreadable conversation", func(t *testing.T) {
		m, _ := staleFixture(t, "slot-notice-bad", [][3]any{{user, stepStatusDone, []byte("x")}, refused}, [][]byte{executorRow(1, 1)}, time.Minute)
		conv := sids.Read(session.UUID(m.Dir, m.Name))
		if err := os.WriteFile(conversationDBPath(conv), []byte("not a database"), 0o600); err != nil {
			t.Fatal(err)
		}
		defer forgetQuota(m.Name)
		capturePaneFrame = func(string) string { return underNotice }
		_, at := atQuotaLimit(m)
		_, _, booked := quotaResetAt(m, false, time.Time{})
		if at || booked {
			t.Errorf("at limit %v, booked %v from an unreadable conversation", at, booked)
		}
	})
	if bannerRecorded(session.Meta{Dir: "/home/dev/repos/proj", Name: "slot-notice-none"}, banner) {
		t.Error("a session with no conversation read as refused")
	}
}

// A stopped session is at its limit only while the conversation's newest step is the refusal; an
// agy build that records no such step, another error and a missing conversation answer false.
func TestStoppedAtQuotaLimitReadsTheRefusalStep(t *testing.T) {
	user := [3]any{stepTypeUser, stepStatusDone, []byte("x")}
	reply := [3]any{15, stepStatusDone, []byte("Individual quota reached. Resets in 1h.")}
	refused := [3]any{stepTypeError, stepStatusDone, failurePayload("RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 1h39m46s.")}
	other := [3]any{stepTypeError, stepStatusDone, failurePayload("invalid tool call")}
	for _, tc := range []struct {
		name string
		rows [][3]any
		want bool
	}{
		{"refusal newest", [][3]any{user, refused}, true},
		{"input after the refusal", [][3]any{user, refused, user}, false},
		{"reply quoting the phrase", [][3]any{user, reply}, false},
		{"another error", [][3]any{user, other}, false},
	} {
		m, _ := staleFixture(t, "slot-stopped", tc.rows, nil, time.Minute)
		if _, got := stoppedAtQuotaLimit(m); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	if _, got := stoppedAtQuotaLimit(session.Meta{Dir: "/home/dev/repos/proj", Name: "slot-stopped-none"}); got {
		t.Error("a session with no conversation read as refused")
	}
}

// A prompt that quotes the whole banner is drawn as its echo, indented under the ">" line. Ended with
// no reply below it, the echo is the newest line on screen, so the conversation decides; a real
// banner stands at the left edge and needs no such record.
func TestQuotaBannerInAPromptEchoNeedsTheRefusalStep(t *testing.T) {
	old := capturePaneFrame
	defer func() { capturePaneFrame = old }()
	const real = "⚠ " + quotaLine + "\n"
	user := [3]any{stepTypeUser, stepStatusDone, []byte("x")}
	refused := [3]any{stepTypeError, stepStatusDone, failurePayload("RESOURCE_EXHAUSTED (code 429): " + quotaLine)}
	long := strings.Repeat("  more of the paste\n", quotaBannerLines+2)
	for _, tc := range []struct {
		name, frame string
		newest      [3]any
		want        bool
	}{
		{"echo of a prompt that quotes the banner", "● Done.\n\n  > What is this?\n  " + quotaLine + idleChrome, user, false},
		{"the quote wrapped, with its Error ID", "> What is this?\n  Individual quota reached. Please upgrade your subscription to\n  increase your limits. Resets in 1h39m46s.\n  Error ID: 0f1e2d3c-1" + idleChrome, user, false},
		{"the echo has blank lines", "> What is this?\n\n  " + quotaLine + idleChrome, user, false},
		{"the echo's first line is far above", "● Done.\n> What is this?\n" + long + "  " + real + idleChrome, user, false},
		{"the echo's first line is off screen", long + "  " + real + idleChrome, user, false},
		{"an indented banner the conversation records", "> go on\n  " + quotaLine + idleChrome, refused, true},
		{"a real banner right under a multi-line echo", "  > Reply with a token.\n  Use no tools.\n" + real + idleChrome, user, true},
		{"an indented banner under a reply", "> go on\n● Ran ls\n  " + real + idleChrome, user, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := [][3]any{{stepTypeUser, stepStatusDone, []byte("x")}, tc.newest}
			m, _ := staleFixture(t, "slot-echo", rows, [][]byte{executorRow(2, 1)}, time.Minute)
			defer forgetQuota(m.Name)
			capturePaneFrame = func(string) string { return tc.frame }
			if _, ok := quotaBannerInFrame(tc.frame); !ok {
				t.Fatal("control: the frame alone does not show the banner")
			}
			_, at := atQuotaLimit(m)
			_, _, booked := quotaResetAt(m, false, time.Time{})
			if at != tc.want || booked != tc.want {
				t.Errorf("at limit %v, booked %v, want %v", at, booked, tc.want)
			}
		})
	}
}

// refusalID follows the request, not the steps agy appends after the refusal, and a later request
// refused with the very same countdown counts from its own sighting.
func TestRefusalIDFollowsTheRequest(t *testing.T) {
	old, oldNow := capturePaneFrame, quotaNow
	defer func() { capturePaneFrame, quotaNow = old, oldNow }()
	capturePaneFrame = func(string) string { return quotaLine + idleChrome }
	t0 := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	quotaNow = func() time.Time { return t0 }
	step := func(kind int) [3]any { return [3]any{kind, stepStatusDone, []byte("x")} }
	read := func(end int, rows ...[3]any) (string, time.Time) {
		t.Helper()
		m, _ := staleFixture(t, "slot-refusal-id", rows, [][]byte{executorRow(4, end)}, time.Minute)
		id, ok := refusalID(m)
		at, _, booked := quotaResetAt(m, false, time.Time{})
		if !ok || !booked {
			t.Fatalf("refusalID %q ok=%v booked=%v", id, ok, booked)
		}
		return id, at
	}
	defer forgetQuota("slot-refusal-id")
	id1, at1 := read(1, step(stepTypeUser), step(stepTypeError))
	quotaNow = func() time.Time { return t0.Add(time.Hour) }
	id2, at2 := read(2, step(stepTypeUser), step(stepTypeError), step(98))
	if id2 != id1 || !at2.Equal(at1) {
		t.Errorf("a step after the refusal changed it: %q %v, then %q %v", id1, at1, id2, at2)
	}
	id3, at3 := read(3, step(stepTypeUser), step(stepTypeError), step(stepTypeUser), step(stepTypeError))
	if id3 == id1 || !at3.Equal(at1.Add(time.Hour)) {
		t.Errorf("the next refusal reads %q %v, want another id and its own sighting", id3, at3)
	}
	if id, ok := refusalID(session.Meta{Dir: "/home/dev/repos/proj", Name: "slot-refusal-none"}); ok {
		t.Errorf("a session with no conversation named refusal %q", id)
	}
	if (agentImpl{}).UsageLimitTraits().RefusalID == nil {
		t.Error("RefusalID is not wired")
	}
}
