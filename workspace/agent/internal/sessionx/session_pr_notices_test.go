package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

type sentNotice struct {
	once string
	ev   notice.Event
}

// capturePRNotices records what recordBranchPRs would put, and forgets what earlier tests sent.
func capturePRNotices(t *testing.T) *[]sentNotice {
	t.Helper()
	old := putPRNotice
	t.Cleanup(func() { putPRNotice = old })
	prNoticesSent.Range(func(k, _ any) bool { prNoticesSent.Delete(k); return true })
	resetPRCloses()
	var got []sentNotice
	putPRNotice = func(once string, ev notice.Event) error {
		got = append(got, sentNotice{once, ev})
		return nil
	}
	return &got
}

// resetPRCloses forgets what the process knew about Bitbucket closes, as an Agent restart does.
func resetPRCloses() {
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	prCloses.known, prCloses.pruned = nil, time.Time{}
}

func TestPRNoticeTellsAChangeSeenFromOpenAndReadinessPerHead(t *testing.T) {
	ready := &branchpr.PR{State: "open", Checks: "success", Mergeable: "MERGEABLE", Head: "abc"}
	for _, c := range []struct {
		name         string
		pr           *branchpr.PR
		role, before string
		kind, extra  string
	}{
		{"merged from open", &branchpr.PR{State: "merged"}, "working", "open", prMergedNotice, ""},
		{"merged from draft", &branchpr.PR{State: "merged"}, "working", "draft", prMergedNotice, ""},
		{"closed from open", &branchpr.PR{State: "closed"}, "working", "open", prClosedNotice, ""},
		{"first seen merged", &branchpr.PR{State: "merged"}, "working", "", "", ""},
		{"merged and known merged", &branchpr.PR{State: "merged"}, "working", "merged", "", ""},
		{"watching child", &branchpr.PR{State: "merged"}, "watching", "open", "", ""},
		{"ready", ready, "working", "open", prReadyNotice, "abc"},
		{"ready, approved", &branchpr.PR{State: "open", Checks: "success", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", Head: "h"}, "working", "open", prReadyNotice, "h"},
		{"review required", &branchpr.PR{State: "open", Checks: "success", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED", Head: "h"}, "working", "open", "", ""},
		{"changes requested", &branchpr.PR{State: "open", Checks: "success", Mergeable: "MERGEABLE", ReviewDecision: "CHANGES_REQUESTED", Head: "h"}, "working", "open", "", ""},
		{"draft", &branchpr.PR{State: "open", Draft: true, Checks: "success", Mergeable: "MERGEABLE", Head: "h"}, "working", "draft", "", ""},
		{"ci pending", &branchpr.PR{State: "open", Checks: "pending", Mergeable: "MERGEABLE", Head: "h"}, "working", "open", "", ""},
		{"no checks", &branchpr.PR{State: "open", Mergeable: "MERGEABLE", Head: "h"}, "working", "open", "", ""},
		{"conflicting", &branchpr.PR{State: "open", Checks: "success", Mergeable: "CONFLICTING", Head: "h"}, "working", "open", "", ""},
		{"mergeability unknown", &branchpr.PR{State: "open", Checks: "success", Mergeable: "UNKNOWN", Head: "h"}, "working", "open", "", ""},
		{"no head (Bitbucket)", &branchpr.PR{State: "open", Checks: "success", Mergeable: "MERGEABLE"}, "working", "open", "", ""},
	} {
		kind, extra := prNotice("github", c.pr, c.role, session.WorkItemLink{State: c.before}, time.Now())
		if kind != c.kind || extra != c.extra {
			t.Errorf("%s: prNotice = %q %q, want %q %q", c.name, kind, extra, c.kind, c.extra)
		}
	}
}

// memWatchStore keeps the engine's state in memory, as a copy, the way a disk would.
type memWatchStore struct{ b []byte }

func (m *memWatchStore) Load() (watch.State, bool) {
	var st watch.State
	if m.b == nil || json.Unmarshal(m.b, &st) != nil {
		return watch.State{}, false
	}
	return st, true
}

func (m *memWatchStore) Save(st watch.State) error {
	b, err := json.Marshal(st)
	m.b = b
	return err
}

// prNoticeFixture runs the session list's PR recording against an engine of the test's own, and
// ticks it after each poll as the Agent's engine loop would.
type prNoticeFixture struct {
	t     *testing.T
	store *memWatchStore
	e     *watch.Engine
	sent  *[]sentNotice
}

func newPRNoticeFixture(t *testing.T) *prNoticeFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	f := &prNoticeFixture{t: t, store: &memWatchStore{}, sent: capturePRNotices(t)}
	f.restart()
	old := prNoticesEngine
	prNoticesEngine = func() *watch.Engine { return f.e }
	t.Cleanup(func() { prNoticesEngine = old })
	return f
}

// restart is an Agent restart: the engine reloads its state, the in-process sent map is gone.
func (f *prNoticeFixture) restart() {
	f.e = watch.New(f.store, newWatchSink())
	prNoticesSent.Clear()
}

func (f *prNoticeFixture) poll(rows []session.Session) {
	recordBranchPRs(rows, time.Now())
	f.e.Tick(context.Background())
}

// rowsOf are the list rows of names, each on pr.
func prRowsOf(pr *branchpr.PR, names ...string) []session.Session {
	var out []session.Session
	for _, n := range names {
		m, _ := session.ReadMeta(n)
		out = append(out, session.Session{Name: n, Dir: m.Dir, Kind: m.Kind, OriginSession: m.OriginSession,
			PR: pr, Links: session.LinksOf(m)})
	}
	return out
}

func TestRecordBranchPRsNotifiesOnceForAHeldPR(t *testing.T) {
	f := newPRNoticeFixture(t)
	sent := f.sent
	session.WriteMeta(session.Meta{Name: "own", Dir: "/wt/a", Kind: session.KindClaude, Title: "own-title"})
	session.WriteMeta(session.Meta{Name: "rev", Dir: "/wt/a", Kind: session.KindClaude, OriginSession: "own"})
	url := "https://github.com/o/r/pull/7"
	open := &branchpr.PR{Number: 7, State: "open", URL: url, Checks: "pending", Mergeable: "MERGEABLE", Head: "h1"}
	rows := func(pr *branchpr.PR) []session.Session { return prRowsOf(pr, "own", "rev") }
	// First seen: linked, nothing told.
	f.poll(rows(open))
	if len(*sent) != 0 {
		t.Fatalf("sent %+v on the poll that first linked the PR", *sent)
	}
	// CI turns green: ready, told once however many polls follow.
	green := *open
	green.Checks = "success"
	for i := 0; i < 3; i++ {
		f.poll(rows(&green))
	}
	if len(*sent) != 1 || (*sent)[0].ev.Kind != prReadyNotice || (*sent)[0].once != "pr-ready|github:o/r#7|h1" {
		t.Fatalf("sent %+v, want one pr-ready for head h1", *sent)
	}
	ev := (*sent)[0].ev
	if ev.SessionName != "own" || ev.DisplayName != "own-title" || !ev.NoBridge ||
		ev.Payload["key"] != "o/r#7" || ev.Payload["url"] != url || ev.Payload["number"] != 7 || ev.Payload["provider"] != "github" {
		t.Fatalf("event = %+v, want own's, off the bridge, with the PR's provider, key, number and url", ev)
	}
	// A push: ready again for the new head.
	pushed := green
	pushed.Head = "h2"
	f.poll(rows(&pushed))
	if len(*sent) != 2 || (*sent)[1].once != "pr-ready|github:o/r#7|h2" {
		t.Fatalf("sent %+v, want a second pr-ready for h2", *sent)
	}
	// Merged: told once, to the working session only.
	merged := &branchpr.PR{Number: 7, State: "merged", URL: url, ClosedAt: "t1"}
	f.poll(rows(merged))
	f.poll(rows(merged))
	if len(*sent) != 3 || (*sent)[2].ev.Kind != prMergedNotice || (*sent)[2].ev.SessionName != "own" ||
		(*sent)[2].once != "pr-merged|github:o/r#7|t1" {
		t.Fatalf("sent %+v, want one pr-merged for own", *sent)
	}
}

func TestRecordBranchPRsDoesNotTellAboutAPRRemovedByHand(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	if w, _ := postLink(t, "a", `{"provider":"github","key":"o/r#7","remove":true}`); w.Code != 200 {
		t.Fatalf("remove: %d", w.Code)
	}
	// Ready to merge: told for a held PR whatever it was before, so only the removal keeps it quiet.
	f.poll(prRowsOf(&branchpr.PR{Number: 7, State: "open", Checks: "success", Mergeable: "MERGEABLE", Head: "h",
		URL: "https://github.com/o/r/pull/7"}, "a"))
	if len(*f.sent) != 0 {
		t.Fatalf("sent %+v for a PR removed by hand", *f.sent)
	}
}

func TestAPRFirstSeenMergedIsHistoryButAMergeWhileDownIsNews(t *testing.T) {
	f := newPRNoticeFixture(t)
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: "t1"}
	// Linked before states were recorded, or already recorded merged: history.
	for _, state := range []string{"", "merged"} {
		session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
			Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: state}}})
		f.poll(prRowsOf(merged, "a"))
	}
	if len(*f.sent) != 0 {
		t.Fatalf("sent %+v for a PR first seen merged", *f.sent)
	}
	// Recorded open, merged while the Agent was down: the engine has never seen it, and it is news.
	session.WriteMeta(session.Meta{Name: "b", Dir: "/wt2", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#8", Role: "working", State: "open"}}})
	m8 := *merged
	m8.Number, m8.URL = 8, "https://github.com/o/r/pull/8"
	f.poll(prRowsOf(&m8, "b"))
	if len(*f.sent) != 1 || (*f.sent)[0].once != "pr-merged|github:o/r#8|t1" {
		t.Fatalf("sent %+v, want the merge of a PR recorded open", *f.sent)
	}
}

func TestAPRSeveralSessionsWorkOnIsToldOnceAndAcrossARestart(t *testing.T) {
	f := newPRNoticeFixture(t)
	for _, n := range []string{"a", "b"} {
		session.WriteMeta(session.Meta{Name: n, Dir: "/wt/" + n, Kind: session.KindClaude,
			Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open", At: "2026-11-0" + map[string]string{"a": "1", "b": "2"}[n]}}})
	}
	ready := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "success", Mergeable: "MERGEABLE", Head: "h1"}
	f.poll(prRowsOf(ready, "a", "b"))
	f.restart()
	f.poll(prRowsOf(ready, "a", "b"))
	f.poll(prRowsOf(ready, "b"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.SessionName != "b" {
		t.Fatalf("sent %+v, want one pr-ready, for the newer holder", *f.sent)
	}
}

func TestAFailedOutboxWriteIsRetriedOnTheNextPoll(t *testing.T) {
	sent := capturePRNotices(t)
	fail := true
	putPRNotice = func(once string, ev notice.Event) error {
		if fail {
			return errTest{}
		}
		*sent = append(*sent, sentNotice{once, ev})
		return nil
	}
	s := &session.Session{Name: "a"}
	pr := &branchpr.PR{Number: 1, State: "merged", URL: "https://github.com/o/r/pull/1"}
	sendPRNotice(s, prMergedNotice, "github:o/r#1", "github", "o/r#1", "", pr)
	fail = false
	sendPRNotice(s, prMergedNotice, "github:o/r#1", "github", "o/r#1", "", pr)
	sendPRNotice(s, prMergedNotice, "github:o/r#1", "github", "o/r#1", "", pr)
	if len(*sent) != 1 {
		t.Fatalf("sent %d, want the failed one retried once and then held", len(*sent))
	}
}

func TestAMergeIsToldAfterTheOutboxRecovers(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: "2026-11-01T00:00:00Z"}
	ok := putPRNotice
	putPRNotice = func(string, notice.Event) error { return errTest{} }
	f.poll(prRowsOf(merged, "a"))
	// The engine keeps the merge owed, so the link may record it at once.
	if m, _ := session.ReadMeta("a"); m.Links[0].State != "merged" {
		t.Fatalf("state = %q, want merged recorded", m.Links[0].State)
	}
	putPRNotice = ok
	f.poll(prRowsOf(merged, "a"))
	f.poll(prRowsOf(merged, "a"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.Kind != prMergedNotice {
		t.Fatalf("sent %+v, want the merge told once the outbox works", *f.sent)
	}
}

func TestASessionLaunchedFromThePRIsToldOfItsMerge(t *testing.T) {
	f := newPRNoticeFixture(t)
	sent := f.sent
	session.WriteMeta(session.Meta{Name: "lp", Dir: "/wt", Kind: session.KindClaude,
		WorkItem: &session.WorkItemRef{Provider: "github", Key: "o/r#7"}})
	row := func(pr *branchpr.PR) []session.Session {
		m, _ := session.ReadMeta("lp")
		return []session.Session{{Name: "lp", Dir: "/wt", PR: pr, Links: session.LinksOf(m)}}
	}
	url := "https://github.com/o/r/pull/7"
	f.poll(row(&branchpr.PR{Number: 7, State: "open", URL: url}))
	f.poll(row(&branchpr.PR{Number: 7, State: "merged", URL: url, ClosedAt: "t1"}))
	if len(*sent) != 1 || (*sent)[0].ev.Kind != prMergedNotice || (*sent)[0].ev.SessionName != "lp" {
		t.Fatalf("sent %+v, want pr-merged for the session launched from the PR", *sent)
	}
}

func TestAPRClosedAgainAfterAReopenIsToldAgain(t *testing.T) {
	f := newPRNoticeFixture(t)
	sent := f.sent
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	row := func(pr *branchpr.PR) []session.Session {
		m, _ := session.ReadMeta("a")
		return []session.Session{{Name: "a", Dir: "/wt", PR: pr, Links: session.LinksOf(m)}}
	}
	url := "https://github.com/o/r/pull/7"
	f.poll(row(&branchpr.PR{Number: 7, State: "closed", URL: url, ClosedAt: "t1"}))
	f.poll(row(&branchpr.PR{Number: 7, State: "open", URL: url}))
	f.poll(row(&branchpr.PR{Number: 7, State: "closed", URL: url, ClosedAt: "t2"}))
	if len(*sent) != 2 || (*sent)[0].once == (*sent)[1].once {
		t.Fatalf("sent %+v, want two pr-closed, one per close", *sent)
	}
}

func TestAPRIsToldFromThePollAfterItWasLinkedAndNotToAWatchingChild(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "own", Dir: "/wt/a", Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "rev", Dir: "/wt/a", Kind: session.KindClaude, OriginSession: "own"})
	ready := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "success", Mergeable: "MERGEABLE", Head: "h1"}
	f.poll(prRowsOf(ready, "own", "rev"))
	if len(*f.sent) != 0 {
		t.Fatalf("sent %+v on the poll that first linked the PR", *f.sent)
	}
	f.poll(prRowsOf(ready, "own", "rev"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.SessionName != "own" {
		t.Fatalf("sent %+v, want one pr-ready for own and none for its watching child", *f.sent)
	}
}

func TestAWatchingChildIsNotToldWhenItsParentLetThePRGo(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "own", Dir: "/wt/a", Kind: session.KindClaude,
		Unlinked: []string{"o/r#7"}})
	session.WriteMeta(session.Meta{Name: "rev", Dir: "/wt/a", Kind: session.KindClaude, OriginSession: "own",
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "watching", State: "open"}}})
	ready := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "success", Mergeable: "MERGEABLE", Head: "h1"}
	f.poll(prRowsOf(ready, "own", "rev"))
	f.poll(prRowsOf(ready, "own", "rev"))
	if len(*f.sent) != 0 {
		t.Fatalf("sent %+v to a child that only watches", *f.sent)
	}
}

