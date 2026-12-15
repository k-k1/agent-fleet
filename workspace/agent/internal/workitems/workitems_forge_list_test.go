package workitems

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// asLogin gives the connection forgeServer installed an account name, for @me.
func asLogin(login string) {
	inner := forgeConnFor
	forgeConnFor = func(h string) (gitx.ForgeConn, error) {
		c, err := inner(h)
		c.Login = login
		return c, err
	}
}

func listOne(provider, query string) ([]workItemOut, []workItemErrOut, []workItemTruncOut) {
	return fetchWorkItems(context.Background(), &secrets.Data{}, []workItemQueryIn{{ID: "q1", Provider: provider, Query: query}})
}

func answerList(body string, total string) func(http.ResponseWriter, forgeHit) {
	return func(w http.ResponseWriter, _ forgeHit) {
		if total != "" {
			w.Header().Set("X-Total", total)
			w.Header().Set("X-Total-Count", total)
		}
		_, _ = w.Write([]byte(body))
	}
}

func TestForgeListGitLabRows(t *testing.T) {
	body := `[
	 {"iid":3,"title":"Fix login","description":"secret body","state":"opened","draft":true,"updated_at":"2026-12-01T09:00:00.5+09:00","user_notes_count":4,
	  "labels":["bug"],"assignees":[{"username":"ann"},{"username":"bob"}],"references":{"full":"grp/sub/web!3"},"web_url":"https://evil.example/x"},
	 {"iid":4,"title":"Second","state":"opened","updated_at":"2026-12-01T00:00:00Z","labels":[],"assignees":[],"references":{"full":"grp/api!4"}},
	 {"iid":5,"title":"No reference","state":"opened"},
	 {"iid":6,"title":"An issue","state":"opened","references":{"full":"grp/api#6"}}]`
	hits := forgeServer(t, "gitlab", "git.example:8443", "https://git.example:8443/gitlab", "fp", answerList(body, "60"))
	asLogin("ann")
	rows, errs, truncs := listOne("gitlab", "Git.Example:8443 merge_requests?scope=all&reviewer_username=@me")
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
	h := hits()
	if len(h) != 1 || h[0].path != "/api/merge_requests" {
		t.Fatalf("calls = %+v", h)
	}
	got, _ := url.ParseQuery(h[0].query)
	want := url.Values{"scope": {"all"}, "reviewer_username": {"ann"}, "state": {"opened"}, "order_by": {"updated_at"}, "sort": {"desc"}, "per_page": {"50"}}
	if got.Encode() != want.Encode() {
		t.Errorf("query = %v, want %v", got, want)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	if r.QueryID != "q1" || r.Provider != "gitlab" || r.Kind != "pr" || r.Key != "git.example:8443/grp/sub/web!3" ||
		r.URL != "https://git.example:8443/gitlab/grp/sub/web/-/merge_requests/3" || r.State != "in_progress" ||
		r.Assignee != "ann" || r.Repo != "git.example:8443/grp/sub/web" || r.UpdatedAt != "2026-12-01T00:00:00Z" ||
		r.CommentCount == nil || *r.CommentCount != 4 || r.CanComment || r.Mergeable == "clean" {
		t.Errorf("row = %+v", r)
	}
	if rows[1].State != "open" {
		t.Errorf("an opened merge request is %q", rows[1].State)
	}
	// The Console iterates both, and null has blanked it before.
	if b, _ := json.Marshal(rows); strings.Contains(string(b), "null") || strings.Contains(string(b), "secret body") || strings.Contains(string(b), "evil") {
		t.Errorf("wire = %s", b)
	}
	if len(truncs) != 1 || truncs[0].Total != 60 {
		t.Errorf("truncated = %v", truncs)
	}
}

func TestForgeListGitLabIssuesOfAProject(t *testing.T) {
	hits := forgeServer(t, "gitlab", "gitlab.com", "https://gitlab.com", "fp", answerList(
		`[{"iid":7,"title":"Down","state":"closed","issue_type":"incident","references":{"full":"grp/sub/web#7"}}]`, "1"))
	rows, errs, truncs := listOne("gitlab", "gitlab.com/grp/sub/web issues?state=all&labels=needs review&not[labels]=wontfix")
	if len(errs) != 0 || len(rows) != 1 || len(truncs) != 0 {
		t.Fatalf("rows=%v errs=%v truncs=%v", rows, errs, truncs)
	}
	if r := rows[0]; r.Kind != "issue" || r.State != "done" || r.Type != "incident" || r.URL != "https://gitlab.com/grp/sub/web/-/issues/7" {
		t.Errorf("row = %+v", r)
	}
	h := hits()[0]
	q, _ := url.ParseQuery(h.query)
	if h.path != "/api/projects/grp%2Fsub%2Fweb/issues" || q.Get("state") != "all" || q.Get("labels") != "needs review" || q.Get("not[labels]") != "wontfix" {
		t.Errorf("call = %+v", h)
	}
}

func TestForgeListGitea(t *testing.T) {
	body := `[
	 {"number":4,"title":"WIP: two","body":"secret body","state":"open","updated_at":"2026-12-15T15:44:34+09:00","comments":0,"assignees":null,"labels":[{"name":"bug","color":"EE0701"}],
	  "pull_request":{"merged":false,"draft":true},"repository":{"full_name":"acme/web"}},
	 {"number":5,"title":"two","state":"open","labels":[{"name":"bug","color":"x"}],"pull_request":{"merged":false},"repository":{"full_name":"acme/api"}}]`
	hits := forgeServer(t, "gitea", "git.example", "https://git.example/tea", "fp", answerList(body, "2"))
	rows, errs, truncs := listOne("gitea", "git.example pulls?review_requested=true&labels=bug")
	if len(errs) != 0 || len(rows) != 2 || len(truncs) != 0 {
		t.Fatalf("rows=%v errs=%v truncs=%v", rows, errs, truncs)
	}
	if r := rows[0]; r.Kind != "pr" || r.Key != "git.example/acme/web#4" || r.URL != "https://git.example/tea/acme/web/pulls/4" ||
		r.State != "in_progress" || r.LabelColors["bug"] != "ee0701" || r.UpdatedAt != "2026-12-15T06:44:34Z" {
		t.Errorf("pull request = %+v", r)
	}
	if r := rows[1]; r.Kind != "pr" || r.State != "open" || r.URL != "https://git.example/tea/acme/api/pulls/5" {
		t.Errorf("pull request = %+v", r)
	}
	if b, _ := json.Marshal(rows); strings.Contains(string(b), "null") || strings.Contains(string(b), "secret body") {
		t.Errorf("wire = %s", b)
	}
	h := hits()[0]
	q, _ := url.ParseQuery(h.query)
	want := url.Values{"review_requested": {"true"}, "labels": {"bug"}, "type": {"pulls"}, "state": {"open"}, "sort": {"recentupdate"}, "limit": {"50"}}
	if h.path != "/api/repos/issues/search" || q.Encode() != want.Encode() {
		t.Errorf("call = %+v", h)
	}

	hits = forgeServer(t, "gitea", "git.example", "https://git.example/tea", "fp", answerList("[]", "0"))
	asLogin("ann")
	if _, errs, _ := listOne("gitea", "git.example/acme/web issues?assigned_by=@me"); len(errs) != 0 {
		t.Fatal(errs)
	}
	h = hits()[0]
	q, _ = url.ParseQuery(h.query)
	if h.path != "/api/repos/acme/web/issues" || q.Get("assigned_by") != "ann" || q.Get("type") != "issues" {
		t.Errorf("call = %+v", h)
	}
}

// Gitea leaves a name it does not know out of the filter and lists everything.
func TestForgeListGiteaUnknownNameIsAnError(t *testing.T) {
	body := `[{"number":4,"title":"x","state":"open","labels":[{"name":"bug"}],"milestone":{"title":"v1"},"repository":{"full_name":"acme/web"}},
	 {"number":5,"title":"y","state":"open","labels":[],"milestone":null,"repository":{"full_name":"acme/web"}}]`
	forgeServer(t, "gitea", "git.example", "https://git.example", "fp", answerList(body, ""))
	for q, want := range map[string]string{
		"git.example issues?labels=nosuch":          `label named "nosuch"`,
		"git.example/acme/web issues?milestones=v2": `milestone named "v2"`,
	} {
		rows, errs, _ := listOne("gitea", q)
		if len(rows) != 0 || len(errs) != 1 || !strings.Contains(errs[0].Message, want) {
			t.Errorf("%s: rows=%v errs=%v", q, rows, errs)
		}
	}
}

func TestForgeListRefusesWhatTheForgeWouldIgnore(t *testing.T) {
	hits := forgeServer(t, "gitlab", "gitlab.com", "https://gitlab.com", "fp", answerList("[]", ""))
	check := func(provider, query, want string) {
		t.Helper()
		_, errs, _ := listOne(provider, query)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, want) {
			t.Errorf("%s %q: %v, want %q", provider, query, errs, want)
		}
	}
	check("gitlab", "gitlab.com issues?asignee_username=ann", `"asignee_username" is not a filter`)
	check("gitlab", "gitlab.com issues?reviewer_username=ann", `"reviewer_username" is not a filter`)
	for _, p := range []string{"page", "per_page", "private_token", "access_token", "job_token", "sudo", "order_by", "sort", "with_labels_details"} {
		check("gitlab", "gitlab.com merge_requests?"+p+"=1", fmt.Sprintf("%q is not a filter", p))
	}
	for _, p := range []string{"page", "limit", "type", "token", "access_token", "sudo", "created_by", "assigned_by"} {
		check("gitea", "gitlab.com issues?"+p+"=1", fmt.Sprintf("%q is not a filter", p))
	}
	check("gitea", "gitlab.com issues?review_requested=true", "is not a filter")
	check("gitea", "gitlab.com/a/b issues?assigned=true", "is not a filter")
	check("gitea", "gitlab.com issues?assigned=yes", "takes only true")
	check("gitea", "gitlab.com issues?state=opened", "open, closed or all")
	check("gitlab", "gitlab.com issues?labels=", "has no value")
	check("gitlab", "gitlab.com issues?assignee_username=ann,@me", "takes one username")
	check("gitlab", "gitlab.com issues?labels=a&labels=b", "more than once")
	check("gitlab", "gitlab.com issues?labels=%zz", "cannot be read")
	check("gitlab", "gitlab.com pulls", `<host> issues`)
	check("gitlab", "gitlab.com", `<host> issues`)
	check("gitlab", "https://gitlab.com issues", "without https://")
	check("gitlab", "gitlab.com/grp issues", "not a repository path")
	check("gitlab", "gitlab.com/grp/../x issues", "not a repository path")
	check("gitlab", "user@gitlab.com issues", "not a server's host")
	check("gitlab", "gitlab.com merge_requests?reviewer_username=@me", "@me is not known")
	check("gitlab", "other.example issues", "no GitLab is connected at other.example")
	check("gitea", "gitlab.com issues", "no Gitea / Forgejo is connected")
	if h := hits(); len(h) != 0 {
		t.Errorf("a refused query reached the forge: %+v", h)
	}
}

