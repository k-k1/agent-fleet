package workitemsrv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/watchingress"
)

// liveEnv is a work item env whose stub Agent also answers /work-items/detail with detail().
func liveEnv(t *testing.T, detail func() (int, string), onFetch func()) *workItemEnv {
	t.Helper()
	env := newWorkItemEnv(t, "running")
	fetchBody := func() string { return env.body() }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/work-items/detail":
			code, body := detail()
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		case "/work-items/fetch":
			*env.hits++
			if onFetch != nil {
				onFetch()
			}
			_, _ = w.Write([]byte(fetchBody()))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	env.res = &Resolved{RT: stubRuntime{endpoint: srv.URL, token: "tok", state: "running"}, MV: env.res.MV}
	return env
}

func (e *workItemEnv) seedRows(t *testing.T, rows ...store.WorkItem) {
	t.Helper()
	byQuery := map[string][]store.WorkItem{}
	for _, w := range rows {
		w.ID, w.MembershipID = store.NewID(), e.mid
		if w.FetchedAt == "" {
			w.FetchedAt = "2026-11-29T07:00:00Z"
		}
		byQuery[w.QueryID] = append(byQuery[w.QueryID], w)
	}
	for q, ws := range byQuery {
		if err := e.st.ReplaceWorkItems(context.Background(), e.mid, []string{q}, ws); err != nil {
			t.Fatal(err)
		}
	}
}

func (e *workItemEnv) rows(t *testing.T) map[string]store.WorkItem {
	t.Helper()
	items, err := e.st.ListWorkItems(context.Background(), e.mid)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.WorkItem{}
	for _, it := range items {
		out[it.QueryID+" "+it.Key] = it
	}
	return out
}

func (e *workItemEnv) openPanel(t *testing.T, in string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	e.api.Detail(w, httptest.NewRequest("POST", "/api/work-items/detail", strings.NewReader(in)), e.res)
	return w
}

const livePRAnswer = `{"provider":"github","key":"acme/web#7","kind":"pr","title":"live title","state":"open",
	"labels":["needs-live-run"],"labelColors":{"needs-live-run":"fbca04"},
	"checks":{"state":"pending","total":19,"failed":0,"pending":8},"mergeable":"clean",
	"reviews":[],"headSha":"abc123","checksRead":true,"mergeableRead":true}`

func listedPR(query string) store.WorkItem {
	return store.WorkItem{QueryID: query, Provider: "github", Kind: "pr", Key: "acme/web#7", Title: "listed",
		State: "open", Checks: `{"state":"pending","total":19,"failed":0,"pending":11}`, Mergeable: "unknown"}
}

// #5501: the panel's answer for a pull request reaches every cached row of it, so the rail (and,
// through the push stream, every tab) shows what the panel shows. The answer itself still passes
// through to the panel untouched.
func TestWorkItemDetailWritesThePullRequestRows(t *testing.T) {
	t.Parallel()
	env := liveEnv(t, func() (int, string) { return http.StatusOK, livePRAnswer }, nil)
	env.seedRows(t, listedPR("q1"), listedPR("q2"),
		store.WorkItem{QueryID: "q1", Provider: "github", Kind: "issue", Key: "acme/web#8", Title: "other", State: "open"})

	w := env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
	if w.Code != http.StatusOK || w.Body.String() != livePRAnswer {
		t.Fatalf("relay changed: %d %s", w.Code, w.Body.String())
	}
	got := env.rows(t)
	for _, k := range []string{"q1 acme/web#7", "q2 acme/web#7"} {
		r := got[k]
		if r.Title != "live title" || r.Mergeable != "clean" || r.Labels != "needs-live-run" ||
			r.Checks != `{"state":"pending","total":19,"failed":0,"pending":8,"panel":true}` || r.ObservedAt == "" {
			t.Errorf("%s = %+v, want the live read", k, r)
		}
	}
	if r := got["q1 acme/web#8"]; r.Title != "other" {
		t.Errorf("another row was written: %+v", r)
	}
}

// #6460: the count of workflows held for approval reaches the rail rows with the rest of the line.
func TestWorkItemDetailKeepsAwaitingApproval(t *testing.T) {
	t.Parallel()
	answer := strings.Replace(livePRAnswer, `"pending":8}`, `"pending":8,"awaitingApproval":3}`, 1)
	env := liveEnv(t, func() (int, string) { return http.StatusOK, answer }, nil)
	env.seedRows(t, listedPR("q1"))
	env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
	r := env.rows(t)["q1 acme/web#7"]
	if got := workItemToDTO(r).Checks; got.AwaitingApproval != 3 || got.Pending != 8 {
		t.Errorf("row checks = %+v (stored %s), want awaitingApproval 3 of 8 pending", got, r.Checks)
	}
}

