package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// The member's card is built from what each source fills in beside its text, so every source is read
// here through its own Poll: a field one stops filling shows as a card with a gap, or none.

func wantCards(t *testing.T, evs []Event, want ...string) {
	t.Helper()
	got := make([]transcript.NoticeEvent, len(evs))
	for i, ev := range evs {
		got[i] = Card(Subscription{}, ev)
	}
	wantCardJSON(t, got, want...)
}

func wantCardJSON(t *testing.T, got []transcript.NoticeEvent, want ...string) {
	t.Helper()
	lines := make([]string, len(got))
	for i, c := range got {
		b, _ := json.Marshal(c)
		lines[i] = string(b)
	}
	if g, w := strings.Join(lines, "\n"), strings.Join(want, "\n"); g != w {
		t.Fatalf("cards\n got %s\nwant %s", g, w)
	}
}

func TestCardOfAGitHubPullRequest(t *testing.T) {
	ctx := context.Background()
	f := newFakeGitHub()
	f.bodies[pullPath] = openPull(boolp(true), "clean")
	f.bodies[runsPath] = map[string]any{"total_count": 1, "check_runs": []any{
		map[string]any{"id": 2, "name": "lint", "status": "completed", "conclusion": "failure", "completed_at": "t2", "html_url": "https://github.com/o/r/runs/2"},
	}}
	f.bodies[statusPath] = map[string]any{"total_count": 0, "statuses": []any{}}
	f.bodies[reviewsPath] = []any{map[string]any{"id": 10, "state": "CHANGES_REQUESTED", "user": map[string]any{"login": "rev"}}}
	g := newTestGitHub(t, f)
	g.Threads = func(context.Context, string, int) (int, error) { return 2, nil }
	evs, cur, _, err := g.Poll(ctx, "github:o/r#7", nil, []string{"pr.*"})
	if err != nil {
		t.Fatal(err)
	}
	const lint = `"items":[{"text":"lint","url":"https://github.com/o/r/runs/2"}]`
	wantCards(t, evs,
		`{"source":"github","type":"pr.checks.completed","ref":"o/r#7","result":"failed",`+lint+`}`,
		`{"source":"github","type":"pr.checks.failed","ref":"o/r#7",`+lint+`}`,
		`{"source":"github","type":"pr.mergeable","ref":"o/r#7"}`,
		`{"source":"github","type":"pr.review.changes_requested","ref":"o/r#7","items":[{"text":"rev"}]}`,
		`{"source":"github","type":"pr.review.threads_unresolved","ref":"o/r#7","count":2}`,
	)
	merged := openPull(boolp(true), "clean")
	merged["state"], merged["merged"] = "closed", true
	f.set(pullPath, merged)
	evs, _, _, err = g.Poll(ctx, "github:o/r#7", cur, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantCards(t, evs, `{"source":"github","type":"pr.merged","ref":"o/r#7"}`)
}

func TestCardOfABitbucketPullRequest(t *testing.T) {
	pr := bbOpen()
	b := bbSource(&pr)
	evs, cur, _, _ := b.Poll(context.Background(), "bitbucket:w/r#4", nil, nil)
	wantCards(t, evs,
		`{"source":"bitbucket","type":"pr.checks.completed","ref":"w/r#4","result":"passed"}`,
		`{"source":"bitbucket","type":"pr.mergeable","ref":"w/r#4"}`,
		`{"source":"bitbucket","type":"pr.ready","ref":"w/r#4"}`,
	)
	pr.Checks, pr.ChecksDigest = "failure", "d2"
	pr.FailingChecks = []branchpr.Check{{Name: "unit", URL: "https://ci.test/1"}}
	evs, _, _, _ = b.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	wantCards(t, evs[:1],
		`{"source":"bitbucket","type":"pr.checks.completed","ref":"w/r#4","result":"failed","items":[{"text":"unit","url":"https://ci.test/1"}]}`)
}

func TestCardOfAGitLabMergeRequest(t *testing.T) {
	pr := bbOpen()
	pr.State = "closed"
	evs, _, _ := cachedPRPoll("gitlab", "gitlab:git.example/g/p#7", "MR", "g/p!7", "was closed without being merged", nil, pr)
	if evs[0].Summary != "MR g/p!7 was closed without being merged." {
		t.Fatalf("summary %q", evs[0].Summary)
	}
	wantCards(t, evs, `{"source":"gitlab","type":"pr.closed","ref":"g/p!7"}`)
}

func TestCardOfAWorkflowRun(t *testing.T) {
	f := newFakeGitHub()
	f.bodies["/repos/o/r/actions/runs/55"] = run(55, "completed", "failure", "2026-11-10T01:00:00Z", 1)
	f.bodies["/repos/o/r/actions/runs/55/attempts/1/jobs?per_page=100"] = map[string]any{"jobs": []any{
		map[string]any{"name": "test", "conclusion": "failure", "html_url": "https://github.com/o/r/actions/runs/55/job/2"},
	}}
	evs, _, _, err := newTestActions(t, f).Poll(context.Background(), "github:o/r/actions/runs/55", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	const rest = `"ref":"o/r","result":"failure","items":[{"role":"run","text":"CI #45","url":"https://github.com/o/r/actions/runs/55"},` +
		`{"role":"job","text":"test","url":"https://github.com/o/r/actions/runs/55/job/2"}]}`
	wantCards(t, evs,
		`{"source":"github_actions","type":"ci.run.completed",`+rest,
		`{"source":"github_actions","type":"ci.run.failed",`+rest)
}

func TestCardOfAPipelineRun(t *testing.T) {
	f := newFakeGitHub()
	p := newTestPipelines(t, f)
	f.bodies[plRunPathOf(55)] = plRunBody(55, "COMPLETED", "STOPPED", "2026-11-10T01:00:00Z", "2026-11-10T02:05:00Z", "main", "")
	f.bodies["/2.0/repositories/w/r/pipelines/%7Bu-55%7D/steps/?pagelen=100"] = map[string]any{"values": []any{
		map[string]any{"name": "deploy", "state": map[string]any{"result": map[string]any{"name": "STOPPED"}}},
	}}
	evs, _, _, err := p.Poll(context.Background(), "bitbucket:w/r/pipelines/runs/55", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	const url = `"url":"https://bitbucket.org/w/r/pipelines/results/55"`
	wantCards(t, evs[:1], `{"source":"bitbucket_pipelines","type":"ci.run.completed","ref":"w/r","result":"stopped","items":[`+
		`{"role":"run","text":"main #55",`+url+`},{"role":"step","text":"deploy",`+url+`}]}`)
}

func TestCardOfAReleaseAndOfTags(t *testing.T) {
	f := newFakeGitHub()
	a := NewGitHubReleases(newTestGitHub(t, f))
	for _, tc := range []struct{ name, result, items string }{
		{"Winter", "release", `,{"role":"release","text":"Winter","url":"https://github.com/o/r/releases/tag/v2"}`},
		{"v2", "pre-release", ""}, // named after its tag: once
	} {
		r := rel(2, "v2", "2026-11-10T02:00:00Z", false, tc.result == "pre-release")
		r["name"], r["body"], r["html_url"] = tc.name, "What is new", "https://github.com/o/r/releases/tag/v2"
		f.set(releasesPath("o/r"), []any{r})
		evs, _, _, err := a.Poll(context.Background(), "github:o/r/releases-pre/after/1-0", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantCards(t, evs, `{"source":"github_releases","type":"github.release.published","ref":"o/r","result":"`+tc.result+`","items":[`+
			`{"role":"tag","text":"v2","url":"https://github.com/o/r/releases/tag/v2"}`+tc.items+`]}`)
	}
	tags := newTagRig(t, "", "v1")
	wantCards(t, tags.poll("v1", "v3", "v2"),
		`{"source":"github_tags","type":"github.tag.created","ref":"o/r","items":[{"role":"tag","text":"v3"},{"role":"tag","text":"v2"}]}`)
}

func TestCardOfAnIssue(t *testing.T) {
	ctx := context.Background()
	f := newFakeGitHub()
	f.bodies[issuePath3] = issueBody("closed", "completed", "2026-11-08T12:30:00Z")
	f.bodies[gqlPath] = gqlFix{closedAt: "2026-11-08T12:30:00Z", closer: 9, linked: []int{9}, merged: []int{11}}.body()
	a := NewGitHubIssues(newTestGitHub(t, f))
	evs, _, _, err := a.Poll(ctx, issueSubject("o/r", 3), nil, []string{EventIssueClosed})
	if err != nil {
		t.Fatal(err)
	}
	wantCards(t, evs, `{"source":"github_issues","type":"issue.closed","ref":"o/r#3","result":"completed","items":[`+
		`{"role":"closer","text":"o/r#9","url":"https://github.com/o/r/pull/9"},{"role":"linked","text":"o/r#11","url":"https://github.com/o/r/pull/11"}]}`)

	f.set(issuePath3, issueBody("open", "reopened", "", "bug", "p1"))
	f.set(gqlPath, gqlFix{closedAt: "2026-11-08T12:01:00Z", reopened: "2026-11-08T12:02:00Z",
		labeled: [][2]string{{"2026-11-08T12:03:00Z", "p1"}}}.body())
	evs, _, _, err = a.Poll(ctx, issueSubject("o/r", 3), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantCards(t, evs, `{"source":"github_issues","type":"issue.reopened","ref":"o/r#3"}`,
		`{"source":"github_issues","type":"issue.labeled","ref":"o/r#3","items":[{"role":"label","text":"p1"},{"role":"labels","text":"bug, p1"}]}`)

	if c := (issueCloser{Commit: "abc1234"}); c.short() != "abc1234" {
		t.Errorf("a commit is %q", c.short())
	}
}

func TestCardOfADiscussion(t *testing.T) {
	r := newDiscRig(t)
	d := r.f.list[0]
	d.answerable, d.answerAt = true, "2026-11-08T12:10:00Z"
	r.watch("a", "o/r#1", UntilDeadline, EventDiscussionAnswered)
	r.watch("b", "o/r:discussions", UntilDeadline, "discussion.*")
	r.open(2, "eve", "New one")
	r.reply(d, d.comments[0], "r1", "ann")
	r.tick(2)
	wantCardJSON(t, r.sink.cards,
		`{"source":"github_discussion","type":"discussion.answered","ref":"o/r#1","url":"https://github.com/o/r/discussions/1","items":[{"role":"answer","text":"bob","url":"https://github.com/o/r/discussions/0#discussioncomment-c1"}]}`,
		`{"source":"github_discussions","type":"discussion.created","ref":"o/r","url":"https://github.com/o/r/discussions","items":[{"role":"discussion","text":"eve · #2 New one","url":"https://github.com/o/r/discussions/2"}]}`,
		`{"source":"github_discussions","type":"discussion.commented","ref":"o/r","url":"https://github.com/o/r/discussions","items":[{"role":"reply","text":"ann · #1 Old question","url":"https://github.com/o/r/discussions/0#discussioncomment-r1"}]}`)
}

func TestCardOfAJiraTicket(t *testing.T) {
	f := newJiraFake()
	f.set("9", "Released", "done", jiraAt(4))
	f.resolution = "Fixed"
	for subject, result := range map[SubjectID]string{
		"jira:acme.atlassian.net/PROJ-7":               "changed",
		"jira:acme.atlassian.net/PROJ-7/category/done": "reached",
		"jira:acme.atlassian.net/PROJ-7/status/9":      "reached",
	} {
		evs, _, _, err := newJira(f).Poll(context.Background(), subject, nil, nil)
		if err != nil {
			t.Fatal(subject, err)
		}
		wantCards(t, evs,
			`{"source":"jira","type":"jira.status.changed","ref":"PROJ-7","result":"`+result+`","items":[{"role":"status","text":"Released"}]}`,
			`{"source":"jira","type":"jira.resolved","ref":"PROJ-7","items":[{"role":"resolution","text":"Fixed"},{"role":"status","text":"Released"}]}`)
	}
}

func TestCardOfAServiceStatus(t *testing.T) {
	s, _ := newStatusFake(t)
	evs, _ := poll(t, s, "status:github", nil, EventStatusRecovered)
	wantCards(t, evs, `{"source":"status","type":"status.recovered","ref":"github"}`)

	at := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	inc := spIncident{ID: "i1", Name: "Slow runs", Status: "resolved", Shortlink: "https://stspg.io/x", ResolvedAt: "2026-11-26T03:00:00Z"}
	open := inc
	open.Status = "identified"
	evs = statusLevelEvents("github", "status:github", []spComponent{{ID: "a", Name: "Actions", Status: "major_outage"}},
		[]spIncident{open}, true, at, &statusCursor{}, false, true)
	evs = append(evs, *resolvedIncidentEvent("github", "status:github", []spIncident{inc}, nil, at, &statusCursor{}))
	wantCards(t, evs,
		`{"source":"status","type":"status.degraded","ref":"github","items":[{"role":"component","text":"Actions","state":"major_outage"},`+
			`{"role":"incident","text":"Slow runs","url":"https://stspg.io/x","state":"identified"}]}`,
		`{"source":"status","type":"status.incident.resolved","ref":"github","items":[`+
			`{"role":"incident","text":"Slow runs","url":"https://stspg.io/x","state":"resolved"}]}`)
}

func TestCardOfATimerASessionAndAMembersSource(t *testing.T) {
	due := time.Date(2026, 11, 9, 13, 0, 0, 0, time.UTC)
	timer := &Time{Now: func() time.Time { return due.Add(time.Minute) }}
	evs, _, _, err := timer.Poll(context.Background(), timeSubject(due), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// "in 20m" is what was asked for, not when it was due.
	wantCardJSON(t, []transcript.NoticeEvent{Card(Subscription{Ref: "in 20m"}, evs[0])},
		`{"source":"time","type":"time.fired","at":"2026-11-09T13:00:00Z"}`)

	r := newFleetRig()
	r.fl.set("kid", idleAt(turn1))
	evs, _, _, err = (&FleetSource{Fleet: r.fl}).Poll(context.Background(), "fleet:session/kid", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantCards(t, evs, `{"source":"fleet","type":"fleet.session.idle","ref":"kid"}`)

	src := &mcpSource{slug: "pager"}
	ev, ok := src.compose(mcpWireEvent{Subject: "ext:pager:svc-1", Type: "ext.pager.alert.fired", Version: "1", Summary: "CPU high",
		Data: json.RawMessage(`[{"text":"graph","url":"https://pager.example/1"}]`)}, due)
	if !ok {
		t.Fatal("the event was refused")
	}
	wantCards(t, []Event{ev}, `{"source":"ext.pager","type":"ext.pager.alert.fired","ref":"svc-1","items":[{"text":"CPU high"},{"text":"graph","url":"https://pager.example/1"}]}`)
}

// The card has the items the text has room for and says how many it leaves out, as the text does.
func TestCardShowsWhatTheTextShows(t *testing.T) {
	ev := Event{Source: "github", Type: "pr.checks.failed", Ref: "o/r#7"}
	for i := range noticeItemsMax + 3 {
		ev.Data = append(ev.Data, DataItem{Text: fmt.Sprintf("check\n%d", i), URL: "javascript:alert(1)"})
	}
	sub := Subscription{URL: "https://github.com/o/r/pull/7", Ref: "#7"}
	c := Card(sub, ev)
	if len(c.Items) != noticeItemsMax || c.More != 3 || !strings.Contains(Notice(sub, ev), "… 3 more") {
		t.Fatalf("%d items, %d more", len(c.Items), c.More)
	}
	if c.Items[0] != (transcript.NoticeItem{Text: "check 0"}) || c.URL != sub.URL {
		t.Fatalf("card %+v", c)
	}
}

func TestCardNamesTheSubject(t *testing.T) {
	ev := Event{Source: "teams", Type: "teams.mention"}
	c := Card(Subscription{Name: "Team >\nChannel", Ref: "guid/19:id"}, ev)
	if c.Name != "Team > Channel" || c.Ref != "" {
		t.Errorf("a named subject: %+v", c)
	}
}

// An ended notice, which the engine words itself, is named from its subject. What the session typed as
// the reference is in no notice text, so it must not reach a card: a shared view passes Ref on.
func TestCardOfAnEndedWatchIsNamedFromItsSubject(t *testing.T) {
	forge := func(kind string) SubjectID {
		return (&Forge{ForgeKind: kind}).subject(forgeRef{host: "git.example:8443", repo: "g/sub/p", n: 7, baseID: ForgeBaseID("https://git.example:8443")})
	}
	for _, tc := range []struct {
		source  string
		subject SubjectID
		want    string
	}{
		{"github", "github:o/r#7", "o/r#7"},
		{"bitbucket", "bitbucket:w/r#4", "w/r#4"},
		{"gitlab", forge("gitlab"), "g/sub/p!7"},
		{"gitea", forge("gitea"), "g/sub/p#7"},
		{IssuesKind, issueSubject("o/r", 3), "o/r#3"},
		{DiscussionKind, discussionsSubject("o/r", 3), "o/r#3"},
		{DiscussionsKind, discussionsSubject("o/r", 0), "o/r"},
		{ActionsKind, "github:o/r/actions/runs/55", "o/r"},
		{PipelinesKind, "bitbucket:w/r/pipelines/runs/55", "w/r"},
		{ReleasesKind, "github:o/r/releases/after/1-0", "o/r"},
		{TagsKind, "github:o/r/tags/after/1", "o/r"},
		{JiraKind, "jira:acme.atlassian.net/PROJ-7/status/10042", "PROJ-7"},
		{StatusKind, "status:github/c/aaa1-bbb2", "github"},
		{FleetKind, "fleet:session/kid", "kid"},
		{"ext.pager", "ext:pager:svc-1", "svc-1"},
		{"teams", "teams:guid/19:id/thread.tacv2", ""},
		{"gitlab", "gitlab:broken", ""},
		{IssuesKind, "github:o/r", ""},
	} {
		c := Card(Subscription{Ref: "https://typed.example/?secret=1"}, Event{Source: tc.source, Subject: tc.subject, Type: EventEnded})
		if c.Ref != tc.want {
			t.Errorf("%s %s: ref %q, want %q", tc.source, tc.subject, c.Ref, tc.want)
		}
	}
}

// Twin watches compare their items, and one side may have been saved and loaded.
func TestTwinItemsCompareTimesAsInstants(t *testing.T) {
	at := time.Now()
	mk := func(at time.Time, name string) Event {
		return Event{Subject: "s", Type: "teams.mention", Version: "1", Data: []DataItem{{Text: "x", Name: name, At: at}}}
	}
	if !toldBy(mk(at, "a"), mk(at.Round(0).In(time.FixedZone("x", 3600)), "a")) {
		t.Error("the same instant is another item")
	}
	if toldBy(mk(at, "a"), mk(at.Add(time.Second), "a")) || toldBy(mk(at, "a"), mk(at, "b")) {
		t.Error("another time or name is the same item")
	}
}