func TestForgeListErrorsSayWhatToDoAndForwardNoBody(t *testing.T) {
	for _, tc := range []struct {
		kind, query string
		status      int
		body, want  string
	}{
		{"gitlab", "git.example issues?state=open", 400, `{"error":"state does not have a valid value"}`, `rejected the value of "state"`},
		{"gitlab", "git.example issues?state=open", 400, `{"error":"secret echo"}`, "check the values"},
		{"gitlab", "git.example/a/b issues", 404, `secret echo`, "no git.example/a/b visible"},
		{"gitlab", "git.example issues", 401, `secret echo`, "re-connect"},
		{"gitlab", "git.example issues", 429, `secret echo`, "rate limit"},
		{"gitlab", "git.example issues", 500, `secret echo`, "answered 500"},
		{"gitlab", "git.example issues?scope=all", 400, `{"error":"secret echo"}`, "scope=assigned_to_me"},
		{"gitea", "git.example pulls", 403, `secret echo`, "read:issue"},
		{"gitea", "git.example issues?since=x", 422, `secret echo`, "check the values"},
		{"gitea", "git.example/a/b issues?assigned_by=zz", 404, `secret echo`, "no user the filters name"},
		{"gitea", "git.example issues", 200, `<html>secret echo`, "unreadable list"},
		{"gitea", "git.example issues", 200, `[{"state":"open"}]`, "unreadable list"},
	} {
		forgeServer(t, tc.kind, "git.example", "https://git.example", "fp", func(w http.ResponseWriter, _ forgeHit) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})
		rows, errs, _ := listOne(tc.kind, tc.query)
		if len(rows) != 0 || len(errs) != 1 || !strings.Contains(errs[0].Message, tc.want) || strings.Contains(errs[0].Message, "secret") {
			t.Errorf("%s %d: rows=%v errs=%v, want %q", tc.query, tc.status, rows, errs, tc.want)
		}
	}
}

