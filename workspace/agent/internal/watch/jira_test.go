package watch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// jiraFake answers the Jira source's reads. The ticket is PROJ-7 unless key says otherwise.
type jiraFake struct {
	host         string
	key          string
	status       jiraStatus
	catChanged   string
	updated      string
	resolution   string
	resolvedAt   string
	issueCode    int // 0 = 200
	notConnected bool
	statuses     any
	gets         []string
}

func newJiraFake() *jiraFake {
	f := &jiraFake{host: "acme.atlassian.net", key: "PROJ-7", catChanged: "2026-12-01T09:00:00.000+0900", updated: "2026-12-01T09:00:00.000+0900"}
	f.set("1", "To Do", "new", "")
	return f
}

// set moves the ticket to a status; a non-empty changed is a new category entry time.
func (f *jiraFake) set(id, name, cat, changed string) {
	f.status = jiraStatus{ID: id, Name: name}
	f.status.StatusCategory.Key = cat
	if changed != "" {
		f.catChanged = changed
		f.updated = changed
	}
}

func (f *jiraFake) get(_ context.Context, path string) (string, []byte, int, error) {
	f.gets = append(f.gets, path)
	if f.notConnected {
		return "", nil, 0, ErrJiraNotConnected
	}
	if strings.HasSuffix(path, "/statuses") {
		b, _ := json.Marshal(f.statuses)
		return f.host, b, http.StatusOK, nil
	}
	if f.issueCode != 0 {
		return f.host, []byte(`{}`), f.issueCode, nil
	}
	fields := map[string]any{"status": f.status, "statuscategorychangedate": f.catChanged, "updated": f.updated,
		"project": map[string]any{"key": "PROJ"}, "issuetype": map[string]any{"id": "10001"}, "resolution": nil}
	if f.resolution != "" {
		fields["resolution"] = map[string]any{"name": f.resolution}
		fields["resolutiondate"] = f.resolvedAt
	}
	b, _ := json.Marshal(map[string]any{"key": f.key, "fields": fields})
	return f.host, b, http.StatusOK, nil
}

func newJira(f *jiraFake) *Jira { return &Jira{Get: f.get} }

func TestJiraKindForAndParse(t *testing.T) {
	if JiraKindFor([]string{"jira.resolved"}) != JiraKind || JiraKindFor([]string{"pr.merged"}) != "" || JiraKindFor(nil) != "" {
		t.Fatal("JiraKindFor")
	}
	for ref, want := range map[string]jiraRef{
		"PROJ-12":           {key: "PROJ-12"},
		" proj-12 ":         {key: "PROJ-12"},
		"PROJ-12:done":      {key: "PROJ-12", target: "done"},
		"PROJ-12:Done":      {key: "PROJ-12", target: "done"},
		"PROJ-12:In Review": {key: "PROJ-12", target: "In Review"},
		"https://acme.atlassian.net/browse/PROJ-12?focusedCommentId=1": {key: "PROJ-12", host: "acme.atlassian.net"},
	} {
		got, err := parseJiraRef(ref)
		if err != nil || got != want {
			t.Errorf("%q: %+v %v", ref, got, err)
		}
	}
	for _, ref := range []string{"", "PROJ-0", "PROJ", "12", "PROJ-12:", "PROJ-12:  ", "o/r#12", "http://acme.atlassian.net/browse/PROJ-1",
		"PROJ-12:" + strings.Repeat("x", 61), "PROJ-12:a\nb"} {
		if _, err := parseJiraRef(ref); err == nil {
			t.Errorf("%q accepted", ref)
		}
	}
}

