package workitems

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// docs/log/80 §80.24 — the live pull request read. What is pinned here is the folding: four
// provider shapes (reviews, check runs, Bitbucket participants, Bitbucket statuses) each
// collapse into one line, and every one of those lines is a claim somebody acts on ("approved",
// "green", "no conflicts"). The HTTP plumbing around them is the same as the list adapter's.

func TestParseGitHubPullRequest(t *testing.T) {
	body := []byte(`{"number":518,"title":"埋め込みシェルを出す","state":"open",
	  "html_url":"https://github.com/acme/web/pull/518","updated_at":"2026-09-11T01:00:00Z",
	  "draft":false,"merged":false,"mergeable":null,
	  "additions":120,"deletions":30,"changed_files":7,"comments":2,"review_comments":3,
	  "user":{"login":"taro"},"assignees":[],"labels":[{"name":"infra","color":"0E8A16"}],
	  "requested_reviewers":[{"login":"hanako"}],
	  "base":{"ref":"develop","repo":{"full_name":"acme/web"}},
	  "head":{"ref":"feature/x","sha":"deadbeef"}}`)
	out, head, err := parseGitHubPullRequest(body, "acme/web#518")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if head != "deadbeef" {
		t.Errorf("head sha = %q — the check runs hang off it", head)
	}
	if out.Repo != "acme/web" || out.BaseBranch != "develop" || out.HeadBranch != "feature/x" {
		t.Errorf("repo/branches = %q %q %q", out.Repo, out.BaseBranch, out.HeadBranch)
	}
	if out.Author != "taro" || out.State != "open" {
		t.Errorf("author/state = %q/%q", out.Author, out.State)
	}
	// null means "GitHub is still computing it". Rendering that as mergeable is how a reviewer
	// is sent to a branch that does not apply.
	if out.Mergeable != "unknown" {
		t.Errorf("mergeable = %q, want unknown for null", out.Mergeable)
	}
	// Both counters, or a PR discussed entirely in line comments reads as untouched.
	if out.Comments != 5 {
		t.Errorf("comments = %d, want 2+3", out.Comments)
	}
	if out.Additions != 120 || out.Deletions != 30 || out.ChangedFiles != 7 {
		t.Errorf("diffstat = +%d -%d in %d", out.Additions, out.Deletions, out.ChangedFiles)
	}
	// A requested reviewer who has not answered is the answer to "who is this waiting on".
	if len(out.Reviews) != 1 || out.Reviews[0].Name != "hanako" || out.Reviews[0].State != "pending" {
		t.Errorf("requested reviewers = %+v", out.Reviews)
	}
	// Empty arrays, never null: the Console iterates these and a null blanked the whole app once
	// (docs/log/80 §80.17.5). Checked on the JSON of a PR that has neither, which is what
	// actually crosses the boundary.
	bare, _, err := parseGitHubPullRequest([]byte(`{"number":1}`), "acme/web#1")
	if err != nil {
		t.Fatalf("parse bare: %v", err)
	}
	bareJSON, _ := json.Marshal(bare)
	if out.LabelColors["infra"] != "0e8a16" {
		t.Errorf("labelColors = %v, want infra=0e8a16", out.LabelColors)
	}
	for _, want := range []string{`"labels":[]`, `"labelColors":{}`, `"reviews":[]`} {
		if !strings.Contains(string(bareJSON), want) {
			t.Errorf("JSON has no %s: %s", want, bareJSON)
		}
	}
	// The body promise (ADR 0061 decision 2): no description travels, so none can be stored.
	enc, _ := json.Marshal(out)
	for _, forbidden := range []string{`"body"`, `"description"`, `"diff"`} {
		if strings.Contains(string(enc), forbidden) {
			t.Errorf("detail JSON leaks %s: %s", forbidden, enc)
		}
	}
}

func TestParseGitHubPullRequestMergeableStates(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`{"mergeable":true}`, "clean"},
		{`{"mergeable":false}`, "conflict"},
		{`{}`, "unknown"},
	} {
		out, _, err := parseGitHubPullRequest([]byte(tc.in), "acme/web#1")
		if err != nil {
			t.Fatalf("parse %s: %v", tc.in, err)
		}
		if out.Mergeable != tc.want {
			t.Errorf("%s → %q, want %q", tc.in, out.Mergeable, tc.want)
		}
	}
}

