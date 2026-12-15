package workitems

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
)

const (
	gitlabMRPath   = "/api/projects/g%2Fp/merge_requests/7"
	gitlabMRPage   = "https://git.example/g/p/-/merge_requests/7"
	giteaPRPath    = "/api/repos/o/r/pulls/7"
	giteaPRPage    = "https://git.example/o/r/pulls/7"
	gitlabScopeYes = `{"scopes":["api"]}`
)

var otherSHA, mergedSHA = strings.Repeat("b", 40), strings.Repeat("c", 40)

func gitlabMRJSON(extra string) string {
	return `{"title":"t","state":"opened","sha":"` + mergeSHA + `","target_branch":"main","source_branch":"x",
		"detailed_merge_status":"mergeable","squash_on_merge":false,"user":{"can_merge":true},
		"head_pipeline":null,"diverged_commits_count":0` + extra + `}`
}

const glMergedRef = "refs/merge-requests/7/merge"

func glPipe(status, sha, ref string) string {
	return `,"head_pipeline":{"status":"` + status + `","sha":"` + sha + `","ref":"` + ref + `"}`
}

func giteaPRJSON(extra, repo string) string {
	return `{"title":"t","state":"open","mergeable":true,"merge_base":"b0","head":{"label":"x","ref":"x","sha":"` + mergeSHA + `"},
		"base":{"ref":"rel/1.0","sha":"b1","repo":{"allow_merge_commits":true,"allow_squash_merge":true,"allow_rebase":true,
		"allow_rebase_explicit":true,"allow_fast_forward_only_merge":true,"default_merge_style":"squash"` + repo + `}}` + extra + `}`
}

// forgeRoutes answers "<METHOD> <path>" with a body, or a status when the body is a number; an
// unlisted path is a 404. Gitea's statuses come as one page, and an empty one after it.
func forgeRoutes(routes map[string]string) func(w http.ResponseWriter, h forgeHit) {
	return func(w http.ResponseWriter, h forgeHit) {
		body, ok := routes[h.method+" "+h.path]
		switch {
		case !ok:
			w.WriteHeader(http.StatusNotFound)
		case body == "403":
			w.WriteHeader(http.StatusForbidden)
		case strings.HasPrefix(body, "422 "):
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(body[4:]))
		case strings.HasSuffix(h.path, "/status") && !strings.HasSuffix(h.query, "page=1"):
			_, _ = w.Write([]byte(`{"statuses":null}`))
		default:
			_, _ = w.Write([]byte(body))
		}
	}
}

