package main

// ADR 0148 decision 1, the CP's two ingest paths: the reaper's snapshot and the chip post's
// `limits` envelope feed the board and the history through one parser, a post without the block
// feeds the current value only, and the reset notification keeps its own legacy fields.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	ingGenA = "2026-10-12T08:00:00Z"
	ingGenB = "2026-10-12T11:30:00.000000000Z"
)

// ingestEnv is the chip post and the reaper read against one store, board on.
type ingestEnv struct {
	t  *testing.T
	st *store.SQL
	f  *limitFixture
	mv store.MembershipView
	a  notificationAPI
}

func newIngestEnv(t *testing.T, st *store.SQL) *ingestEnv {
	f := newLimitFixture(t, st, "alice")
	return &ingestEnv{t: t, st: st, f: f, mv: f.members["alice"],
		a: notificationAPI{store: st, limits: st, now: func() time.Time { return limitNow }}}
}

// post sends body to the real handler and returns its status.
func (e *ingestEnv) post(body string) int {
	e.t.Helper()
	w := httptest.NewRecorder()
	e.a.observeUsage(w, httptest.NewRequest("POST", "/", bytes.NewBufferString(body)), store.Identity{}, e.mv)
	return w.Code
}

func (e *ingestEnv) must(body string) {
	e.t.Helper()
	if c := e.post(body); c != 204 {
		e.t.Fatalf("status %d for %s", c, body)
	}
}

func (e *ingestEnv) runs(kind string) []store.LimitRun {
	e.t.Helper()
	h, err := e.st.ListLimitHistory(context.Background(), store.LimitHistoryQuery{MembershipID: e.mv.MembershipID, Kind: kind,
		From: "2026-10-01T00:00:00Z", To: "2026-10-13T00:00:00Z"})
	if err != nil {
		e.t.Fatal(err)
	}
	return h.Runs
}

func (e *ingestEnv) current(kind string) []store.LimitObservation {
	e.t.Helper()
	all, err := e.st.ListLimitObservations(context.Background(), []string{e.mv.MembershipID})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []store.LimitObservation
	for _, o := range all {
		if o.Kind == kind {
			out = append(out, o)
		}
	}
	return out
}

// ep is the 16-hex epoch the Agent would send for a named account (the CP refuses any other form).
func ep(name string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(name)))[:16] }

func envelope(kind, epoch, since string, units ...string) string {
	epoch = ep(epoch)
	body := ""
	for i, u := range units {
		if i > 0 {
			body += ","
		}
		body += u
	}
	return fmt.Sprintf(`{"v":1,"kinds":{%q:{"epoch":%q,"epochSince":%q,"units":[%s]}}}`, kind, epoch, since, body)
}

func unitJSON(unit string, pct float64, reset string, mins int, observed string, extra string) string {
	return fmt.Sprintf(`{"unit":%q,"usedPct":%v,"resetsAt":%q,"windowMins":%d,"observedAt":%q%s}`, unit, pct, reset, mins, observed, extra)
}

// The same units reach the history by either path, and a post without the block reaches only the
// current value.
func TestLimitHistoryIngestPaths(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newIngestEnv(t, st)
		reset := "2026-10-12T14:00:00Z"
		// 1. A chip post carrying the envelope: current value and history, source "browser".
		env1 := envelope("claude", "e1", ingGenA, unitJSON("5h", 40, reset, 300, "2026-10-12T11:10:00Z", ""))
		e.must(fmt.Sprintf(`{"source":"claude","limits":%s}`, env1))
		if got := e.current("claude"); len(got) != 1 || got[0].Source != "browser" || got[0].UsedPct != 40 {
			t.Fatalf("current = %+v", got)
		}
		runs := e.runs("claude")
		if len(runs) != 1 || runs[0].UsedPct != 40 || runs[0].Epoch != ep("e1") || runs[0].FirstObservedAt != "2026-10-12T11:10:00Z" {
			t.Fatalf("runs = %+v, want one run at 11:10", runs)
		}
		// 2. The reaper's read of the same account, a later value: the same series, a new run.
		e.f.observe(t, "alice", envelope("claude", "e1", ingGenA, unitJSON("5h", 45, reset, 300, "2026-10-12T11:40:00Z", "")))
		runs = e.runs("claude")
		if len(runs) != 2 || runs[1].UsedPct != 45 || runs[0].WindowID != runs[1].WindowID {
			t.Fatalf("after the reaper: %+v, want 2 runs in one window", runs)
		}
		// 3. An older Console (no block): the current value follows, the history does not.
		e.must(`{"source":"claude","limitEpoch":"8b5cc4df7eec7d32","limitEpochSince":"` + ingGenA + `","windows":[{"windowKey":"5h","percent":50,"resetsAt":"` + reset +
			`","observedAt":"2026-10-12T11:50:00Z"}]}`)
		if got := e.current("claude"); len(got) != 1 || got[0].UsedPct != 50 {
			t.Fatalf("an older Console's value did not reach the board: %+v", got)
		}
		if n := len(e.runs("claude")); n != 2 {
			t.Fatalf("a post without the limits block fed the history: %d runs", n)
		}
		// 4. The post speaks for its own source only: another kind inside the envelope is ignored.
		e.must(fmt.Sprintf(`{"source":"claude","limits":%s}`,
			envelope("codex", "e9", ingGenA, unitJSON("5h", 70, reset, 300, "2026-10-12T11:55:00Z", ""))))
		if n := len(e.current("codex")) + len(e.runs("codex")); n != 0 {
			t.Fatalf("a claude post wrote codex rows: %d", n)
		}
	})
}

