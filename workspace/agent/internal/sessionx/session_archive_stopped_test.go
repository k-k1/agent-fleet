package sessionx

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// archiveStoppedEnv is a home with no tmux: running is decided by the names in the returned set.
func archiveStoppedEnv(t *testing.T) (home string, running map[string]bool) {
	t.Helper()
	home = writebackEnv(t)
	running = map[string]bool{}
	prev := sessionRunning
	sessionRunning = func(m session.Meta) bool { return running[m.Name] }
	t.Cleanup(func() { sessionRunning = prev })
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
	prev := sessionRunning
	sessionRunning = func(m session.Meta) bool {
		lockOnDisk(t, m.Name) // the member locks it while the archive is deciding
		return false
	}
	t.Cleanup(func() { sessionRunning = prev })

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
	archiveStoppedEnv(t)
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
	} {
		if code, _ := postArchiveStopped(t, body); code != http.StatusBadRequest {
			t.Errorf("%.60s: status %d, want 400", body, code)
		}
	}
}