func TestNoticesPutBeforeTheMoveAreNotPutAgain(t *testing.T) {
	f := newPRNoticeFixture(t)
	putPRNotice = notice.PutOnce // the real outbox and its once markers, under this test's HOME
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	// What the list put before the deploy, under the keys it used then.
	for _, once := range []string{"pr-ready|github:o/r#7|h1", "pr-merged|github:o/r#8|t8"} {
		if err := notice.PutOnce(once, notice.New(prReadyNotice, "a", "claude", "a")); err != nil {
			t.Fatal(err)
		}
	}
	session.WriteMeta(session.Meta{Name: "b", Dir: "/wt2", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#8", Role: "working", State: "open"}}})
	ready := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "success", Mergeable: "MERGEABLE", Head: "h1"}
	merged := &branchpr.PR{Number: 8, State: "merged", URL: "https://github.com/o/r/pull/8", ClosedAt: "t8"}
	rows := append(prRowsOf(ready, "a"), prRowsOf(merged, "b")...)
	f.poll(rows)
	f.poll(rows)
	if n := len(notice.List()); n != 2 {
		t.Fatalf("outbox holds %d notifications, want the 2 from before the move and no repeat", n)
	}
}

func TestAPRMissingFromAPollIsToldOnceItIsBack(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "draft"}}})
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: "t1"}
	recordBranchPRs(prRowsOf(merged, "a"), time.Now()) // seen, not yet delivered
	f.poll(prRowsOf(nil, "a"))                         // the cache did not answer: retired... or kept
	f.poll(prRowsOf(merged, "a"))
	f.poll(prRowsOf(merged, "a"))
	if len(*f.sent) != 1 || (*f.sent)[0].once != "pr-merged|github:o/r#7|t1" {
		t.Fatalf("sent %+v, want one pr-merged", *f.sent)
	}
}

func TestAMergeSeenJustBeforeTheSessionLeavesTheListIsStillTold(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: "t1"}
	recordBranchPRs(prRowsOf(merged, "a"), time.Now())
	f.poll(nil) // archived before the engine's tick
	if len(*f.sent) != 1 {
		t.Fatalf("sent %+v, want the merge told although the session left the list", *f.sent)
	}
}

// A link whose first read came after the PR was merged went from no state straight to merged, and
// its merge is still news when the link was made before it (#5658). History stays history: a
// merge before the link, a link with no time, a PR with no close time, and one closed long ago
// (a link recorded before states were).
func TestPRNoticeTellsAMergeFirstSeenOnALinkMadeBeforeIt(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	merged := func(closed string) *branchpr.PR { return &branchpr.PR{State: "merged", ClosedAt: closed} }
	for _, c := range []struct {
		name     string
		provider string
		pr       *branchpr.PR
		link     session.WorkItemLink
		kind     string
	}{
		{"merged after the link", "github", merged(at(5 * time.Minute)), session.WorkItemLink{At: at(10 * time.Minute)}, prMergedNotice},
		{"closed after the link", "github", &branchpr.PR{State: "closed", ClosedAt: at(5 * time.Minute)}, session.WorkItemLink{At: at(10 * time.Minute)}, prClosedNotice},
		{"merged before the link", "github", merged(at(10 * time.Minute)), session.WorkItemLink{At: at(5 * time.Minute)}, ""},
		{"link made no time", "github", merged(at(5 * time.Minute)), session.WorkItemLink{}, ""},
		{"no close time", "github", merged(""), session.WorkItemLink{At: at(10 * time.Minute)}, ""},
		{"closed long ago", "github", merged(at(3 * 24 * time.Hour)), session.WorkItemLink{At: at(4 * 24 * time.Hour)}, ""},
		{"bitbucket stands in its last update for a close", "bitbucket", merged(at(5 * time.Minute)), session.WorkItemLink{At: at(10 * time.Minute)}, ""},
		{"state known merged", "github", merged(at(5 * time.Minute)), session.WorkItemLink{At: at(10 * time.Minute), State: "merged"}, ""},
		{"still open", "github", &branchpr.PR{State: "open"}, session.WorkItemLink{At: at(10 * time.Minute)}, ""},
	} {
		kind, extra := prNotice(c.provider, c.pr, session.LinkWorking, c.link, now)
		if kind != c.kind || (kind != "" && extra != c.pr.ClosedAt) {
			t.Errorf("%s: prNotice = %q %q, want %q", c.name, kind, extra, c.kind)
		}
	}
}