// resetApprox rides the envelope on both paths and reaches the stored run.
func TestLimitHistoryIngestKeepsResetApprox(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newIngestEnv(t, st)
		reset := "2026-10-19T09:00:00Z"
		e.must(fmt.Sprintf(`{"source":"agy","limits":%s}`, envelope("agy", "g1", ingGenA,
			unitJSON("gemini:7d", 30, reset, 10080, "2026-10-12T11:00:00Z", `,"resetApprox":true`))))
		runs := e.runs("agy")
		if len(runs) != 1 || !runs[0].ResetApprox {
			t.Fatalf("browser path: %+v", runs)
		}
		// The reaper delivers the same window with an exact reset a minute off: same window, exact now.
		e.f.observe(t, "alice", envelope("agy", "g1", ingGenA,
			unitJSON("gemini:7d", 30, "2026-10-19T09:01:00Z", 10080, "2026-10-12T11:30:00Z", "")))
		runs = e.runs("agy")
		if len(runs) != 1 || runs[0].ResetApprox || runs[0].WindowReset != "2026-10-19T09:01:00Z" || runs[0].LastObservedAt != "2026-10-12T11:30:00Z" {
			t.Fatalf("reaper path: %+v, want one run, exact reset, extended to 11:30", runs)
		}
	})
}

// muse and agy join the post; other kinds are still refused, and agy's units are the fixed table.
func TestLimitHistoryIngestSourcesAndAgyUnits(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newIngestEnv(t, st)
		if c := e.post(`{"source":"copilot","limits":` + envelope("copilot", "e", ingGenA) + `}`); c != 400 {
			t.Fatalf("copilot source = %d, want 400", c)
		}
		if c := e.post(`{"source":"cursor"}`); c != 400 {
			t.Fatalf("unknown source = %d, want 400", c)
		}
		reset := "2026-10-12T14:00:00Z"
		e.must(fmt.Sprintf(`{"source":"muse","limits":%s}`, envelope("muse", "m1", ingGenA,
			unitJSON("window", 10, reset, 300, "2026-10-12T11:00:00Z", ""),
			unitJSON("weekly", 5, "2026-10-17T00:00:00Z", 10080, "2026-10-12T11:00:00Z", ""))))
		if n := len(e.runs("muse")); n != 2 {
			t.Fatalf("muse runs = %d, want 2", n)
		}
		e.must(fmt.Sprintf(`{"source":"agy","limits":%s}`, envelope("agy", "a1", ingGenA,
			unitJSON("gemini:5h", 20, reset, 300, "2026-10-12T11:00:00Z", `,"resetApprox":true`),
			unitJSON("claude_gpt:7d", 8, "2026-10-17T00:00:00Z", 10080, "2026-10-12T11:00:00Z", ""),
			unitJSON("argon:7d", 3, "2026-10-17T00:00:00Z", 10080, "2026-10-12T11:00:00Z", ""),
			unitJSON("unknown:5h", 1, reset, 300, "2026-10-12T11:00:00Z", ""),
			unitJSON("gemini:1h", 1, reset, 60, "2026-10-12T11:00:00Z", ""))))
		units := map[string]bool{}
		for _, r := range e.runs("agy") {
			units[r.Unit] = true
		}
		if len(units) != 3 || !units["gemini:5h"] || !units["claude_gpt:7d"] || !units["argon:7d"] {
			t.Fatalf("agy units = %v, want only the three in the fixed table", units)
		}
		// muse and agy have no reset notification.
		if n, _ := st.ListNotifications(context.Background(), e.mv.MembershipID, "", 50); len(n) != 0 {
			t.Fatalf("a muse/agy post reached the notification: %+v", n)
		}
	})
}

