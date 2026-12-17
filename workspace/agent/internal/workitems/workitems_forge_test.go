package workitems

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

// fakeForge serves routes (API path → body; "" answers 404, "403" a refusal, "→<path>" a redirect
// to that path on the same origin) as the connection at host of kind, and records the paths asked
// for.
func fakeForge(t *testing.T, kind, host, base string, routes map[string]string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.URL.EscapedPath())
		mu.Unlock()
		body := routes[r.URL.EscapedPath()]
		switch {
		case body == "":
			http.Error(w, `{"message":"404 Not found: secret echo"}`, http.StatusNotFound)
		case body == "403":
			http.Error(w, `{"message":"token scope: secret echo"}`, http.StatusForbidden)
		case strings.HasPrefix(body, "→"):
			http.Redirect(w, r, strings.TrimPrefix(body, "→"), http.StatusFound)
		default:
			_, _ = w.Write([]byte(body))
		}
	}))
	t.Cleanup(srv.Close)
	old := forgeConnFor
	t.Cleanup(func() { forgeConnFor = old })
	forgeConnFor = func(h string) (gitx.ForgeConn, error) {
		if h != host {
			return gitx.ForgeConn{}, gitx.ErrForgeNotConnected
		}
		return gitx.ForgeConn{Kind: kind, BaseURL: base, APIBase: srv.URL + "/api", Client: srv.Client()}, nil
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := append([]string(nil), hits...)
		hits = nil
		return out
	}
}

// itemReads is hits without the token scope check that follows an item's read (canComment).
func itemReads(hits []string) []string {
	var out []string
	for _, h := range hits {
		if !strings.HasSuffix(h, "/personal_access_tokens/self") && !strings.HasSuffix(h, "/issues/0/comments") {
			out = append(out, h)
		}
	}
	return out
}

func postForgeDetail(t *testing.T, body string) (int, workItemDetailOut, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	req := httptest.NewRequest("POST", "/work-items/detail", strings.NewReader(body))
	w := httptest.NewRecorder()
	HandleWorkItemsDetail(w, req)
	var out workItemDetailOut
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.String()
}