// The PR-feedback tick records a held link's first read as merged and tells the merge once.
func TestRecordWatchedLinkStatesTellsAMergeOnAFirstRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sent := capturePRNotices(t)
	now := time.Now().UTC()
	linked, closed := now.Add(-10*time.Minute).Format(time.RFC3339), now.Add(-5*time.Minute).Format(time.RFC3339)
	session.WriteMeta(session.Meta{Name: "fr1", Dir: "/wt/fr", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkWorking, At: linked}}})
	w := &prWatched{provider: "github", linkKey: "o/r#7", holders: []prHolder{{name: "fr1", role: session.LinkWorking}},
		pr: &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: closed, ObservedAt: now}}
	for i := 0; i < 2; i++ {
		recordWatchedLinkStates([]*prWatched{w}, now)
	}
	if m, _ := session.ReadMeta("fr1"); m.Links[0].State != "merged" {
		t.Fatalf("link = %+v, want the first read recorded as merged", m.Links[0])
	}
	if len(*sent) != 1 || (*sent)[0].ev.Kind != prMergedNotice || (*sent)[0].once != "pr-merged|github:o/r#7|"+closed {
		t.Fatalf("sent %+v, want one pr-merged for the link", *sent)
	}
}

// The session list's recording takes the same view: a link with no state yet, read merged after it
// was made, is told through the built-in subscription instead of being baselined as history.
func TestRecordBranchPRsTellsAMergeOnALinksFirstRead(t *testing.T) {
	f := newPRNoticeFixture(t)
	now := time.Now().UTC()
	session.WriteMeta(session.Meta{Name: "fb1", Dir: "/wt/fb", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working",
			At: now.Add(-10 * time.Minute).Format(time.RFC3339)}}})
	closed := now.Add(-5 * time.Minute).Format(time.RFC3339)
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: closed}
	f.poll(prRowsOf(merged, "fb1"))
	f.poll(prRowsOf(merged, "fb1"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.Kind != prMergedNotice || (*f.sent)[0].once != "pr-merged|github:o/r#7|"+closed {
		t.Fatalf("sent %+v, want one pr-merged", *f.sent)
	}
}

// A read sent before the link was made says nothing of the PR when the link was made, so it does
// not give the link its first state (#5658): the link waits for a read sent after it.
func TestRecordWatchedLinkStatesIgnoresAReadSentBeforeTheLink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sent := capturePRNotices(t)
	now := time.Now().UTC()
	linkedAt := now.Add(-time.Minute).Truncate(time.Second) // as stamped on a link
	session.WriteMeta(session.Meta{Name: "br1", Dir: "/wt/br", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkWorking, At: linkedAt.Format(time.RFC3339)}}})
	w := &prWatched{provider: "github", linkKey: "o/r#7", holders: []prHolder{{name: "br1", role: session.LinkWorking}}}
	// Read two minutes ago, before the link: open then, merged since (before the link was made).
	w.pr = &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", ObservedAt: linkedAt.Add(-2 * time.Minute)}
	recordWatchedLinkStates([]*prWatched{w}, now)
	if m, _ := session.ReadMeta("br1"); m.Links[0].State != "" {
		t.Fatalf("link = %+v, want no state from a read sent before it", m.Links[0])
	}
	// A read sent after the link finds it merged, as it was before the link: history, not news.
	w.pr = &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7",
		ClosedAt: linkedAt.Add(-time.Minute).Format(time.RFC3339), ObservedAt: now}
	recordWatchedLinkStates([]*prWatched{w}, now)
	if m, _ := session.ReadMeta("br1"); m.Links[0].State != "merged" {
		t.Fatalf("link = %+v, want merged recorded from the later read", m.Links[0])
	}
	if len(*sent) != 0 {
		t.Fatalf("sent %+v, want a merge from before the link left untold", *sent)
	}
}

// A link with no state yet is not given an answer sent before it was made, as owner or for the
// built-ins' conditions: it waits for a read of its own (#5658).
func TestCollectPRFeedbackSkipsAnAnswerSentBeforeAStatelessLink(t *testing.T) {
	f := newFeedbackFixture(t)
	linkedAt := f.now.Add(-time.Minute)
	link := session.WorkItemLink{Provider: "github", Key: "o/r#5", Role: session.LinkCreated, At: linkedAt.Format(time.RFC3339),
		URL: "https://github.com/o/r/pull/5"}
	f.session("a", link)
	pr := f.pr(5, "h5")
	pr.ObservedAt = linkedAt.Add(-2 * time.Minute)
	if got := collectPRFeedback(session.ListMetas(), f.now, true); len(got) != 0 {
		t.Fatalf("watched %d PRs, want none from an answer sent before the link", len(got))
	}
	pr.ObservedAt = linkedAt.Add(30 * time.Second)
	if got := collectPRFeedback(session.ListMetas(), f.now.Add(time.Minute), true); len(got) != 1 {
		t.Fatalf("watched %d PRs, want the PR once an answer sent after the link arrives", len(got))
	}
}

// A read sent inside the link's own second (At is stamped down) is the link's own first read, and
// a link time ahead of the clock (set back since) holds no read off: neither leaves the link
// stateless (#5658).
func TestRecordWatchedLinkStatesTakesAReadInTheLinksSecondAndIgnoresAFutureLinkTime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	capturePRNotices(t)
	now := time.Now().UTC()
	for i, c := range []struct {
		name     string
		at, read time.Time
	}{
		{"same second", now.Add(-time.Minute).Truncate(time.Second), now.Add(-time.Minute).Truncate(time.Second).Add(200 * time.Millisecond)},
		{"link time in the future", now.Add(time.Hour).Truncate(time.Second), now},
	} {
		name := "ts" + string(rune('a'+i))
		session.WriteMeta(session.Meta{Name: name, Dir: "/wt/" + name, Kind: session.KindClaude,
			Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkWorking, At: c.at.Format(time.RFC3339)}}})
		w := &prWatched{provider: "github", linkKey: "o/r#7", holders: []prHolder{{name: name, role: session.LinkWorking}},
			pr: &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", ObservedAt: c.read}}
		recordWatchedLinkStates([]*prWatched{w}, now)
		if m, _ := session.ReadMeta(name); m.Links[0].State != "open" {
			t.Errorf("%s: link = %+v, want the read recorded", c.name, m.Links[0])
		}
	}
}

// A link made while the sweep ran is a few seconds after the time the sweep began: that is not a
// clock set back, and a read sent before it still gives it no state (#5658).
func TestRecordWatchedLinkStatesStillHoldsOffAReadForALinkMadeDuringTheSweep(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	capturePRNotices(t)
	now := time.Now().UTC()
	linkedAt := now.Add(3 * time.Second).Truncate(time.Second)
	session.WriteMeta(session.Meta{Name: "ds1", Dir: "/wt/ds", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: session.LinkWorking, At: linkedAt.Format(time.RFC3339)}}})
	w := &prWatched{provider: "github", linkKey: "o/r#7", holders: []prHolder{{name: "ds1", role: session.LinkWorking}},
		pr: &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", ObservedAt: now.Add(-time.Minute)}}
	recordWatchedLinkStates([]*prWatched{w}, now)
	if m, _ := session.ReadMeta("ds1"); m.Links[0].State != "" {
		t.Fatalf("link = %+v, want no state from a read sent before the link", m.Links[0])
	}
}