// Several queries of a server that does not answer cost one wait, not one each, and the answers
// stay in the order the queries were given.
func TestForgeListQueriesRunAtOnce(t *testing.T) {
	const n = 4
	var open atomic.Int32
	all := make(chan struct{})
	forgeServer(t, "gitea", "git.example", "https://git.example", "fp", func(w http.ResponseWriter, h forgeHit) {
		if open.Add(1) == n {
			close(all)
		}
		select {
		case <-all:
		case <-time.After(10 * time.Second):
			t.Error("the queries ran one after another")
		}
		repo := strings.TrimSuffix(strings.TrimPrefix(h.path, "/api/repos/"), "/issues")
		_, _ = fmt.Fprintf(w, `[{"number":1,"title":"x","state":"open","repository":{"full_name":%q}}]`, repo)
	})
	var qs []workItemQueryIn
	for i := range n {
		qs = append(qs, workItemQueryIn{ID: fmt.Sprint("q", i), Provider: "gitea", Query: fmt.Sprintf("git.example/acme/r%d issues", i)})
	}
	rows, errs, _ := fetchWorkItems(context.Background(), &secrets.Data{}, qs)
	if len(rows) != n || len(errs) != 0 {
		t.Fatalf("rows=%v errs=%v", rows, errs)
	}
	for i, r := range rows {
		if r.QueryID != fmt.Sprint("q", i) || r.Key != fmt.Sprintf("git.example/acme/r%d#1", i) {
			t.Errorf("row %d = %s %s", i, r.QueryID, r.Key)
		}
	}
}

