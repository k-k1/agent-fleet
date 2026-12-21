package sessionx

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The held flag only exists in the work-item panel's read, which the cache keeps beside its
// snapshot and the chip shows over it. A link's facts are built from the snapshot, so they must
// ask the cache for it: through the real cache, a panel read that found every pending check held
// reaches the stored link, and the next full read replaces it.
func TestRecordBranchPRsCarriesThePanelsHeldReadToTheLink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":{"r0":{"owner":{"login":"o"},"pullRequest":{"number":9,"state":"OPEN","isDraft":false,`+
			`"url":"https://github.com/o/r/pull/9","headRepositoryOwner":{"login":"o"},`+
			`"commits":{"nodes":[{"commit":{"oid":"abc1234def","statusCheckRollup":{"state":"PENDING"}}}]}}}}}`)
	}))
	defer srv.Close()
	c := branchpr.New(func() (string, error) { return "tok", nil })
	c.Endpoint = srv.URL
	old := sessionPRs
	sessionPRs = c
	defer func() { sessionPRs = old }()

	session.WriteMeta(session.Meta{Name: "hp1", Dir: "/wt/hp", Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "hp2", Dir: "/wt/hp2", Kind: session.KindClaude})
	read := func() *branchpr.PR {
		t.Helper()
		pr, err := c.FetchOne(context.Background(), branchpr.Key{Repo: "o/r", Number: 9}, time.Now())
		if err != nil || pr.Checks != "pending" || pr.AwaitingApproval {
			t.Fatalf("snapshot = %+v, %v, want pending and no flag (the list cannot tell)", pr, err)
		}
		return pr
	}
	recordAs := func(name, dir string, pr *branchpr.PR) *session.PRFacts {
		t.Helper()
		m, _ := session.ReadMeta(name)
		recordBranchPRs([]session.Session{{Name: name, Dir: dir, PR: pr, Links: session.LinksOf(m)}}, time.Now())
		m, _ = session.ReadMeta(name)
		if len(m.Links) != 1 {
			t.Fatalf("links=%+v, want o/r#9 alone", m.Links)
		}
		return m.Links[0].Facts
	}
	record := func(pr *branchpr.PR) *session.PRFacts { return recordAs("hp1", "/wt/hp", pr) }

	snap := read()
	if f := record(snap); f == nil || f.Checks != "pending" || f.AwaitingApproval {
		t.Fatalf("facts=%+v, want pending that is not a wait before any panel read", f)
	}
	time.Sleep(2 * time.Millisecond)
	at := time.Now()
	if !c.NoteRead("o/r", 9, branchpr.Read{At: at, State: "open", Head: "abc1234def", ChecksRead: true,
		Checks: "pending", ChecksPending: true, ChecksHeld: true}) {
		t.Fatal("the panel read was not kept")
	}
	if f := record(snap); f == nil || !f.AwaitingApproval || f.Checks != "pending" || f.ObservedAt != at.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("facts=%+v, want the wait as of the panel read at %v", f, at)
	}
	// A fork's PR with a held workflow has no check run: the snapshot says no checks (or green for
	// its other checks), and the panel's read still makes it a wait, as it does on the chip.
	green := *snap // a copy: the cache hands the same pointer to every caller
	green.Checks, green.ChecksPending, green.Mergeable = "success", false, "MERGEABLE"
	if !green.Ready() {
		t.Fatalf("snapshot %+v is not ready, so the test would not show the wait taking the verdict away", green)
	}
	if f := recordAs("hp2", "/wt/hp2", &green); f == nil || !f.AwaitingApproval || f.Checks != "pending" || f.Ready {
		t.Fatalf("facts=%+v, want the read's wait, pending and not ready, over a snapshot with other checks green", f)
	}
	// The next full read is newer than the panel's: the list cannot tell held from running.
	time.Sleep(2 * time.Millisecond)
	if f := record(read()); f == nil || f.AwaitingApproval || f.Checks != "pending" {
		t.Fatalf("facts=%+v, want the wait replaced by the newer full read", f)
	}
}