// Of two sessions holding one PR with no state yet, the one linked before the merge is told even
// when the strongest and newest holder, linked after it, is not (#5658).
func TestRecordBranchPRsTellsAFirstReadMergeToTheHolderLinkedBeforeIt(t *testing.T) {
	f := newPRNoticeFixture(t)
	now := time.Now().UTC()
	closed := now.Add(-5 * time.Minute).Format(time.RFC3339)
	for name, linked := range map[string]time.Duration{"old": -10 * time.Minute, "new": -2 * time.Minute} {
		session.WriteMeta(session.Meta{Name: name, Dir: "/wt/" + name, Kind: session.KindClaude,
			Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", At: now.Add(linked).Format(time.RFC3339)}}})
	}
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: closed}
	f.poll(prRowsOf(merged, "old", "new"))
	f.poll(prRowsOf(merged, "old", "new"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.Kind != prMergedNotice || (*f.sent)[0].ev.SessionName != "old" {
		t.Fatalf("sent %+v, want one pr-merged, for the session linked before the merge", *f.sent)
	}
}

// An open PR's ready notice stays with the strongest holder, whatever state a weaker one has
// recorded (#5658).
func TestRecordBranchPRsKeepsAReadyNoticeWithTheStrongestHolder(t *testing.T) {
	f := newPRNoticeFixture(t)
	now := time.Now().UTC()
	session.WriteMeta(session.Meta{Name: "strong", Dir: "/wt/strong", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", At: now.Add(-time.Minute).Format(time.RFC3339)}}})
	session.WriteMeta(session.Meta{Name: "weak", Dir: "/wt/weak", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open", At: now.Add(-10 * time.Minute).Format(time.RFC3339)}}})
	ready := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "success", Mergeable: "MERGEABLE", Head: "h1"}
	f.poll(prRowsOf(ready, "strong", "weak"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.Kind != prReadyNotice || (*f.sent)[0].ev.SessionName != "strong" {
		t.Fatalf("sent %+v, want one pr-ready for the strongest holder", *f.sent)
	}
}

// Two list polls must not interleave from recording a merge to feeding it: a poll that read the
// recorded merge before the first had fed it would baseline it as history, and the merge would
// never be told.
func TestTwoPollsDoNotBaselineAMergeTheOtherIsAboutToTell(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: "t1"}
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	inner := prNoticesEngine
	prNoticesEngine = func() *watch.Engine {
		if calls.Add(1) == 1 {
			close(entered)
			<-release // the first poll stops before it feeds
		}
		return inner()
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		recordBranchPRs(prRowsOf(merged, "a"), time.Now())
	}()
	<-entered // the first poll has recorded the merge on the link
	if recordBranchPRsMu.TryLock() {
		recordBranchPRsMu.Unlock() // the first poll is still released and collected below
		t.Error("a poll between recording a merge and feeding it does not hold the poll lock")
	}
	second := make(chan struct{})
	go func() {
		defer wg.Done()
		defer close(second)
		recordBranchPRs(prRowsOf(merged, "a"), time.Now()) // reads the merge the first recorded
	}()
	select {
	case <-second: // it got through before the first fed the merge
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	wg.Wait()
	f.e.Tick(context.Background())
	if len(*f.sent) != 1 || (*f.sent)[0].once != "pr-merged|github:o/r#7|t1" {
		t.Fatalf("sent %+v, want the one pr-merged", *f.sent)
	}
}

// brokenWatchStore is a stored watch state whose reads fail while broken (an I/O error).
type brokenWatchStore struct {
	memWatchStore
	broken bool
}

func (b *brokenWatchStore) LoadState() (watch.State, bool, error) {
	if b.broken {
		return watch.State{}, false, errTest{}
	}
	st, ok := b.memWatchStore.Load()
	return st, ok, nil
}

// brokenWatchFixture is a PR notice fixture whose stored watch state can be made unreadable.
// restart is an Agent restart that reads it again; reread is the same process reading it again
// (the engine's retry), which keeps what it already put in the outbox.
func brokenWatchFixture(t *testing.T) (f *prNoticeFixture, store *brokenWatchStore, restart, reread func()) {
	f = newPRNoticeFixture(t)
	store = &brokenWatchStore{}
	reread = func() { f.e = watch.New(store, newWatchSink()) }
	restart = func() {
		reread()
		prNoticesSent.Clear()
		resetPRCloses()
	}
	restart()
	return f, store, restart, reread
}

// A merge polled while the watch state cannot be read is told by the poll itself, once, and
// is then recorded: the link may be gone before the read passes.
func TestAMergeSeenWhileTheWatchStateCannotBeReadIsToldOnce(t *testing.T) {
	f, store, restart, reread := brokenWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	open := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "pending", Mergeable: "MERGEABLE", Head: "h1"}
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: "2026-11-01T00:00:00Z"}
	f.poll(prRowsOf(open, "a"))

	store.broken = true
	restart()
	f.poll(prRowsOf(merged, "a"))
	if m, _ := session.ReadMeta("a"); len(*f.sent) != 1 || (*f.sent)[0].ev.Kind != prMergedNotice || m.Links[0].State != "merged" {
		t.Fatalf("while unreadable: sent %+v, link state %q, want the merge told and recorded", *f.sent, m.Links[0].State)
	}
	store.broken = false
	reread()
	f.poll(prRowsOf(merged, "a"))
	f.poll(prRowsOf(merged, "a"))
	if len(*f.sent) != 1 {
		t.Fatalf("sent %+v, want the merge told once", *f.sent)
	}
}

// A merge that cannot be put in the outbox while the watch state cannot be read is not recorded
// either, so a later poll tells it.
func TestAMergeNotQueuedWhileTheWatchStateCannotBeReadIsNotRecorded(t *testing.T) {
	f, store, restart, _ := brokenWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: "2026-11-01T00:00:00Z"}
	store.broken = true
	restart()
	ok := putPRNotice
	putPRNotice = func(string, notice.Event) error { return errTest{} }
	f.poll(prRowsOf(merged, "a"))
	if m, _ := session.ReadMeta("a"); m.Links[0].State != "open" {
		t.Fatalf("link state %q, want open kept while the notice is not queued", m.Links[0].State)
	}
	putPRNotice = ok
	f.poll(prRowsOf(merged, "a"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.Kind != prMergedNotice {
		t.Fatalf("sent %+v, want the merge told on the next poll", *f.sent)
	}
}

// What a poll reads of an open PR is recorded while the watch state cannot be read.
func TestPRFactsAreRecordedWhileTheWatchStateCannotBeRead(t *testing.T) {
	f, store, restart, _ := brokenWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	at := time.Now().Add(-time.Hour)
	failing := &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "failure", Mergeable: "MERGEABLE", Head: "h1", ObservedAt: at}
	f.poll(prRowsOf(failing, "a"))
	store.broken = true
	restart()
	passing := *failing
	passing.Checks, passing.ObservedAt = "success", at.Add(time.Minute)
	f.poll(prRowsOf(&passing, "a"))
	if m, _ := session.ReadMeta("a"); m.Links[0].Facts == nil || m.Links[0].Facts.Checks != "success" {
		t.Fatalf("facts = %+v, want the passing checks recorded", m.Links[0].Facts)
	}
}

// Told while the watch state cannot be read, a merge names the holder the engine would: the
// strongest link, whatever the order of the rows.
func TestAMergeToldWhileTheWatchStateCannotBeReadNamesTheStrongestHolder(t *testing.T) {
	f, store, restart, _ := brokenWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "weak", Dir: "/wt/weak", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open", At: "2026-11-02T00:00:00Z"}}})
	session.WriteMeta(session.Meta{Name: "strong", Dir: "/wt/strong", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "created", State: "open", At: "2026-11-01T00:00:00Z"}}})
	merged := &branchpr.PR{Number: 7, State: "merged", URL: "https://github.com/o/r/pull/7", ClosedAt: "2026-11-03T00:00:00Z"}
	store.broken = true
	restart()
	f.poll(prRowsOf(merged, "weak", "strong"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.SessionName != "strong" {
		t.Fatalf("sent %+v, want one notice naming strong", *f.sent)
	}
}

// bbMergeFixture is a Bitbucket PR two sessions may hold, polled open while the watch state can be
// read, with the real outbox. notices are the closes in it.
func bbMergeFixture(t *testing.T) (f *prNoticeFixture, store *brokenWatchStore, restart, reread func(), pr func(state, updated string) *branchpr.PR, notices func() []string) {
	t.Helper()
	f, store, restart, reread = brokenWatchFixture(t)
	putPRNotice = notice.PutOnce // capturePRNotices restores it
	pr = func(state, updated string) *branchpr.PR {
		return &branchpr.PR{Number: 7, State: state, URL: "https://bitbucket.org/w/r/pull-requests/7",
			Checks: "pending", Mergeable: "MERGEABLE", Head: "h1", ClosedAt: updated}
	}
	notices = func() (kinds []string) {
		for _, ev := range notice.List() {
			kinds = append(kinds, ev.Kind+":"+ev.SessionName)
		}
		return kinds
	}
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude, Links: bbLinks("open")})
	open := pr("open", "")
	open.ObservedAt = time.Now().Add(-2 * time.Hour) // before every read a test makes; without a time it is now
	f.poll(prRowsOf(open, "a"))
	return f, store, restart, reread, pr, notices
}

func bbLinks(state string) []session.WorkItemLink {
	return []session.WorkItemLink{{Provider: "bitbucket", Key: "w/r#7", Role: "working", State: state}}
}

// A Bitbucket merge polled while the watch state cannot be read is in the outbox before its last
// link can go, and the read that passes later, with nothing observing the PR again, adds nothing.
func TestABitbucketMergeSeenWhileTheWatchStateCannotBeReadSurvivesItsLastLink(t *testing.T) {
	f, store, restart, reread, pr, notices := bbMergeFixture(t)
	store.broken = true
	restart()
	f.poll(prRowsOf(pr("merged", "2026-11-01T00:00:00Z"), "a"))
	if m, _ := session.ReadMeta("a"); m.Links[0].State != "merged" {
		t.Fatalf("link state %q, want the told merge recorded", m.Links[0].State)
	}
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude}) // the last link goes
	store.broken = false
	reread()
	f.poll(nil)
	f.poll(nil)
	if got := notices(); len(got) != 1 || got[0] != prMergedNotice+":a" {
		t.Fatalf("outbox %v, want the merge once", got)
	}
}

// The merge told by the poll is the one the engine sees after the read passes, although a comment
// moved the PR's last update meanwhile: to the same holder, across an Agent restart, and to a
// session that linked the PR after its last link was gone.
func TestABitbucketMergeToldWhileTheWatchStateCannotBeReadIsNotToldAgainWhenItsUpdateMoves(t *testing.T) {
	for _, c := range []struct {
		name            string
		relink, restart bool
	}{{"same link", false, false}, {"same link, restarted", false, true}, {"another session's link, restarted", true, true}} {
		t.Run(c.name, func(t *testing.T) {
			f, store, restart, reread, pr, notices := bbMergeFixture(t)
			store.broken = true
			restart()
			f.poll(prRowsOf(pr("merged", "2026-11-01T00:00:00Z"), "a"))
			f.poll(prRowsOf(pr("merged", "2026-11-01T00:30:00Z"), "a")) // still unreadable
			if got := notices(); len(got) != 1 || got[0] != prMergedNotice+":a" {
				t.Fatalf("outbox %v while unreadable, want the merge once", got)
			}
			holder := "a"
			store.broken = false
			if c.restart {
				restart()
			} else {
				reread()
			}
			if c.relink {
				session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude})
				f.poll(nil) // the PR's subscription is retired
				holder = "b"
				session.WriteMeta(session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude, Links: bbLinks("")})
			}
			moved := pr("merged", "2026-11-01T01:00:00Z")
			f.poll(prRowsOf(moved, holder))
			f.poll(prRowsOf(moved, holder))
			st, _ := store.memWatchStore.Load()
			told := ""
			for _, s := range st.Subs {
				if s.ID == watch.BuiltinID(prNoticesPurpose, prSubject("bitbucket", "w/r#7", nil)) {
					told = s.Told["pr.merged"]
				}
			}
			if told != "2026-11-01T00:00:00Z" {
				t.Fatalf("the engine told %q, want it to have delivered the close under the version the poll told, or this proves nothing", told)
			}
			if got := notices(); len(got) != 1 || got[0] != prMergedNotice+":a" {
				t.Fatalf("outbox %v, want the merge once", got)
			}
		})
	}
}