// A row the query does not ask for is not a match, whatever dropped the condition: a proxy, a
// lagging search index, a server of another version.
func TestForgeListKeepsOnlyWhatTheQueryAsksFor(t *testing.T) {
	gitea := `[{"number":1,"title":"a","state":"open","repository":{"full_name":"acme/web"}},
	 {"number":2,"title":"closed","state":"closed","repository":{"full_name":"acme/web"}},
	 {"number":3,"title":"pull","state":"open","pull_request":{"merged":false},"repository":{"full_name":"acme/web"}},
	 {"number":4,"title":"elsewhere","state":"open","repository":{"full_name":"acme/api"}}]`
	gitlab := `[{"iid":1,"title":"a","state":"opened","references":{"full":"Acme/web#1"}},
	 {"iid":2,"title":"closed","state":"closed","references":{"full":"acme/web#2"}},
	 {"iid":3,"title":"mr","state":"opened","references":{"full":"acme/web!3"}},
	 {"iid":5,"title":"locked","state":"locked","references":{"full":"acme/web!5"}},
	 {"iid":4,"title":"elsewhere","state":"opened","references":{"full":"acme/api#4"}}]`
	for _, tc := range []struct{ provider, body, query, want string }{
		{"gitea", gitea, "issues", "a"},
		{"gitea", gitea, "issues?state=closed", "closed"},
		{"gitea", gitea, "issues?state=all", "a,closed"},
		{"gitea", gitea, "pulls", "pull"},
		{"gitlab", gitlab, "issues", "a"},
		{"gitlab", gitlab, "issues?state=all", "a,closed"},
		{"gitlab", gitlab, "merge_requests", "mr"},
		{"gitlab", gitlab, "merge_requests?state=all", "mr,locked"},
	} {
		t.Run(tc.provider+" "+tc.query, func(t *testing.T) {
			forgeServer(t, tc.provider, "git.example", "https://git.example", "fp", answerList(tc.body, ""))
			rows, errs, _ := listOne(tc.provider, "git.example/acme/web "+tc.query)
			var got []string
			for _, r := range rows {
				got = append(got, r.Title)
			}
			if len(errs) != 0 || strings.Join(got, ",") != tc.want {
				t.Errorf("rows = %v, want %s (errs %v)", got, tc.want, errs)
			}
		})
	}
}