func TestForgeDetailReadsAGitLabIssueAndMergeRequest(t *testing.T) {
	hits := fakeForge(t, "gitlab", "git.example:8443", "https://git.example:8443/gitlab", map[string]string{
		"/api/projects/grp%2Fsub%2Fproj/issues/3": `{"title":"Broken login","state":"closed","updated_at":"2026-12-01T10:00:00.000+09:00",
			"user_notes_count":4,"author":{"username":"taro"},"assignees":[{"username":"hanako"},{"username":"jiro"}],
			"labels":["bug"],"issue_type":"incident","description":"never read","web_url":"https://evil.example/x"}`,
		"/api/projects/grp%2Fsub%2Fproj/merge_requests/12": `{"title":"Fix login","state":"opened","draft":true,
			"source_branch":"fix/login","target_branch":"main","sha":"abc123","has_conflicts":false,
			"detailed_merge_status":"mergeable","author":{"username":"taro"},"labels":[],"assignees":[]}`,
	})
	code, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"git.example:8443/grp/sub/proj#3"}`)
	if code != http.StatusOK {
		t.Fatalf("issue: %d %s", code, raw)
	}
	if out.Kind != "issue" || out.Title != "Broken login" || out.State != "done" || out.Type != "incident" ||
		out.URL != "https://git.example:8443/gitlab/grp/sub/proj/-/issues/3" || out.Author != "taro" ||
		out.Assignee != "hanako" || len(out.Assignees) != 2 || out.Comments != 4 || out.UpdatedAt != "2026-12-01T01:00:00Z" ||
		out.Repo != "git.example:8443/grp/sub/proj" || len(out.Labels) != 1 {
		t.Fatalf("issue = %+v", out)
	}
	if strings.Contains(raw, "never read") || strings.Contains(raw, "evil.example") {
		t.Fatalf("the answer carries the body or the forge's own URL: %s", raw)
	}
	code, out, raw = postForgeDetail(t, `{"provider":"gitlab","key":"git.example:8443/grp/sub/proj!12"}`)
	if code != http.StatusOK || out.Kind != "pr" || out.State != "in_progress" || !out.Draft || out.Merged ||
		out.Mergeable != "clean" || out.HeadSHA != "abc123" || out.BaseBranch != "main" || out.HeadBranch != "fix/login" ||
		out.URL != "https://git.example:8443/gitlab/grp/sub/proj/-/merge_requests/12" || out.CanMerge || len(out.MergeMethods) != 0 {
		t.Fatalf("MR: %d %+v", code, out)
	}
	if h := itemReads(hits()); len(h) != 2 {
		t.Fatalf("reads = %v, want one per item", h)
	}
}

func TestForgeDetailReadsAGiteaNumberAsWhatItIs(t *testing.T) {
	hits := fakeForge(t, "gitea", "gitea.example", "https://gitea.example/", map[string]string{
		"/api/repos/o/r/issues/5": `{"title":"Typo","state":"open","comments":1,"user":{"login":"taro"},
			"labels":[{"name":"docs","color":"00ff00"}],"pull_request":null}`,
		// A merged pull request whose source branch was deleted: ref is the PR's own ref then.
		"/api/repos/o/r/pulls/6": `{"title":"wip: Add CI","state":"closed","merged":true,"mergeable":true,
			"head":{"label":"ci","ref":"refs/pull/6/head","sha":"def456"},"base":{"ref":"main"},"additions":3,"deletions":1,"changed_files":2,"user":{"login":"jiro"}}`,
		"/api/repos/o/r/pulls/7":  `{"title":"WIP: still a draft?","state":"open","draft":false,"mergeable":true,"head":{"label":"x","ref":"x"}}`,
		"/api/repos/o/r/pulls/8":  `{"title":"Checks running","state":"open","mergeable":false,"head":{"label":"y","ref":"y"}}`,
		"/api/repos/o/r/issues/9": "403",
	})
	// An issue number: the pull request read answers 404 and the issue read follows.
	code, out, raw := postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#5"}`)
	if code != http.StatusOK || out.Kind != "issue" || out.State != "open" || out.URL != "https://gitea.example/o/r/issues/5" ||
		out.LabelColors["docs"] != "00ff00" {
		t.Fatalf("issue: %d %+v %s", code, out, raw)
	}
	if h := itemReads(hits()); len(h) != 2 || h[0] != "/api/repos/o/r/pulls/5" || h[1] != "/api/repos/o/r/issues/5" {
		t.Fatalf("issue reads = %v", h)
	}
	// A pull request is read with the repository scope alone: no issue read.
	code, out, _ = postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#6"}`)
	if code != http.StatusOK || out.Kind != "pr" || !out.Merged || out.State != "done" || !out.Draft ||
		out.HeadBranch != "ci" || out.HeadSHA != "def456" || out.URL != "https://gitea.example/o/r/pulls/6" || out.ChangedFiles != 2 {
		t.Fatalf("merged PR: %d %+v", code, out)
	}
	if h := itemReads(hits()); len(h) != 1 {
		t.Fatalf("PR reads = %v", h)
	}
	// An explicit draft field wins over the title; only an open mergeable:true reads clean, since
	// false also means a check is running.
	if _, out, _ = postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#7"}`); out.Draft || out.State != "open" || out.Mergeable != "clean" {
		t.Fatalf("open PR: %+v", out)
	}
	if _, out, _ = postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#8"}`); out.Mergeable != "unknown" || out.CanMerge || len(out.MergeMethods) != 0 {
		t.Fatalf("mergeable false: %+v", out)
	}
	// A token without read:issue is told what it lacks.
	if code, _, raw := postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#9"}`); code != http.StatusBadGateway || !strings.Contains(raw, "read:issue") {
		t.Fatalf("issue without read:issue: %d %s", code, raw)
	}
}