// Two holders of one Bitbucket PR whose links see the merge on different polls, the PR updated in
// between, are told once while the watch state cannot be read.
func TestABitbucketMergeIsToldOnceToHoldersThatSeeItOnDifferentPolls(t *testing.T) {
	f, store, restart, _, pr, notices := bbMergeFixture(t)
	session.WriteMeta(session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude, Links: bbLinks("open")})
	store.broken = true
	restart()
	f.poll(prRowsOf(pr("merged", "2026-11-01T00:00:00Z"), "a"))
	f.poll(prRowsOf(pr("merged", "2026-11-01T01:00:00Z"), "a", "b"))
	if m, _ := session.ReadMeta("b"); m.Links[0].State != "merged" {
		t.Fatalf("b's link state %q, want the merge recorded", m.Links[0].State)
	}
	if got := notices(); len(got) != 1 {
		t.Fatalf("outbox %v, want the merge once", got)
	}
}

// The PR feedback tick tells a held link's merge itself. It and the engine, which sees the PR's
// branch later, share the version.
func TestABitbucketMergeToldByTheFeedbackTickIsNotToldAgainByTheEngine(t *testing.T) {
	f, _, _, _, pr, notices := bbMergeFixture(t)
	w := &prWatched{provider: "bitbucket", linkKey: "w/r#7", pr: pr("merged", "2026-11-01T00:00:00Z"), holders: []prHolder{{name: "a"}}}
	recordWatchedLinkStates([]*prWatched{w}, time.Now())
	if got := notices(); len(got) != 1 {
		t.Fatalf("setup: outbox %v, want the tick's notice", got)
	}
	f.poll(prRowsOf(pr("merged", "2026-11-01T01:00:00Z"), "a"))
	if got := notices(); len(got) != 1 {
		t.Fatalf("outbox %v, want the merge once", got)
	}
}

// A declined PR seen open again and declined once more is news again, whichever of the poll and
// the feedback tick saw it open; an open answer read before the close is no reopen.
func TestABitbucketPRDeclinedAgainAfterAReopenIsToldAgain(t *testing.T) {
	for _, by := range []string{"poll", "tick", "older answer"} {
		t.Run(by, func(t *testing.T) {
			f, store, restart, _, pr, notices := bbMergeFixture(t)
			store.broken = true
			restart()
			at := time.Now().Add(-time.Hour)
			declined := pr("closed", "2026-11-01T00:00:00Z")
			declined.ObservedAt = at
			f.poll(prRowsOf(declined, "a"))
			open := pr("open", "")
			open.ObservedAt = at.Add(time.Minute)
			want := 2
			switch by {
			case "poll":
				f.poll(prRowsOf(open, "a"))
			case "tick":
				recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: open, holders: []prHolder{{name: "a"}}}}, at)
			case "older answer":
				open.ObservedAt = at.Add(-time.Minute)
				f.poll(prRowsOf(open, "a"))
				want = 1
			}
			session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude, Links: bbLinks("open")})
			f.poll(prRowsOf(pr("closed", "2026-11-01T02:00:00Z"), "a"))
			if got := notices(); len(got) != want {
				t.Fatalf("outbox %v, want %d close notices", got, want)
			}
		})
	}
}

// With the watch state readable, the close after a reopen is told as it always was: whatever order
// the first close's delivery and the reopen take, and when its record cannot be removed.
func TestABitbucketCloseAfterAReopenIsToldWhileTheWatchStateIsReadable(t *testing.T) {
	for _, name := range []string{"open read sent before the poll that told the close", "reopened while the close is delivered", "record not removable"} {
		t.Run(name, func(t *testing.T) {
			f, _, _, _, pr, notices := bbMergeFixture(t)
			start := time.Now().Add(-time.Hour)
			read := func(state, updated string, after time.Duration) []session.Session {
				p := pr(state, updated)
				p.ObservedAt = start.Add(after)
				return prRowsOf(p, "a")
			}
			open := read("open", "", time.Minute)
			if name == "reopened while the close is delivered" {
				raced := false
				putPRNotice = func(once string, ev notice.Event) error {
					if !raced {
						raced = true
						recordBranchPRs(open, time.Now())
					}
					return notice.PutOnce(once, ev)
				}
			}
			f.poll(read("closed", "2026-11-01T00:00:00Z", 0))
			if got := notices(); len(got) != 1 {
				t.Fatalf("setup: outbox %v, want the first close", got)
			}
			if name == "record not removable" {
				if err := os.Chmod(prCloseIDs.Dir(), 0o500); err != nil {
					t.Fatal(err)
				}
			}
			f.poll(prRowsOf(open[0].PR, "a"))
			if err := os.Chmod(prCloseIDs.Dir(), 0o700); err != nil {
				t.Fatal(err)
			}
			f.poll(read("closed", "2026-11-01T02:00:00Z", 2*time.Minute))
			if got := notices(); len(got) != 2 {
				t.Fatalf("outbox %v, want both closes", got)
			}
		})
	}
}

// What a reopen ends stays ended across an Agent restart: the record on disk says open, a damaged
// one is replaced, and a closed read that lands after a newer open one is no close and moves nothing.
func TestAReopenEndsABitbucketCloseAcrossARestart(t *testing.T) {
	for _, c := range []string{"record", "damaged record", "late closed read"} {
		t.Run(c, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			resetPRCloses()
			const subject = "bitbucket:w/r#7"
			at := time.Now().Add(-time.Hour)
			open := func(after time.Duration) {
				notePRRead("bitbucket:w/r#7", &branchpr.PR{State: "open", ObservedAt: at.Add(after)})
			}
			settle := func(version string, after time.Duration) (string, error) {
				return settlePRClose(subject, &branchpr.PR{State: "closed", ClosedAt: version, ObservedAt: at.Add(after)})
			}
			open(0)
			if c == "late closed read" {
				open(2 * time.Minute)
				if _, err := settle("t1", time.Minute); !errors.Is(err, errPRReadLate) {
					t.Fatalf("a late closed read settled with %v, want errPRReadLate", err)
				}
			} else {
				if v, err := settle("t1", time.Minute); v != "t1" || err != nil {
					t.Fatalf("settled %q, %v", v, err)
				}
				if c == "damaged record" {
					if err := os.WriteFile(prCloseIDs.Path(prCloseIDKey(subject)), []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				open(2 * time.Minute)
			}
			resetPRCloses()
			if id, _, err := prCloseIDs.Load(prCloseIDKey(subject)); id.State != "open" || err != nil {
				t.Fatalf("the record on disk is %+v, %v, want the PR open", id, err)
			}
			if v, err := settle("t2", 3*time.Minute); v != "t2" || err != nil {
				t.Fatalf("settled %q, %v, want the next close under its own version", v, err)
			}
		})
	}
}

// A closed read from before a reopen, landing while the watch state cannot be read, is neither
// told nor recorded: on its own poll, in one poll with the open read, or in the feedback tick.
func TestABitbucketClosedReadFromBeforeAReopenIsNotTold(t *testing.T) {
	for _, by := range []string{"own poll", "same poll", "tick"} {
		t.Run(by, func(t *testing.T) {
			f, store, restart, _, pr, notices := bbMergeFixture(t)
			session.WriteMeta(session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude, Links: bbLinks("open")})
			store.broken = true
			restart()
			at := time.Now().Add(-time.Hour)
			read := func(state, updated string, after time.Duration) *branchpr.PR {
				p := pr(state, updated)
				p.ObservedAt = at.Add(after)
				return p
			}
			f.poll(prRowsOf(read("closed", "t1", 0), "b"))
			open, late := prRowsOf(read("open", "", 2*time.Minute), "b"), prRowsOf(read("closed", "t1-moved", time.Minute), "a")
			switch by {
			case "own poll":
				f.poll(open)
				f.poll(late)
			case "same poll":
				f.poll(append(late, open...))
			case "tick":
				f.poll(open)
				recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: late[0].PR, holders: []prHolder{{name: "a"}}}}, time.Now())
			}
			if m, _ := session.ReadMeta("a"); len(notices()) != 1 || m.Links[0].State != "open" {
				t.Fatalf("outbox %v, a's link %q, want the first close alone and open kept", notices(), m.Links[0].State)
			}
		})
	}
}

// The same with the watch state readable, when only the feedback tick saw the PR open (its notices
// off): the late closed read reaches neither the engine nor the link.
func TestABitbucketClosedReadFromBeforeAReopenTheTickSawIsNoObservation(t *testing.T) {
	f, _, _, _, pr, notices := bbMergeFixture(t)
	at := time.Now().Add(-time.Hour)
	open, late := pr("open", ""), pr("closed", "t1")
	open.ObservedAt, late.ObservedAt = at, at.Add(-time.Minute)
	recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: open}}, time.Now())
	f.poll(prRowsOf(late, "a"))
	if m, _ := session.ReadMeta("a"); len(notices()) != 0 || m.Links[0].State != "open" {
		t.Fatalf("outbox %v, link %q, want nothing told and open kept", notices(), m.Links[0].State)
	}
}