func TestGitLabDetailOffersTheMergeGitLabWouldMake(t *testing.T) {
	for _, tc := range []struct {
		name, mr, project, scope string
		can                      bool
		method, state, checks    string
	}{
		{"merge commit", "", `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "clean", ""},
		{"semi-linear", "", `{"merge_method":"rebase_merge"}`, gitlabScopeYes, true, "merge", "clean", ""},
		{"fast-forward", "", `{"merge_method":"ff"}`, gitlabScopeYes, true, "fast_forward", "clean", ""},
		{"squash on merge", `,"squash_on_merge":true`, `{"merge_method":"merge"}`, gitlabScopeYes, true, "squash", "clean", ""},
		{"squash and fast-forward", `,"squash_on_merge":true`, `{"merge_method":"ff"}`, gitlabScopeYes, true, "squash_fast_forward", "clean", ""},
		// The effective answer wins over the merge request's own option.
		{"squash never", `,"squash":true,"squash_on_merge":false`, `{"merge_method":"merge","squash_option":"never"}`, gitlabScopeYes, true, "merge", "clean", ""},
		// An older GitLab names only the two settings.
		{"old, squash required", `,"squash_on_merge":null`, `{"merge_method":"merge","squash_option":"always"}`, gitlabScopeYes, true, "squash", "clean", ""},
		{"old, squash forbidden", `,"squash":true,"squash_on_merge":null`, `{"merge_method":"merge","squash_option":"never"}`, gitlabScopeYes, true, "merge", "clean", ""},
		{"old, squash chosen", `,"squash":true,"squash_on_merge":null`, `{"merge_method":"merge","squash_option":"default_off"}`, gitlabScopeYes, true, "squash", "clean", ""},
		{"merge trains", "", `{"merge_method":"merge","merge_trains_enabled":true}`, gitlabScopeYes, false, "", "clean", ""},
		{"unknown method", "", `{"merge_method":"octopus"}`, gitlabScopeYes, false, "", "clean", ""},
		{"project not readable", "", "403", gitlabScopeYes, false, "", "clean", ""},
		{"account may not merge", `,"user":{"can_merge":false}`, `{"merge_method":"merge"}`, gitlabScopeYes, false, "", "clean", ""},
		{"token without api", "", `{"merge_method":"merge"}`, `{"scopes":["read_api"]}`, false, "merge", "clean", ""},
		{"being merged", `,"state":"locked"`, `{"merge_method":"merge"}`, gitlabScopeYes, false, "", "clean", ""},
		{"closed", `,"state":"closed"`, `{"merge_method":"merge"}`, gitlabScopeYes, false, "", "", ""},
		{"pipeline failed", glPipe("failed", mergeSHA, "x"), `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "unstable", "failure"},
		{"pipeline running", glPipe("running", mergeSHA, "x"), `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "unstable", "pending"},
		{"pipeline passed", glPipe("success", mergeSHA, "x"), `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "clean", "success"},
		{"pipeline skipped", glPipe("skipped", mergeSHA, "x"), `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "clean", ""},
		// Only what is known of this very head counts.
		{"an older head's pipeline", glPipe("success", otherSHA, "x"), `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "not_mergeable", ""},
		{"a pipeline of no commit", `,"head_pipeline":{"status":"success"}`, `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "not_mergeable", ""},
		{"merged-results pipeline", glPipe("success", mergedSHA, glMergedRef), `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "clean", "success"},
		{"merged-results pipeline failed", glPipe("failed", mergedSHA, glMergedRef), `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "unstable", "failure"},
		{"merged-results pipeline of an older head", glPipe("success", otherSHA, glMergedRef), `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "not_mergeable", ""},
		{"pipelines hidden", "HIDDEN", `{"merge_method":"merge","builds_access_level":"private"}`, gitlabScopeYes, true, "merge", "not_mergeable", ""},
		{"no CI/CD in the project", "HIDDEN", `{"merge_method":"merge","builds_access_level":"disabled"}`, gitlabScopeYes, true, "merge", "clean", ""},
		// GitLab calls these mergeable when the project rebases automatically.
		{"automatic rebase, semi-linear", `,"diverged_commits_count":2`, `{"merge_method":"rebase_merge"}`, gitlabScopeYes, true, "merge", "behind", ""},
		{"automatic rebase, fast-forward", `,"diverged_commits_count":2`, `{"merge_method":"ff"}`, gitlabScopeYes, true, "fast_forward", "behind", ""},
		{"how far behind is not said", `,"diverged_commits_count":null`, `{"merge_method":"ff"}`, gitlabScopeYes, true, "fast_forward", "behind", ""},
		{"a merge commit may be behind", `,"diverged_commits_count":2`, `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "clean", ""},
		{"not approved", `,"detailed_merge_status":"not_approved"`, `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "blocked", ""},
		{"behind", `,"detailed_merge_status":"need_rebase"`, `{"merge_method":"ff"}`, gitlabScopeYes, true, "fast_forward", "behind", ""},
		{"conflict", `,"detailed_merge_status":"conflict"`, `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "dirty", ""},
		{"checking", `,"detailed_merge_status":"checking"`, `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "unknown", ""},
		{"a reason of its own", `,"detailed_merge_status":"merge_time"`, `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "not_mergeable", ""},
		{"no status at all", `,"detailed_merge_status":null`, `{"merge_method":"merge"}`, gitlabScopeYes, true, "merge", "clean", ""},
	} {
		mr := gitlabMRJSON(tc.mr)
		if tc.name == "no status at all" { // GitLab before 15.6
			mr, tc.state = strings.Replace(mr, `"detailed_merge_status":"mergeable",`, "", 1), "not_mergeable"
		}
		if tc.mr == "HIDDEN" {
			mr = strings.Replace(gitlabMRJSON(""), `"head_pipeline":null,`, "", 1)
		}
		forgeServer(t, "gitlab", "git.example", "https://git.example", "", forgeRoutes(map[string]string{
			"GET /api/projects/g%2Fp/repository/commits/" + mergedSHA: `{"parent_ids":["b1","` + mergeSHA + `"]}`,
			"GET /api/projects/g%2Fp/repository/commits/" + otherSHA:  `{"parent_ids":["b1","b2"]}`,
			"GET " + gitlabMRPath: mr, "GET /api/projects/g%2Fp": tc.project, "GET /api/personal_access_tokens/self": tc.scope}))
		code, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"git.example/g/p!7"}`)
		method := strings.Join(out.MergeMethods, ",")
		if code != http.StatusOK || out.CanMerge != tc.can || method != tc.method || out.DefaultMergeMethod != tc.method ||
			out.MergeableState != tc.state || out.Checks.State != tc.checks {
			t.Errorf("%s: %d can=%v methods=%q state=%q checks=%q\n%s", tc.name, code, out.CanMerge, method, out.MergeableState, out.Checks.State, raw)
		}
	}
}

