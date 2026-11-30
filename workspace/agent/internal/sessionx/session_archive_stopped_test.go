package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// archiveStoppedEnv is a home with no tmux: running is decided by the names in the returned set.
func archiveStoppedEnv(t *testing.T) (home string, running map[string]bool) {
	t.Helper()
	home = writebackEnv(t)
	running = map[string]bool{}
	prev := sessionRunningChecked
	sessionRunningChecked = func(m session.Meta) (bool, error) { return running[m.Name], nil }
	t.Cleanup(func() { sessionRunningChecked = prev })
	return home, running
}

func postArchiveStopped(t *testing.T, body string) (int, archiveStoppedAnswer) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/sessions/archive-stopped", strings.NewReader(body))
	w := httptest.NewRecorder()
	HandleArchiveStopped(w, r)
	var out archiveStoppedAnswer
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("answer %s: %v", w.Body, err)
		}
	}
	return w.Code, out
}

func outcomesOf(a archiveStoppedAnswer) map[string]string {
	got := map[string]string{}
	for _, r := range a.Results {
		got[r.Name] = r.Outcome + ":" + r.Reason
	}
	return got
}

func archivedOnDisk(t *testing.T, name string) bool {
	t.Helper()
	m, ok := session.ReadMeta(name)
	return ok && m.Archived
}

