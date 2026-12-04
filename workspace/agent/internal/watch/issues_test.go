package watch

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	issuePath3 = "/repos/o/r/issues/3"
	gqlPath    = "/graphql"
)

func issueBody(state, reason, closedAt string, labels ...string) map[string]any {
	ls := []any{}
	for _, l := range labels {
		ls = append(ls, map[string]any{"name": l})
	}
	return map[string]any{"state": state, "state_reason": reason, "closed_at": closedAt,
		"html_url": "https://github.com/o/r/issues/3", "labels": ls}
}

// gqlIssue is a GraphQL answer for the detail read. closer is nil, a PR number, or a commit oid.
func gqlIssue(closedAt string, closer any, reopenedAt, labeledAt, label string, closedBy ...int) map[string]any {
	nodes := func(n map[string]any) map[string]any {
		if n == nil {
			return map[string]any{"nodes": []any{}}
		}
		return map[string]any{"nodes": []any{n}}
	}
	pr := func(n int, merged bool) map[string]any {
		return map[string]any{"__typename": "PullRequest", "number": n, "merged": merged,
			"url": "https://github.com/o/r/pull/" + itoa(n), "repository": map[string]any{"nameWithOwner": "O/R"}}
	}
	var closed, reopened, labeled map[string]any
	if closedAt != "" {
		closed = map[string]any{"createdAt": closedAt}
		switch c := closer.(type) {
		case int:
			closed["closer"] = pr(c, true)
		case string:
			closed["closer"] = map[string]any{"__typename": "Commit", "abbreviatedOid": c, "url": "https://github.com/o/r/commit/" + c}
		}
	}
	if reopenedAt != "" {
		reopened = map[string]any{"createdAt": reopenedAt}
	}
	if labeledAt != "" {
		labeled = map[string]any{"createdAt": labeledAt, "label": map[string]any{"name": label}}
	}
	by := []any{}
	for i, n := range closedBy {
		by = append(by, pr(n, i == 0))
	}
	return map[string]any{"data": map[string]any{"repository": map[string]any{"issue": map[string]any{
		"closed": nodes(closed), "reopened": nodes(reopened), "labeled": nodes(labeled),
		"closedByPullRequestsReferences": map[string]any{"nodes": by},
	}}}}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestIssuesKindForAndParse(t *testing.T) {
	cases := []struct {
		ref   string
		types []string
		want  string
	}{
		{"o/r#3", []string{"issue.closed"}, IssuesKind},
		{"#3", []string{"pr.merged", "issue.*"}, IssuesKind},
		{"https://github.com/o/r/issues/3", []string{"pr.merged"}, IssuesKind},
		{"https://github.com/o/r/issues/3#issuecomment-1", nil, IssuesKind},
		{"o/r#3", []string{"pr.merged"}, ""},
		{"https://github.com/o/r/pull/3", []string{"issue.closed"}, ""},
		{"o/r:releases", []string{"issue.closed"}, ""},
	}
	for _, c := range cases {
		if got := IssuesKindFor(c.ref, c.types); got != c.want {
			t.Errorf("IssuesKindFor(%q, %v) = %q, want %q", c.ref, c.types, got, c.want)
		}
	}
	if repo, n, ok := parseIssueRef("https://github.com/O/R/issues/12", ""); !ok || repo != "o/r" || n != 12 {
		t.Fatalf("url: %q %d %v", repo, n, ok)
	}
	if repo, n, ok := parseIssueRef("#12", "a/b"); !ok || repo != "a/b" || n != 12 {
		t.Fatalf("bare: %q %d %v", repo, n, ok)
	}
	for _, bad := range []string{"../x#1", "o/r#0", "o/r", "https://github.com/o/r/pull/3"} {
		if _, _, ok := parseIssueRef(bad, ""); ok {
			t.Errorf("%q was accepted", bad)
		}
	}
	if s := issueSubject("o/r", 3); !TokenOK(string(s)) || issueSubjRE.FindStringSubmatch(string(s)) == nil {
		t.Fatalf("subject %q", s)
	}
	if _, _, ok := parseGHSubject(issueSubject("o/r", 3)); ok {
		t.Fatal("an issue subject reads as a pull request subject")
	}
	if err := checkTypes([]string{"pr.merged"}, NewGitHubIssues(nil).Types()); err == nil {
		t.Fatal("the issues source accepted a pull request type")
	}
}

func TestIssuesResolve(t *testing.T) {
	f := newFakeGitHub()
	f.bodies[issuePath3] = issueBody("open", "", "")
	a := NewGitHubIssues(newTestGitHub(t, f))
	res, err := a.Resolve(context.Background(), "O/R#3", "")
	if err != nil || res.Subject != "github:o/r/issues/3" || res.URL != "https://github.com/o/r/issues/3" {
		t.Fatalf("resolve: %+v %v", res, err)
	}
	pr := issueBody("open", "", "")
	pr["pull_request"] = map[string]any{"url": "x"}
	f.bodies[issuePath3] = pr
	if _, err := a.Resolve(context.Background(), "o/r#3", ""); err == nil || !strings.Contains(err.Error(), "is a pull request") {
		t.Fatalf("a pull request was taken for an issue: %v", err)
	}
	if _, err := a.Resolve(context.Background(), "o/r#4", ""); err == nil || !strings.Contains(err.Error(), "not an issue") {
		t.Fatalf("missing issue: %v", err)
	}
	if _, err := a.Resolve(context.Background(), "#4", ""); err == nil || !strings.Contains(err.Error(), "bare #N") {
		t.Fatalf("bare ref without repo: %v", err)
	}
}

// The acceptance case: a watch on an open issue gets one notice when a merged PR closes it,
// naming that PR and the reason; an issue already closed fires at once.
func TestIssueClosedByMergedPRIsToldOnceWithThePRAndReason(t *testing.T) {
	f := newFakeGitHub()
	f.bodies[issuePath3] = issueBody("open", "", "")
	a := NewGitHubIssues(newTestGitHub(t, f))
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(a, sink)
	if _, err := e.Subscribe(context.Background(), Request{Owner: "s", Source: IssuesKind, Ref: "o/r#3", Types: []string{EventIssueClosed}}); err != nil {
		t.Fatal(err)
	}
	e.Tick(context.Background())
	if len(sink.told) != 0 || f.served[gqlPath] != 0 {
		t.Fatalf("an open issue told %v or read GraphQL %d times", sink.told, f.served[gqlPath])
	}

	f.mu.Lock()
	f.bodies[issuePath3] = issueBody("closed", "completed", "2026-11-08T12:30:00Z")
	f.bodies[gqlPath] = gqlIssue("2026-11-08T12:30:00Z", 9, "", "", "", 9, 10)
	f.mu.Unlock()
	c.add(2 * time.Minute)
	e.Tick(context.Background())
	if len(sink.told) != 1 || sink.told[0] != "s:issue.closed:2026-11-08T12:30:00Z" {
		t.Fatalf("told = %v", sink.told)
	}
	n := sink.notices[0]
	// #10 is linked but not merged: it did not close the issue.
	if !strings.Contains(n, "Issue o/r#3 was closed (completed) by PR o/r#9 (merged).") || strings.Contains(n, "#10") ||
		!strings.Contains(n, "https://github.com/o/r/pull/9") || !strings.Contains(n, "source=github_issues") {
		t.Fatalf("notice = %s", n)
	}

	// A watch made on the closed issue fires at once.
	if _, err := e.Subscribe(context.Background(), Request{Owner: "t", Source: IssuesKind, Ref: "o/r#3", Types: []string{EventIssueClosed}}); err != nil {
		t.Fatal(err)
	}
	c.add(time.Minute)
	e.Tick(context.Background())
	if len(sink.told) != 2 || sink.told[1] != "t:issue.closed:2026-11-08T12:30:00Z" {
		t.Fatalf("told = %v", sink.told)
	}
}

func TestIssueClosedNotPlannedByHandAndCommit(t *testing.T) {
	f := newFakeGitHub()
	f.bodies[issuePath3] = issueBody("closed", "not_planned", "2026-11-08T12:30:00Z")
	f.bodies[gqlPath] = gqlIssue("2026-11-08T12:30:00Z", nil, "", "", "")
	a := NewGitHubIssues(newTestGitHub(t, f))
	evs, cur, hint, err := a.Poll(context.Background(), issueSubject("o/r", 3), nil, []string{EventIssueClosed})
	if err != nil || len(evs) != 1 || evs[0].Summary != "Issue o/r#3 was closed (not_planned)." || len(evs[0].Data) != 0 {
		t.Fatalf("by hand: %+v %v", evs, err)
	}
	if !hint.Settled || hint.After != ghSettledAfter {
		t.Fatalf("a closed issue watched for issue.closed only is not settled: %+v", hint)
	}
	// Reopened and closed again by a commit: a new close, told with the commit.
	f.mu.Lock()
	f.bodies[issuePath3] = issueBody("closed", "weird", "2026-11-09T00:00:00Z")
	f.bodies[gqlPath] = gqlIssue("2026-11-09T00:00:00Z", "abc1234", "", "", "")
	f.mu.Unlock()
	evs, _, _, err = a.Poll(context.Background(), issueSubject("o/r", 3), cur, []string{EventIssueClosed})
	if err != nil || len(evs) != 1 || evs[0].Version != "2026-11-09T00:00:00Z" ||
		evs[0].Summary != "Issue o/r#3 was closed (unspecified) by commit abc1234." {
		t.Fatalf("by commit: %+v %v", evs, err)
	}
}

// A GraphQL read that keeps failing does not hold issue.closed back forever: after the limit it is
// told without the closing pull request. Reopen has nothing to tell without the event time, so its
// read fails instead.
func TestIssueDetailFailures(t *testing.T) {
	f := newFakeGitHub()
	f.bodies[issuePath3] = issueBody("closed", "completed", "2026-11-08T12:30:00Z")
	f.status[gqlPath] = http.StatusBadGateway
	a := NewGitHubIssues(newTestGitHub(t, f))
	subj := issueSubject("o/r", 3)
	var cur json.RawMessage
	for i := 1; i < issueDetailFailLimit; i++ {
		evs, next, hint, err := a.Poll(context.Background(), subj, cur, []string{EventIssueClosed})
		if err != nil || len(evs) != 0 || hint.Settled {
			t.Fatalf("failure %d: %+v %+v %v", i, evs, hint, err)
		}
		cur = next
	}
	evs, _, _, err := a.Poll(context.Background(), subj, cur, []string{EventIssueClosed})
	if err != nil || len(evs) != 1 || evs[0].Summary != "Issue o/r#3 was closed (completed); what closed it could not be read." {
		t.Fatalf("after the limit: %+v %v", evs, err)
	}

	f.bodies[issuePath3] = issueBody("open", "reopened", "")
	cur = nil
	var lastErr error
	for i := 0; i < issueDetailFailLimit; i++ {
		var next json.RawMessage
		_, next, _, lastErr = a.Poll(context.Background(), subj, cur, []string{EventIssueReopened})
		cur = next
	}
	if lastErr == nil {
		t.Fatal("a reopen whose events cannot be read never fails the read")
	}
}

// issue.reopened and issue.labeled are told only for a reopen or a label that happened after the
// watch was made (Occurred), and a GraphQL read is made only when the issue's REST answer changed.
func TestIssueReopenedAndLabeledAreToldOnlyAfterTheWatch(t *testing.T) {
	f := newFakeGitHub()
	f.bodies[issuePath3] = issueBody("open", "reopened", "", "bug")
	f.bodies[gqlPath] = gqlIssue("2026-11-01T00:00:00Z", nil, "2026-11-02T00:00:00Z", "2026-11-02T00:00:00Z", "bug")
	a := NewGitHubIssues(newTestGitHub(t, f))
	sink := &fakeSink{answer: Ready}
	e, _, c := newTestEngine(a, sink)
	if _, err := e.Subscribe(context.Background(), Request{Owner: "s", Source: IssuesKind, Ref: "o/r#3",
		Types: []string{EventIssueReopened, EventIssueLabeled}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	e.Tick(context.Background())
	if len(sink.told) != 0 || f.served[gqlPath] != 1 {
		t.Fatalf("history was told: %v (graphql %d)", sink.told, f.served[gqlPath])
	}
	c.add(2 * time.Minute)
	e.Tick(context.Background())
	if f.served[gqlPath] != 1 {
		t.Fatalf("an unchanged issue was read over GraphQL again: %d", f.served[gqlPath])
	}

	// Closed and reopened, then labelled, after the watch (engine clock 2026-11-08 12:00).
	f.mu.Lock()
	f.bodies[issuePath3] = issueBody("open", "reopened", "", "bug", "p1")
	f.bodies[gqlPath] = gqlIssue("2026-11-08T12:01:00Z", nil, "2026-11-08T12:02:00Z", "2026-11-08T12:03:00Z", "p1")
	f.mu.Unlock()
	c.add(2 * time.Minute)
	e.Tick(context.Background())
	e.Tick(context.Background()) // one notice per owner per tick
	got := strings.Join(sink.told, " ")
	if !strings.Contains(got, "s:issue.reopened:2026-11-08T12:02:00Z") || !strings.Contains(got, "s:issue.labeled:2026-11-08T12:03:00Z") {
		t.Fatalf("told = %v", sink.told)
	}
	all := strings.Join(sink.notices, "\n")
	if !strings.Contains(all, `"added: p1"`) || !strings.Contains(all, `"labels now: bug, p1"`) {
		t.Fatalf("labels are not quoted data: %s", all)
	}

	// The newest label taken off again: nothing new to tell.
	f.mu.Lock()
	f.bodies[issuePath3] = issueBody("open", "reopened", "", "bug")
	f.mu.Unlock()
	n := len(sink.told)
	c.add(2 * time.Minute)
	e.Tick(context.Background())
	if len(sink.told) != n {
		t.Fatalf("told again: %v", sink.told)
	}
}

func TestIssuePollGoneAndBecamePR(t *testing.T) {
	f := newFakeGitHub()
	a := NewGitHubIssues(newTestGitHub(t, f))
	var gone *ErrGone
	if _, _, _, err := a.Poll(context.Background(), issueSubject("o/r", 3), nil, nil); !asGone(err, &gone) {
		t.Fatalf("a missing issue is not gone: %v", err)
	}
	if _, _, _, err := a.Poll(context.Background(), "github:o/r#3", nil, nil); err == nil {
		t.Fatal("a pull request subject was read as an issue")
	}
}

func asGone(err error, g **ErrGone) bool {
	e, ok := err.(*ErrGone)
	*g = e
	return ok
}
