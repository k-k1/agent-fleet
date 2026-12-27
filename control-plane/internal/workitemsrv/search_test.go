package workitemsrv

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestNarrowWorkItemQuery(t *testing.T) {
	for _, tc := range []struct {
		provider, query, needle string
		want                    string
		ok                      bool
	}{
		{"github", "is:open involves:@me", "#1028", "is:open involves:@me 1028", true},
		{"", "is:open involves:@me", "ssm login", "is:open involves:@me ssm login", true},
		// Without the parentheses the number would bind to review-requested only.
		{"github", "is:open assignee:@me OR review-requested:@me", "1028",
			"(is:open assignee:@me OR review-requested:@me) 1028", true},
		{"github", "is:open", "#", "", false},
		{"jira", "assignee = currentUser()", "login modal",
			`(assignee = currentUser()) AND text ~ "login modal"`, true},
		{"jira", "project = WEB ORDER BY priority DESC", "web-12",
			`(project = WEB) AND key = "WEB-12" ORDER BY priority DESC`, true},
		{"jira", "", `say "hi"`, `text ~ "say \"hi\""`, true},
		{"bitbucket", "acme/web", "x", "", false},
		{"gitlab", "gitlab.com issues", "login & logout", "gitlab.com issues?search=login+%26+logout", true},
		{"gitlab", " gitlab.com/acme/web  merge_requests?target_branch=main ", "login",
			"gitlab.com/acme/web merge_requests?target_branch=main&search=login", true},
		// search= never finds a number, so "#12" and "!12" ask for it, each in its own list only.
		{"gitlab", "gitlab.com issues?scope=all", "#12", "gitlab.com issues?scope=all&iids%5B%5D=12", true},
		{"gitlab", "gitlab.com/acme/web merge_requests", "!12", "gitlab.com/acme/web merge_requests?iids%5B%5D=12", true},
		{"gitlab", "gitlab.com/acme/web merge_requests", "#12", "gitlab.com/acme/web merge_requests?search=%2312", true},
		{"gitlab", "gitlab.com/acme/web issues", "!12", "gitlab.com/acme/web issues?search=%2112", true},
		{"gitlab", "gitlab.com issues", "404", "gitlab.com issues?search=404", true},
		// GitLab ignores iids[] across the server, which would list every merge request as a match.
		{"gitlab", "gitlab.com merge_requests?scope=all", "!12", "", false},
		{"gitlab", "gitlab.com/ merge_requests?scope=all", "!12", "", false},
		{"gitlab", "gitlab.com// merge_requests?scope=all", "!12", "", false},
		// A list takes one search term, and the saved query has it.
		{"gitlab", "gitlab.com issues?search=login", "logout", "", false},
		{"gitlab", "gitlab.com issues?%73earch=login", "logout", "", false},
		{"gitlab", "gitlab.com issues?search=login", "#12", "", false},
		{"gitlab", "gitlab.com/a/b issues?iids[]=7", "#12", "", false},
		{"gitlab", "gitlab.com issues?labels=%zz", "login", "", false},
		{"gitea", "git.example pulls?created=true", "login", "git.example pulls?created=true&q=login", true},
		{"gitea", "git.example/acme/web issues", "#12", "git.example/acme/web issues?q=12", true},
		{"gitea", "git.example issues?q=login", "logout", "", false},
	} {
		got, ok := narrowWorkItemQuery(tc.provider, tc.query, tc.needle)
		if got != tc.want || ok != tc.ok {
			t.Errorf("narrow(%q, %q, %q) = %q, %v; want %q, %v", tc.provider, tc.query, tc.needle, got, ok, tc.want, tc.ok)
		}
	}
}

func searchReq(env *workItemEnv, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	env.api.Search(w, httptest.NewRequest("POST", "/api/work-items/search", strings.NewReader(body)), env.res)
	return w
}

// A stopped Workspace is never started to search, and nothing reaches the Agent.
func TestWorkItemSearchStoppedDoesNotStart(t *testing.T) {
	env := newWorkItemEnv(t, "stopped")
	env.addQuery(t, "q1", "mine", "is:open involves:@me", true)
	if w := searchReq(env, `{"q":"1028"}`); w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", w.Code)
	}
	if *env.hits != 0 {
		t.Errorf("reached the agent %d times while stopped", *env.hits)
	}
}