// A closed pull request is written the way the list writes one: no CI or mergeability marker.
func TestWorkItemDetailClosedPullRequestClearsTheMarkers(t *testing.T) {
	t.Parallel()
	closed := strings.Replace(livePRAnswer, `"state":"open"`, `"state":"done"`, 1)
	env := liveEnv(t, func() (int, string) { return http.StatusOK, closed }, nil)
	env.seedRows(t, listedPR("q1"))
	env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
	if r := env.rows(t)["q1 acme/web#7"]; r.State != "done" || r.Checks != "" || r.Mergeable != "" {
		t.Errorf("closed pull request row = %+v", r)
	}
}

// Nothing but a successful pull request answer writes: an issue answer, a provider error and a
// body that is not JSON leave the rows as the list wrote them.
func TestWorkItemDetailWritesOnlyAPullRequestAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code int
		body string
	}{
		{"issue", http.StatusOK, strings.Replace(livePRAnswer, `"kind":"pr"`, `"kind":"issue"`, 1)},
		{"provider error", http.StatusBadGateway, `{"error":{"code":"provider_error","message":"x"}}`},
		{"not json", http.StatusOK, `<html>`},
		{"jira", http.StatusOK, strings.Replace(livePRAnswer, `"provider":"github"`, `"provider":"jira"`, 1)},
		// The answer must be the pull request asked for, from the provider asked.
		{"other provider", http.StatusOK, strings.Replace(livePRAnswer, `"provider":"github"`, `"provider":"bitbucket"`, 1)},
		{"other key", http.StatusOK, strings.Replace(livePRAnswer, `"key":"acme/web#7"`, `"key":"acme/web#70"`, 1)},
		{"no key", http.StatusOK, strings.Replace(livePRAnswer, `"key":"acme/web#7",`, ``, 1)},
		{"no title", http.StatusOK, strings.Replace(livePRAnswer, `"title":"live title",`, ``, 1)},
		{"no state", http.StatusOK, strings.Replace(livePRAnswer, `"state":"open",`, ``, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := liveEnv(t, func() (int, string) { return tc.code, tc.body }, nil)
			env.seedRows(t, listedPR("q1"))
			env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
			if r := env.rows(t)["q1 acme/web#7"]; r.Title != "listed" || r.Mergeable != "unknown" {
				t.Errorf("row written: %+v", r)
			}
		})
	}
}

// A list refresh that was already asking the provider when the panel read the pull request must
// not put its older read back: refreshNow stamps its rows with the time it asked.
func TestWorkItemRefreshKeepsALiveReadMadeDuringIt(t *testing.T) {
	t.Parallel()
	var env *workItemEnv
	opened := false
	env = liveEnv(t, func() (int, string) { return http.StatusOK, livePRAnswer }, func() {
		if opened {
			return
		}
		opened = true
		// The panel opens while the Agent is answering the first refresh.
		time.Sleep(time.Millisecond)
		env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
	})
	env.addQuery(t, "q1", "PRs", "is:pr is:open", true)
	env.seedRows(t, listedPR("q1"))
	env.body = func() string {
		return `{"items":[{"queryId":"q1","provider":"github","kind":"pr","key":"acme/web#7","title":"listed again",
		          "state":"open","checks":{"state":"pending","total":19,"failed":0,"pending":11},"mergeable":"unknown"}]}`
	}
	env.api.refreshNow(context.Background(), env.res, true)
	if r := env.rows(t)["q1 acme/web#7"]; r.Title != "live title" || r.Mergeable != "clean" {
		t.Errorf("the refresh rolled the live read back: %+v", r)
	}
	// The next refresh asked after the live read: the list's answer wins again.
	env.api.refreshNow(context.Background(), env.res, true)
	if r := env.rows(t)["q1 acme/web#7"]; r.Title != "listed again" || r.Mergeable != "unknown" {
		t.Errorf("a later refresh did not replace the live read: %+v", r)
	}
}