func TestGiteaDetailOffersTheMergesItAllows(t *testing.T) {
	const (
		branch = "GET /api/repos/o/r/branches/rel/1.0"
		status = "GET /api/repos/o/r/commits/" + mergeSHA + "/status"
		probe  = "POST /api/repos/o/r/pulls/0/merge"
		yes    = `{"user_can_merge":true}`
		scope  = `422 {"message":"[Do]: Required"}`
		none   = `{"state":"pending","statuses":null}`
	)
	all := "merge,squash,rebase,rebase_merge"
	for _, tc := range []struct {
		name, pr, branch, status, probe string
		can                             bool
		methods, def, state, checks     string
	}{
		{"all styles", giteaPRJSON("", ""), yes, none, scope, true, all, "squash", "clean", ""},
		{"a fast-forward is possible", giteaPRJSON(`,"merge_base":"b1"`, ""), yes, none, scope, true, all + ",fast_forward", "squash", "clean", ""},
		{"one style, not the default", giteaPRJSON("", `,"allow_squash_merge":false,"allow_merge_commits":false,"allow_rebase_explicit":false`),
			yes, none, scope, true, "rebase", "rebase", "clean", ""},
		{"archived", giteaPRJSON("", `,"archived":true`), yes, none, scope, false, all, "squash", "not_mergeable", ""},
		{"account may not merge", giteaPRJSON("", ""), `{"user_can_merge":false}`, none, scope, false, all, "squash", "not_mergeable", ""},
		{"branch not readable", giteaPRJSON("", ""), "403", none, scope, false, all, "squash", "not_mergeable", ""},
		{"token without the scope", giteaPRJSON("", ""), yes, none, "403", false, all, "squash", "clean", ""},
		{"a proxy's refusal says nothing", giteaPRJSON("", ""), yes, none, `422 {"message":"blocked"}`, false, all, "squash", "clean", ""},
		{"check failed", giteaPRJSON("", ""), yes, `{"state":"success","statuses":[{"context":"c1","status":"success"},{"context":"c2","status":"error"}]}`, scope, true, all, "squash", "unstable", "failure"},
		{"check running", giteaPRJSON("", ""), yes, `{"statuses":[{"context":"c1","status":"success"},{"context":"c2","status":"pending"}]}`, scope, true, all, "squash", "unstable", "pending"},
		{"checks passed", giteaPRJSON("", ""), yes, `{"statuses":[{"context":"c1","status":"success"},{"context":"c2","status":"skipped"}]}`, scope, true, all, "squash", "clean", "success"},
		{"check warned", giteaPRJSON("", ""), yes, `{"statuses":[{"context":"c1","status":"success"},{"context":"c2","status":"warning"}]}`, scope, true, all, "squash", "unstable", "failure"},
		{"a context listed twice", giteaPRJSON("", ""), yes, `{"statuses":[{"context":"c1","status":"success"},{"context":"c1","status":"success"}]}`, scope, true, all, "squash", "not_mergeable", ""},
		{"a status of no known kind", giteaPRJSON("", ""), yes, `{"statuses":[{"context":"c1","status":"success"},{"context":"c2","status":"odd"}]}`, scope, true, all, "squash", "not_mergeable", ""},
		{"an answer without statuses", giteaPRJSON("", ""), yes, `{}`, scope, true, all, "squash", "not_mergeable", ""},
		// Unread checks are never green.
		{"checks not readable", giteaPRJSON("", ""), yes, "403", scope, true, all, "squash", "not_mergeable", ""},
		{"conflict or still checking", giteaPRJSON(`,"mergeable":false`, ""), yes, none, scope, true, all, "squash", "not_mergeable", ""},
	} {
		hits := forgeServer(t, "gitea", "git.example", "https://git.example", "", forgeRoutes(map[string]string{
			"GET " + giteaPRPath: tc.pr, branch: tc.branch, status: tc.status, probe: tc.probe}))
		code, out, raw := postForgeDetail(t, `{"provider":"gitea","key":"git.example/o/r#7"}`)
		methods := strings.Join(out.MergeMethods, ",")
		if code != http.StatusOK || out.CanMerge != tc.can || methods != tc.methods || out.DefaultMergeMethod != tc.def ||
			out.MergeableState != tc.state || out.Checks.State != tc.checks {
			t.Errorf("%s: %d can=%v methods=%q default=%q state=%q checks=%q\n%s", tc.name, code, out.CanMerge, methods, out.DefaultMergeMethod, out.MergeableState, out.Checks.State, raw)
		}
		for _, h := range hits() {
			// Reading an item writes nothing but the two requests that cannot.
			if h.method != "GET" && (h.body != "{}" || h.path != "/api/repos/o/r/pulls/0/merge" && h.path != "/api/repos/o/r/issues/0/comments") {
				t.Errorf("%s: %+v", tc.name, h)
			}
		}
	}
}