// An epoch-only envelope is accepted, clears the previous account's current values, keeps the
// history, and never reaches the reset notification.
func TestLimitHistoryIngestEpochOnly(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newIngestEnv(t, st)
		reset := "2026-10-12T14:00:00Z"
		e.must(fmt.Sprintf(`{"source":"claude","limitEpoch":"ca978112ca1bbdca","limitEpochSince":%q,"windows":[{"windowKey":"5h","percent":95,"resetsAt":%q,"observedAt":"2026-10-12T11:50:00Z"}],"limits":%s}`,
			ingGenA, reset, envelope("claude", "a", ingGenA, unitJSON("5h", 95, reset, 300, "2026-10-12T11:50:00Z", ""))))
		if len(e.current("claude")) != 1 || len(e.runs("claude")) != 1 {
			t.Fatal("account a was not recorded")
		}
		armedBefore, _, _ := st.GetUsageNotificationState(context.Background(), e.mv.MembershipID, "claude", "5h")
		// Signing in to b: the Agent can name it, nothing of it is observed yet.
		e.must(fmt.Sprintf(`{"source":"claude","limits":%s}`, envelope("claude", "b", ingGenB)))
		if got := e.current("claude"); len(got) != 0 {
			t.Fatalf("account a's values survived the switch: %+v", got)
		}
		if n := len(e.runs("claude")); n != 1 {
			t.Fatalf("the switch changed the history: %d runs", n)
		}
		if armedAfter, _, _ := st.GetUsageNotificationState(context.Background(), e.mv.MembershipID, "claude", "5h"); armedAfter != armedBefore {
			t.Fatalf("an epoch-only post reached the notification: %+v -> %+v", armedBefore, armedAfter)
		}
		// A late report of account a (its generation is older) is refused whole.
		e.must(fmt.Sprintf(`{"source":"claude","limits":%s}`, envelope("claude", "a", ingGenA,
			unitJSON("5h", 99, reset, 300, "2026-10-12T11:58:00Z", ""))))
		if len(e.current("claude")) != 0 || len(e.runs("claude")) != 1 {
			t.Fatal("a late report of the previous generation came back")
		}
	})
}