// The Agent says what it read. A whole empty CI line (a repository with no CI) is written like
// any other; CI or mergeability it could not read is kept while the rest of the answer is written.
func TestWorkItemDetailWritesOnlyWhatWasRead(t *testing.T) {
	t.Parallel()
	noChecks := strings.Replace(livePRAnswer, `"checks":{"state":"pending","total":19,"failed":0,"pending":8},`, ``, 1)
	listed := listedPR("q1")
	listed.Mergeable = "conflict" // unlike every answer below, so a kept column shows
	for name, tc := range map[string]struct {
		body, wantChecks, wantMergeable string
	}{
		"no CI at all":          {noChecks, "", "clean"},
		"checks not read":       {strings.Replace(noChecks, `"checksRead":true`, `"checksRead":false`, 1), listed.Checks, "clean"},
		"mergeability not read": {strings.NewReplacer(`"mergeableRead":true`, `"mergeableRead":false`, `"mergeable":"clean"`, `"mergeable":"unknown"`).Replace(livePRAnswer), `{"state":"pending","total":19,"failed":0,"pending":8,"panel":true}`, listed.Mergeable},
		"older Agent":           {strings.Replace(livePRAnswer, `,"checksRead":true,"mergeableRead":true`, ``, 1), listed.Checks, listed.Mergeable},
	} {
		t.Run(name, func(t *testing.T) {
			env := liveEnv(t, func() (int, string) { return http.StatusOK, tc.body }, nil)
			env.seedRows(t, listed)
			env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
			r := env.rows(t)["q1 acme/web#7"]
			if r.Title != "live title" || r.Checks != tc.wantChecks || r.Mergeable != tc.wantMergeable {
				t.Errorf("row = title %q checks %q mergeable %q; want live title, %q, %q", r.Title, r.Checks, r.Mergeable, tc.wantChecks, tc.wantMergeable)
			}
		})
	}
}

// A pull request opened under another spelling of its repository (a reference in a body) still
// reaches its cached rows: GitHub compares repository names without case.
func TestWorkItemDetailMatchesTheKeyWithoutCase(t *testing.T) {
	t.Parallel()
	upper := strings.Replace(livePRAnswer, `"key":"acme/web#7"`, `"key":"Acme/Web#7"`, 1)
	env := liveEnv(t, func() (int, string) { return http.StatusOK, upper }, nil)
	env.seedRows(t, listedPR("q1"))
	env.openPanel(t, `{"provider":" github ","key":"Acme/Web#7","kind":"pr"}`)
	if r := env.rows(t)["q1 acme/web#7"]; r.Title != "live title" {
		t.Errorf("row = %+v", r)
	}
}

// A request without a provider means GitHub, as the Agent reads it.
func TestWorkItemDetailWritesForAnImplicitGitHubProvider(t *testing.T) {
	t.Parallel()
	env := liveEnv(t, func() (int, string) { return http.StatusOK, livePRAnswer }, nil)
	env.seedRows(t, listedPR("q1"))
	env.openPanel(t, `{"key":"acme/web#7","kind":"pr"}`)
	if r := env.rows(t)["q1 acme/web#7"]; r.Title != "live title" {
		t.Errorf("row = %+v", r)
	}
}

// #5514: a partial live answer (CI it could not read in full) committed while an earlier-started
// refresh is reading the new head's CI must not put the previous head's CI over it. The kept CI
// keeps its own stamp, so the refresh's value wins, and the live read's title is still taken.
func TestWorkItemPartialLiveReadDoesNotOutrankARefreshOfTheNewHead(t *testing.T) {
	t.Parallel()
	const ciA = `{"state":"success","total":3,"failed":0,"pending":0}`
	const ciB = `{"state":"pending","total":4,"failed":0,"pending":2}`
	partial := strings.NewReplacer(`"checksRead":true`, `"checksRead":false`, `"headSha":"abc123"`, `"headSha":"bbbbbbbbbbbb111"`).Replace(livePRAnswer)
	var env *workItemEnv
	opened := false
	env = liveEnv(t, func() (int, string) { return http.StatusOK, partial }, func() {
		if opened {
			return
		}
		opened = true
		time.Sleep(time.Millisecond)
		env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
	})
	env.addQuery(t, "q1", "PRs", "is:pr is:open", true)
	seed := listedPR("q1")
	seed.Checks, seed.CIHead = ciA, "aaaaaaaaaaaa111"
	env.seedRows(t, seed)
	env.body = func() string {
		return `{"items":[{"queryId":"q1","provider":"github","kind":"pr","key":"acme/web#7","title":"listed again",
		          "state":"open","checks":{"state":"pending","total":4,"failed":0,"pending":2},"mergeable":"unknown","ciHead":"BBBBBBBBBBBB111"}]}`
	}
	env.api.refreshNow(context.Background(), env.res, true)
	r := env.rows(t)["q1 acme/web#7"]
	if r.Title != "live title" || r.Checks != ciB || r.ChecksHead != "bbbbbbbbbbbb" {
		t.Errorf("row = title %q checks %q head %q; want the live title and the refresh's CI of the new head", r.Title, r.Checks, r.ChecksHead)
	}
}

// #6297: a GitLab merge request's live read reaches its own rows only. Its key names the server by
// host alone, so a row another server left under the same key (same host, other base path) is not
// written. CI and mergeability are not written at all: the list never reads a forge's, so nothing
// would correct them after the next push.
func TestWorkItemDetailWritesAForgeRowOfTheSamePageOnly(t *testing.T) {
	t.Parallel()
	for _, it := range []struct{ kind, key, path string }{
		{"pr", "git.example/acme/web!7", "/acme/web/-/merge_requests/7"},
		{"issue", "git.example/acme/web#7", "/acme/web/-/issues/7"},
	} {
		t.Run(it.kind, func(t *testing.T) { testForgeRowOfTheSamePageOnly(t, it.kind, it.key, it.path) })
	}
}