// Statuses past the first page count: the failure on the second one must not read as green.
func TestGiteaDetailReadsEveryPageOfStatuses(t *testing.T) {
	for name, tc := range map[string]struct {
		last  string // the page the failure is on
		state string
		read  bool
	}{"second page": {"2", "failure", true}, "more than is read": {"99", "", false}} {
		forgeServer(t, "gitea", "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
			switch {
			case h.path == giteaPRPath:
				_, _ = w.Write([]byte(giteaPRJSON("", "")))
			case strings.HasSuffix(h.path, "/branches/rel/1.0"):
				_, _ = w.Write([]byte(`{"user_can_merge":true}`))
			case strings.HasSuffix(h.path, "/status"):
				switch page := h.query[strings.LastIndex(h.query, "=")+1:]; {
				case page == tc.last:
					_, _ = w.Write([]byte(`{"statuses":[{"context":"last","status":"failure"}]}`))
				case len(page) == len(tc.last) && page > tc.last:
					_, _ = w.Write([]byte(`{"statuses":[]}`))
				default:
					_, _ = w.Write([]byte(`{"statuses":[{"context":"p` + page + `","status":"success"}]}`))
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		_, out, raw := postForgeDetail(t, `{"provider":"gitea","key":"git.example/o/r#7"}`)
		if out.Checks.State != tc.state || out.ChecksRead != tc.read || out.MergeableState == "clean" {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

// The statuses are ordered by their last update: the last one turns red once the first page is read, so
// it moves to the front and the second page repeats one already seen.
func TestGiteaMergeSendsNothingWhenAStatusMovesBetweenPages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	hits := forgeServer(t, "gitea", "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
		switch {
		case h.method != "GET":
		case strings.HasSuffix(h.path, "/branches/rel/1.0"):
			_, _ = w.Write([]byte(`{"user_can_merge":true}`))
		case strings.HasSuffix(h.query, "page=1"):
			_, _ = w.Write([]byte(`{"statuses":[{"context":"a","status":"success"},{"context":"b","status":"success"}]}`))
		case strings.HasSuffix(h.query, "page=2"):
			_, _ = w.Write([]byte(`{"statuses":[{"context":"b","status":"success"}]}`)) // "late" failed and went first
		case strings.HasSuffix(h.path, "/status"):
			_, _ = w.Write([]byte(`{"statuses":null}`))
		default:
			_, _ = w.Write([]byte(giteaPRJSON("", "")))
		}
	})
	w := postMerge(t, s, mergeJSON("gitea", "git.example/o/r#7", giteaPRPage, mergeSHA, "merge"))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "does not say now") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
	for _, h := range hits() {
		if h.method != "GET" {
			t.Errorf("sent %+v", h)
		}
	}
}

// The read that counts the commits a branch is behind is the newest one: what it shows changed is not
// merged on the strength of the read before it.
func TestGitLabMergeHeedsTheLastRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	green := glPipe("success", mergeSHA, "x")
	for name, tc := range map[string]struct {
		last string
		sent int
	}{
		"nothing changed":    {green, 1},
		"retargeted":         {green + `,"target_branch":"release"`, 0},
		"pushed":             {green + `,"sha":"` + otherSHA + `"`, 0},
		"pipeline failed":    {glPipe("failed", mergeSHA, "x"), 0},
		"approval withdrawn": {green + `,"detailed_merge_status":"not_approved"`, 0},
		"a draft now":        {green + `,"draft":true`, 0},
		"squash on":          {green + `,"squash_on_merge":true`, 0},
		"closed":             {green + `,"state":"closed"`, 0},
		"merge right lost":   {green + `,"user":{"can_merge":false}`, 0},
	} {
		hits := forgeServer(t, "gitlab", "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
			switch {
			case h.method != "GET":
				_, _ = w.Write([]byte(`{"state":"merged"}`))
			case h.path == gitlabMRPath && h.query != "":
				_, _ = w.Write([]byte(gitlabMRJSON(tc.last)))
			case h.path == gitlabMRPath:
				_, _ = w.Write([]byte(gitlabMRJSON(green)))
			default:
				_, _ = w.Write([]byte(`{"merge_method":"ff"}`))
			}
		})
		w := postMerge(t, s, mergeJSON("gitlab", "git.example/g/p!7", gitlabMRPage, mergeSHA, "fast_forward"))
		sent := 0
		for _, h := range hits() {
			if h.method != "GET" {
				sent++
			}
		}
		if sent != tc.sent || (w.Code == http.StatusOK) != (tc.sent == 1) {
			t.Errorf("%s: %d %s, %d sent", name, w.Code, w.Body.String(), sent)
		}
	}
}

// An account that loses the right to merge between the two reads gets no enabled Merge button.
func TestGitLabDetailHeedsTheMergeRightOfTheLastRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name, last, state string
	}{
		{"kept", gitlabMRJSON(""), "clean"},
		{"lost", gitlabMRJSON(`,"user":{"can_merge":false}`), "unknown"},
	} {
		forgeServer(t, "gitlab", "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
			switch {
			case h.path == gitlabMRPath && h.query != "":
				_, _ = w.Write([]byte(tc.last))
			case h.path == gitlabMRPath:
				_, _ = w.Write([]byte(gitlabMRJSON("")))
			default:
				_, _ = w.Write([]byte(`{"merge_method":"ff"}`))
			}
		})
		code, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"git.example/g/p!7"}`)
		if code != http.StatusOK || out.MergeableState != tc.state {
			t.Errorf("%s: %d state=%q, want %q\n%s", tc.name, code, out.MergeableState, tc.state, raw)
		}
	}
}

// No pipeline, a hidden one and an unreadable one are different answers, and a merged-results pipeline
// is known by its ref.
func TestGitLabMergeHeedsThePipelineOfTheLastRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	none := gitlabMRJSON("")
	hidden := strings.Replace(none, `"head_pipeline":null,`, "", 1)
	merged := gitlabMRJSON(glPipe("success", mergedSHA, glMergedRef))
	for _, tc := range []struct {
		name, first, last, builds string
		sent                      int
	}{
		{"none twice", none, none, "enabled", 1},
		{"hidden now", none, hidden, "enabled", 0},
		{"unreadable now", none, gitlabMRJSON(`,"head_pipeline":{}`), "enabled", 0},
		{"hidden twice, no CI/CD", hidden, hidden, "disabled", 1},
		{"merged results twice", merged, merged, "enabled", 1},
		{"another ref now", merged, gitlabMRJSON(glPipe("success", mergedSHA, "x")), "enabled", 0},
	} {
		hits := forgeServer(t, "gitlab", "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
			switch {
			case h.method != "GET":
				_, _ = w.Write([]byte(`{"state":"merged"}`))
			case h.path == gitlabMRPath && h.query != "":
				_, _ = w.Write([]byte(tc.last))
			case h.path == gitlabMRPath:
				_, _ = w.Write([]byte(tc.first))
			case strings.Contains(h.path, "/repository/commits/"):
				_, _ = w.Write([]byte(`{"parent_ids":["b1","` + mergeSHA + `"]}`))
			default:
				_, _ = w.Write([]byte(`{"merge_method":"ff","builds_access_level":"` + tc.builds + `"}`))
			}
		})
		w := postMerge(t, s, mergeJSON("gitlab", "git.example/g/p!7", gitlabMRPage, mergeSHA, "fast_forward"))
		sent := 0
		for _, h := range hits() {
			if h.method != "GET" {
				sent++
			}
		}
		if sent != tc.sent || (w.Code == http.StatusOK) != (tc.sent == 1) {
			t.Errorf("%s: %d %s, %d sent", tc.name, w.Code, w.Body.String(), sent)
		}
	}
}

// Counting the commits a branch is behind can stall on its own: the item and the comment stay.
func TestGitLabDetailDoesNotWaitForAStalledCommitCount(t *testing.T) {
	old := forgeGateTimeout
	t.Cleanup(func() { forgeGateTimeout = old })
	forgeGateTimeout = 200 * time.Millisecond
	release := make(chan struct{})
	forgeServer(t, "gitlab", "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
		switch {
		case h.path == gitlabMRPath && h.query != "":
			<-release
		case h.path == gitlabMRPath:
			_, _ = w.Write([]byte(gitlabMRJSON("")))
		case h.path == "/api/projects/g%2Fp":
			_, _ = w.Write([]byte(`{"merge_method":"ff"}`))
		default:
			_, _ = w.Write([]byte(gitlabScopeYes))
		}
	})
	began := time.Now()
	code, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"git.example/g/p!7"}`)
	waited := time.Since(began)
	close(release)
	if code != http.StatusOK || out.Title != "t" || !out.CanComment || out.MergeableState != "behind" || waited > 2*time.Second {
		t.Fatalf("after %v: %d %s", waited, code, raw)
	}
}