// Only the last decision per reviewer counts, and only decisions count.
func TestParseGitHubReviews(t *testing.T) {
	body := []byte(`[
	  {"state":"CHANGES_REQUESTED","user":{"login":"taro"}},
	  {"state":"COMMENTED","user":{"login":"jiro"}},
	  {"state":"APPROVED","user":{"login":"taro"}},
	  {"state":"APPROVED","user":{"login":"saburo"}},
	  {"state":"DISMISSED","user":{"login":"saburo"}}
	]`)
	got := parseGitHubReviews(body)
	if len(got) != 1 || got[0].Name != "taro" || got[0].State != "approved" {
		// taro re-reviewed (changes → approved), jiro only commented, saburo's approval was
		// dismissed. Any other answer misstates who is happy with this PR.
		t.Fatalf("reviews = %+v, want taro approved only", got)
	}
}

// A re-requested reviewer is pending again even though an old review of theirs is on record.
func TestMergeGitHubReviewsPendingWins(t *testing.T) {
	decided := []workItemReviewOut{{Name: "taro", State: "approved"}, {Name: "jiro", State: "changes_requested"}}
	pending := []workItemReviewOut{{Name: "taro", State: "pending"}}
	got := mergeGitHubReviews(decided, pending)
	if len(got) != 2 {
		t.Fatalf("want one line per person, got %+v", got)
	}
	if got[0].Name != "jiro" || got[1].Name != "taro" || got[1].State != "pending" {
		t.Errorf("merged = %+v, want jiro's decision then taro pending", got)
	}
}

