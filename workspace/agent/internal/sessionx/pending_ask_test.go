package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func TestPendingAskOf(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "ask1", Dir: "/w", Kind: session.KindClaude}
	sid := session.UUID(m.Dir, m.Name)
	if a, ok := PendingAskOf(m, true); ok {
		t.Fatalf("nothing pending, got %+v", a)
	}
	q := json.RawMessage(`[{"question":"Which?","options":[{"label":"A"}]}]`)
	status.WritePendingQuestionCall(sid, q, "tool1")
	one, ok := PendingAskOf(m, true)
	if !ok || one.Kind != "question" || one.ID == "" || len(one.Questions) != 1 || one.Questions[0].Options[0].Label != "A" {
		t.Fatalf("question: %+v %v", one, ok)
	}
	if raw, ok := status.ReadPendingQuestion(sid); !ok || string(raw) != string(q) {
		t.Fatalf("the Console's form: %s", raw)
	}
	// A hook that runs twice for one call is one asking, whatever the file's time says.
	time.Sleep(20 * time.Millisecond)
	status.WritePendingQuestionCall(sid, q, "tool1")
	if again, _ := PendingAskOf(m, true); again.ID != one.ID {
		t.Fatal("the same call has another id")
	}
	// The same words asked again are another asking: an answer to the first must not fit it.
	status.WritePendingQuestionCall(sid, q, "tool2")
	two, _ := PendingAskOf(m, true)
	if two.ID == one.ID {
		t.Fatal("the question put again kept its id")
	}
	if !status.PromoteCarried(sid, "halt") {
		t.Fatal("not carried")
	}
	if c, ok := PendingAskOf(m, false); !ok || c.Kind != "question" || c.ID != two.ID || len(c.Questions) != 1 {
		t.Fatalf("carried: %+v %v, want the asking %s", c, ok, two.ID)
	}
	// What is up now and what was carried are two things: a stopped row shows the carried one.
	status.RemovePendingQuestion(sid)
	status.WritePendingPlanCall(sid, "do it", "call1")
	if c, _ := PendingAskOf(m, false); c.Kind != "question" {
		t.Fatalf("a stopped session answered the live file: %+v", c)
	}
	if p, ok := PendingAskOf(m, true); !ok || p.Kind != "plan" || p.Plan != "do it" || p.ID == "" {
		t.Fatalf("plan: %+v %v", p, ok)
	}
	status.RemovePendingPlan(sid)

	// claude can notify twice for one dialog, which writes the payload again without its call.
	status.WriteLastToolCall(sid, "Bash", "npm ci", "tool1")
	status.PublishPermissionPrompt(sid, "")
	first, ok := PendingAskOf(m, true)
	status.PublishPermissionPrompt(sid, "")
	if again, _ := PendingAskOf(m, true); !ok || first.Kind != "permission" || first.ID == "" || again.ID != first.ID {
		t.Fatalf("permission notified twice: %+v then %+v", first, again)
	}
	status.WriteLastToolCall(sid, "Bash", "npm ci", "tool2")
	status.PublishPermissionPrompt(sid, "")
	second, _ := PendingAskOf(m, true)
	// Settled, then one more from a tool that records no call.
	status.RemovePendingPermission(sid)
	status.PublishPermissionPrompt(sid, "")
	third, _ := PendingAskOf(m, true)
	if second.ID == first.ID || third.ID == second.ID || third.ID == "" {
		t.Fatalf("three dialogs: %q %q %q", first.ID, second.ID, third.ID)
	}
}