func TestJiraResolve(t *testing.T) {
	ctx := context.Background()
	f := newJiraFake()
	j := newJira(f)
	res, err := j.Resolve(ctx, "PROJ-7", "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if res.Subject != "jira:acme.atlassian.net/PROJ-7" || !TokenOK(string(res.Subject)) || res.URL != "https://acme.atlassian.net/browse/PROJ-7" {
		t.Fatalf("%+v", res)
	}
	// A watch on any change takes the status at watch time as told.
	if res.Told[EventJiraStatusChanged] != "1/2026-12-01T09:00:00.000+0900" {
		t.Fatalf("told %v", res.Told)
	}
	if res, err = j.Resolve(ctx, "PROJ-7:done", ""); err != nil || res.Subject != "jira:acme.atlassian.net/PROJ-7/category/done" || len(res.Told) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	// A moved ticket answers under its new key, which names the subject.
	f.key = "NEW-3"
	if res, err = j.Resolve(ctx, "PROJ-7", ""); err != nil || res.Subject != "jira:acme.atlassian.net/NEW-3" {
		t.Fatalf("%+v %v", res, err)
	}
	f.key = "PROJ-7"

	var ref *ErrRefused
	if _, err := j.Resolve(ctx, "https://other.atlassian.net/browse/PROJ-7", ""); !errors.As(err, &ref) {
		t.Fatalf("another site: %v", err)
	}
	f.issueCode = http.StatusNotFound
	if _, err := j.Resolve(ctx, "PROJ-7", ""); !errors.As(err, &ref) || !strings.Contains(ref.Reason, "PROJ-7") {
		t.Fatalf("404: %v", err)
	}
	f.issueCode = 0
	f.notConnected = true
	if _, err := j.Resolve(ctx, "PROJ-7", ""); !errors.As(err, &ref) || !strings.Contains(ref.Reason, "not connected") {
		t.Fatalf("not connected: %v", err)
	}
}

func TestJiraResolveStatusName(t *testing.T) {
	ctx := context.Background()
	f := newJiraFake()
	st := func(id, name string) map[string]any {
		return map[string]any{"id": id, "name": name, "statusCategory": map[string]any{"key": "indeterminate"}}
	}
	f.statuses = []any{
		map[string]any{"id": "10002", "statuses": []any{st("5", "In Review"), st("6", "QA")}},
		map[string]any{"id": "10001", "statuses": []any{st("3", "In Review"), st("4", "Blocked")}},
	}
	j := newJira(f)
	// The ticket's own issue type wins over another type's status of the same name.
	res, err := j.Resolve(ctx, "PROJ-7:in review", "")
	if err != nil || res.Subject != "jira:acme.atlassian.net/PROJ-7/status/3" {
		t.Fatalf("%+v %v", res, err)
	}
	if res, err = j.Resolve(ctx, "PROJ-7:QA", ""); err != nil || res.Subject != "jira:acme.atlassian.net/PROJ-7/status/6" {
		t.Fatalf("%+v %v", res, err)
	}
	// The refusal reaches the model unquoted, so it never repeats the workflow's own names.
	var ref *ErrRefused
	if _, err := j.Resolve(ctx, "PROJ-7:Nope", ""); !errors.As(err, &ref) || strings.Contains(ref.Reason, "Blocked") || strings.Contains(ref.Reason, "Nope") {
		t.Fatalf("unknown status: %v", err)
	}
}

func jiraEngine(t *testing.T, f *jiraFake) (*Engine, *fakeSink, *clock) {
	t.Helper()
	j := newJira(f)
	clk := &clock{t: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}
	j.Now = clk.now
	sink := &fakeSink{answer: Ready}
	e := New(&memStore{}, sink, j)
	e.now = clk.now
	return e, sink, clk
}

func jiraSub(t *testing.T, e *Engine, owner, ref, until string, types ...string) {
	t.Helper()
	if _, err := e.Subscribe(context.Background(), Request{Owner: owner, Source: JiraKind, Ref: ref, Types: types, Until: until}); err != nil {
		t.Fatal(err)
	}
}