// A read that only decides about the button does not hold back the item.
func TestForgeDetailDoesNotWaitForAStalledMergeRead(t *testing.T) {
	old := forgeGateTimeout
	t.Cleanup(func() { forgeGateTimeout = old })
	forgeGateTimeout = 20 * time.Millisecond
	release := make(chan struct{})
	forgeServer(t, "gitlab", "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
		switch h.path {
		case gitlabMRPath:
			_, _ = w.Write([]byte(gitlabMRJSON("")))
		case "/api/projects/g%2Fp":
			<-release
		default:
			_, _ = w.Write([]byte(gitlabScopeYes))
		}
	})
	began := time.Now()
	code, out, raw := postForgeDetail(t, `{"provider":"gitlab","key":"git.example/g/p!7"}`)
	close(release)
	if waited := time.Since(began); code != http.StatusOK || out.Title != "t" || out.CanMerge || waited > 2*time.Second {
		t.Fatalf("after %v: %d %s", waited, code, raw)
	}
}

// forgeBase is the target branch of the two fixtures above.
var forgeBase = map[string]string{"gitlab": "main", "gitea": "rel/1.0"}

func mergeJSON(provider, key, page, sha, method string) string {
	b, _ := json.Marshal(map[string]string{"provider": provider, "key": key, "url": page, "sha": sha, "method": method, "base": forgeBase[provider]})
	return string(b)
}