// A source branch that is no branch of the item's own repository is answered with the ref that
// repository keeps the head under; a branch of the repository itself with none.
func TestForgeDetailNamesTheHeadRefOfASourceElsewhere(t *testing.T) {
	const mr = `{"title":"t","state":"opened","source_branch":"main","target_branch":"main","sha":"abc",%s}`
	fakeForge(t, "gitlab", "git.example", "https://git.example", map[string]string{
		"/api/projects/g%2Fp/merge_requests/1": fmt.Sprintf(mr, `"source_project_id":7,"target_project_id":7`),
		"/api/projects/g%2Fp/merge_requests/2": fmt.Sprintf(mr, `"source_project_id":8,"target_project_id":7`),
		"/api/projects/g%2Fp/merge_requests/3": fmt.Sprintf(mr, `"source_project_id":null,"target_project_id":7`),
		"/api/projects/g%2Fp/merge_requests/4": strings.Replace(fmt.Sprintf(mr, `"source_project_id":7,"target_project_id":7`), "opened", "merged", 1),
	})
	for key, want := range map[string]string{"!1": "", "!2": "refs/merge-requests/2/head", "!3": "refs/merge-requests/3/head", "!4": "refs/merge-requests/4/head"} {
		if _, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"git.example/g/p`+key+`"}`); out.HeadRef != want || out.HeadBranch != "main" {
			t.Errorf("GitLab %s: headRef = %q, want %q (%s)", key, out.HeadRef, want, raw)
		}
	}
	const pr = `{"title":"t","state":"open","head":{"label":"x","ref":"%s","repo_id":%d},"base":{"ref":"main","repo_id":7}}`
	fakeForge(t, "gitea", "git.example", "https://git.example", map[string]string{
		"/api/repos/o/r/pulls/1": fmt.Sprintf(pr, "x", 7),
		"/api/repos/o/r/pulls/2": fmt.Sprintf(pr, "x", 8),
		// Pushed to refs/for/…: the source is the repository itself, and there is no branch.
		"/api/repos/o/r/pulls/3": fmt.Sprintf(pr, "refs/pull/3/head", 7),
		"/api/repos/o/r/pulls/4": strings.Replace(fmt.Sprintf(pr, "x", 7), "open", "closed", 1),
	})
	for key, want := range map[string]string{"#1": "", "#2": "refs/pull/2/head", "#3": "refs/pull/3/head", "#4": "refs/pull/4/head"} {
		if _, out, raw := postForgeDetail(t, `{"provider":"gitea","key":"git.example/o/r`+key+`"}`); out.HeadRef != want || out.HeadBranch != "x" {
			t.Errorf("Gitea %s: headRef = %q, want %q (%s)", key, out.HeadRef, want, raw)
		}
	}
}

func TestForgeDetailRefusesAnAnswerWithNoItem(t *testing.T) {
	fakeForge(t, "gitea", "gitea.example", "https://gitea.example", map[string]string{
		// Gitea answers 200 null when it cannot convert a pull request (its head repository gone).
		"/api/repos/o/r/pulls/10": "null",
		"/api/repos/o/r/pulls/11": "{}",
		"/api/repos/o/r/pulls/12": `{"title":"x","state":"merging"}`,
	})
	for _, n := range []string{"10", "11", "12"} {
		if code, out, raw := postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#`+n+`"}`); code != http.StatusBadGateway || out.State != "" {
			t.Errorf("#%s: %d %s", n, code, raw)
		}
	}
	fakeForge(t, "gitlab", "gitlab.example", "https://gitlab.example", map[string]string{
		"/api/projects/g%2Fp/issues/1":         "null",
		"/api/projects/g%2Fp/merge_requests/1": "{}",
	})
	for _, key := range []string{"gitlab.example/g/p#1", "gitlab.example/g/p!1"} {
		if code, _, raw := postForgeDetail(t, `{"provider":"gitlab","key":"`+key+`"}`); code != http.StatusBadGateway {
			t.Errorf("%s: %d %s", key, code, raw)
		}
	}
}