func TestParseGitHubCheckRuns(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want workItemChecksOut
	}{
		{"no checks is not green", `{"check_runs":[]}`, workItemChecksOut{}},
		{"all green", `{"check_runs":[{"status":"completed","conclusion":"success"},
		  {"status":"completed","conclusion":"skipped"}]}`,
			workItemChecksOut{State: "success", Total: 2}},
		{"one red beats thirty green", `{"check_runs":[{"status":"completed","conclusion":"success"},
		  {"status":"completed","conclusion":"failure"},{"status":"in_progress"}]}`,
			workItemChecksOut{State: "failure", Total: 3, Failed: 1, Pending: 1}},
		{"still running", `{"check_runs":[{"status":"queued"},{"status":"completed","conclusion":"neutral"}]}`,
			workItemChecksOut{State: "pending", Total: 2, Pending: 1}},
	} {
		if got := parseGitHubCheckRuns([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestParseBitbucketPullRequest(t *testing.T) {
	body := []byte(`{"id":42,"title":"fix login","state":"OPEN","draft":false,
	  "updated_on":"2026-09-10T07:10:55.049604+00:00","comment_count":4,
	  "author":{"display_name":"Taro","nickname":"taro"},
	  "source":{"branch":{"name":"bugfix/login"}},
	  "destination":{"branch":{"name":"main"},"repository":{"full_name":"acme/web"}},
	  "links":{"html":{"href":"https://bitbucket.org/acme/web/pull-requests/42"}},
	  "participants":[
	    {"role":"REVIEWER","approved":true,"state":"approved","user":{"display_name":"Hanako"}},
	    {"role":"REVIEWER","approved":false,"state":"changes_requested","user":{"display_name":"Jiro"}},
	    {"role":"REVIEWER","approved":false,"state":null,"user":{"display_name":"Saburo"}},
	    {"role":"PARTICIPANT","approved":false,"user":{"display_name":"Bystander"}}]}`)
	out, err := parseBitbucketPullRequest(body, "acme/web#42")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if out.BaseBranch != "main" || out.HeadBranch != "bugfix/login" {
		t.Errorf("branches = %q ← %q", out.BaseBranch, out.HeadBranch)
	}
	// Offsets sort wrong against the GitHub rows, so the stamp is normalised here as in the list.
	if out.UpdatedAt != "2026-09-10T07:10:55.049604Z" {
		t.Errorf("updatedAt = %q, want UTC RFC3339", out.UpdatedAt)
	}
	// The PR body alone says nothing about conflicts; bitbucketFetchPRDetail fills it in from the
	// mergeability checks, and a guess here would be a lie.
	if out.Mergeable != "unknown" {
		t.Errorf("mergeable = %q", out.Mergeable)
	}
	// Reviewers only. A participant list also holds everyone who commented, and counting those
	// as reviewers turns "4 reviewers" into a number nobody can act on.
	if len(out.Reviews) != 3 {
		t.Fatalf("reviews = %+v, want the three REVIEWERs", out.Reviews)
	}
	if out.Reviews[0].State != "approved" || out.Reviews[1].State != "changes_requested" || out.Reviews[2].State != "pending" {
		t.Errorf("review states = %+v", out.Reviews)
	}
}

func TestParseBitbucketStatuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want workItemChecksOut
	}{
		{"none reported", `{"values":[]}`, workItemChecksOut{}},
		{"green", `{"values":[{"state":"SUCCESSFUL"}]}`, workItemChecksOut{State: "success", Total: 1}},
		// A cancelled build never finished, so calling it a pass would claim a green PR.
		{"stopped counts as failing", `{"values":[{"state":"SUCCESSFUL"},{"state":"STOPPED"}]}`,
			workItemChecksOut{State: "failure", Total: 2, Failed: 1}},
		{"running", `{"values":[{"state":"INPROGRESS"}]}`, workItemChecksOut{State: "pending", Total: 1, Pending: 1}},
	} {
		if got := parseBitbucketStatuses([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// `size` is the whole diff's file count; len(values) is only the page that was asked for.
func TestParseBitbucketDiffstat(t *testing.T) {
	files, added, removed := parseBitbucketDiffstat([]byte(
		`{"size":9,"values":[{"lines_added":10,"lines_removed":2},{"lines_added":1,"lines_removed":0}]}`))
	if files != 9 || added != 11 || removed != 2 {
		t.Errorf("diffstat = %d files +%d -%d, want 9 +11 -2", files, added, removed)
	}
	if files, _, _ := parseBitbucketDiffstat([]byte(`{"values":[{"lines_added":1}]}`)); files != 1 {
		t.Errorf("missing size should fall back to the page length, got %d", files)
	}
}

// A provider the route does not know, and a Jira key asked as a pull request, are refused
// before any read.
func TestWorkItemsDetailRejectsUnknownProviders(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct{ body, want string }{
		{`{"provider":"linear","key":"G3-1"}`, "GitHub, Bitbucket, Jira, GitLab and Gitea"},
		{`{"provider":"jira","key":"G3-1","kind":"pr"}`, "never a pull request"},
		{`{"provider":"github","key":"  "}`, "key is required"},
	} {
		req := httptest.NewRequest("POST", "/work-items/detail", strings.NewReader(tc.body))
		w := httptest.NewRecorder()
		HandleWorkItemsDetail(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s → status %d, want 400", tc.body, w.Code)
		}
		if !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s → %s, want it to mention %q", tc.body, w.Body.String(), tc.want)
		}
	}
}

// fakeGitHub serves the three reads a reference lookup can make and counts the paths asked for.
func fakeGitHub(t *testing.T, routes map[string]string) *[]string {
	t.Helper()
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	old := githubAPIBase
	githubAPIBase = srv.URL
	t.Cleanup(func() { githubAPIBase = old; srv.Close() })
	return &hits
}

func TestGitHubReferenceDetailIssue(t *testing.T) {
	hits := fakeGitHub(t, map[string]string{"/repos/o/r/issues/7": `{
		"title":"Crash on save","state":"closed","state_reason":"not_planned",
		"html_url":"https://github.com/o/r/issues/7","updated_at":"2026-10-01T00:00:00Z",
		"body":"SECRET BODY","user":{"login":"alice"},
		"assignees":[{"login":"bob"},{"login":"carol"}],"labels":[{"name":"bug","color":"d73a4a"}],
		"type":{"name":"Feature"}}`})
	out, err := githubReferenceDetail("tok", "o/r#7")
	if err != nil {
		t.Fatal(err)
	}
	if out.Type != "Feature" {
		t.Errorf("issue type = %q, want Feature", out.Type)
	}
	if out.Kind != "issue" || out.Title != "Crash on save" || out.State != "done" || out.StateReason != "not_planned" {
		t.Errorf("issue row wrong: %+v", out)
	}
	if strings.Join(out.Assignees, ",") != "bob,carol" || out.Assignee != "bob" || out.Repo != "o/r" {
		t.Errorf("assignees/repo wrong: %+v", out)
	}
	if len(*hits) != 1 {
		t.Errorf("an issue needs exactly one call, got %v", *hits)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "SECRET BODY") {
		t.Error("the body must never reach the response")
	}
}

func TestGitHubReferenceDetailChainsIntoPullRequest(t *testing.T) {
	hits := fakeGitHub(t, map[string]string{
		"/repos/o/r/issues/9": `{"title":"x","state":"closed","pull_request":{"url":"u"}}`,
		"/repos/o/r/pulls/9": `{"title":"Add thing","state":"closed","merged":true,
			"html_url":"https://github.com/o/r/pull/9","base":{"ref":"develop","repo":{"full_name":"o/r"}},
			"head":{"ref":"feat","sha":"abc"}}`,
	})
	out, err := githubReferenceDetail("tok", "o/r#9")
	if err != nil {
		t.Fatal(err)
	}
	if out.Kind != "pr" || !out.Merged || out.Title != "Add thing" || out.HeadBranch != "feat" {
		t.Errorf("pull request row wrong: %+v", out)
	}
	if len(*hits) < 2 || (*hits)[0] != "/repos/o/r/issues/9" || (*hits)[1] != "/repos/o/r/pulls/9" {
		t.Errorf("want issues then pulls, got %v", *hits)
	}
}

// A guessed `#N` that does not exist must come back as an error the panel can degrade on.
func TestGitHubReferenceDetailMissing(t *testing.T) {
	fakeGitHub(t, nil)
	if _, err := githubReferenceDetail("tok", "o/r#404"); err == nil || !strings.Contains(err.Error(), "no o/r#404 visible") {
		t.Fatalf("want a not-visible error, got %v", err)
	}
	if _, err := githubReferenceDetail("tok", "nonsense"); err == nil {
		t.Fatal("a malformed key must be refused")
	}
}

// A cached pull request row (kind "pr") keeps the direct read: no extra issues call.
func TestGitHubKindPRSkipsIssuesLookup(t *testing.T) {
	hits := fakeGitHub(t, map[string]string{"/repos/o/r/pulls/3": `{"title":"p","state":"open","base":{"repo":{"full_name":"o/r"}},"head":{}}`})
	if _, err := githubPullRequestDetail("tok", "o/r#3"); err != nil {
		t.Fatal(err)
	}
	for _, h := range *hits {
		if strings.Contains(h, "/issues/") {
			t.Errorf("unexpected issues call: %v", *hits)
		}
	}
}

// A kind outside the contract is refused before any GitHub read.
func TestWorkItemsDetailRejectsUnknownKind(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	hits := fakeGitHub(t, nil)
	req := httptest.NewRequest("POST", "/work-items/detail", strings.NewReader(`{"provider":"github","key":"o/r#1","kind":"banana"}`))
	w := httptest.NewRecorder()
	HandleWorkItemsDetail(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "kind must be") {
		t.Fatalf("got %d %s, want 400 about kind", w.Code, w.Body.String())
	}
	if len(*hits) != 0 {
		t.Errorf("GitHub was reached: %v", *hits)
	}
}

func fakeJira(t *testing.T, routes map[string]string) (*secrets.JiraCreds, *[]string) {
	t.Helper()
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.RequestURI())
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &secrets.JiraCreds{Site: srv.URL, Email: "a@example.com", Token: "t"}, &hits
}

func TestJiraReferenceDetail(t *testing.T) {
	c, hits := fakeJira(t, map[string]string{"/rest/api/3/issue/PROJ-12": `{"key":"PROJ-12","fields":{
		"summary":"Fix login","updated":"2026-10-01T10:00:00.000+0900",
		"status":{"name":"Shipped","statusCategory":{"key":"done"}},
		"assignee":{"displayName":"Bob"},"labels":["auth"],"issuetype":{"name":"Epic"},
		"description":"SECRET BODY"}}`})
	out, err := jiraReferenceDetail(c, "PROJ-12")
	if err != nil {
		t.Fatal(err)
	}
	if out.Provider != "jira" || out.Kind != "issue" || out.Title != "Fix login" || out.State != "done" ||
		out.Assignee != "Bob" || len(out.Assignees) != 1 || out.UpdatedAt != "2026-10-01T01:00:00Z" ||
		out.URL != c.Site+"/browse/PROJ-12" || out.Reviews == nil || out.LabelColors == nil {
		t.Errorf("row wrong: %+v", out)
	}
	if out.Type != "Epic" {
		t.Errorf("issue type = %q, want Epic", out.Type)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), "SECRET") {
		t.Errorf("a body leaked into the answer: %s", b)
	}
	if len(*hits) != 1 || !strings.Contains((*hits)[0], "fields=summary,status,assignee,labels,issuetype,updated") {
		t.Errorf("the request must project fields (no body): %v", *hits)
	}
}

func TestJiraReferenceDetailRefusesBadKeysAndMissing(t *testing.T) {
	c, hits := fakeJira(t, nil)
	for _, k := range []string{"../../myself", "PROJ-1/../x", "proj-1", "PROJ-0", "PROJ-1?x=1", "PROJ", "PROJ-1 "} {
		if _, err := jiraReferenceDetail(c, k); err == nil {
			t.Errorf("%q must be refused", k)
		}
	}
	if len(*hits) != 0 {
		t.Errorf("a malformed key reached Jira: %v", *hits)
	}
	if _, err := jiraReferenceDetail(c, "PROJ-404"); err == nil || !strings.Contains(err.Error(), "no PROJ-404 visible") {
		t.Fatalf("want a not-visible error, got %v", err)
	}
}

func TestWorkItemsDetailJiraNotConnected(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	req := httptest.NewRequest("POST", "/work-items/detail", strings.NewReader(`{"provider":"jira","key":"G3-1"}`))
	w := httptest.NewRecorder()
	HandleWorkItemsDetail(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not_connected") {
		t.Fatalf("got %d %s, want 400 not_connected", w.Code, w.Body.String())
	}
}

// jirax.Get words a 400 for a JQL failure and appends Jira's own errorMessages; a single-issue
// read must neither say "JQL" nor pass the upstream text on.
func TestJiraReferenceDetailErrorsCarryNoUpstreamText(t *testing.T) {
	for _, code := range []int{400, 401, 403, 429, 500} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"errorMessages":["UPSTREAM_SENTINEL"]}`))
		}))
		c := &secrets.JiraCreds{Site: srv.URL, Email: "a@example.com", Token: "t"}
		_, err := jiraReferenceDetail(c, "PROJ-1")
		srv.Close()
		if err == nil {
			t.Fatalf("%d: want an error", code)
		}
		if strings.Contains(err.Error(), "UPSTREAM_SENTINEL") || strings.Contains(err.Error(), "JQL") {
			t.Errorf("%d: error leaks upstream text or JQL wording: %v", code, err)
		}
	}
}

// An expired OAuth token is renewed through the CP bridge, whose failure text (a response body,
// or an internal URL when unreachable) must not become the panel's error.
func TestJiraReferenceDetailOAuthRefreshFailureCarriesNoBridgeText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	hits := 0
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_grant","message":"BRIDGE_SENTINEL"}}`))
	}))
	s, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	s.GitOAuthBridge = &secrets.CPBridge{BaseURL: bridge.URL, Token: "afo_x"}
	s.Jira = &secrets.JiraCreds{AuthKind: "oauth", AccessToken: "old", RefreshToken: "rt0", Expiry: 1, CloudID: "cid", Site: "https://x.atlassian.net"}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	for _, unreachable := range []bool{false, true} {
		if unreachable {
			bridge.Close()
		}
		hits = 0
		cur, _ := secrets.Load()
		_, err = jiraReferenceDetail(cur.Jira, "PROJ-1")
		if err == nil {
			t.Fatal("want an error")
		}
		if !unreachable && hits != 1 {
			t.Fatalf("the bridge was not exercised (hits=%d)", hits)
		}
		if m := err.Error(); strings.Contains(m, "BRIDGE_SENTINEL") || strings.Contains(m, "invalid_grant") || strings.Contains(m, "127.0.0.1") {
			t.Errorf("unreachable=%v: error leaks bridge text: %v", unreachable, err)
		}
	}
}