// An empty list replaces the cached rows, so an answer that is no list must not pass for one.
func TestForgeListNullIsNotAnEmptyList(t *testing.T) {
	for provider, list := range map[string]string{"gitlab": "issues", "gitea": "issues"} {
		for body, bad := range map[string]bool{"null": true, "[]": false, `[{"number":2,"iid":2,"title":"x","state":"closed","references":{"full":"a/b#2"},"repository":{"full_name":"a/b"}}]`: false} {
			forgeServer(t, provider, "git.example", "https://git.example", "fp", answerList(body, ""))
			if rows, errs, _ := listOne(provider, "git.example "+list); len(rows) != 0 || (len(errs) != 0) != bad {
				t.Errorf("%s %s: rows=%v errs=%v", provider, body, rows, errs)
			}
		}
	}
}

func TestForgeListGiteaNamesAreExactAndMilestonesHaveIDs(t *testing.T) {
	body := `[{"number":4,"title":"x","state":"open","labels":[{"name":"bug"}],"milestone":{"id":42,"title":"v1"},"repository":{"full_name":"acme/web"}}]`
	forgeServer(t, "gitea", "git.example", "https://git.example", "fp", answerList(body, ""))
	for q, ok := range map[string]bool{
		"git.example/acme/web issues?milestones=42":    true,
		"git.example/acme/web issues?milestones=v1":    true,
		"git.example/acme/web issues?milestones=43":    false,
		"git.example issues?milestones=42":             false, // the search takes names only
		"git.example/acme/web issues?labels=other,bug": true,
		"git.example/acme/web issues?labels=BUG":       false,
	} {
		if rows, errs, _ := listOne("gitea", q); (len(rows) == 1) != ok || (len(errs) == 0) != ok {
			t.Errorf("%s: rows=%v errs=%v", q, rows, errs)
		}
	}
}

// A redirect can drop the filters, and its answer would pass for the query's match. One out of the API
// would take the credential with it.
func TestForgeListFollowsNoRedirect(t *testing.T) {
	for _, location := range []string{"/api/projects/acme%2Fweb/issues", "/other/app"} {
		hits := forgeServer(t, "gitlab", "git.example", "https://git.example", "fp", func(w http.ResponseWriter, h forgeHit) {
			if h.query != "" {
				w.Header().Set("Location", location)
				w.WriteHeader(http.StatusMovedPermanently)
				return
			}
			_, _ = w.Write([]byte(`[{"iid":1,"title":"unfiltered","state":"opened","references":{"full":"acme/web#1"}}]`))
		})
		rows, errs, _ := listOne("gitlab", "git.example/acme/web issues?labels=bug")
		if len(rows) != 0 || len(errs) != 1 || !strings.Contains(errs[0].Message, "new path") {
			t.Errorf("rows = %v, errs = %v", rows, errs)
		}
		if h := hits(); len(h) != 1 {
			t.Errorf("calls = %+v", h)
		}
	}
}

// A forge that does not answer must cost the other providers no time of the refresh, wherever its
// query stands.
func TestForgeListDoesNotHoldUpOtherProviders(t *testing.T) {
	release := make(chan struct{})
	forgeServer(t, "gitea", "git.example", "https://git.example", "fp", func(w http.ResponseWriter, _ forgeHit) {
		<-release
		_, _ = w.Write([]byte(`[{"number":1,"title":"forge","state":"open","repository":{"full_name":"a/b"}}]`))
	})
	asked := make(chan struct{})
	var once sync.Once
	st := newBBStatusStub(t)
	st.set(func() {
		st.prs = []bbListPR{{id: 1, repo: "acme/web"}}
		// The CI read, the last call of the refresh for Bitbucket.
		st.override = func(http.ResponseWriter, int, string) bool { once.Do(func() { close(asked) }); return false }
	})
	go func() {
		select {
		case <-asked:
		case <-time.After(10 * time.Second):
			t.Error("the other provider waited for the forge")
		}
		close(release)
	}()
	rows, errs, _ := fetchWorkItems(context.Background(), bbTokenStore(), []workItemQueryIn{
		{ID: "f", Provider: "gitea", Query: "git.example issues"},
		{ID: "b", Provider: "bitbucket", Query: "acme/web"},
	})
	if len(errs) != 0 || len(rows) != 2 || rows[0].QueryID != "f" || rows[1].QueryID != "b" || rows[1].Checks.State == "" {
		t.Errorf("rows = %+v, errs = %v", rows, errs)
	}
}