func TestForgeDetailFindsTheConnectionUnderADefaultPort(t *testing.T) {
	fakeForge(t, "gitlab", "gitlab.example", "https://gitlab.example", map[string]string{
		"/api/projects/g%2Fp/issues/1": `{"title":"t","state":"opened"}`,
	})
	if code, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"GitLab.example:443/g/p#1"}`); code != http.StatusOK || out.Title != "t" {
		t.Fatalf(":443: %d %s", code, raw)
	}
}

func TestGiteaDraftPrefixIgnoresCase(t *testing.T) {
	no := false
	for _, c := range []struct {
		field *bool
		title string
		want  bool
	}{{nil, "wip: x", true}, {nil, "[Wip] x", true}, {nil, "Wipe the cache", false}, {&no, "WIP: x", false}} {
		if got := giteaDraft(c.field, c.title); got != c.want {
			t.Errorf("giteaDraft(%v, %q) = %v", c.field, c.title, got)
		}
	}
}

func TestForgeDetailGitLabMergeability(t *testing.T) {
	fakeForge(t, "gitlab", "gitlab.example", "https://gitlab.example", map[string]string{
		"/api/projects/g%2Fp/merge_requests/1": `{"title":"a","state":"opened","has_conflicts":true,"detailed_merge_status":"conflict"}`,
		"/api/projects/g%2Fp/merge_requests/2": `{"title":"b","state":"opened","has_conflicts":false,"detailed_merge_status":"checking"}`,
		"/api/projects/g%2Fp/merge_requests/3": `{"title":"c","state":"opened","has_conflicts":false,"detailed_merge_status":"ci_must_pass"}`,
		"/api/projects/g%2Fp/merge_requests/4": `{"title":"d","state":"merged"}`,
	})
	for n, want := range map[string]string{"1": "conflict", "2": "unknown", "3": "unknown"} {
		if _, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"gitlab.example/g/p!`+n+`"}`); out.Mergeable != want || out.State != "open" || out.CanMerge {
			t.Errorf("!%s: mergeable %q, want %q (%s)", n, out.Mergeable, want, raw)
		}
	}
	if _, out, _ := postForgeDetail(t, `{"provider":"gitlab","key":"gitlab.example/g/p!4"}`); !out.Merged || out.State != "done" {
		t.Errorf("merged MR: %+v", out)
	}
}

func TestForgeDetailReadsPastALongDescription(t *testing.T) {
	desc := strings.Repeat("説明", 400_000) // 2.4 MB of UTF-8, well within GitLab's million characters
	body, _ := json.Marshal(map[string]any{"title": "Long", "state": "opened", "description": desc})
	fakeForge(t, "gitlab", "gitlab.example", "https://gitlab.example", map[string]string{"/api/projects/g%2Fp/issues/1": string(body)})
	code, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"gitlab.example/g/p#1"}`)
	if code != http.StatusOK || out.Title != "Long" || strings.Contains(raw, "説明") {
		t.Fatalf("long description: %d %q, body leaked=%v", code, out.Title, strings.Contains(raw, "説明"))
	}
}

func TestForgeDetailDoesNotFollowARedirectOutOfTheAPI(t *testing.T) {
	fakeForge(t, "gitlab", "gitlab.example", "https://gitlab.example/gl", map[string]string{
		"/api/projects/g%2Fp/issues/1": "→/other-app/steal",
		"/other-app/steal":             `{"title":"stolen","state":"opened"}`,
		"/api/projects/g%2Fp/issues/2": "→/api/projects/g%2Fq/issues/2",
		"/api/projects/g%2Fq/issues/2": `{"title":"moved","state":"opened"}`,
		// Under the API as a string, elsewhere once a proxy decodes and resolves the dot segments.
		"/api/projects/g%2Fp/issues/3": "→/api/%2e%2e/other-app/steal",
		"/api/projects/g%2Fp/issues/4": "→/api/projects/g%2F%2E%2E%2Fq/issues/4",
	})
	if code, _, raw := postForgeDetail(t, `{"provider":"gitlab","key":"gitlab.example/g/p#1"}`); code != http.StatusBadGateway || strings.Contains(raw, "stolen") {
		t.Fatalf("redirect out of the API: %d %s", code, raw)
	}
	for _, n := range []string{"3", "4"} {
		if code, _, raw := postForgeDetail(t, `{"provider":"gitlab","key":"gitlab.example/g/p#`+n+`"}`); code != http.StatusBadGateway || !strings.Contains(raw, "outside its API") {
			t.Fatalf("encoded dot segment #%s: %d %s", n, code, raw)
		}
	}
	// Within the API (a moved project, its path encoded) it is followed.
	if code, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"gitlab.example/g/p#2"}`); code != http.StatusOK || out.Title != "moved" {
		t.Fatalf("redirect inside the API: %d %s", code, raw)
	}
}