func TestParseBitbucketMergeability(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"clean", `{"values":[{"type":"pullrequest_state_check","status":"PASSED"},{"type":"git_mergeability_check","status":"PASSED","reason":"clean"}]}`, "clean"},
		{"conflicts", `{"values":[{"type":"git_mergeability_check","status":"FAILED","reason":"conflicts"}]}`, "conflict"},
		// A branch restriction that blocks the merge is not a conflict.
		{"blocked by restriction", `{"values":[{"type":"standard_merge_check","status":"FAILED","blocking":true},{"type":"git_mergeability_check","status":"PASSED","reason":"clean"}]}`, "clean"},
		// The docs: reason is omitted when status is UNKNOWN, and that is not "conflict-free".
		{"unevaluated", `{"values":[{"type":"git_mergeability_check","status":"UNKNOWN"}]}`, "unknown"},
		{"merge impossible", `{"values":[{"type":"git_mergeability_check","status":"FAILED","reason":"merge_impossible"}]}`, "unknown"},
		{"no git check", `{"values":[{"type":"pullrequest_state_check","status":"PASSED"}]}`, "unknown"},
		{"case differs", `{"values":[{"type":"git_mergeability_check","status":"passed","reason":"Clean"}]}`, "clean"},
		{"not json", `<html>`, "unknown"},
	} {
		if got := parseBitbucketMergeability([]byte(tc.body)); got != tc.want {
			t.Errorf("%s → %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The extra mergeability call must stay best-effort and must not be made for a finished PR.
func TestBitbucketFetchPRDetailMergeability(t *testing.T) {
	seedBktStore(t, func(d *secrets.Data) {
		d.Bitbucket = &secrets.BitbucketCreds{AccessToken: "x"}
	})
	prJSON := func(state string) string {
		return `{"id":7,"title":"t","state":"` + state + `","draft":false,"updated_on":"2026-09-10T07:10:55+00:00",
		  "author":{"display_name":"Taro"},"source":{"branch":{"name":"feat"},"commit":{"hash":"ab37a6993eb1","links":{"self":{"href":"BASE/2.0/repositories/acme/web/commit/ab37a6993eb1"}}}},
		  "destination":{"branch":{"name":"main"},"repository":{"full_name":"acme/web"}},
		  "links":{"html":{"href":"https://example.test/pr/7"}},"participants":[]}`
	}
	for _, tc := range []struct {
		name, state, checks string
		checksStatus        int
		want, mergeState    string
		wantCalled, allowed bool
		wantBlockers        string
	}{
		{"blocking freshness", "OPEN", `{"values":[
			{"type":"git_mergeability_check","status":"PASSED","reason":"clean","blocking":false},
			{"type":"current_user_permission_check","status":"PASSED","blocking":false},
			{"type":"standard_merge_check","status":"FAILED","required":true,"blocking":true,
			 "check":{"type":"standard_merge_check_definition","kind":"maximum_commits_behind"},
			 "requirement":{},"observed":{}}
		]}`, 200, "clean", "blocked", true, true, `[{"kind":"maximum_commits_behind"}]`},
		{"advisory", "OPEN", `{"values":[
			{"type":"git_mergeability_check","status":"PASSED","reason":"clean","blocking":false},
			{"type":"current_user_permission_check","status":"PASSED","blocking":false},
			{"type":"standard_merge_check","status":"FAILED","required":false,"blocking":false,
			 "check":{"type":"standard_merge_check_definition","kind":"maximum_commits_behind"}}
		]}`, 200, "clean", "clean", true, true, ""},
		{"conflict", "OPEN", `{"values":[{"type":"git_mergeability_check","status":"FAILED","reason":"conflicts","blocking":true}]}`, 200, "conflict", "dirty", true, false, ""},
		{"conflict and blocking freshness", "OPEN", `{"values":[
			{"type":"git_mergeability_check","status":"FAILED","reason":"conflicts","blocking":true},
			{"type":"current_user_permission_check","status":"PASSED","blocking":false},
			{"type":"standard_merge_check","status":"FAILED","required":true,"blocking":true,
			 "check":{"type":"standard_merge_check_definition","kind":"maximum_commits_behind"}}
		]}`, 200, "conflict", "dirty", true, true, `[{"kind":"maximum_commits_behind"}]`},
		{"permission denied", "OPEN", `{"values":[
			{"type":"git_mergeability_check","status":"PASSED","reason":"clean","blocking":false},
			{"type":"current_user_permission_check","status":"FAILED","required":true,"blocking":true}
		]}`, 200, "clean", "blocked", true, false, `[{"kind":"permission"}]`},
		{"call fails, detail survives", "OPEN", `boom`, 500, "unknown", "", true, false, ""},
		{"merged PR is not asked", "MERGED", `{"values":[{"type":"git_mergeability_check","status":"PASSED","reason":"clean"}]}`, 200, "unknown", "", false, false, ""},
	} {
		var called atomic.Bool
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/mergeability/checks"):
				called.Store(true)
				fields := strings.Split(r.URL.Query().Get("fields"), ",")
				for _, field := range []string{"values.check.kind", "values.check.name", "values.message"} {
					if !slices.Contains(fields, field) {
						t.Errorf("mergeability request missing field %s", field)
					}
				}
				w.WriteHeader(tc.checksStatus)
				_, _ = w.Write([]byte(tc.checks))
			case strings.HasSuffix(r.URL.Path, "/statuses"):
				_, _ = w.Write([]byte(`{"values":[{"state":"SUCCESSFUL"}]}`))
			case strings.HasSuffix(r.URL.Path, "/diffstat"):
				_, _ = w.Write([]byte(`{"values":[]}`))
			case strings.Contains(r.URL.Path, "/commit/"):
				_, _ = w.Write([]byte(`{"hash":"ab37a6993eb10000000000000000000000000000"}`))
			default:
				w.Header().Set("X-OAuth-Scopes", "pullrequest:write")
				_, _ = w.Write([]byte(strings.ReplaceAll(prJSON(tc.state), "BASE", srv.URL)))
			}
		}))
		prev := BitbucketAPIBase
		BitbucketAPIBase = srv.URL
		out, err := bitbucketFetchPRDetail("Bearer x", "acme/web", 7, "acme/web#7")
		BitbucketAPIBase = prev
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if out.Mergeable != tc.want || called.Load() != tc.wantCalled {
			t.Errorf("%s: mergeable=%q called=%v, want %q / %v", tc.name, out.Mergeable, called.Load(), tc.want, tc.wantCalled)
		}
		if out.MergeableState != tc.mergeState || out.Checks.State != "success" {
			t.Errorf("%s: merge state %q, CI %q; want %q and success", tc.name, out.MergeableState, out.Checks.State, tc.mergeState)
		}
		if out.CanMerge != tc.allowed {
			t.Errorf("%s: canMerge=%v, want %v", tc.name, out.CanMerge, tc.allowed)
		}
		// #5501: the CP writes mergeability into its cache only when it was really read.
		if wantRead := tc.wantCalled && tc.checksStatus == http.StatusOK; out.MergeableRead != wantRead || !out.ChecksRead {
			t.Errorf("%s: mergeableRead=%v checksRead=%v, want %v / true", tc.name, out.MergeableRead, out.ChecksRead, wantRead)
		}
		body, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Blockers json.RawMessage `json:"mergeBlockers"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			t.Fatal(err)
		}
		if string(wire.Blockers) != tc.wantBlockers {
			t.Errorf("%s: mergeBlockers=%s, want %s", tc.name, wire.Blockers, tc.wantBlockers)
		}
		if out.Title != "t" {
			t.Errorf("%s: detail lost, title=%q", tc.name, out.Title)
		}
		// The merge guard needs the full commit id, which the payload's 12 characters are not: an
		// unfinished PR gets it resolved, and an unresolvable head leaves "" (no Merge button).
		if tc.wantCalled && out.HeadSHA != "ab37a6993eb10000000000000000000000000000" {
			t.Errorf("%s: headSha = %q, want the full commit id", tc.name, out.HeadSHA)
		}
	}
}

// What the Merge button needs from a Bitbucket pull request: the strategies the destination branch
// allows, the head the panel will send back, and the PR's own close-source setting.
func TestParseBitbucketPullRequestMergeFacts(t *testing.T) {
	body := []byte(`{"id":3,"title":"t","state":"OPEN","draft":false,"close_source_branch":true,
	  "source":{"branch":{"name":"feat"},"commit":{"hash":"ab37a6993eb1"}},
	  "destination":{"branch":{"name":"main","default_merge_strategy":"squash",
	    "merge_strategies":["merge_commit","squash","fast_forward","something_new"]},
	    "repository":{"full_name":"ws/repo"}},
	  "links":{"html":{"href":"https://example.test/pr/3"}},"participants":[]}`)
	out, err := parseBitbucketPullRequest(body, "ws/repo#3")
	if err != nil {
		t.Fatal(err)
	}
	if out.HeadSHA != "ab37a6993eb1" || !out.CloseSourceBranch {
		t.Errorf("head=%q closeSource=%v", out.HeadSHA, out.CloseSourceBranch)
	}
	// A strategy the Agent cannot send is not offered; the branch's default wins when it is allowed.
	if strings.Join(out.MergeMethods, ",") != "merge_commit,squash,fast_forward" || out.DefaultMergeMethod != "squash" {
		t.Errorf("methods=%v default=%q", out.MergeMethods, out.DefaultMergeMethod)
	}
	// No strategies reported (an older workspace plan, a field Bitbucket drops): no Merge button.
	bare, _ := parseBitbucketPullRequest([]byte(`{"id":3,"state":"OPEN","destination":{"branch":{"name":"main"}}}`), "ws/repo#3")
	if len(bare.MergeMethods) != 0 || bare.DefaultMergeMethod != "" {
		t.Errorf("methods=%v default=%q", bare.MergeMethods, bare.DefaultMergeMethod)
	}
}

func TestParseBitbucketMergeChecksState(t *testing.T) {
	perm := `{"type":"current_user_permission_check","status":"PASSED","blocking":false}`
	for _, tc := range []struct {
		name, body, mergeable, state string
		permitted                    bool
	}{
		{"all green", `{"values":[` + perm + `,{"type":"git_mergeability_check","status":"PASSED","reason":"clean","blocking":false}]}`, "clean", "clean", true},
		{"conflicts", `{"values":[` + perm + `,{"type":"git_mergeability_check","status":"FAILED","reason":"conflicts","blocking":true}]}`, "conflict", "dirty", true},
		{"restriction blocks", `{"values":[` + perm + `,{"type":"standard_merge_check","status":"FAILED","blocking":true},{"type":"git_mergeability_check","status":"PASSED","reason":"clean"}]}`, "clean", "blocked", true},
		{"may not merge", `{"values":[{"type":"current_user_permission_check","status":"FAILED","blocking":true},{"type":"git_mergeability_check","status":"PASSED","reason":"clean"}]}`, "clean", "blocked", false},
		{"unevaluated", `{"values":[` + perm + `,{"type":"git_mergeability_check","status":"UNKNOWN"}]}`, "unknown", "unknown", true},
		{"not json", `<html>`, "unknown", "unknown", false},
	} {
		v := parseBitbucketMergeChecks([]byte(tc.body))
		if v.mergeable != tc.mergeable || v.state != tc.state || v.permitted != tc.permitted {
			t.Errorf("%s: got %+v, want %s/%s/%v", tc.name, v, tc.mergeable, tc.state, tc.permitted)
		}
	}
}

func TestParseBitbucketMergeBlockerDetails(t *testing.T) {
	body := []byte(`{"values":[
		{"type":"current_user_permission_check","status":"PASSED","blocking":false},
		{"type":"git_mergeability_check","status":"PASSED","reason":"clean","blocking":false},
		{"type":"standard_merge_check","status":"UNKNOWN","blocking":true,"check":{"kind":"maximum_commits_behind"}},
		{"type":"standard_merge_check","status":"FAILED","blocking":true,"check":42},
		{"type":"standard_merge_check","status":"FAILED","blocking":true,"check":{"kind":"future_rule"}},
		{"type":"standard_merge_check","status":"FAILED","blocking":true,"check":{"kind":"minimum_approvals"}},
		{"type":"standard_merge_check","status":"PENDING","blocking":true,"check":{"kind":"minimum_successful_builds"}},
		{"type":"custom_pre_merge_check","status":"FAILED","blocking":true,
		 "check":{"name":" Release\u202epolicy ","id":"internal-id"},"message":" Fix the manifest.\nRetry.",
		 "links":{"details":{"href":"https://example.test/details"}}},
		{"type":"custom_on_merge_check","status":"FAILED","blocking":true,"check":{"name":"Release gate"},"message":{"html":"ignore"}},
		{"type":"custom_pre_merge_check","status":"FAILED","blocking":false,"check":{"name":"Advisory"},"message":"Advisory"},
		{"type":"custom_pre_merge_check","status":"FAILED","blocking":true,"check":{"name":" "},"message":"\t"}
	]}`)
	v := parseBitbucketMergeChecks(body)
	want := []bitbucketMergeBlocker{
		{Kind: "minimum_approvals"},
		{Kind: "minimum_successful_builds"},
		{Kind: "custom", Name: "Release policy", Message: "Fix the manifest. Retry."},
		{Kind: "custom", Name: "Release gate"},
	}
	if !slices.Equal(v.blockers, want) {
		t.Errorf("blockers=%+v, want %+v", v.blockers, want)
	}
	if v.mergeable != "clean" || v.state != "blocked" || !v.permitted {
		t.Errorf("optional detail changed merge verdict: %+v", v)
	}
}