// Nor does a link with no state take the close of such a read, or a session without the link get
// one from it.
func TestABitbucketClosedReadFromBeforeAReopenIsNotRecordedOnANewLink(t *testing.T) {
	for _, by := range []string{"no link", "no state", "tick"} {
		t.Run(by, func(t *testing.T) {
			f, _, _, _, pr, _ := bbMergeFixture(t)
			at := time.Now().Add(-time.Hour)
			open, late := pr("open", ""), pr("closed", "t1")
			open.ObservedAt, late.ObservedAt = at, at.Add(-time.Minute)
			m := session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude}
			if by != "no link" {
				m.Links = bbLinks("")
			}
			session.WriteMeta(m)
			f.poll(prRowsOf(open, "a"))
			if by == "tick" {
				recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: late, holders: []prHolder{{name: "b"}}}}, time.Now())
			} else {
				f.poll(append(prRowsOf(open, "a"), prRowsOf(late, "b")...))
			}
			got, _ := session.ReadMeta("b")
			for _, l := range got.Links {
				if l.State != "" {
					t.Fatalf("b's link records %q from a read older than the reopen", l.State)
				}
			}
		})
	}
}

// The feedback tick feeds a reopen to the engine before it looks at the links. A list poll that
// reads the next close between the two must not pin it under the version of the first.
func TestABitbucketCloseReadWhileTheTickRecordsAReopenIsTold(t *testing.T) {
	f, _, _, _, pr, notices := bbMergeFixture(t)
	at := time.Now().Add(-time.Hour)
	read := func(state, updated string, after time.Duration) *branchpr.PR {
		p := pr(state, updated)
		p.ObservedAt = at.Add(after)
		return p
	}
	f.poll(prRowsOf(read("closed", "t1", 0), "a"))
	open := read("open", "", time.Minute)
	observePRRead(f.e, prSubject("bitbucket", "w/r#7", nil), open, time.Now()) // the tick, up to its links
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude, Links: bbLinks("open")})
	again := read("closed", "t2", 2*time.Minute)
	f.poll(prRowsOf(again, "a"))
	recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: open}}, time.Now())
	f.poll(prRowsOf(again, "a"))
	if got := notices(); len(got) != 2 {
		t.Fatalf("outbox %v, want both closes", got)
	}
}

// While the watch state cannot be read, a session that linked the PR after its merge records the
// merge as history. That is no notice, so it must not keep the one another link is owed.
func TestABitbucketMergeRecordedAsHistoryIsStillToldToAnOpenLink(t *testing.T) {
	f, store, restart, reread, pr, notices := bbMergeFixture(t)
	session.WriteMeta(session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude, Links: bbLinks("")})
	store.broken = true
	restart()
	merged := pr("merged", "2026-11-01T00:00:00Z")
	f.poll(prRowsOf(merged, "b"))
	if m, _ := session.ReadMeta("b"); len(notices()) != 0 || m.Links[0].State != "merged" {
		t.Fatalf("setup: outbox %v, b's link %q, want history", notices(), m.Links[0].State)
	}
	f.poll(prRowsOf(merged, "a", "b"))
	for _, n := range []string{"a", "b"} {
		session.WriteMeta(session.Meta{Name: n, Dir: "/wt", Kind: session.KindClaude})
	}
	store.broken = false
	reread()
	f.poll(nil)
	if got := notices(); len(got) != 1 || got[0] != prMergedNotice+":a" {
		t.Fatalf("outbox %v, want the merge told to a", got)
	}
}

// A reopen only the feedback tick saw (its notices off, so the engine's cursor still holds the
// first close) ends the close for every teller, also after a restart.
func TestABitbucketReopenSeenOnlyByTheTickLetsTheNextCloseBeTold(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run("restarted="+strconv.FormatBool(restarted), func(t *testing.T) {
			f, _, restart, _, pr, notices := bbMergeFixture(t)
			session.WriteMeta(session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude, Links: bbLinks("open")})
			tick := func(p *branchpr.PR) {
				recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: p, holders: []prHolder{{name: "b"}}}}, time.Now())
			}
			f.poll(prRowsOf(pr("closed", "t1"), "a"))
			tick(pr("closed", "t1"))
			tick(pr("open", ""))
			if restarted {
				restart()
			}
			again := pr("closed", "t2")
			f.poll(prRowsOf(again, "a"))
			tick(again)
			if got := notices(); len(got) != 2 {
				t.Fatalf("outbox %v, want both closes", got)
			}
		})
	}
}

// A close told by an Agent from before the records, or whose record is damaged, is not told under a
// newer version while the watch state cannot be read, whether or not the session told still holds
// the PR: the link is left open, and the engine settles it once the read passes.
func TestABitbucketCloseToldWithoutAUsableRecordIsLeftToTheEngine(t *testing.T) {
	for _, damaged := range []bool{false, true} {
		for _, unlinked := range []bool{false, true} {
			t.Run("damaged="+strconv.FormatBool(damaged)+",unlinked="+strconv.FormatBool(unlinked), func(t *testing.T) {
				f, store, restart, reread, pr, notices := bbMergeFixture(t)
				session.WriteMeta(session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude, Links: bbLinks("open")})
				f.poll(prRowsOf(pr("merged", "2026-11-01T00:00:00Z"), "a"))
				key := prCloseIDKey(prSubject("bitbucket", "w/r#7", nil))
				if damaged {
					if err := os.WriteFile(prCloseIDs.Path(key), []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
				} else if err := os.RemoveAll(prCloseIDs.Dir()); err != nil { // as an older Agent left it
					t.Fatal(err)
				}
				holders := []string{"a", "b"}
				if unlinked {
					session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude})
					holders = holders[1:]
				}
				store.broken = true
				restart()
				moved := pr("merged", "2026-11-01T01:00:00Z")
				f.poll(prRowsOf(moved, holders...))
				if m, _ := session.ReadMeta("b"); len(notices()) != 1 || m.Links[0].State != "open" {
					t.Fatalf("while unreadable: outbox %v, b's link %q, want nothing new and open kept", notices(), m.Links[0].State)
				}
				store.broken = false
				reread()
				f.poll(prRowsOf(moved, holders...))
				if m, _ := session.ReadMeta("b"); len(notices()) != 1 || m.Links[0].State != "merged" {
					t.Fatalf("once readable: outbox %v, b's link %q, want nothing new and the merge recorded", notices(), m.Links[0].State)
				}
				if damaged {
					return
				}
				// Taken over now, it still may have been told under a version nobody knows.
				session.WriteMeta(session.Meta{Name: "c", Dir: "/wt/c", Kind: session.KindClaude, Links: bbLinks("open")})
				store.broken = true
				restart()
				f.poll(prRowsOf(moved, "c"))
				if m, _ := session.ReadMeta("c"); len(notices()) != 1 || m.Links[0].State != "open" {
					t.Fatalf("after the takeover: outbox %v, c's link %q, want nothing new and open kept", notices(), m.Links[0].State)
				}
			})
		}
	}
}

// A merge an older Agent's feedback tick told is on no cursor of the engine's: nothing but its link
// and the outbox marker knows it, and it is still not told again while the watch state is unreadable.
func TestABitbucketMergeToldByAnOlderAgentsTickIsNotToldAgain(t *testing.T) {
	f, store, restart, _, pr, notices := bbMergeFixture(t)
	session.WriteMeta(session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude, Links: bbLinks("open")})
	recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: pr("merged", "t1"), holders: []prHolder{{name: "a"}}}}, time.Now())
	if got := notices(); len(got) != 1 {
		t.Fatalf("setup: outbox %v, want the tick's notice", got)
	}
	if err := os.RemoveAll(prCloseIDs.Dir()); err != nil { // an older Agent kept none
		t.Fatal(err)
	}
	restart()
	f.poll(nil) // the watch state is read, b's PR not answered yet
	store.broken = true
	restart()
	f.poll(prRowsOf(pr("merged", "t2"), "b"))
	if m, _ := session.ReadMeta("b"); len(notices()) != 1 || m.Links[0].State != "open" {
		t.Fatalf("outbox %v, b's link %q, want nothing new and open kept", notices(), m.Links[0].State)
	}
}

// A merge with no record is told under the teller's own version. An open read from before it that
// lands later must not begin a record: the same merge, updated since, would pass for a new one.
// Told by the tick or left to the engine by the poll, the merge is remembered for that.
func TestALateOpenReadDoesNotBeginARecordAfterABitbucketMerge(t *testing.T) {
	for _, by := range []string{"tick", "poll"} {
		t.Run(by, func(t *testing.T) {
			f, store, restart, _, pr, notices := bbMergeFixture(t)
			session.WriteMeta(session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude, Links: bbLinks("open")})
			if err := os.RemoveAll(prCloseIDs.Dir()); err != nil { // an older Agent kept none
				t.Fatal(err)
			}
			store.broken = true
			restart()
			at := time.Now().Add(-time.Hour)
			open, merged := pr("open", ""), pr("merged", "t1")
			open.ObservedAt, merged.ObservedAt = at, at.Add(time.Minute)
			want := 0
			if by == "tick" {
				recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: merged, holders: []prHolder{{name: "a"}}}}, time.Now())
				want = 1
			} else {
				f.poll(prRowsOf(merged, "b"))
			}
			f.poll(prRowsOf(open, "b"))
			f.poll(prRowsOf(pr("merged", "t2"), "b"))
			if m, _ := session.ReadMeta("b"); len(notices()) != want || m.Links[0].State != "open" {
				t.Fatalf("outbox %v, b's link %q, want %d notices and open kept", notices(), m.Links[0].State, want)
			}
		})
	}
}

// An open read from before a merge the feedback tick took is late too: it neither reopens a link
// nor tells the PR ready.
func TestALateOpenReadAfterABitbucketMergeIsNoObservation(t *testing.T) {
	f, _, _, _, pr, notices := bbMergeFixture(t)
	session.WriteMeta(session.Meta{Name: "b", Dir: "/wt/b", Kind: session.KindClaude, Links: bbLinks("merged")})
	at := time.Now().Add(-time.Hour)
	ready, merged := pr("open", ""), pr("merged", "t1")
	ready.Checks, ready.ObservedAt, merged.ObservedAt = "success", at, at.Add(time.Minute)
	tick := func(p *branchpr.PR, name string) {
		recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: p, holders: []prHolder{{name: name}}}}, time.Now())
	}
	tick(merged, "a")
	f.poll(prRowsOf(ready, "b"))
	tick(ready, "b")
	if m, _ := session.ReadMeta("b"); m.Links[0].State != "merged" {
		t.Fatalf("b's link %q, want the late open read not recorded", m.Links[0].State)
	}
	if got := notices(); len(got) != 1 || got[0] != prMergedNotice+":a" {
		t.Fatalf("outbox %v, want the merge alone", got)
	}
}