// Records of an older Agent hold no id. A made-up one would read as another asking.
func TestPendingAskOfOlderRecords(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "ask2", Dir: "/w", Kind: session.KindClaude}
	sid := session.UUID(m.Dir, m.Name)
	dir := filepath.Join(paths.AgentStateDir(), "pending-question")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sid+".json"), []byte(`[{"question":"Which?"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a, ok := PendingAskOf(m, true); !ok || a.ID != "" || len(a.Questions) != 1 {
		t.Fatalf("live: %+v %v", a, ok)
	}
	status.PromoteCarried(sid, "halt")
	if a, ok := PendingAskOf(m, false); !ok || a.ID != "" || len(a.Questions) != 1 {
		t.Fatalf("carried: %+v %v", a, ok)
	}
}

// "No pull request" is an answer only where one was read.
func TestBranchPRUnread(t *testing.T) {
	resetOriginCache(t)
	now := time.Now()
	oldLookup, oldUnread, oldOrigin := lookupPRs, branchPRUnread, originOf
	t.Cleanup(func() { lookupPRs, branchPRUnread, originOf = oldLookup, oldUnread, oldOrigin })
	originOf = func(string, time.Time) originRepo { return originRepo{provider: "github", repo: "o/r"} }
	answered := false
	branchPRUnread = func(string, branchpr.Key, time.Time) bool { return !answered }
	lookupPRs = func([]branchpr.Key, time.Time) map[branchpr.Key]*branchpr.PR {
		answered = true // the refresh this lookup starts lands right behind it
		return nil
	}
	rows := []session.Session{{Name: "a", Dir: "/w", Branch: "b"}}
	annotateLinks(rows, nil, now)
	if !rows[0].PRUnread {
		t.Fatal("an answer that landed behind the lookup made an empty read look like none")
	}
	annotateLinks(rows, nil, now)
	if rows[0].PRUnread {
		t.Fatal("answered none, still unread")
	}
	// A PR still held although the reads after it fail is not a current answer.
	lookupPRs = func(keys []branchpr.Key, _ time.Time) map[branchpr.Key]*branchpr.PR {
		return map[branchpr.Key]*branchpr.PR{keys[0]: {Number: 7, State: "open"}}
	}
	for _, answered = range []bool{false, true} {
		if annotateLinks(rows, nil, now); rows[0].PR == nil || rows[0].PRUnread == answered {
			t.Fatalf("held PR, answered lately %v: unread %v", answered, rows[0].PRUnread)
		}
	}
	c := branchpr.New(func() (string, error) { return "", nil })
	if c.Answered(branchpr.Key{Repo: "o/r", Branch: "b"}, now) {
		t.Fatal("never asked, reads as answered")
	}
}

// An origin that could not be read is not "on no provider".
func TestOriginUnread(t *testing.T) {
	resetOriginCache(t)
	old := prSnapshotOrigin
	t.Cleanup(func() { prSnapshotOrigin = old })
	originsOf = func([]string) map[string]string { return nil }
	prSnapshotOrigin = func(dir string) (originRepo, bool) { return originRepo{}, dir != "/failed" }
	rows := []session.Session{{Name: "a", Dir: "/failed", Branch: "b"}, {Name: "b", Dir: "/none", Branch: "b"}}
	annotateLinks(rows, nil, time.Now())
	if !rows[0].PRUnread || rows[1].PRUnread {
		t.Fatalf("failed %v, none %v", rows[0].PRUnread, rows[1].PRUnread)
	}
}

// The second read may find what the batch missed: it is kept, and a failure is asked again soon. A
// git that hangs there holds up no directory whose origin is known.
func TestOriginSecondRead(t *testing.T) {
	resetOriginCache(t)
	old := prSnapshotOrigin
	t.Cleanup(func() { prSnapshotOrigin = old })
	now := time.Now()
	originsOf = func([]string) map[string]string { return nil }
	prSnapshotOrigin = func(dir string) (originRepo, bool) {
		if dir == "/failed" {
			return originRepo{}, false
		}
		return originRepo{provider: "github", repo: "o/r"}, true
	}
	warmOrigins([]string{"/found", "/failed"}, now)
	if r, ok := freshOrigin("/found", now); !ok || r.repo != "o/r" || originUnread("/found") {
		t.Errorf("found: %+v %v", r, ok)
	}
	if _, ok := freshOrigin("/failed", now.Add(originRetry)); ok || !originUnread("/failed") {
		t.Error("a failed read is kept as long as a good one")
	}

	asked, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	prSnapshotOrigin = func(string) (originRepo, bool) { close(asked); <-release; return originRepo{}, false }
	go func() { warmOrigins([]string{"/hangs"}, now); close(done) }()
	<-asked
	free := originMu.TryLock()
	if free {
		originMu.Unlock()
	}
	close(release)
	<-done
	if !free {
		t.Error("the cache is locked while git runs")
	}
}

func TestPRFactsOfOneRead(t *testing.T) {
	pr := &branchpr.PR{Number: 7, State: "open", Provider: "github", Head: "h1", Mergeable: "UNKNOWN", ReviewUnread: true, ObservedAt: time.Now()}
	pr.ChecksCount.ReadFailed = true
	f := prLinkFacts(pr)
	if f == nil || f.Head != "h1" || f.Unread != "checks,conflict,reviews" {
		t.Fatalf("%+v", f)
	}
	later := *f
	later.ObservedAt = time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
	if session.PRFactsDue(f, later) {
		t.Fatal("the same facts are written again")
	}
	later.Head = "h2"
	if !session.PRFactsDue(f, later) {
		t.Fatal("another commit is not written")
	}
	pr.State = "merged"
	if f := prLinkFacts(pr); f.Unread != "" {
		t.Fatalf("merged: %+v", f)
	}
}

// Nothing may be stamped, archived or told as stopped because tmux could not be asked.
func TestSessionRowsCheckedStopsOnAFailedProbe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	session.WriteMeta(session.Meta{Name: "run1", Dir: "/w", Kind: session.KindShell})
	old := liveNamesChecked
	t.Cleanup(func() { liveNamesChecked = old })
	liveNamesChecked = func() (map[string]bool, error) { return nil, errors.New("no answer") }
	if l, err := SessionRowsChecked(context.Background()); err == nil {
		t.Fatalf("answered %+v", l)
	}
	if m, ok := session.ReadMeta("run1"); !ok || m.StoppedAt != "" {
		t.Fatalf("the failed probe stamped the session: %+v %v", m, ok)
	}
	if err := os.WriteFile(session.MetaPath("bad1"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	liveNamesChecked = func() (map[string]bool, error) { return map[string]bool{"bad1": true}, nil }
	l, err := SessionRowsChecked(context.Background())
	if err != nil || len(l.Rows) != 1 || l.Rows[0].Name != "run1" || len(l.Unreadable) != 1 || l.Unreadable[0] != "bad1" {
		t.Fatalf("rows %+v unreadable %v err %v", l.Rows, l.Unreadable, err)
	}
}