// Each session is judged on the Agent: only the stopped, eligible ones are archived, and every
// other one is reported with its reason and left as it was.
func TestArchiveStoppedArchivesOnlyEligibleStoppedSessions(t *testing.T) {
	home, running := archiveStoppedEnv(t)
	write := func(m session.Meta) {
		if m.Dir == "" {
			m.Dir = home
		}
		if m.Kind == "" {
			m.Kind = session.KindClaude
		}
		session.WriteMeta(m)
	}
	write(session.Meta{Name: "stop1", StopAfterTurnAt: time.Now().Format(time.RFC3339)})
	write(session.Meta{Name: "live1"})
	running["live1"] = true
	write(session.Meta{Name: "lock1", Locked: true})
	write(session.Meta{Name: "shell1", Kind: session.KindShell})
	write(session.Meta{Name: "ssm1", Kind: session.KindSSM})
	write(session.Meta{Name: "arch1", Archived: true, ArchivedAt: "2026-01-01T00:00:00Z"})
	write(session.Meta{Name: "move1", Moving: "target1"})
	write(session.Meta{Name: "ask1"})
	if !status.PutCarried(session.UUID(home, "ask1"), status.Carried{Kind: "permission", Permission: "Bash · ls"}, "halt") {
		t.Fatal("carried not stored")
	}
	write(session.Meta{Name: "hand1"})
	if _, err := AddHandoffProposal("hand1", "carry on", "next"); err != nil {
		t.Fatal(err)
	}

	code, out := postArchiveStopped(t, `{"names":["stop1","live1","lock1","shell1","ssm1","arch1","move1","ask1","hand1","gone1","stop1"]}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	want := map[string]string{
		"stop1":  "archived:",
		"live1":  "skipped:live",
		"lock1":  "skipped:locked",
		"shell1": "skipped:terminal",
		"ssm1":   "skipped:terminal",
		"arch1":  "skipped:archived",
		"move1":  "skipped:moving",
		"ask1":   "skipped:needs_member",
		"hand1":  "skipped:needs_member",
		"gone1":  "skipped:not_found",
	}
	if got := outcomesOf(out); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("outcomes = %v\nwant       %v", got, want)
	}
	if len(out.Results) != len(want) || out.Archived != 1 || out.Skipped != 9 || out.Failed != 0 {
		t.Errorf("counts: %d results, archived=%d skipped=%d failed=%d", len(out.Results), out.Archived, out.Skipped, out.Failed)
	}
	m, _ := session.ReadMeta("stop1")
	if !m.Archived || m.ArchivedAt == "" || m.ShelfRevision == "" || m.StopAfterTurnAt != "" {
		t.Errorf("stop1 after the archive: %+v", m)
	}
	for _, n := range []string{"live1", "lock1", "shell1", "ssm1", "move1", "ask1", "hand1"} {
		if archivedOnDisk(t, n) {
			t.Errorf("%s was archived", n)
		}
	}
	if a, _ := session.ReadMeta("arch1"); a.ArchivedAt != "2026-01-01T00:00:00Z" {
		t.Errorf("an archived session's date moved: %q", a.ArchivedAt)
	}
}

// The case the route exists for: a session the member saw stopped in the preview and that was
// resumed before the request arrived is skipped, and stays running and unarchived.
func TestArchiveStoppedSkipsASessionResumedAfterThePreview(t *testing.T) {
	home, running := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "res1", Dir: home, Kind: session.KindClaude, StoppedAt: time.Now().Format(time.RFC3339)})
	running["res1"] = true // resumed after the Console read the list

	_, out := postArchiveStopped(t, `{"names":["res1"]}`)
	if got := outcomesOf(out)["res1"]; got != "skipped:live" {
		t.Fatalf("res1 = %q, want skipped:live", got)
	}
	if archivedOnDisk(t, "res1") {
		t.Fatal("a resumed session was archived")
	}
}

// A start in flight holds the session's gate shared until its process is up: the archive waits
// for it, and when it does not end in time the session is skipped as busy, never archived.
func TestArchiveStoppedSkipsASessionWhoseStartHoldsTheGate(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home, _ := archiveStoppedEnv(t)
	prev := archiveStoppedGateWait
	archiveStoppedGateWait = 50 * time.Millisecond
	t.Cleanup(func() { archiveStoppedGateWait = prev })
	session.WriteMeta(session.Meta{Name: "boot1", Dir: home, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "idle1", Dir: home, Kind: session.KindClaude})

	lease, err := lifegate.Enter(context.Background(), "boot1")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	_, out := postArchiveStopped(t, `{"names":["boot1","idle1"]}`)
	got := outcomesOf(out)
	if got["boot1"] != "skipped:busy" || got["idle1"] != "archived:" {
		t.Fatalf("outcomes = %v, want boot1 skipped:busy and idle1 archived", got)
	}
	if archivedOnDisk(t, "boot1") {
		t.Fatal("a session with a start in flight was archived")
	}
}

// The other order: the archive's mark lands first, and a start that read the session as stopped
// before it is refused at its launch reservation rather than running an archived session.
func TestArchiveStoppedRefusesAStartThatReadTheMetaBefore(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "late1", Dir: home, Kind: session.KindClaude})
	snap, _ := session.ReadMeta("late1")

	if _, out := postArchiveStopped(t, `{"names":["late1"]}`); out.Archived != 1 {
		t.Fatalf("answer = %+v, want late1 archived", out)
	}
	release, ref := reserveLaunch(snap, &snap)
	if ref == nil {
		release()
		t.Fatal("a start that read the session before the archive was let through")
	}
}

// A lock set between the gate's check and the write wins over the archive.
func TestArchiveStoppedHonoursALockSetDuringTheDecision(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "race1", Dir: home, Kind: session.KindClaude})
	setRunning(t, func(m session.Meta) (bool, error) {
		lockOnDisk(t, m.Name) // the member locks it while the archive is deciding
		return false, nil
	})

	_, out := postArchiveStopped(t, `{"names":["race1"]}`)
	if got := outcomesOf(out)["race1"]; got != "skipped:locked" {
		t.Fatalf("race1 = %q, want skipped:locked", got)
	}
	if m := assertLocked(t, "race1"); m.Archived {
		t.Fatal("a session locked during the decision was archived")
	}
}

// Sessions the request's budget did not reach are reported and left alone.
func TestArchiveStoppedReportsWhatTheBudgetDidNotReach(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	prev := archiveStoppedBudget
	archiveStoppedBudget = 0
	t.Cleanup(func() { archiveStoppedBudget = prev })
	session.WriteMeta(session.Meta{Name: "late2", Dir: home, Kind: session.KindClaude})

	_, out := postArchiveStopped(t, `{"names":["late2"]}`)
	if got := outcomesOf(out)["late2"]; got != "skipped:timeout" || out.Skipped != 1 {
		t.Fatalf("answer = %+v, want late2 skipped:timeout", out)
	}
	if archivedOnDisk(t, "late2") {
		t.Fatal("a session past the budget was archived")
	}
}

func TestArchiveStoppedRejectsABadRequest(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "ok1", Dir: home, Kind: session.KindClaude})
	many := make([]string, archiveStoppedMaxNames+1)
	for i := range many {
		many[i] = fmt.Sprintf("%q", fmt.Sprintf("s%d", i))
	}
	for _, body := range []string{
		`{}`,
		`{"names":[]}`,
		`{"names":["ok1","../x"]}`,
		`{"names":[` + strings.Join(many, ",") + `]}`,
		`not json`,
		`{"names":["ok1"]}{"names":["ok2"]}`,
		`{"names":["ok1"]} trailing`,
	} {
		if code, _ := postArchiveStopped(t, body); code != http.StatusBadRequest {
			t.Errorf("%.60s: status %d, want 400", body, code)
		}
	}
	if archivedOnDisk(t, "ok1") {
		t.Error("a refused request archived a session")
	}
	big := `{"names":["ok1"],"pad":"` + strings.Repeat("x", archiveStoppedMaxBody) + `"}`
	if code, _ := postArchiveStopped(t, big); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: status %d, want 413", code)
	}
}

func setRunning(t *testing.T, fn func(session.Meta) (bool, error)) {
	t.Helper()
	prev := sessionRunningChecked
	sessionRunningChecked = fn
	t.Cleanup(func() { sessionRunningChecked = prev })
}

// A tmux that cannot answer is not "no pane": the session is reported failed and left as it was.
func TestArchiveStoppedFailsWhenLivenessCannotBeRead(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "probe1", Dir: home, Kind: session.KindClaude})
	setRunning(t, func(session.Meta) (bool, error) { return false, errors.New("tmux list-sessions: permission denied") })

	_, out := postArchiveStopped(t, `{"names":["probe1"]}`)
	if r := out.Results[0]; r.Outcome != "failed" || !strings.Contains(r.Reason, "permission denied") || out.Failed != 1 {
		t.Fatalf("answer = %+v, want probe1 failed with the tmux error", out)
	}
	if archivedOnDisk(t, "probe1") {
		t.Fatal("a session whose liveness could not be read was archived")
	}
}

// A liveness check that hangs is cut off by the request's budget: what was decided before it
// stays in the answer, and nothing after it is touched.
func TestArchiveStoppedAnswersWithinTheBudgetWhenAProbeHangs(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	prev := archiveStoppedBudget
	archiveStoppedBudget = 300 * time.Millisecond
	t.Cleanup(func() { archiveStoppedBudget = prev })
	for _, n := range []string{"fast1", "hang1", "after1"} {
		session.WriteMeta(session.Meta{Name: n, Dir: home, Kind: session.KindClaude})
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	setRunning(t, func(m session.Meta) (bool, error) {
		if m.Name == "hang1" {
			<-release
		}
		return false, nil
	})

	start := time.Now()
	_, out := postArchiveStopped(t, `{"names":["fast1","hang1","after1"]}`)
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the answer took %v", took)
	}
	got := outcomesOf(out)
	if got["fast1"] != "archived:" || got["hang1"] != "skipped:timeout" || got["after1"] != "skipped:timeout" {
		t.Fatalf("outcomes = %v", got)
	}
	if !archivedOnDisk(t, "fast1") || archivedOnDisk(t, "hang1") || archivedOnDisk(t, "after1") {
		t.Fatal("the shelf does not match the answer")
	}
}

// A question the session stopped on before any list noticed is carried first, and the session is
// left listed with it.
func TestArchiveStoppedKeepsAQuestionThatWasNotCarriedYet(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "q1", Dir: home, Kind: session.KindClaude})
	sid := session.UUID(home, "q1")
	status.WritePendingQuestion(sid, json.RawMessage(`[{"question":"Which one?","options":[{"label":"A"}]}]`))

	_, out := postArchiveStopped(t, `{"names":["q1"]}`)
	if got := outcomesOf(out)["q1"]; got != "skipped:needs_member" {
		t.Fatalf("q1 = %q, want skipped:needs_member", got)
	}
	if archivedOnDisk(t, "q1") {
		t.Fatal("a session holding a question was archived")
	}
	if _, pending := status.ReadPendingQuestion(sid); !pending {
		t.Fatal("the question is gone")
	}
}

// A handoff file that cannot be read is taken for a pending handoff, not for none.
func TestArchiveStoppedKeepsASessionWhoseHandoffCannotBeRead(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "ho1", Dir: home, Kind: session.KindClaude})
	path := HandoffProposalPath("ho1")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil { // a directory where the file belongs: unreadable
		t.Fatal(err)
	}

	_, out := postArchiveStopped(t, `{"names":["ho1"]}`)
	if got := outcomesOf(out)["ho1"]; got != "skipped:needs_member" {
		t.Fatalf("ho1 = %q, want skipped:needs_member", got)
	}
}

// A shelf write that fails reports that session failed and leaves it as it was; the batch goes on.
func TestArchiveStoppedReportsAFailedShelfWrite(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	arm := time.Now().Format(time.RFC3339)
	session.WriteMeta(session.Meta{Name: "wf1", Dir: home, Kind: session.KindClaude, StopAfterTurnAt: arm})
	session.WriteMeta(session.Meta{Name: "ok2", Dir: home, Kind: session.KindClaude})
	prev := writeArchiveMark
	writeArchiveMark = func(name string, fn func(*session.Meta) bool) (session.Meta, bool, error) {
		if name == "wf1" {
			return session.Meta{}, false, errors.New("disk full")
		}
		return prev(name, fn)
	}
	t.Cleanup(func() { writeArchiveMark = prev })

	_, out := postArchiveStopped(t, `{"names":["wf1","ok2"]}`)
	got := outcomesOf(out)
	if got["wf1"] != "failed:could not shelve the session: disk full" || got["ok2"] != "archived:" ||
		out.Failed != 1 || out.Archived != 1 {
		t.Fatalf("answer = %+v", out)
	}
	if archivedOnDisk(t, "wf1") || !archivedOnDisk(t, "ok2") {
		t.Fatal("the shelf does not match the answer")
	}
	if m, _ := session.ReadMeta("wf1"); m.StopAfterTurnAt != arm {
		t.Fatal("a session whose shelf write failed lost its state")
	}
}

// The managed handle of a session archived here is dropped, as the single archive drops it: a
// runtime that died leaves its handle, with any input still queued in it.
func TestArchiveStoppedDropsTheManagedHandle(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "mh1", Dir: home, Kind: session.KindCodex, Driver: session.DriverManaged, StoppedAt: time.Now().Format(time.RFC3339), HaltedAt: time.Now().Format(time.RFC3339)})
	var dropped []string
	prev := dropArchivedRuntime
	dropArchivedRuntime = func(m session.Meta) { dropped = append(dropped, m.Name) }
	t.Cleanup(func() { dropArchivedRuntime = prev })

	if _, out := postArchiveStopped(t, `{"names":["mh1"]}`); out.Archived != 1 {
		t.Fatalf("answer = %+v", out)
	}
	if fmt.Sprint(dropped) != "[mh1]" {
		t.Fatalf("dropped = %v, want [mh1]", dropped)
	}
}

// A Terminal slot has no handle to drop, and the kind's drop would interrupt a turn a shared
// server may still run after the pane is gone: it is never called for one.
func TestArchiveStoppedLeavesATerminalSlotsRuntimeAlone(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "tui1", Dir: home, Kind: session.KindClaude})
	var dropped []string
	prev := dropArchivedRuntime
	dropArchivedRuntime = func(m session.Meta) { dropped = append(dropped, m.Name) }
	t.Cleanup(func() { dropArchivedRuntime = prev })

	if _, out := postArchiveStopped(t, `{"names":["tui1"]}`); out.Archived != 1 {
		t.Fatalf("answer = %+v", out)
	}
	if len(dropped) != 0 {
		t.Fatalf("dropped %v for a Terminal slot", dropped)
	}
}

// The check for a pending exchange is bounded by the budget like the running check: one that
// hangs leaves the session as it is.
func TestArchiveStoppedAnswersWithinTheBudgetWhenThePendingCheckHangs(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	prevBudget := archiveStoppedBudget
	archiveStoppedBudget = 300 * time.Millisecond
	t.Cleanup(func() { archiveStoppedBudget = prevBudget })
	session.WriteMeta(session.Meta{Name: "carry1", Dir: home, Kind: session.KindClaude})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	prev := pendingForArchive
	pendingForArchive = func(session.Meta) bool { <-release; return false }
	t.Cleanup(func() { pendingForArchive = prev })

	start := time.Now()
	_, out := postArchiveStopped(t, `{"names":["carry1"]}`)
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the answer took %v", took)
	}
	if got := outcomesOf(out)["carry1"]; got != "skipped:timeout" || archivedOnDisk(t, "carry1") {
		t.Fatalf("carry1 = %q (archived=%v), want skipped:timeout and left alone", got, archivedOnDisk(t, "carry1"))
	}
}

// An exchange the kind reports keeps the session listed whether or not it was carried; so does a
// pending payload file that exists but cannot be read.
func TestArchiveStoppedKeepsAnExchangeTheKindReports(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "lost1", Dir: home, Kind: session.KindCodex, Driver: session.DriverManaged, StoppedAt: time.Now().Format(time.RFC3339), HaltedAt: time.Now().Format(time.RFC3339)})
	session.WriteMeta(session.Meta{Name: "empty1", Dir: home, Kind: session.KindClaude})
	status.WritePendingQuestion(session.UUID(home, "empty1"), json.RawMessage{}) // present, unreadable
	prev := pendingForArchive
	pendingForArchive = func(m session.Meta) bool {
		if m.Name == "lost1" {
			return true // the kind's ModalReporter sees an Interaction in the dead handle
		}
		return prev(m)
	}
	t.Cleanup(func() { pendingForArchive = prev })

	_, out := postArchiveStopped(t, `{"names":["lost1","empty1"]}`)
	got := outcomesOf(out)
	if got["lost1"] != "skipped:needs_member" || got["empty1"] != "skipped:needs_member" {
		t.Fatalf("outcomes = %v, want both skipped:needs_member", got)
	}
	if !status.PendingPayloadPresent(session.UUID(home, "empty1")) {
		t.Fatal("the unreadable payload was removed")
	}
}

// The usage-limit cancellation waits on a lock the sweep holds across its deletes; the answer
// does not wait for it.
func TestArchiveStoppedDoesNotWaitForTheBookingCancellation(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlbulk1")
	setRunning(t, func(session.Meta) (bool, error) { return false, nil })
	rateLimitCleanupMu.Lock() // a sweep stuck on an unanswered delete
	locked := true
	defer func() {
		if locked {
			rateLimitCleanupMu.Unlock()
		}
	}()

	start := time.Now()
	_, out := postArchiveStopped(t, `{"names":["`+m.Name+`"]}`)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the answer waited %v for the cancellation", took)
	}
	if out.Archived != 1 {
		t.Fatalf("answer = %+v", out)
	}
	rateLimitCleanupMu.Unlock()
	locked = false
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, has := RateLimitStates.Read(m.Name); !has && len(pendingRateLimitCleanups()) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the bookings were never cancelled")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The meta lock can be held across a tmux call by another operation. A wait for it that outlasts
// the budget answers timeout, and the write that gets the lock afterwards writes nothing.
func TestArchiveStoppedWritesNothingAfterTheBudget(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	prevBudget := archiveStoppedBudget
	archiveStoppedBudget = 300 * time.Millisecond
	t.Cleanup(func() { archiveStoppedBudget = prevBudget })
	session.WriteMeta(session.Meta{Name: "slow1", Dir: home, Kind: session.KindClaude})
	held, release := make(chan struct{}), make(chan struct{})
	go WithSessionMetaLock(func() { close(held); <-release })
	<-held

	_, out := postArchiveStopped(t, `{"names":["slow1"]}`)
	if got := outcomesOf(out)["slow1"]; got != "skipped:timeout" {
		t.Fatalf("slow1 = %q, want skipped:timeout", got)
	}
	close(release)
	WithSessionMetaLock(func() {}) // the abandoned write has had the lock by now, or never will
	time.Sleep(50 * time.Millisecond)
	if archivedOnDisk(t, "slow1") {
		t.Fatal("the write landed after the budget")
	}
}

// A handoff proposal is serialised with the archive's decision: one that arrives after the shelf
// mark is refused rather than hidden on the shelf.
func TestHandoffProposalWaitsForTheArchiveAndIsRefusedOnTheShelf(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "hp1", Dir: home, Kind: session.KindClaude})
	post := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/sessions/hp1/handoff-proposal", strings.NewReader(`{"prompt":"go on","title":"next"}`))
		r.SetPathValue("name", "hp1")
		w := httptest.NewRecorder()
		HandleSessionHandoffProposal(w, r)
		return w
	}

	x, err := lifegate.Lock(context.Background(), "hp1") // the archive deciding
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- post() }()
	select {
	case w := <-done:
		t.Fatalf("the proposal was saved while the archive held the gate: %d %s", w.Code, w.Body)
	case <-time.After(100 * time.Millisecond):
	}
	m, _ := session.ReadMeta("hp1")
	markArchived(&m)
	session.WriteMeta(m)
	x.Unlock()
	if w := <-done; w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "session_archived") {
		t.Fatalf("proposal after the shelf mark = %d %s, want 409 session_archived", w.Code, w.Body)
	}
	if pending, _ := handoffPendingChecked("hp1"); pending {
		t.Fatal("a proposal was saved on the shelf")
	}
}

// A Terminal slot whose turn can run on a shared server without a pane cannot be proven stopped
// from here, and is left alone.
func TestArchiveStoppedLeavesAPanelessRunnerAlone(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "shared1", Dir: home, Kind: session.KindOpencode})
	prev := stopUnprovable
	stopUnprovable = func(m session.Meta) bool { return m.Name == "shared1" }
	t.Cleanup(func() { stopUnprovable = prev })

	_, out := postArchiveStopped(t, `{"names":["shared1"]}`)
	if got := outcomesOf(out)["shared1"]; got != "skipped:unverified" || archivedOnDisk(t, "shared1") {
		t.Fatalf("shared1 = %q, want skipped:unverified and left listed", got)
	}
}

// A check the budget abandoned only reads: released after the answer, it carries nothing and
// notifies nobody.
func TestArchiveStoppedAbandonedCheckWritesNothing(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	prevBudget := archiveStoppedBudget
	archiveStoppedBudget = 200 * time.Millisecond
	t.Cleanup(func() { archiveStoppedBudget = prevBudget })
	session.WriteMeta(session.Meta{Name: "late3", Dir: home, Kind: session.KindClaude})
	sid := session.UUID(home, "late3")
	status.WritePendingQuestion(sid, json.RawMessage(`[{"question":"Which one?","options":[{"label":"A"}]}]`))
	release, finished := make(chan struct{}), make(chan struct{})
	setRunning(t, func(session.Meta) (bool, error) { <-release; return false, nil })
	prev := pendingForArchive
	pendingForArchive = func(m session.Meta) bool { defer close(finished); return prev(m) }
	t.Cleanup(func() { pendingForArchive = prev })

	if got := outcomesOf(func() archiveStoppedAnswer { _, o := postArchiveStopped(t, `{"names":["late3"]}`); return o }())["late3"]; got != "skipped:timeout" {
		t.Fatalf("late3 = %q, want skipped:timeout", got)
	}
	close(release)
	<-finished
	if _, carried := status.ReadCarried(sid); carried {
		t.Fatal("the abandoned check carried the question")
	}
}

// The deadline is judged with the meta lock held: a write that gets the lock after it writes
// nothing, whether or not the waiter has noticed the deadline yet.
func TestArchiveStoppedMarkAfterTheDeadlineWritesNothing(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if reason, err := markWithin(ctx, "none"); reason != archiveSkipTimeout || err != nil {
		t.Fatalf("markWithin after the deadline = %q, %v", reason, err)
	}
	prev := writeArchiveMark
	t.Cleanup(func() { writeArchiveMark = prev })
	for i := range 50 {
		name := fmt.Sprintf("late4x%d", i)
		session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindClaude})
		ctx, cancel := context.WithCancel(context.Background())
		// The lock comes free at the deadline: the write runs at once, racing the waiter.
		writeArchiveMark = func(n string, fn func(*session.Meta) bool) (session.Meta, bool, error) {
			cancel()
			return prev(n, fn)
		}
		if reason, err := markWithin(ctx, name); reason != archiveSkipTimeout || err != nil {
			t.Fatalf("%s: markWithin = %q, %v, want timeout", name, reason, err)
		}
		if archivedOnDisk(t, name) {
			t.Fatalf("%s: the mark was written after the deadline", name)
		}
	}
}

// The bookings of a session the answer called archived are cancelled even when the member restores
// it before the background step runs.
func TestArchiveStoppedCancelsTheBookingsOfASessionRestoredRightAway(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlbulk2")
	setRunning(t, func(session.Meta) (bool, error) { return false, nil })
	episode := rateLimitEpisodeLock(m.Name) // the background step waits for the episode
	episode.Lock()
	locked := true
	defer func() {
		if locked {
			episode.Unlock()
		}
	}()

	if _, out := postArchiveStopped(t, `{"names":["`+m.Name+`"]}`); out.Archived != 1 {
		t.Fatalf("answer = %+v", out)
	}
	if !refuseCancelledResume(m.Name, TurnSourceSchedule, rateLimitResumePrompt(), "sch_live") {
		t.Fatal("a fire of the shelved booking would be delivered before the background step")
	}
	if w := callHandler(HandleRestoreSession, http.MethodPost, m.Name, ""); w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body)
	}
	episode.Unlock()
	locked = false
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, has := RateLimitStates.Read(m.Name); !has && len(pendingRateLimitCleanups()) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the shelved bookings survived the restore: episode/pending = %v", pendingRateLimitCleanups())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !refuseCancelledResume(m.Name, TurnSourceSchedule, rateLimitResumePrompt(), "sch_live") {
		t.Fatal("a fire of the shelved booking would be delivered to the restored session")
	}
}

// A proposal whose caller goes away while the archive holds the gate saves nothing.
func TestHandoffProposalAbandonedBehindTheArchiveSavesNothing(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "hp2", Dir: home, Kind: session.KindClaude})
	x, err := lifegate.Lock(context.Background(), "hp2")
	if err != nil {
		t.Fatal(err)
	}
	defer x.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	r := httptest.NewRequest(http.MethodPost, "/sessions/hp2/handoff-proposal", strings.NewReader(`{"prompt":"go on","title":"next"}`)).WithContext(ctx)
	r.SetPathValue("name", "hp2")
	w := httptest.NewRecorder()
	HandleSessionHandoffProposal(w, r)
	if w.Code == http.StatusOK {
		t.Fatalf("a proposal was saved without the gate: %s", w.Body)
	}
	if pending, _ := handoffPendingChecked("hp2"); pending {
		t.Fatal("a proposal was saved without the gate")
	}
}

// keptHandleAgent is a Managed runtime that is never alive and reports which names still hold a
// handle; registered nil means the kind cannot say.
type keptHandleAgent struct {
	agents.Agent
	registered map[string]bool
	dropped    *[]string
}

func (k keptHandleAgent) ManagedRuntime() agents.ManagedRuntimeOps {
	no := func(string) bool { return false }
	ops := agents.ManagedRuntimeOps{Alive: no, Busy: no, InFlight: no, RemoveLedger: func(string) {},
		Drop: func(n string) { *k.dropped = append(*k.dropped, n) }}
	if k.registered != nil {
		ops.Registered = func(n string) bool { return k.registered[n] }
	}
	return ops
}

// A Managed slot that kept its handle after its runtime went away may still be working or about
// to reconnect: it is left alone, and so is every slot of a kind that cannot say.
func TestArchiveStoppedLeavesAManagedSlotThatKeptItsHandle(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	var dropped []string
	t.Cleanup(agentreg.SwapForTest("kh-fake", keptHandleAgent{Agent: AgentOf(session.KindClaude),
		registered: map[string]bool{"kept1": true}, dropped: &dropped}))
	t.Cleanup(agentreg.SwapForTest("kh-mute", keptHandleAgent{Agent: AgentOf(session.KindClaude), dropped: &dropped}))
	stopped := time.Now().Format(time.RFC3339)
	for _, m := range []session.Meta{
		{Name: "kept1", Kind: "kh-fake", StoppedAt: stopped, HaltedAt: stopped},
		{Name: "free1", Kind: "kh-fake", StoppedAt: stopped, HaltedAt: stopped},
		{Name: "mute1", Kind: "kh-mute", StoppedAt: stopped, HaltedAt: stopped},
		// Not halted on purpose: after an Agent crash the registry is empty and the list stamps
		// StoppedAt, while a runtime that outlives the Agent may still run the turn.
		{Name: "boot1", Kind: "kh-fake"},
		{Name: "crash1", Kind: "kh-fake", StoppedAt: stopped},
	} {
		m.Dir, m.Driver = home, session.DriverManaged
		session.WriteMeta(m)
	}

	_, out := postArchiveStopped(t, `{"names":["kept1","free1","mute1","boot1","crash1"]}`)
	got := outcomesOf(out)
	if got["kept1"] != "skipped:unverified" || got["mute1"] != "skipped:unverified" ||
		got["boot1"] != "skipped:unverified" || got["crash1"] != "skipped:unverified" || got["free1"] != "archived:" {
		t.Fatalf("outcomes = %v", got)
	}
	if archivedOnDisk(t, "kept1") || archivedOnDisk(t, "mute1") || fmt.Sprint(dropped) != "[free1]" {
		t.Fatalf("archived kept1=%v mute1=%v, dropped %v", archivedOnDisk(t, "kept1"), archivedOnDisk(t, "mute1"), dropped)
	}
}

// An unfinished route switch owns the session: it is left to the switch.
func TestArchiveStoppedLeavesASessionWithAnUnfinishedRouteSwitch(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "sw1", Dir: home, Kind: session.KindClaude})
	if err := routeSwitchRecords.Write("sw1", routeSwitchRecord{}); err != nil {
		t.Fatal(err)
	}
	_, out := postArchiveStopped(t, `{"names":["sw1"]}`)
	if got := outcomesOf(out)["sw1"]; got != "skipped:moving" || archivedOnDisk(t, "sw1") {
		t.Fatalf("sw1 = %q, want skipped:moving and left listed", got)
	}
}

// The shelved bookings are recorded for cancellation before the answer: an Agent restart that
// loses the in-memory refusal, followed by a restore, still refuses and deletes them.
func TestArchiveStoppedRecordsTheBookingCancellationBeforeAnswering(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlbulk3")
	setRunning(t, func(session.Meta) (bool, error) { return false, nil })
	prev := inBackground
	inBackground = func(func()) {} // the restart: nothing started in the background ever runs
	t.Cleanup(func() { inBackground = prev })

	if _, out := postArchiveStopped(t, `{"names":["`+m.Name+`"]}`); out.Archived != 1 {
		t.Fatalf("answer = %+v", out)
	}
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Fatal("the episode still holds the shelved bookings after the answer")
	}
	if p := pendingRateLimitCleanups(); p["sch_live"].Session != m.Name || p["sch_old"].Session != m.Name {
		t.Fatalf("recorded cancellations = %v, want sch_live and sch_old", p)
	}
	unrecordedCancels.Clear() // the in-memory refusal goes with the process
	if w := callHandler(HandleRestoreSession, http.MethodPost, m.Name, ""); w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body)
	}
	if !refuseCancelledResume(m.Name, TurnSourceSchedule, rateLimitResumePrompt(), "sch_live") {
		t.Fatal("a fire of the shelved booking would reach the restored session after a restart")
	}
}

// A check the budget abandoned deletes nothing either: an expired carried file is left for the
// sweep, never unlinked by the archive.
func TestArchiveStoppedAbandonedCheckLeavesAnExpiredCarry(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	prevBudget := archiveStoppedBudget
	archiveStoppedBudget = 200 * time.Millisecond
	t.Cleanup(func() { archiveStoppedBudget = prevBudget })
	session.WriteMeta(session.Meta{Name: "late5", Dir: home, Kind: session.KindClaude})
	sid := session.UUID(home, "late5")
	path := filepath.Join(home, ".local", "state", "agent-fleet", "carried-interaction", sid+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * status.CarriedTTL).Format(time.RFC3339)
	if err := os.WriteFile(path, []byte(`{"kind":"permission","permission":"Bash","capturedAt":"`+old+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	release, finished := make(chan struct{}), make(chan struct{})
	setRunning(t, func(session.Meta) (bool, error) { <-release; return false, nil })
	prevAwait := awaitsMemberCheck
	awaitsMemberCheck = func(m session.Meta) bool { defer close(finished); return prevAwait(m) }
	t.Cleanup(func() { awaitsMemberCheck = prevAwait })

	if _, out := postArchiveStopped(t, `{"names":["late5"]}`); outcomesOf(out)["late5"] != "skipped:timeout" {
		t.Fatalf("answer = %+v, want late5 skipped:timeout", out)
	}
	close(release)
	<-finished
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the abandoned check removed the expired carry: %v", err)
	}
}

// A carried exchange whose file cannot be read still waits for the member.
func TestArchiveStoppedKeepsACarriedExchangeItCannotRead(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "cr1", Dir: home, Kind: session.KindClaude})
	path := filepath.Join(home, ".local", "state", "agent-fleet", "carried-interaction", session.UUID(home, "cr1")+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, out := postArchiveStopped(t, `{"names":["cr1"]}`)
	if got := outcomesOf(out)["cr1"]; got != "skipped:needs_member" || archivedOnDisk(t, "cr1") {
		t.Fatalf("cr1 = %q, want skipped:needs_member and left listed", got)
	}
}