// The wall clock can be set back across a restart. The reads of the new process are still newer
// than what the old one recorded.
func TestABitbucketMergeIsToldAfterTheClockWasSetBackAcrossARestart(t *testing.T) {
	f, _, restart, _, pr, notices := bbMergeFixture(t) // recorded open two hours ago
	restart()
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude, Links: bbLinks("open")}) // facts of the old clock aside
	at := time.Now().Add(-5 * time.Hour)
	open, merged := pr("open", ""), pr("merged", "t1")
	open.ObservedAt, merged.ObservedAt = at, at.Add(time.Minute)
	prReads.at = nil // as a new process begins
	f.poll(prRowsOf(open, "a"))
	f.poll(prRowsOf(merged, "a"))
	if m, _ := session.ReadMeta("a"); len(notices()) != 1 || m.Links[0].State != "merged" {
		t.Fatalf("outbox %v, link %q, want the merge told and recorded", notices(), m.Links[0].State)
	}
}

// Without an open read there is no reopen to see, but a late read of an earlier state is still late:
// it must not take the record of the merge that followed, or the merge is told again.
func TestALateDeclinedReadDoesNotReplaceABitbucketMerge(t *testing.T) {
	f, store, restart, _, pr, notices := bbMergeFixture(t)
	for _, n := range []string{"b", "c"} {
		session.WriteMeta(session.Meta{Name: n, Dir: "/wt/" + n, Kind: session.KindClaude, Links: bbLinks("open")})
	}
	at := time.Now().Add(-time.Hour)
	read := func(state, updated string, after time.Duration, name string) []session.Session {
		p := pr(state, updated)
		p.ObservedAt = at.Add(after)
		return prRowsOf(p, name)
	}
	store.broken = true
	restart()
	f.poll(read("merged", "t3", 3*time.Minute, "b"))
	f.poll(read("closed", "t1", time.Minute, "a"))
	if m, _ := session.ReadMeta("a"); m.Links[0].State != "open" {
		t.Fatalf("a's link %q, want the late read not recorded", m.Links[0].State)
	}
	// In one poll, the late row of the stronger holder does not hide the newer one.
	f.poll(append(read("closed", "t1", time.Minute, "a"), read("merged", "t4", 4*time.Minute, "c")...))
	if m, _ := session.ReadMeta("c"); m.Links[0].State != "merged" {
		t.Fatalf("c's link %q, want the merge recorded", m.Links[0].State)
	}
	if got := notices(); len(got) != 1 || got[0] != prMergedNotice+":b" {
		t.Fatalf("outbox %v, want the merge once", got)
	}
}

// Declined, then merged without an open read in between, is two closes.
func TestABitbucketMergeAfterADeclineIsToldWithoutAnOpenRead(t *testing.T) {
	f, _, _, _, pr, notices := bbMergeFixture(t)
	f.poll(prRowsOf(pr("closed", "t1"), "a"))
	f.poll(prRowsOf(pr("merged", "t2"), "a"))
	if got := notices(); len(got) != 2 {
		t.Fatalf("outbox %v, want the decline and the merge", got)
	}
}

// Only an open read begins a record, and it is written once: not again on every poll, again when
// the write failed.
func TestABitbucketRecordBeginsWithAnOpenRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetPRCloses()
	const subject = "bitbucket:w/r#7"
	path := prCloseIDs.Path(prCloseIDKey(subject))
	for _, v := range []string{"t1", "t2"} {
		if got, err := settlePRClose(subject, &branchpr.PR{State: "merged", ClosedAt: v}); got != v || err != nil {
			t.Fatalf("settled %q, %v, want the read's own version", got, err)
		}
	}
	notePRRead("github:o/r#7", &branchpr.PR{State: "open"})
	if _, err := os.Stat(prCloseIDs.Dir()); !os.IsNotExist(err) {
		t.Fatalf("stat = %v, want no record of a PR not seen open, or of a GitHub one", err)
	}
	if err := errors.Join(os.MkdirAll(prCloseIDs.Dir(), 0o700), os.Chmod(prCloseIDs.Dir(), 0o500)); err != nil {
		t.Fatal(err)
	}
	notePRRead(subject, &branchpr.PR{State: "open"})
	if err := os.Chmod(prCloseIDs.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	notePRRead(subject, &branchpr.PR{State: "open"})
	if err := os.Remove(path); err != nil {
		t.Fatalf("the record was not written on the read after a failed write: %v", err)
	}
	notePRRead(subject, &branchpr.PR{State: "open"})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stat = %v, want a steady poll to write nothing", err)
	}
}

// When the version of a Bitbucket close cannot be read or cannot be kept, the close is neither told
// nor recorded, and a later poll tells it.
func TestABitbucketMergeWhoseVersionCannotBeKeptIsTriedAgain(t *testing.T) {
	for _, c := range []struct {
		name           string
		damage, repair func(path string) error // path is the close's record
	}{
		{"unreadable", func(path string) error { // a good record that a write could still replace
			return errors.Join(os.WriteFile(path, []byte(`{"state":"merged","version":"t0"}`), 0o600), os.Chmod(path, 0))
		}, func(path string) error { return os.Chmod(path, 0o600) }},
		{"unwritable", func(path string) error { return os.Chmod(filepath.Dir(path), 0o500) },
			func(path string) error { return os.Chmod(filepath.Dir(path), 0o700) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, store, restart, _, pr, notices := bbMergeFixture(t)
			store.broken = true
			restart()
			path := prCloseIDs.Path(prCloseIDKey(prSubject("bitbucket", "w/r#7", nil)))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := c.damage(path); err != nil {
				t.Fatal(err)
			}
			merged := pr("merged", "2026-11-01T00:00:00Z")
			f.poll(prRowsOf(merged, "a"))
			m, _ := session.ReadMeta("a")
			before := notices()
			if err := c.repair(path); err != nil { // before any Fatal: the temp dir must be removable
				t.Fatal(err)
			}
			if len(before) != 0 || m.Links[0].State != "open" {
				t.Fatalf("outbox %v, link state %q, want nothing told and open kept", before, m.Links[0].State)
			}
			f.poll(prRowsOf(merged, "a"))
			if m, _ := session.ReadMeta("a"); len(notices()) != 1 || m.Links[0].State != "merged" {
				t.Fatalf("outbox %v, link state %q, want the merge told and recorded", notices(), m.Links[0].State)
			}
		})
	}
}

// What a teller outside the engine gets for a close, read by read.
func TestSettlePRCloseByReadOrderAndRecord(t *testing.T) {
	const subject = "bitbucket:w/r#7"
	at := time.Now().Add(-time.Hour)
	type read struct {
		state, version string
		after          time.Duration
	}
	for _, c := range []struct {
		name   string
		before []read
		file   func(path string) error // done to the record by then, with a restart
		last   read
		want   string
		err    bool
	}{
		{name: "an older read of the same close shares its version",
			before: []read{{"open", "", 0}, {"merged", "t2", 2 * time.Minute}}, last: read{"merged", "t1", time.Minute}, want: "t2"},
		{name: "an older open read does not move the PR's open time back",
			before: []read{{"open", "", 3 * time.Minute}, {"open", "", time.Minute}}, last: read{"closed", "t2", 2 * time.Minute}, err: true},
		{name: "a close never seen open shares no version",
			before: []read{{"merged", "t1", 0}}, last: read{"merged", "t2", time.Minute}, want: "t2"},
		{name: "a record that cannot be read", before: []read{{"open", "", 0}, {"merged", "t1", time.Minute}},
			file: func(path string) error { return os.Chmod(path, 0) }, last: read{"merged", "t2", 2 * time.Minute}, err: true},
		{name: "a damaged record is none", before: []read{{"open", "", 0}, {"merged", "t1", time.Minute}},
			file: func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) }, last: read{"merged", "t2", 2 * time.Minute}, want: "t2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			resetPRCloses()
			prOf := func(r read) *branchpr.PR {
				return &branchpr.PR{State: r.state, ClosedAt: r.version, ObservedAt: at.Add(r.after)}
			}
			for _, r := range c.before {
				notePRRead(subject, prOf(r))
				if r.state != "open" {
					if _, err := settlePRClose(subject, prOf(r)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if c.file != nil {
				if err := c.file(prCloseIDs.Path(prCloseIDKey(subject))); err != nil {
					t.Fatal(err)
				}
				resetPRCloses()
			}
			got, err := settlePRClose(subject, prOf(c.last))
			if got != c.want || (err != nil) != c.err {
				t.Fatalf("settled %q, %v, want %q, error %v", got, err, c.want, c.err)
			}
			// The engine is not fed a late read another teller overtook, and is fed the rest whatever the record.
			if pr, nerr := namedPRClose(subject, prOf(c.last), nil); (pr == nil) != errors.Is(err, errPRReadLate) {
				t.Fatalf("named %+v, %v, want nothing for a late read alone (%v)", pr, nerr, err)
			}
		})
	}
}

// The reads of a PR with no record are ordered too, by the newest state it showed.
func TestNotePRReadOrdersClosesWithoutARecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetPRCloses()
	at := time.Now().Add(-time.Hour)
	for i, r := range []struct {
		state string
		after time.Duration
		late  bool
	}{{"closed", time.Minute, false}, {"merged", 3 * time.Minute, false}, {"open", 2 * time.Minute, true}, {"closed", time.Minute, true}, {"open", 4 * time.Minute, false}} {
		if late := notePRRead("bitbucket:w/r#7", &branchpr.PR{State: r.state, ObservedAt: at.Add(r.after)}); late != r.late {
			t.Fatalf("read %d (%s): late = %v, want %v", i, r.state, late, r.late)
		}
	}
}