func TestWorkItemSearchNeedsQ(t *testing.T) {
	env := newWorkItemEnv(t, "running")
	for _, body := range []string{`{"q":"  "}`, `{"q":"` + strings.Repeat("x", 201) + `"}`} {
		if w := searchReq(env, body); w.Code != http.StatusBadRequest {
			t.Errorf("%.20s…: status = %d, want 400", body, w.Code)
		}
	}
}

// The search narrows each enabled saved query, answers one row per ticket, names the queries it
// could not narrow, and writes nothing into the rail's cache.
func TestWorkItemSearchNarrowsAndDoesNotCache(t *testing.T) {
	env := newWorkItemEnv(t, "running")
	ctx := context.Background()
	env.addQuery(t, "a", "mine", "is:open involves:@me", true)
	env.addQuery(t, "b", "reviews", "is:open review-requested:@me", true)
	env.addQuery(t, "off", "off", "is:closed", false)
	if err := env.st.CreateWorkItemQuery(ctx, store.WorkItemQuery{ID: "bb", MembershipID: env.mid,
		Provider: "bitbucket", Label: "bb", Query: "acme/web", Enabled: true, CreatedAt: store.NowTS()}); err != nil {
		t.Fatal(err)
	}
	for _, q := range [][3]string{
		{"gl", "gitlab", "gitlab.com issues?scope=assigned_to_me"}, {"gl2", "gitlab", "gitlab.com issues?search=ssm"},
		{"gt", "gitea", "git.example/acme/web issues?labels=bug"},
	} {
		if err := env.st.CreateWorkItemQuery(ctx, store.WorkItemQuery{ID: q[0], MembershipID: env.mid,
			Provider: q[1], Label: q[0], Query: q[2], Enabled: true, CreatedAt: store.NowTS()}); err != nil {
			t.Fatal(err)
		}
	}
	row := `{"queryId":"%s","provider":"github","kind":"issue","key":"k-k1/agent-fleet#1028","title":"SSM login","state":"in_progress","labels":[],"labelColors":{}}`
	env.body = func() string {
		return `{"items":[` + strings.Replace(row, "%s", "a", 1) + `,` + strings.Replace(row, "%s", "b", 1) + `],"errors":[]}`
	}
	w := searchReq(env, `{"q":"#1028"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	var sent agentWorkItemsReq
	if err := json.Unmarshal([]byte(*env.sent), &sent); err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, q := range sent.Queries {
		got = append(got, q.ID+" "+q.Provider+" "+q.Query)
	}
	slices.Sort(got)
	// One request per query, each with its own provider.
	want := []string{
		"a github is:open involves:@me 1028",
		"b github is:open review-requested:@me 1028",
		"gl gitlab gitlab.com issues?scope=assigned_to_me&iids%5B%5D=1028",
		"gt gitea git.example/acme/web issues?labels=bug&q=1028",
	}
	if !slices.Equal(got, want) {
		t.Errorf("agent got %q, want %q", got, want)
	}
	var out workItemSearchWire
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Items[0].Key != "k-k1/agent-fleet#1028" {
		t.Errorf("items = %+v, want the one ticket once", out.Items)
	} else if out.Items[0].State != "in_progress" {
		t.Errorf("issue state through search = %q, want in_progress", out.Items[0].State)
	}
	slices.Sort(out.Skipped)
	if !slices.Equal(out.Skipped, []string{"bb", "gl2"}) {
		t.Errorf("skipped = %v, want [bb gl2]", out.Skipped)
	}
	if out.Searched != 4 {
		t.Errorf("searched = %d, want 4", out.Searched)
	}
	if items, _ := env.st.ListWorkItems(ctx, env.mid); len(items) != 0 {
		t.Errorf("the search wrote %d rows into the cache", len(items))
	}
}

// With every query skipped the Agent is not asked, and the answer says so.
func TestWorkItemSearchAllSkipped(t *testing.T) {
	env := newWorkItemEnv(t, "running")
	if err := env.st.CreateWorkItemQuery(context.Background(), store.WorkItemQuery{ID: "gl", MembershipID: env.mid,
		Provider: "gitlab", Label: "gl", Query: "gitlab.com merge_requests?scope=all", Enabled: true, CreatedAt: store.NowTS()}); err != nil {
		t.Fatal(err)
	}
	w := searchReq(env, `{"q":"!12"}`)
	var out workItemSearchWire
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if *env.hits != 0 || out.Searched != 0 || !slices.Equal(out.Skipped, []string{"gl"}) {
		t.Errorf("hits=%d answer=%+v, want no call and gl skipped", *env.hits, out)
	}
}