// Compatibility: B is accepted through `limits` first (the board's floor moves to B's generation
// and B's history starts), and only then B's chip posts its legacy stamp together with the
// envelope; B's reset notification still arms and fires.
func TestLimitHistoryIngestLegacyNotificationStillArms(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newIngestEnv(t, st)
		reset := "2026-10-12T14:00:00Z"
		unitB := unitJSON("5h", 30, reset, 300, "2026-10-12T11:40:00Z", "")
		e.must(fmt.Sprintf(`{"source":"claude","limits":%s}`, envelope("claude", "b", ingGenB, unitB)))
		// The envelope alone has already done the board's and the history's work for B.
		if got := e.current("claude"); len(got) != 1 || got[0].Epoch != ep("b") || got[0].UsedPct != 30 {
			t.Fatalf("after the envelope: board = %+v", got)
		}
		if runs := e.runs("claude"); len(runs) != 1 || runs[0].Epoch != ep("b") {
			t.Fatalf("after the envelope: history = %+v", runs)
		}
		if _, found, _ := st.GetUsageNotificationState(context.Background(), e.mv.MembershipID, "claude", "5h"); found {
			t.Fatal("the envelope alone touched the notification state")
		}
		// B's chip then posts the legacy stamp with the same envelope.
		unitB95 := unitJSON("5h", 95, reset, 300, "2026-10-12T11:55:00Z", "")
		e.must(fmt.Sprintf(`{"source":"claude","limitEpoch":%q,"limitEpochSince":%q,"windows":[{"windowKey":"5h","percent":95,"resetsAt":%q,"observedAt":"2026-10-12T11:55:00Z"}],"limits":%s}`,
			ep("b"), ingGenB, reset, envelope("claude", "b", ingGenB, unitB95)))
		if ns, found, _ := st.GetUsageNotificationState(context.Background(), e.mv.MembershipID, "claude", "5h"); !found || ns.Armed != 1 {
			t.Fatalf("b's notification did not arm: %+v found=%v", ns, found)
		}
		// An epoch-only envelope for the same generation changes nothing about it.
		e.must(fmt.Sprintf(`{"source":"claude","limits":%s}`, envelope("claude", "b", ingGenB)))
		if ns, _, _ := st.GetUsageNotificationState(context.Background(), e.mv.MembershipID, "claude", "5h"); ns.Armed != 1 {
			t.Fatalf("an epoch-only post disarmed the notification: %+v", ns)
		}
		// The window then resets: the legacy path fires exactly once.
		unitReset := unitJSON("5h", 2, "2026-10-12T19:00:00Z", 300, "2026-10-12T11:59:00Z", "")
		e.must(fmt.Sprintf(`{"source":"claude","limitEpoch":%q,"limitEpochSince":%q,"windows":[{"windowKey":"5h","percent":2,"resetsAt":"2026-10-12T19:00:00Z","observedAt":"2026-10-12T11:59:00Z"}],"limits":%s}`,
			ep("b"), ingGenB, envelope("claude", "b", ingGenB, unitReset)))
		if n, _ := st.ListNotifications(context.Background(), e.mv.MembershipID, "", 50); len(n) != 1 || n[0].Kind != "usage-reset" {
			t.Fatalf("notifications = %+v, want one usage-reset", n)
		}
	})
}

// The notification takes only a response whose legacy windows belong to the envelope's login: a
// chip that stamped account A and was switched to B before it posted must not arm A's reset, with
// the board off (where B's envelope moves no floor) or on. An envelope that does not parse (an
// unknown version) leaves the legacy input usable.
func TestLimitHistoryIngestNotificationNeedsTheEnvelopesLogin(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newIngestEnv(t, st)
		if err := st.SetLimitBoardEnabled(context.Background(), e.f.tenant.ID, false, "t"); err != nil {
			t.Fatal(err)
		}
		reset := "2026-10-12T14:00:00Z"
		legacyA := func(env string) string {
			return fmt.Sprintf(`{"source":"claude","limitEpoch":%q,"limitEpochSince":%q,"windows":[{"windowKey":"5h","percent":95,"resetsAt":%q,"observedAt":"2026-10-12T11:55:00Z"}]%s}`,
				ep("a"), ingGenA, reset, env)
		}
		armed := func() bool {
			ns, found, _ := st.GetUsageNotificationState(context.Background(), e.mv.MembershipID, "claude", "5h")
			return found && ns.Armed == 1
		}
		// A's windows beside B's empty (epoch-only) envelope.
		e.must(legacyA(`,"limits":` + envelope("claude", "b", ingGenB)))
		if _, found, _ := st.GetUsageNotificationState(context.Background(), e.mv.MembershipID, "claude", "5h"); found {
			t.Fatal("A's windows beside B's epoch-only envelope reached the notification")
		}
		// A's windows beside an envelope of another login that does carry a unit.
		e.must(legacyA(`,"limits":` + envelope("claude", "b", ingGenB, unitJSON("5h", 10, reset, 300, "2026-10-12T11:56:00Z", ""))))
		if _, found, _ := st.GetUsageNotificationState(context.Background(), e.mv.MembershipID, "claude", "5h"); found {
			t.Fatal("A's windows beside B's envelope reached the notification")
		}
		// An unknown version is not an envelope: the legacy input is used as before.
		e.must(legacyA(`,"limits":{"v":2,"kinds":{}}`))
		if !armed() {
			t.Fatal("an unknown-version envelope took the legacy notification input away")
		}
	})
}