// Writing a record removes the ones whose notification markers are gone by now.
func TestPRCloseRecordsArePruned(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetPRCloses()
	notePRRead("bitbucket:w/r#1", &branchpr.PR{State: "open"})
	old := prCloseIDs.Path(prCloseIDKey("bitbucket:w/r#1"))
	past := time.Now().Add(-prCloseIDKeep - time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	prCloses.pruned = time.Time{} // an hour later
	notePRRead("bitbucket:w/r#2", &branchpr.PR{State: "open"})
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("stat = %v, want the old record pruned", err)
	}
	notePRRead("bitbucket:w/r#3", &branchpr.PR{State: "merged", ObservedAt: time.Now().Add(-prReadsKeep)}) // no record, so no file
	prCloses.pruned = time.Time{}
	notePRRead("bitbucket:w/r#4", &branchpr.PR{State: "open"})
	if len(prCloses.known) != 2 {
		t.Fatalf("%d records kept in memory, want the pruned one and the one without a record gone", len(prCloses.known))
	}
}

// A poll that began while the watch state could not be read must not sync the PR notices even if
// the engine's retry read passes mid-poll: it would retire the notice of a PR this poll did not
// feed. The next poll syncs them.
func TestAPollBegunWhileTheWatchStateCannotBeReadDoesNotRetireNoticesWhenTheReadPassesMidPoll(t *testing.T) {
	f, store, restart, reread := brokenWatchFixture(t)
	for _, n := range []string{"a", "b"} {
		session.WriteMeta(session.Meta{Name: n, Dir: "/wt/" + n, Kind: session.KindClaude,
			Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#" + map[string]string{"a": "7", "b": "8"}[n], Role: "working", State: "open"}}})
	}
	prOf := func(n int, state string) *branchpr.PR {
		return &branchpr.PR{Number: n, State: state, URL: "https://github.com/o/r/pull/" + strconv.Itoa(n),
			Checks: "pending", Mergeable: "MERGEABLE", Head: "h1", ClosedAt: "2026-11-01T00:00:00Z"}
	}
	rows := func(aState string) []session.Session {
		return append(prRowsOf(prOf(7, aState), "a"), prRowsOf(prOf(8, "open"), "b")...)
	}
	subOf := func(key string) (live, retired bool) {
		st, _ := store.memWatchStore.Load()
		id := watch.BuiltinID(prNoticesPurpose, prSubject("github", key, nil))
		for _, s := range st.Subs {
			if s.ID == id && !s.Done {
				live = true
			}
		}
		_, retired = st.Retired[id]
		return live, retired
	}
	f.poll(rows("open"))
	if live, _ := subOf("o/r#8"); !live {
		t.Fatal("setup: the notice of PR 8 is not subscribed")
	}

	store.broken = true
	restart()
	// The read passes while this poll tells the merge of PR 7, before it reaches its end.
	ok := putPRNotice
	passed := false
	putPRNotice = func(once string, ev notice.Event) error {
		store.broken = false
		reread() // the engine, its read passed
		passed = true
		return ok(once, ev)
	}
	// Only PR 7 is in this poll's list: PR 8 is a notice this poll did not feed.
	recordBranchPRs(prRowsOf(prOf(7, "merged"), "a"), time.Now())
	putPRNotice = ok
	if !passed || !f.e.TakesBuiltins() {
		t.Fatal("setup: the read did not pass mid-poll, the test would prove nothing")
	}
	if live, retired := subOf("o/r#8"); !live || retired {
		t.Fatalf("PR 8's notice live=%v retired=%v after a poll that began unreadable, want it kept", live, retired)
	}
	// The next poll begins with the read passed and syncs: PR 8, not in its list, is retired. A
	// sync that never ran would leave it live.
	f.poll(prRowsOf(prOf(7, "merged"), "a"))
	if live, _ := subOf("o/r#8"); live {
		t.Fatal("PR 8's notice is still live after a full poll that did not list it")
	}
}

// Two polls list the same links, and the one that looked the PR up first feeds it last: its older
// read must not reach the engine after the newer one. The ready head h1 of the older read was
// already superseded by a push whose checks still run, so telling it would be wrong.
func TestAnOlderReadFedAfterANewerOneDoesNotReachTheEngine(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	url := "https://github.com/o/r/pull/7"
	start := time.Now()
	f.poll(prRowsOf(&branchpr.PR{Number: 7, State: "open", URL: url, Checks: "pending", Mergeable: "MERGEABLE", Head: "h1", ObservedAt: start}, "a"))
	older := &branchpr.PR{Number: 7, State: "open", URL: url, Checks: "success", Mergeable: "MERGEABLE", Head: "h1", ObservedAt: start.Add(time.Second)}
	newer := &branchpr.PR{Number: 7, State: "open", URL: url, Checks: "pending", Mergeable: "MERGEABLE", Head: "h2", ObservedAt: start.Add(2 * time.Second)}
	listedByA := prRowsOf(older, "a") // poll A lists the links before poll B records its read
	f.poll(prRowsOf(newer, "a"))
	f.poll(listedByA)
	if len(*f.sent) != 0 {
		t.Fatalf("sent %+v, want nothing: the ready read is older than the one the engine holds", *f.sent)
	}
	// A later read is fed as usual.
	ready := *newer
	ready.Checks, ready.ObservedAt = "success", start.Add(3*time.Second)
	f.poll(prRowsOf(&ready, "a"))
	if len(*f.sent) != 1 || (*f.sent)[0].once != "pr-ready|github:o/r#7|h2" {
		t.Fatalf("sent %+v, want one pr-ready for h2", *f.sent)
	}
}

// observePRRead skips an answer read before the newest one the engine took, and feeds one that
// carries no read time without letting it move the order.
func TestObservePRReadSkipsAnOlderAnswerAndFeedsOneWithoutReadTime(t *testing.T) {
	f := newPRNoticeFixture(t)
	subject := prSubject("github", "o/r#7", nil)
	f.e.SyncBuiltins(prNoticesPurpose, []watch.BuiltinSpec{{Subject: subject, Owner: "a", Ref: "o/r#7",
		URL: "https://github.com/o/r/pull/7", Types: prNoticeTypes, Notify: watch.NotifyMember}})
	// Read two days ago, as a cache holds an answer through a long provider outage: the order is
	// kept from when it was fed.
	start := time.Now().Add(-48 * time.Hour)
	pr := func(head string, at time.Time) *branchpr.PR {
		return &branchpr.PR{Number: 7, State: "open", URL: "https://github.com/o/r/pull/7", Checks: "success", Mergeable: "MERGEABLE", Head: head, ObservedAt: at}
	}
	var fedHeads []string
	observe := func(p *branchpr.PR) {
		observePRRead(f.e, subject, p, time.Now())
		f.e.Tick(context.Background())
		fedHeads = fedHeads[:0]
		for _, s := range *f.sent {
			fedHeads = append(fedHeads, s.once)
		}
	}
	observe(pr("h2", start.Add(time.Minute)))
	observe(pr("h1", start)) // older: skipped
	if len(fedHeads) != 1 || fedHeads[0] != "pr-ready|github:o/r#7|h2" {
		t.Fatalf("sent %v, want only the newer read's pr-ready", fedHeads)
	}
	observe(pr("h3", time.Time{})) // no read time: fed
	if len(fedHeads) != 2 || fedHeads[1] != "pr-ready|github:o/r#7|h3" {
		t.Fatalf("sent %v, want the answer without a read time fed", fedHeads)
	}
	observe(pr("h0", start.Add(time.Second))) // the answer without a read time moved nothing
	if len(fedHeads) != 2 {
		t.Fatalf("sent %v, want an answer older than the newest timed one still skipped", fedHeads)
	}
	observe(pr("h4", start.Add(time.Minute))) // the same read time is the same read: fed
	if len(fedHeads) != 3 || fedHeads[2] != "pr-ready|github:o/r#7|h4" {
		t.Fatalf("sent %v, want an answer with the newest read time fed", fedHeads)
	}
}

// A poll whose read of a merge is older than one the engine already took (here the PR feedback
// tick, while a conflict notice of its was still owed) neither feeds nor records it: recorded, the
// next poll would baseline the merge as history for the PR notice this poll made, and it would
// never be told.
func TestAMergeReadBeforeOneTheEngineTookIsLeftForTheNextPoll(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "open"}}})
	url := "https://github.com/o/r/pull/7"
	subject := prSubject("github", "o/r#7", nil)
	f.e.SyncBuiltins(prFeedbackConflictPurpose, []watch.BuiltinSpec{{Subject: subject, Owner: "a", Ref: "o/r#7",
		URL: url, Types: []string{"pr.conflict"}, Notify: watch.NotifyMember}})
	start := time.Now()
	merged := func(at time.Time) *branchpr.PR {
		return &branchpr.PR{Number: 7, State: "merged", URL: url, ClosedAt: "2026-12-01T00:00:00Z", ObservedAt: at}
	}
	observePRRead(f.e, subject, merged(start.Add(2*time.Second)), time.Now())
	f.poll(prRowsOf(merged(start.Add(time.Second)), "a"))
	if m, _ := session.ReadMeta("a"); m.Links[0].State != "open" || m.Links[0].Facts != nil {
		t.Fatalf("link = %+v, want the older read left unrecorded", m.Links[0])
	}
	f.poll(prRowsOf(merged(start.Add(2*time.Second)), "a"))
	if len(*f.sent) != 1 || (*f.sent)[0].once != "pr-merged|github:o/r#7|2026-12-01T00:00:00Z" {
		t.Fatalf("sent %+v, want the merge told once", *f.sent)
	}
	if m, _ := session.ReadMeta("a"); m.Links[0].State != "merged" {
		t.Fatalf("link = %+v, want the merge recorded with the read that was fed", m.Links[0])
	}
}