func testForgeRowOfTheSamePageOnly(t *testing.T, kind, key, path string) {
	page := "https://git.example/gitlab" + path
	answer := `{"provider":"gitlab","key":"` + key + `","kind":"` + kind + `","url":"` + page + `","title":"live title","state":"in_progress",
		"labels":["bug"],"labelColors":{},"checks":{"state":"success","total":2,"failed":0,"pending":0},"mergeable":"clean",
		"headSha":"abc123","checksRead":true,"mergeableRead":true}`
	for _, tc := range []struct {
		name, body string
		own        bool
	}{
		{"same page", answer, true},
		{"no page", strings.Replace(answer, page, "", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := liveEnv(t, func() (int, string) { return http.StatusOK, tc.body }, nil)
			row := func(q, url string) store.WorkItem {
				return store.WorkItem{QueryID: q, Provider: "gitlab", Kind: kind, Key: key, Title: "listed", State: "open", URL: url}
			}
			env.seedRows(t, row("own", page), row("other", "https://git.example"+path))
			if w := env.openPanel(t, `{"provider":"gitlab","key":"`+key+`","kind":"`+kind+`"}`); w.Code != http.StatusOK {
				t.Fatalf("detail = %d %s", w.Code, w.Body)
			}
			got := env.rows(t)
			r := got["own "+key]
			if written := r.Title == "live title" && r.State == "in_progress" && r.Labels == "bug"; written != tc.own {
				t.Errorf("own row = %+v", r)
			}
			if r.Checks != "" || r.Mergeable != "" || r.HeadSeen != "" {
				t.Errorf("CI was written to a forge row: %+v", r)
			}
			if r := got["other "+key]; r.Title != "listed" {
				t.Errorf("another server's row was written: %+v", r)
			}
		})
	}
}

// #6464: the list refresh and the watch do not see a workflow held for approval, so their reads of
// the same head must not word the row as passed over what the panel stored.
func TestWorkItemShorterReadsKeepThePanelsHeldWorkflows(t *testing.T) {
	t.Parallel()
	answer := strings.Replace(livePRAnswer, `"checks":{"state":"pending","total":19,"failed":0,"pending":8}`,
		`"checks":{"state":"pending","total":2,"failed":0,"pending":1,"awaitingApproval":1}`, 1)
	env := liveEnv(t, func() (int, string) { return http.StatusOK, answer }, nil)
	env.addQuery(t, "q1", "PRs", "is:pr is:open", true)
	env.seedRows(t, listedPR("q1"))
	env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
	held := workItemChecksDTO{State: "pending", Total: 2, Pending: 1, AwaitingApproval: 1}
	want := func(step string, checks workItemChecksDTO) {
		t.Helper()
		r := env.rows(t)["q1 acme/web#7"]
		if got := workItemToDTO(r).Checks; got != checks {
			t.Errorf("after %s: row checks = %+v (stored %s), want %+v", step, got, r.Checks, checks)
		}
	}
	want("the panel", held)

	listed := func(head string) func() string {
		return func() string {
			return `{"items":[{"queryId":"q1","provider":"github","kind":"pr","key":"acme/web#7","title":"listed",
			          "state":"open","checks":{"state":"success","total":1,"failed":0,"pending":0},"mergeable":"clean","ciHead":"` + head + `"}]}`
		}
	}
	env.body = listed("abc123")
	env.api.refreshNow(context.Background(), env.res, true)
	want("a list refresh", held)

	read := watchingress.PRRead{Title: "watched", State: "open", Head: "abc123", Merge: "mergeable"}
	read.Checks.State, read.Checks.Total = "passed", 1
	if _, err := RecordWatchPRRead(context.Background(), env.api.store, env.res.MV.MembershipID, "acme/web#7", read, time.Now()); err != nil {
		t.Fatal(err)
	}
	if r := env.rows(t)["q1 acme/web#7"]; r.Title != "watched" {
		t.Fatalf("the watch read was not written: %+v", r)
	}
	want("a watch read", held)

	open := answer
	answer = strings.Replace(open, `"state":"open"`, `"state":"done"`, 1)
	env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
	want("a panel read of the merged pull request", workItemChecksDTO{})
	answer = open
	env.openPanel(t, `{"provider":"github","key":"acme/web#7","kind":"pr"}`)
	want("the panel again", held)

	env.body = listed("def456")
	env.api.refreshNow(context.Background(), env.res, true)
	want("a list refresh of a new head", workItemChecksDTO{State: "success", Total: 1})
}