// With the board off nothing moves the notification's floor, so the envelope is the only thing
// that can say which login a legacy stamp belongs to. A stamp must match the envelope's epoch AND
// generation: the same account signed in again is a newer login than the one the stamp may still
// describe, and a response with no stamp (one of its windows predates the login, so the Agent
// left the stamp off) must not arm the window it does carry.
func TestLimitHistoryIngestNotificationNeedsTheStampToMatchTheEnvelope(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newIngestEnv(t, st)
		if err := st.SetLimitBoardEnabled(context.Background(), e.f.tenant.ID, false, "t"); err != nil {
			t.Fatal(err)
		}
		reset := "2026-10-12T14:00:00Z"
		envB := envelope("claude", "b", ingGenB, unitJSON("5h", 10, reset, 300, "2026-10-12T11:56:00Z", ""))
		window := `"windows":[{"windowKey":"7d","percent":95,"resetsAt":"2026-10-15T00:00:00Z","observedAt":"2026-10-12T11:55:00Z"}]`
		state := func() bool {
			_, found, _ := st.GetUsageNotificationState(context.Background(), e.mv.MembershipID, "claude", "7d")
			return found
		}
		// B's 5h envelope beside an unstamped A 7d window.
		e.must(`{"source":"claude",` + window + `,"limits":` + envB + `}`)
		if state() {
			t.Fatal("an unstamped window beside a valid envelope reached the notification")
		}
		// The same epoch, a different (older) generation: the account signed in again since.
		e.must(fmt.Sprintf(`{"source":"claude","limitEpoch":%q,"limitEpochSince":%q,%s,"limits":%s}`, ep("b"), ingGenA, window, envB))
		if state() {
			t.Fatal("a stamp of an older generation of the same epoch reached the notification")
		}
		// The stamp that matches (epoch and generation) goes through.
		e.must(fmt.Sprintf(`{"source":"claude","limitEpoch":%q,"limitEpochSince":%q,%s,"limits":%s}`, ep("b"), ingGenB, window, envB))
		if !state() {
			t.Fatal("a matching stamp was refused")
		}
	})
}

// An epoch that is not the Agent's 16-hex HMAC form is refused on both paths alike, so a raw
// account identifier never reaches the database: not through the reaper's snapshot, not through a
// chip's envelope, not through the legacy fields.
func TestLimitHistoryIngestRefusesAnEpochOfAnotherForm(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newIngestEnv(t, st)
		reset := "2026-10-12T14:00:00Z"
		unit := unitJSON("5h", 40, reset, 300, "2026-10-12T11:10:00Z", "")
		for name, bad := range map[string]string{
			"empty":        "",
			"an address":   "k1.kami@example.com",
			"too short":    "abc123",
			"upper case":   "ABCDEF0123456789",
			"too long hex": "0123456789abcdef0",
		} {
			raw := fmt.Sprintf(`{"v":1,"kinds":{"claude":{"epoch":%q,"epochSince":%q,"units":[%s]}}}`, bad, ingGenA, unit)
			e.f.observe(t, "alice", raw)
			e.must(fmt.Sprintf(`{"source":"claude","limits":%s}`, raw))
			e.must(fmt.Sprintf(`{"source":"claude","limitEpoch":%q,"limitEpochSince":%q,"windows":[{"windowKey":"5h","percent":95,"resetsAt":%q,"observedAt":"2026-10-12T11:55:00Z"}]}`, bad, ingGenA, reset))
			if len(e.current("claude")) != 0 || len(e.runs("claude")) != 0 {
				t.Fatalf("%s: an epoch of the wrong form was stored", name)
			}
		}
		// The same bytes with a proper epoch are stored by both paths.
		good := fmt.Sprintf(`{"v":1,"kinds":{"claude":{"epoch":%q,"epochSince":%q,"units":[%s]}}}`, ep("a"), ingGenA, unit)
		e.must(fmt.Sprintf(`{"source":"claude","limits":%s}`, good))
		if len(e.current("claude")) != 1 {
			t.Fatal("a proper epoch was refused")
		}
	})
}

// The board switch: a post while the board is off writes nothing, history included.
func TestLimitHistoryIngestBoardOff(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newIngestEnv(t, st)
		if err := st.SetLimitBoardEnabled(context.Background(), e.f.tenant.ID, false, "t"); err != nil {
			t.Fatal(err)
		}
		e.must(fmt.Sprintf(`{"source":"claude","limits":%s}`, envelope("claude", "e1", ingGenA,
			unitJSON("5h", 40, "2026-10-12T14:00:00Z", 300, "2026-10-12T11:10:00Z", ""))))
		if len(e.current("claude")) != 0 || len(e.runs("claude")) != 0 {
			t.Fatal("collected while the board is off")
		}
	})
}