// Acceptance: a watch with target category done fires on the transition into any done-category
// status and not on other transitions.
func TestJiraDoneCategoryFiresOnlyOnEnteringDone(t *testing.T) {
	f := newJiraFake()
	e, sink, clk := jiraEngine(t, f)
	ctx := context.Background()
	jiraSub(t, e, "a", "PROJ-7:done", UntilDeadline, EventJiraStatusChanged)
	step := func(id, name, cat, changed string) {
		f.set(id, name, cat, changed)
		clk.add(3 * time.Minute)
		e.Tick(ctx)
	}
	e.Tick(ctx)
	step("2", "In Progress", "indeterminate", "2026-12-04T09:10:00.000+0900")
	step("3", "In Review", "indeterminate", "")
	if len(sink.told) != 0 {
		t.Fatalf("told before done: %v", sink.told)
	}
	step("4", "Done", "done", "2026-12-04T09:20:00.000+0900")
	if strings.Join(sink.told, ",") != "a:jira.status.changed:2026-12-04T09:20:00.000+0900" {
		t.Fatalf("told = %v", sink.told)
	}
	if !strings.Contains(sink.notices[0], "PROJ-7 reached the done status category") || !strings.Contains(sink.notices[0], "Done") {
		t.Fatalf("notice %s", sink.notices[0])
	}
	// Another status of the same category is no new entry; leaving and coming back is.
	step("5", "Closed", "done", "")
	if len(sink.told) != 1 {
		t.Fatalf("told within done: %v", sink.told)
	}
	step("2", "In Progress", "indeterminate", "2026-12-04T09:30:00.000+0900")
	step("5", "Closed", "done", "2026-12-04T09:40:00.000+0900")
	if len(sink.told) != 2 || !strings.HasSuffix(sink.told[1], ":2026-12-04T09:40:00.000+0900") {
		t.Fatalf("re-entry: %v", sink.told)
	}
}

// A condition that already holds fires at once: a ticket that is done, a ticket that is resolved.
func TestJiraAlreadyDoneOrResolvedFiresAtOnce(t *testing.T) {
	f := newJiraFake()
	f.set("4", "Done", "done", "2026-12-02T10:00:00.000+0900")
	f.resolution, f.resolvedAt = "Fixed", "2026-12-02T10:00:00.000+0900"
	e, sink, _ := jiraEngine(t, f)
	jiraSub(t, e, "a", "PROJ-7:done", "", EventJiraStatusChanged)
	jiraSub(t, e, "b", "PROJ-7", "", EventJiraResolved)
	e.Tick(context.Background())
	got := strings.Join(sink.told, ",")
	if !strings.Contains(got, "a:jira.status.changed:2026-12-02T10:00:00.000+0900") || !strings.Contains(got, "b:jira.resolved:2026-12-02T10:00:00.000+0900") || len(sink.told) != 2 {
		t.Fatalf("told = %v", got)
	}
	for _, n := range sink.notices {
		if strings.Contains(n, "resolved") && !strings.Contains(n, "Fixed") {
			t.Fatalf("resolution not in the notice: %s", n)
		}
	}
	if len(e.List("a"))+len(e.List("b")) != 0 {
		t.Fatal("until first should end both")
	}
}

// Without a target, only a status other than the one at watch time is told, and a later watch is
// not told a change made before it.
func TestJiraAnyChangeIsToldOnlyAfterTheWatch(t *testing.T) {
	f := newJiraFake()
	e, sink, clk := jiraEngine(t, f)
	ctx := context.Background()
	jiraSub(t, e, "a", "PROJ-7", UntilDeadline, "jira.*")
	e.Tick(ctx)
	if len(sink.told) != 0 {
		t.Fatalf("the status at watch time was told: %v", sink.told)
	}
	f.set("2", "In Progress", "indeterminate", "2026-12-04T09:10:00.000+0900")
	clk.add(time.Minute)
	jiraSub(t, e, "b", "PROJ-7", UntilDeadline, EventJiraStatusChanged)
	clk.add(2 * time.Minute)
	e.Tick(ctx)
	if strings.Join(sink.told, ",") != "a:jira.status.changed:2/2026-12-04T09:10:00.000+0900" {
		t.Fatalf("told = %v", sink.told)
	}
	// A status change within the category (no new category time) is still a change.
	f.set("3", "In Review", "indeterminate", "")
	f.updated = "2026-12-04T09:20:00.000+0900"
	clk.add(3 * time.Minute)
	e.Tick(ctx)
	if len(sink.told) != 3 || !strings.Contains(strings.Join(sink.told, ","), "b:jira.status.changed:3/") {
		t.Fatalf("told = %v", sink.told)
	}
}