// forgeMergeServer serves one open, mergeable item of provider and answers its merge with status and
// reply; checks is the first page of a Gitea head's statuses. sent returns the writes the forge got.
func forgeMergeServer(t *testing.T, provider, item string, status int, reply string, checks ...string) (sent func() []forgeHit) {
	t.Helper()
	hits := forgeServer(t, provider, "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
		switch {
		case h.method != "GET":
			if status == 307 {
				w.Header().Set("Location", h.path+"x")
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(reply))
		case h.path == gitlabMRPath || h.path == giteaPRPath:
			_, _ = w.Write([]byte(item))
		case h.path == "/api/projects/g%2Fp":
			_, _ = w.Write([]byte(`{"merge_method":"merge"}`))
		case strings.HasSuffix(h.path, "/branches/rel/1.0"):
			_, _ = w.Write([]byte(`{"user_can_merge":true}`))
		case strings.HasSuffix(h.path, "/status") && len(checks) > 0 && strings.HasSuffix(h.query, "page=1"):
			_, _ = w.Write([]byte(checks[0]))
		case strings.HasSuffix(h.path, "/status"):
			_, _ = w.Write([]byte(`{"statuses":null}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return func() []forgeHit {
		var out []forgeHit
		for _, h := range hits() {
			if h.method != "GET" {
				out = append(out, h)
			}
		}
		return out
	}
}

func TestForgeMergeSendsTheHeadTheMemberSaw(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	for _, tc := range []struct{ name, provider, key, page, method, item, reply, want, sent string }{
		{"gitlab", "gitlab", "git.example/g/p!7", gitlabMRPage, "merge", gitlabMRJSON(""), `{"state":"merged","merge_commit_sha":"m1"}`, "m1",
			"PUT " + gitlabMRPath + `/merge {"sha":"` + mergeSHA + `"}`},
		{"gitlab squash", "gitlab", "git.example/g/p!7", gitlabMRPage, "squash", gitlabMRJSON(`,"squash_on_merge":true`), `{"state":"merged","squash_commit_sha":"s1"}`, "s1",
			"PUT " + gitlabMRPath + `/merge {"sha":"` + mergeSHA + `","squash":true}`},
		{"gitea", "gitea", "git.example/o/r#7", giteaPRPage, "rebase_merge", giteaPRJSON("", ""), "", "",
			"POST " + giteaPRPath + `/merge {"Do":"rebase-merge","head_commit_id":"` + mergeSHA + `"}`},
		// The panel of a pull request opened by its issue page.
		{"gitea issue page", "gitea", "git.example/o/r#7", "https://git.example/o/r/issues/7", "squash", giteaPRJSON("", ""), "", "",
			"POST " + giteaPRPath + `/merge {"Do":"squash","head_commit_id":"` + mergeSHA + `"}`},
	} {
		sent := forgeMergeServer(t, tc.provider, tc.item, 200, tc.reply)
		w := postMerge(t, s, mergeJSON(tc.provider, tc.key, tc.page, mergeSHA, tc.method))
		var out workItemMergeOut
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusOK || !out.Merged || out.SHA != tc.want {
			t.Errorf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
		if h := sent(); len(h) != 1 || h[0].method+" "+h[0].path+" "+h[0].body != tc.sent {
			t.Errorf("%s: sent %+v, want %s", tc.name, h, tc.sent)
		}
	}
}

// Whatever changed since the panel was drawn refuses the merge before anything is sent.
func TestForgeMergeSendsNothingWhenThePanelIsStale(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	const gl, gt = "git.example/g/p!7", "git.example/o/r#7"
	for _, tc := range []struct {
		name, item, body string
		status           int
		code             string
	}{
		{"gitlab head moved", gitlabMRJSON(""), mergeJSON("gitlab", gl, gitlabMRPage, otherSHA, "merge"), 409, "head_changed"},
		{"gitea head moved", giteaPRJSON("", ""), mergeJSON("gitea", gt, giteaPRPage, otherSHA, "merge"), 409, "head_changed"},
		{"gitlab retargeted", gitlabMRJSON(`,"target_branch":"release"`), mergeJSON("gitlab", gl, gitlabMRPage, mergeSHA, "merge"), 409, "head_changed"},
		{"gitea retargeted", strings.Replace(giteaPRJSON("", ""), `"rel/1.0"`, `"release"`, 1), mergeJSON("gitea", gt, giteaPRPage, mergeSHA, "merge"), 409, "head_changed"},
		{"gitlab pipeline running again", gitlabMRJSON(glPipe("running", mergeSHA, "x")), mergeJSON("gitlab", gl, gitlabMRPage, mergeSHA, "merge"), 409, "no longer all green"},
		{"gitlab behind now", gitlabMRJSON(`,"detailed_merge_status":"need_rebase"`), mergeJSON("gitlab", gl, gitlabMRPage, mergeSHA, "merge"), 409, "does not say now"},
		{"gitea conflict now", giteaPRJSON(`,"mergeable":false`, ""), mergeJSON("gitea", gt, giteaPRPage, mergeSHA, "merge"), 409, "does not say now"},
		{"gitlab merged meanwhile", gitlabMRJSON(`,"state":"merged"`), mergeJSON("gitlab", gl, gitlabMRPage, mergeSHA, "merge"), 409, "not_mergeable"},
		{"gitea closed meanwhile", giteaPRJSON(`,"state":"closed"`, ""), mergeJSON("gitea", gt, giteaPRPage, mergeSHA, "merge"), 409, "not_mergeable"},
		{"a draft now", gitlabMRJSON(`,"draft":true`), mergeJSON("gitlab", gl, gitlabMRPage, mergeSHA, "merge"), 409, "not_mergeable"},
		{"squash switched on", gitlabMRJSON(`,"squash_on_merge":true`), mergeJSON("gitlab", gl, gitlabMRPage, mergeSHA, "merge"), 409, "not_mergeable"},
		{"squash switched off", gitlabMRJSON(""), mergeJSON("gitlab", gl, gitlabMRPage, mergeSHA, "squash"), 409, "not_mergeable"},
		{"gitea style no longer allowed", giteaPRJSON("", `,"allow_rebase":false`), mergeJSON("gitea", gt, giteaPRPage, mergeSHA, "rebase"), 409, "not_mergeable"},
		{"gitea archived meanwhile", giteaPRJSON("", `,"archived":true`), mergeJSON("gitea", gt, giteaPRPage, mergeSHA, "merge"), 409, "not_mergeable"},
		{"no method", giteaPRJSON("", ""), mergeJSON("gitea", gt, giteaPRPage, mergeSHA, ""), 409, "not_mergeable"},
		{"may no longer merge", gitlabMRJSON(`,"user":{"can_merge":false}`), mergeJSON("gitlab", gl, gitlabMRPage, mergeSHA, "merge"), 409, "not_mergeable"},
		{"another server's page", gitlabMRJSON(""), mergeJSON("gitlab", gl, "https://git.example/old/g/p/-/merge_requests/7", mergeSHA, "merge"), 409, "connection_changed"},
		{"no page", giteaPRJSON("", ""), mergeJSON("gitea", gt, "", mergeSHA, "merge"), 409, "connection_changed"},
		{"short sha", giteaPRJSON("", ""), mergeJSON("gitea", gt, giteaPRPage, mergeSHA[:12], "merge"), 400, "bad_request"},
		{"a GitLab issue", gitlabMRJSON(""), mergeJSON("gitlab", "git.example/g/p#7", "https://git.example/g/p/-/issues/7", mergeSHA, "merge"), 400, "bad_request"},
		{"not connected", gitlabMRJSON(""), mergeJSON("gitlab", "other.example/g/p!7", "https://other.example/g/p/-/merge_requests/7", mergeSHA, "merge"), 400, "not_connected"},
		{"unreadable now", "null", mergeJSON("gitea", gt, giteaPRPage, mergeSHA, "merge"), 502, "provider_error"},
	} {
		provider := "gitlab"
		if strings.Contains(tc.body, `"provider":"gitea"`) {
			provider = "gitea"
		}
		sent := forgeMergeServer(t, provider, tc.item, 200, `{"state":"merged"}`)
		w := postMerge(t, s, tc.body)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
			t.Errorf("%s: %d %s, want %d %s", tc.name, w.Code, w.Body.String(), tc.status, tc.code)
		}
		if h := sent(); len(h) != 0 {
			t.Errorf("%s: sent %+v", tc.name, h)
		}
	}
}

// Gitea's statuses are read again too: no required check holds an optional one's failure back.
func TestGiteaMergeSendsNothingOnAHeadThatTurnedRed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	for checks, want := range map[string]string{
		`{"statuses":[{"context":"c1","status":"failure"}]}`: "no longer all green",
		`{"statuses":[{"context":"c1","status":"pending"}]}`: "no longer all green",
		`{}`: "does not say now",
	} {
		sent := forgeMergeServer(t, "gitea", giteaPRJSON("", ""), 200, "", checks)
		w := postMerge(t, s, mergeJSON("gitea", "git.example/o/r#7", giteaPRPage, mergeSHA, "merge"))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), want) || len(sent()) != 0 {
			t.Errorf("%s: %d %s, sent %+v", checks, w.Code, w.Body.String(), sent())
		}
	}
}

// An item that moved is merged at neither address: the old one may be another project's by now.
func TestForgeMergeRefusesAMovedItem(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	hits := forgeServer(t, "gitea", "git.example", "https://git.example", "test:moved-merge", func(w http.ResponseWriter, h forgeHit) {
		switch h.path {
		case giteaPRPath:
			w.Header().Set("Location", "/api/repos/o/r2/pulls/7")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/api/repos/o/r2/pulls/7":
			_, _ = w.Write([]byte(giteaPRJSON("", "")))
		}
	})
	if _, out, raw := postForgeDetail(t, `{"provider":"gitea","key":"git.example/o/r#7"}`); out.Title != "t" || out.CanMerge {
		t.Errorf("a moved item offers the merge: %s", raw)
	}
	w := postMerge(t, s, mergeJSON("gitea", "git.example/o/r#7", giteaPRPage, mergeSHA, "merge"))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "has moved") {
		t.Errorf("merge: %d %s", w.Code, w.Body.String())
	}
	for _, h := range hits() {
		if h.method != "GET" {
			t.Errorf("sent %+v", h)
		}
	}
}

func TestForgeMergeOutcomes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	msg := func(m string) string { return `{"message":"` + m + `","url":"secret echo"}` }
	for _, tc := range []struct {
		provider string
		status   int
		reply    string
		code     int
		want     string
		maybe    bool // it may have been merged all the same
	}{
		{"gitlab", 409, msg("SHA does not match HEAD of source branch"), 409, "head_changed", false},
		{"gitea", 409, msg("head out of date"), 409, "head_changed", false},
		// Gitea answers 409 to a conflict and to a target that moved, too.
		{"gitea", 409, msg("merge push out of date"), 409, "the target branch moved", false},
		{"gitea", 409, `{"Style":"merge","StdErr":"secret echo"}`, 409, "not_mergeable", false},
		{"gitea", 405, msg("Does not have enough approvals"), 409, "enough approvals", false},
		{"gitea", 405, msg("not allowed to merge [reason: Not all required status checks successful]"), 409, "required status check", false},
		{"gitea", 405, msg("User not allowed to merge PR"), 409, "this account may not merge", false},
		{"gitea", 405, msg("secret echo"), 409, "its page says which", false},
		{"gitlab", 405, msg("405 Method Not Allowed"), 409, "not_mergeable", false},
		{"gitlab", 422, msg("Branch cannot be merged"), 409, "not_mergeable", false},
		{"gitlab", 401, msg("401 Unauthorized"), 502, "may not merge into the target branch", false},
		{"gitlab", 403, msg("insufficient_scope"), 502, "the api scope", false},
		{"gitea", 403, msg("token"), 502, "the write:repository scope", false},
		{"gitea", 404, "", 502, "visible to this connection", false},
		{"gitea", 423, "", 409, "archived", false},
		{"gitea", 429, "", 502, "rate limit", false},
		{"gitea", 307, "", 502, "not followed", false},
		{"gitea", 500, msg("secret echo"), 502, "answered 500", true},
		{"gitlab", 504, "", 502, "answered 504", true},
		// Accepted, and not known to be merged.
		{"gitlab", 200, `{"state":"opened"}`, 202, "merge_pending", false},
		{"gitlab", 200, `<html>`, 202, "merge_pending", false},
		{"gitea", 201, "", 202, "merge_pending", false}, // a merge queue took it
		{"gitea", 202, "", 202, "merge_pending", false},
		{"gitea", 200, `<html>secret echo</html>`, 202, "merge_pending", false},
	} {
		key, page, item := "git.example/g/p!7", gitlabMRPage, gitlabMRJSON("")
		if tc.provider == "gitea" {
			key, page, item = "git.example/o/r#7", giteaPRPage, giteaPRJSON("", "")
		}
		sent := forgeMergeServer(t, tc.provider, item, tc.status, tc.reply)
		w := postMerge(t, s, mergeJSON(tc.provider, key, page, mergeSHA, "merge"))
		got := w.Body.String()
		if w.Code != tc.code || !strings.Contains(got, tc.want) || strings.Contains(got, "secret echo") || strings.Contains(got, `"merged":true`) {
			t.Errorf("%s %d %s: %d %s", tc.provider, tc.status, tc.reply, w.Code, got)
		}
		if strings.Contains(got, "may have been merged") != tc.maybe || strings.Contains(got, `"merge_unknown"`) != tc.maybe {
			t.Errorf("%s %d: %s, want maybe-merged %v", tc.provider, tc.status, got, tc.maybe)
		}
		if n := len(sent()); n != 1 {
			t.Errorf("%s %d: %d writes, want one", tc.provider, tc.status, n)
		}
	}
	// A connection cut before the answer says nothing about the merge, and is not retried.
	var writes atomic.Int32
	forgeServer(t, "gitea", "git.example", "https://git.example", "", func(w http.ResponseWriter, h forgeHit) {
		if h.method != "GET" {
			writes.Add(1)
			panic(http.ErrAbortHandler)
		}
		forgeRoutes(map[string]string{"GET " + giteaPRPath: giteaPRJSON("", ""), "GET /api/repos/o/r/branches/rel/1.0": `{"user_can_merge":true}`,
			"GET /api/repos/o/r/commits/" + mergeSHA + "/status": `{"statuses":null}`})(w, h)
	})
	w := postMerge(t, s, mergeJSON("gitea", "git.example/o/r#7", giteaPRPage, mergeSHA, "merge"))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"merge_unknown"`) || writes.Load() != 1 {
		t.Errorf("cut connection: %d %s (%d writes)", w.Code, w.Body.String(), writes.Load())
	}
}

// Closing the panel while the forge merges must not cut the merge off half way.
func TestForgeMergeOutlivesItsRequest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := memberorigintest.Install(t)
	sent := forgeMergeServer(t, "gitea", giteaPRJSON("", ""), 200, "")
	body := mergeJSON("gitea", "git.example/o/r#7", giteaPRPage, mergeSHA, "merge")
	r := mergeReq(body)
	s.Sign(r, []byte(body))
	ctx, cancel := context.WithCancel(r.Context())
	cancel()
	if w := serveMerge(r.WithContext(ctx)); w.Code != http.StatusOK || len(sent()) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