// A cancellation ledger that exists but cannot be read is never rewritten by the record made before
// the answer: the cancellations already on it stay, and the episode keeps its bookings for the
// background step and the sweep.
func TestArchiveStoppedNeverOverwritesAnUnreadableCancellationLedger(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlbulk4")
	setRunning(t, func(session.Meta) (bool, error) { return false, nil })
	var deferred []func()
	prev := inBackground
	inBackground = func(f func()) { deferred = append(deferred, f) }
	t.Cleanup(func() { inBackground = prev })
	path := rateLimitCleanups.Path(rateLimitCleanupKey)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	torn := []byte(`{"sch_prev":{"session":"other","since":"2026-11-30T00:00:00Z"`)
	if err := os.WriteFile(path, torn, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, out := postArchiveStopped(t, `{"names":["`+m.Name+`"]}`); out.Archived != 1 {
		t.Fatalf("answer = %+v", out)
	}
	if b, _ := os.ReadFile(path); string(b) != string(torn) {
		t.Fatalf("the unreadable ledger was rewritten: %s", b)
	}
	if st, has := RateLimitStates.Read(m.Name); !has || st.ScheduleID != "sch_live" {
		t.Fatal("the episode lost its bookings without a record")
	}
	// The background step, run for real, must not rewrite it either.
	if len(deferred) != 1 {
		t.Fatalf("%d background steps, want 1", len(deferred))
	}
	deferred[0]()
	if b, _ := os.ReadFile(path); string(b) != string(torn) {
		t.Fatalf("the background step rewrote the unreadable ledger: %s", b)
	}
}

// A ledger that holds JSON null is an empty one: the record is made, and both locks are free
// afterwards.
func TestArchiveStoppedRecordsOnANullCancellationLedger(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlbulk6")
	setRunning(t, func(session.Meta) (bool, error) { return false, nil })
	prev := inBackground
	inBackground = func(func()) {}
	t.Cleanup(func() { inBackground = prev })
	path := rateLimitCleanups.Path(rateLimitCleanupKey)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, out := postArchiveStopped(t, `{"names":["`+m.Name+`"]}`); out.Archived != 1 {
		t.Fatalf("answer = %+v", out)
	}
	if p := pendingRateLimitCleanups(); p["sch_live"].Session != m.Name || p["sch_old"].Session != m.Name {
		t.Fatalf("ledger = %v, want both bookings recorded", p)
	}
	episode := rateLimitEpisodeLock(m.Name)
	if !episode.TryLock() || !rateLimitCleanupMu.TryLock() {
		t.Fatal("a lock was left held")
	}
	rateLimitCleanupMu.Unlock()
	episode.Unlock()
}

// Only a halt marks a stop as deliberate; a restore clears it with StoppedAt.
func TestHaltedAtFollowsAHaltAndClearsWithTheStop(t *testing.T) {
	home, _ := archiveStoppedEnv(t)
	session.WriteMeta(session.Meta{Name: "ht1", Dir: home, Kind: session.KindCodex, Driver: session.DriverManaged})
	m, _ := session.ReadMeta("ht1")
	if got := stampHalted(m); got.HaltedAt == "" || got.HaltedAt != got.StoppedAt {
		t.Fatalf("after a halt: stoppedAt=%q haltedAt=%q", got.StoppedAt, got.HaltedAt)
	}
	m, _ = session.ReadMeta("ht1")
	markArchived(&m)
	session.WriteMeta(m)
	if w := callHandler(HandleRestoreSession, http.MethodPost, "ht1", ""); w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body)
	}
	if got, _ := session.ReadMeta("ht1"); got.StoppedAt != "" || got.HaltedAt != "" {
		t.Fatalf("after a restore: stoppedAt=%q haltedAt=%q", got.StoppedAt, got.HaltedAt)
	}
}

// Both bookings are recorded in one write: neither can be lost to the other's read.
func TestRecordRateLimitCancelsKeepsWhatIsOnTheLedger(t *testing.T) {
	newRateLimitFixture(t)
	if err := recordRateLimitCancelKeep("other", "sch_prev", 0); err != nil {
		t.Fatal(err)
	}
	rateLimitCleanupMu.Lock()
	err := recordRateLimitCancelsLocked("rlbulk5", []string{"sch_a", "sch_b"}, time.Hour)
	rateLimitCleanupMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	p := pendingRateLimitCleanups()
	if p["sch_prev"].Session != "other" || p["sch_a"].Session != "rlbulk5" || p["sch_b"].Session != "rlbulk5" || p["sch_a"].KeepUntil == "" {
		t.Fatalf("ledger = %v", p)
	}
}