// A status named as the target fires when the ticket enters it, and again after it left and came
// back, even within one category.
func TestJiraStatusTargetReentry(t *testing.T) {
	f := newJiraFake()
	f.statuses = []any{map[string]any{"id": "10001", "statuses": []any{
		map[string]any{"id": "3", "name": "In Review"}, map[string]any{"id": "2", "name": "In Progress"}}}}
	e, sink, clk := jiraEngine(t, f)
	ctx := context.Background()
	jiraSub(t, e, "a", "PROJ-7:In Review", UntilDeadline, EventJiraStatusChanged)
	step := func(id, name, cat, changed string) {
		f.set(id, name, cat, changed)
		clk.add(3 * time.Minute)
		e.Tick(ctx)
	}
	e.Tick(ctx)
	step("2", "In Progress", "indeterminate", "2026-12-04T09:10:00.000+0900")
	if len(sink.told) != 0 {
		t.Fatalf("told = %v", sink.told)
	}
	step("3", "In Review", "indeterminate", "")
	step("3", "In Review", "indeterminate", "")
	step("2", "In Progress", "indeterminate", "")
	step("3", "In Review", "indeterminate", "")
	if len(sink.told) != 2 || sink.told[0] == sink.told[1] {
		t.Fatalf("told = %v", sink.told)
	}
}

func TestJiraPollErrors(t *testing.T) {
	ctx := context.Background()
	f := newJiraFake()
	j := newJira(f)
	subj := SubjectID("jira:acme.atlassian.net/PROJ-7")
	var gone *ErrGone
	f.issueCode = http.StatusNotFound
	if _, _, _, err := j.Poll(ctx, subj, nil, nil); !errors.As(err, &gone) {
		t.Fatalf("404: %v", err)
	}
	f.issueCode = http.StatusTooManyRequests
	var rl *ErrRateLimited
	if _, _, _, err := j.Poll(ctx, subj, nil, nil); !errors.As(err, &rl) || time.Until(rl.Until) < time.Minute {
		t.Fatalf("429: %v", err)
	}
	f.issueCode = http.StatusUnauthorized
	if _, _, _, err := j.Poll(ctx, subj, nil, nil); err == nil || errors.As(err, &gone) {
		t.Fatalf("401 must not end the watch: %v", err)
	}
	f.issueCode = 0
	f.host = "other.atlassian.net"
	if _, _, _, err := j.Poll(ctx, subj, nil, nil); !errors.As(err, &gone) {
		t.Fatalf("another site: %v", err)
	}
	f.host = "acme.atlassian.net"
	f.notConnected = true
	if _, _, _, err := j.Poll(ctx, subj, nil, nil); err == nil || errors.As(err, &gone) {
		t.Fatalf("not connected must not end the watch: %v", err)
	}
}

// An answer older than one already seen (the watch's own Resolve included) lags and changes
// nothing: it must not be told as a change.
func TestJiraLaggingAnswerIsNotAChange(t *testing.T) {
	ctx := context.Background()
	f := newJiraFake()
	f.set("2", "In Progress", "indeterminate", "2026-12-04T09:10:00.000+0900")
	j := newJira(f)
	res, err := j.Resolve(ctx, "PROJ-7", "")
	if err != nil {
		t.Fatal(err)
	}
	cur := j.SeedCursor(nil, res.Seed)
	// The read lags behind Resolve's: the old status with an older update time.
	f.set("1", "To Do", "new", "2026-12-04T09:00:00.000+0900")
	if _, _, _, err := j.Poll(ctx, res.Subject, cur, nil); !errors.Is(err, errJiraBehind) {
		t.Fatalf("lagging first read: %v", err)
	}
	f.set("2", "In Progress", "indeterminate", "2026-12-04T09:10:00.000+0900")
	evs, cur, _, err := j.Poll(ctx, res.Subject, cur, nil)
	if err != nil || len(evs) != 1 || evs[0].Version != res.Told[EventJiraStatusChanged] {
		t.Fatalf("%+v %v", evs, err)
	}
	f.set("1", "To Do", "new", "2026-12-04T09:00:00.000+0900")
	evs, _, _, err = j.Poll(ctx, res.Subject, cur, nil)
	if err != nil || len(evs) != 1 || evs[0].Version != res.Told[EventJiraStatusChanged] {
		t.Fatalf("lagging later read: %+v %v", evs, err)
	}
}
