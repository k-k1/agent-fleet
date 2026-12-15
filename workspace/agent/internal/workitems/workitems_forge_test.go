package workitems

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

// fakeForge serves routes (API path → body; "" answers 404) as the connection at host of kind,
// and records the paths asked for.
func fakeForge(t *testing.T, kind, host, base string, routes map[string]string) *[]string {
	t.Helper()
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.EscapedPath())
		body, ok := routes[r.URL.EscapedPath()]
		if !ok || body == "" {
			http.Error(w, `{"message":"404 Not found: secret echo"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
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
	return &hits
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
	if len(*hits) != 2 {
		t.Fatalf("reads = %v, want one per item", *hits)
	}
}

func TestForgeDetailReadsAGiteaNumberAsWhatItIs(t *testing.T) {
	hits := fakeForge(t, "gitea", "gitea.example", "https://gitea.example/", map[string]string{
		"/api/repos/o/r/issues/5": `{"title":"Typo","state":"open","comments":1,"user":{"login":"taro"},
			"labels":[{"name":"docs","color":"00ff00"}],"pull_request":null}`,
		"/api/repos/o/r/issues/6": `{"title":"Add CI","state":"closed","pull_request":{"merged":true}}`,
		"/api/repos/o/r/pulls/6": `{"title":"WIP: Add CI","state":"closed","merged":true,"mergeable":true,
			"head":{"ref":"ci","sha":"def456"},"base":{"ref":"main"},"additions":3,"deletions":1,"changed_files":2,"user":{"login":"jiro"}}`,
	})
	code, out, raw := postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#5"}`)
	if code != http.StatusOK || out.Kind != "issue" || out.State != "open" || out.URL != "https://gitea.example/o/r/issues/5" ||
		out.LabelColors["docs"] != "00ff00" {
		t.Fatalf("issue: %d %+v %s", code, out, raw)
	}
	// An issue read that turns out to be a pull request reads the pull request.
	code, out, _ = postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#6"}`)
	if code != http.StatusOK || out.Kind != "pr" || !out.Merged || out.State != "done" || !out.Draft ||
		out.Mergeable != "unknown" || out.URL != "https://gitea.example/o/r/pulls/6" || out.ChangedFiles != 2 {
		t.Fatalf("PR: %d %+v", code, out)
	}
	// kind pr skips the issue read.
	*hits = nil
	if code, out, _ = postForgeDetail(t, `{"provider":"gitea","key":"gitea.example/o/r#6","kind":"pr"}`); code != http.StatusOK || out.Kind != "pr" {
		t.Fatalf("kind pr: %d %+v", code, out)
	}
	if len(*hits) != 1 || (*hits)[0] != "/api/repos/o/r/pulls/6" {
		t.Fatalf("kind pr read %v", *hits)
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