func TestForgeDetailRefusesWhatItCannotRead(t *testing.T) {
	fakeForge(t, "gitea", "gitea.example", "https://gitea.example", map[string]string{})
	for _, tc := range []struct {
		body string
		code int
		want string
	}{
		// The host is connected, but as the other kind.
		{`{"provider":"gitlab","key":"gitea.example/o/r#1"}`, http.StatusBadRequest, "no GitLab is connected at gitea.example"},
		{`{"provider":"gitea","key":"other.example/o/r#1"}`, http.StatusBadRequest, "not_connected"},
		{`{"provider":"gitea","key":"gitea.example/o/r!1"}`, http.StatusBadGateway, "cannot read"},
		// The forge's own error text is never forwarded.
		{`{"provider":"gitea","key":"gitea.example/o/r#9"}`, http.StatusBadGateway, "no gitea.example/o/r#9 visible"},
	} {
		code, _, raw := postForgeDetail(t, tc.body)
		if code != tc.code || !strings.Contains(raw, tc.want) || strings.Contains(raw, "secret echo") {
			t.Errorf("%s → %d %s, want %d mentioning %q", tc.body, code, raw, tc.code, tc.want)
		}
	}
	old := forgeConnFor
	t.Cleanup(func() { forgeConnFor = old })
	forgeConnFor = func(string) (gitx.ForgeConn, error) { return gitx.ForgeConn{}, errors.New("store locked") }
	if code, _, raw := postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#1"}`); code != http.StatusBadGateway || strings.Contains(raw, "not_connected") {
		t.Fatalf("store error → %d %s, want 502 that is not not_connected", code, raw)
	}
}

func TestForgeInAPI(t *testing.T) {
	for _, c := range []struct {
		api, to string
		want    bool
	}{
		{"https://git.example/gl/api/v4/", "https://git.example:443/gl/api/v4/projects/g%2Fq/issues/1", true},
		{"https://git.example:443/gl/api/v4/", "https://git.example/gl/api/v4/projects/1", true},
		{"https://git.example/gl/api/v4/", "https://GIT.example/gl/api/v4/projects/1", true},
		{"https://git.example:08443/gl/api/v4/", "https://git.example:8443/gl/api/v4/projects/1", true},
		{"https://[2001:db8::1]/api/v4/", "https://[2001:DB8:0::1]:443/api/v4/projects/1", true},
		{"https://[2001:db8::1]/api/v4/", "https://[2001:db8::2]/api/v4/projects/1", false},
		{"https://git.example/gl/api/v4/", "https://git.example:8443/gl/api/v4/projects/1", false},
		{"https://git.example/gl/api/v4/", "http://git.example/gl/api/v4/projects/1", false},
		{"https://git.example/gl/api/v4/", "https://u@git.example/gl/api/v4/projects/1", false},
		{"https://git.example/gl/api/v4/", "https://git.example/gl/api/v4/%2e%2e/x", false},
		{"https://git.example/gl/api/v4/", "https://git.example/gl/api/v4/a%5c..%5cx", false},
		{"https://git.example/gl/api/v4/", "https://git.example/other/api/v4/projects/1", false},
	} {
		u, _ := url.Parse(c.to)
		if got := forgeInAPI(u, c.api); got != c.want {
			t.Errorf("forgeInAPI(%s, %s) = %v", c.to, c.api, got)
		}
	}
}
