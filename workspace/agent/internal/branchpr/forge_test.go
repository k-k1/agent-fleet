package branchpr

import (
	"cmp"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// forgeStub answers GET paths (query included, as sent) from a table; anything else is a 404.
// header adds response headers per path; codes answers a path with that status instead.
type forgeStub struct {
	mu     sync.Mutex
	routes map[string]string
	header map[string]http.Header
	codes  map[string]int
	status int  // non-zero: every call answers this
	budget *int // non-nil: calls past this many answer 429
	// onAsk runs, with the stub's lock held, after a call to its path was recorded and before it is
	// answered: it may change routes, as a PR that changes between two reads.
	onAsk map[string]func()
	asked []string
	auth  []string
}

func (f *forgeStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		p += "?" + r.URL.RawQuery
	}
	f.asked = append(f.asked, p)
	if h := f.onAsk[p]; h != nil {
		h()
	}
	f.auth = append(f.auth, r.Header.Get("PRIVATE-TOKEN")+r.Header.Get("Authorization"))
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	if f.budget != nil {
		if *f.budget <= 0 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		*f.budget--
	}
	if c := f.codes[p]; c != 0 {
		w.WriteHeader(c)
		return
	}
	body, ok := f.routes[p]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	for k, v := range f.header[p] {
		w.Header()[k] = v
	}
	_, _ = w.Write([]byte(body))
}

func (f *forgeStub) count(substr string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.asked {
		if strings.Contains(p, substr) {
			n++
		}
	}
	return n
}

func newForgeCache(t *testing.T, kind string, stub *forgeStub) *Cache {
	t.Helper()
	old := giteaConfirmAfter
	giteaConfirmAfter = 0
	t.Cleanup(func() { giteaConfirmAfter = old })
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	api := "/api/v4"
	if kind == "gitea" {
		api = "/api/v1"
	}
	site := ForgeSite{Kind: kind, BaseURL: "https://forge.example:8443/sub", APIBase: srv.URL + "/sub" + api, Client: srv.Client(),
		Authorize: func(r *http.Request) { r.Header.Set("PRIVATE-TOKEN", "pat") }}
	c := NewForge("forge.example:8443", func() (ForgeSite, error) { return site, nil })
	c.Async = func(f func()) { f() }
	c.keepFront = func() bool { return false } // the random choice, fixed: yield
	return c
}

func nextLink() http.Header {
	return http.Header{"Link": {`<https://x/next>; rel="next",<https://x/last>; rel="last"`}}
}

const glBase = "/sub/api/v4/projects/grp%2Fsub%2Fproj"

func glList(branch string) string { return glListPage(branch, 1) }

func glListPage(branch string, page int) string {
	return glBase + "/merge_requests?order_by=created_at&page=" + strconv.Itoa(page) + "&per_page=100&sort=desc&source_branch=" + branch + "&state=all&with_merge_status_recheck=true"
}

func TestForgeGitLabBranchMR(t *testing.T) {
	stub := &forgeStub{routes: map[string]string{
		glBase: `{"default_branch":"main"}`,
		glList("feat%2Fa"): `[
			{"id":900,"iid":8,"project_id":1,"source_project_id":2,"title":"fork","state":"opened","source_branch":"feat/a","sha":"aaaa"},
			{"id":901,"iid":7,"project_id":1,"source_project_id":1,"title":"Fix A","state":"opened","source_branch":"feat/a","sha":"c0ffee"}]`,
		// The MR itself carries the head pipeline and the fresh merge status.
		glBase + "/merge_requests/7": `{"id":901,"iid":7,"project_id":1,"source_project_id":1,"title":"Fix A","state":"opened","draft":true,
			"source_branch":"feat/a","sha":"c0ffee","detailed_merge_status":"not_approved","head_pipeline":{"id":55,"status":"failed"}}`,
		glBase + "/pipelines/55/jobs?per_page=100&page=1": `[
			{"name":"lint","status":"failed","allow_failure":true,"web_url":"https://ci/lint"},
			{"name":"test","status":"failed","web_url":"https://ci/test","finished_at":"t1"},
			{"name":"build","status":"running"},
			{"name":"optional","status":"manual","allow_failure":true}]`,
		glList("old"): `[
			{"id":800,"iid":3,"project_id":1,"source_project_id":1,"title":"Old","state":"merged","source_branch":"old","sha":"bbbb","merged_at":"2026-12-01T00:00:00Z"}]`,
		glList("none"): `[]`,
	}}
	c := newForgeCache(t, "gitlab", stub)
	a := Key{Repo: "grp/sub/proj", Branch: "feat/a"}
	old := Key{Repo: "grp/sub/proj", Branch: "old"}
	none := Key{Repo: "grp/sub/proj", Branch: "none"}
	got, err := c.Fetch(t.Context(), []Key{a, old, none})
	if err != nil {
		t.Fatal(err)
	}
	pr := got[a]
	if pr == nil {
		t.Fatalf("no PR for feat/a; asked %v", stub.asked)
	}
	if pr.Number != 7 || pr.State != "open" || !pr.Draft || pr.Provider != "gitlab" || pr.NodeID != "gitlab:901" {
		t.Fatalf("pr = %+v", pr)
	}
	// Built from the connection's base URL, never the server's web_url.
	if pr.URL != "https://forge.example:8443/sub/grp/sub/proj/-/merge_requests/7" {
		t.Fatalf("URL = %q", pr.URL)
	}
	if pr.Checks != "failure" || !pr.ChecksPending || len(pr.FailingChecks) != 1 || pr.FailingChecks[0].Name != "test" {
		t.Fatalf("checks = %q pending=%v failing=%+v", pr.Checks, pr.ChecksPending, pr.FailingChecks)
	}
	if pr.ChecksCount != (ChecksCount{Total: 3, Failed: 1, Pending: 1, Complete: true}) || pr.ChecksDigest == "" {
		t.Fatalf("count = %+v digest %q", pr.ChecksCount, pr.ChecksDigest)
	}
	if pr.ReviewDecision != "REVIEW_REQUIRED" || pr.Mergeable != "BLOCKED" || pr.Conflict || pr.Ready() {
		t.Fatalf("merge facts = %q %q conflict=%v", pr.ReviewDecision, pr.Mergeable, pr.Conflict)
	}
	if o := got[old]; o == nil || o.State != "merged" || o.ClosedAt != "2026-12-01T00:00:00Z" || o.Checks != "" {
		t.Fatalf("old = %+v", o)
	}
	if got[none] != nil {
		t.Fatalf("none = %+v", got[none])
	}
	for _, a := range stub.auth {
		if a != "pat" {
			t.Fatalf("auth %q", a)
		}
	}
	// A merged MR costs neither a detail read nor a pipeline read.
	if n := stub.count("/merge_requests/3"); n != 0 {
		t.Fatalf("read a merged MR's detail %d times", n)
	}
}

// The head pipeline is the verdict: an older pipeline of the same commit that failed never counts,
// and a manual job that blocks it keeps it from being green.
func TestForgeGitLabHeadPipelineIsTheVerdict(t *testing.T) {
	stub := &forgeStub{routes: map[string]string{
		glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
			"detailed_merge_status":"mergeable","head_pipeline":{"id":61,"status":"success"}}`,
		glBase + "/pipelines/61/jobs?per_page=100&page=1": `[{"name":"test","status":"success"}]`,
		glBase + "/merge_requests/6": `{"id":906,"iid":6,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc2",
			"detailed_merge_status":"mergeable","head_pipeline":{"id":62,"status":"manual"}}`,
		glBase + "/pipelines/62/jobs?per_page=100&page=1": `[{"name":"test","status":"success"},{"name":"deploy","status":"manual","allow_failure":false}]`,
		glBase + "/merge_requests/8": `{"id":908,"iid":8,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc3",
			"has_conflicts":true,"detailed_merge_status":"conflict"}`,
		glBase + "/merge_requests/9": `{"id":909,"iid":9,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc4",
			"detailed_merge_status":"requested_changes","head_pipeline":{"id":63,"status":"success"}}`,
		// Jobs that cannot be read leave the pipeline's verdict.
		glBase + "/pipelines/63/jobs?per_page=100&page=1": `not json`,
	}}
	c := newForgeCache(t, "gitlab", stub)
	k := func(n int) Key { return Key{Repo: "grp/sub/proj", Number: n} }
	got, err := c.Fetch(t.Context(), []Key{k(5), k(6), k(8), k(9)})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k(5)]; p == nil || p.Checks != "success" || p.Mergeable != "MERGEABLE" || !p.Ready() {
		t.Fatalf("5 = %+v", p)
	}
	if p := got[k(6)]; p == nil || p.Checks != "pending" || !p.ChecksPending || p.ChecksCount.Pending != 1 || p.Ready() {
		t.Fatalf("6 = %+v", p)
	}
	if p := got[k(8)]; p == nil || !p.Conflict || p.Mergeable != "CONFLICTING" || p.Checks != "" || p.ChecksDigest != "" {
		t.Fatalf("8 = %+v", p)
	}
	if p := got[k(9)]; p == nil || !p.ChangesRequested || p.ReviewDecision != "CHANGES_REQUESTED" || p.Checks != "success" || !p.ChecksCount.ReadFailed {
		t.Fatalf("9 = %+v", p)
	}
	if stub.count("/statuses") != 0 {
		t.Fatalf("read commit statuses, which mix every pipeline of the commit: %v", stub.asked)
	}
}

// A blocking job that failed while others still run reads as failing early, naming it; one
// allowed to fail does not.
func TestForgeGitLabFailedJobInARunningPipeline(t *testing.T) {
	stub := &forgeStub{routes: map[string]string{
		glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
			"detailed_merge_status":"mergeable","head_pipeline":{"id":61,"status":"running"}}`,
		glBase + "/pipelines/61/jobs?per_page=100&page=1": `[{"name":"unit","status":"failed","web_url":"https://gitlab.example/j/1"},{"name":"e2e","status":"running"}]`,
		glBase + "/merge_requests/6": `{"id":906,"iid":6,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc2",
			"detailed_merge_status":"mergeable","head_pipeline":{"id":62,"status":"running"}}`,
		glBase + "/pipelines/62/jobs?per_page=100&page=1": `[{"name":"lint","status":"failed","allow_failure":true},{"name":"e2e","status":"running"}]`,
	}}
	c := newForgeCache(t, "gitlab", stub)
	k := func(n int) Key { return Key{Repo: "grp/sub/proj", Number: n} }
	got, err := c.Fetch(t.Context(), []Key{k(5), k(6)})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k(5)]; p == nil || p.Checks != "failure" || !p.ChecksPending || len(p.FailingChecks) != 1 || p.FailingChecks[0].Name != "unit" {
		t.Fatalf("5 = %+v, want failing early with unit named", p)
	}
	if p := got[k(6)]; p == nil || p.Checks != "pending" || !p.ChecksPending || len(p.FailingChecks) != 0 {
		t.Fatalf("6 = %+v, want running with no failure", p)
	}
}

func TestForgeGitLabMergeStatusMapping(t *testing.T) {
	for status, want := range map[string]string{
		"mergeable": "MERGEABLE", "conflict": "CONFLICTING", "checking": "UNKNOWN", "unchecked": "UNKNOWN", "": "UNKNOWN",
		"need_rebase": "BLOCKED", "discussions_not_resolved": "BLOCKED", "ci_must_pass": "BLOCKED", "draft_status": "BLOCKED",
		"not_approved": "BLOCKED", "blocked_status": "BLOCKED",
	} {
		if got := gitlabMergeable(status); got != want {
			t.Errorf("gitlabMergeable(%q) = %q, want %q", status, got, want)
		}
	}
}

// A follow-up read refused for the whole host (429) holds the host off; the keys answered before
// it are kept, so a host that limits at the same point of every refresh still moves forward. The
// MR whose follow-up was cut short is shown with that read as unread; a key not reached yet is
// asked again after the hold.
func TestForgeFollowUpRateLimitKeepsWhatWasRead(t *testing.T) {
	stub := &forgeStub{
		routes: map[string]string{
			glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
				"detailed_merge_status":"mergeable","head_pipeline":{"id":61,"status":"success"}}`,
			glBase + "/pipelines/61/jobs?per_page=100&page=1": `[{"name":"test","status":"success"}]`,
			glBase + "/merge_requests/6": `{"id":906,"iid":6,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc2",
				"detailed_merge_status":"mergeable","head_pipeline":{"id":62,"status":"success"}}`,
			glBase + "/merge_requests/7": `{"id":907,"iid":7,"project_id":1,"source_project_id":1,"state":"merged","sha":"abc3"}`,
		},
		codes: map[string]int{glBase + "/pipelines/62/jobs?per_page=100&page=1": http.StatusTooManyRequests},
	}
	c := newForgeCache(t, "gitlab", stub)
	k5, k6, k7 := Key{Repo: "grp/sub/proj", Number: 5}, Key{Repo: "grp/sub/proj", Number: 6}, Key{Repo: "grp/sub/proj", Number: 7}
	c.Lookup([]Key{k5, k6, k7}, time.Now())
	if !c.Holding(time.Now()) {
		t.Fatal("a 429 on a follow-up read must hold the host off")
	}
	if n := stub.count("/merge_requests/7"); n != 0 {
		t.Fatalf("kept asking the host after its 429: %v", stub.asked)
	}
	got := c.Lookup([]Key{k5, k6, k7}, time.Now())
	if p := got[k5]; p == nil || p.Checks != "success" {
		t.Fatalf("5 = %+v, want the answer read before the 429 kept", p)
	}
	if p := got[k6]; p == nil || p.Number != 6 || !p.ChecksCount.ReadFailed || p.Checks != "success" {
		t.Fatalf("6 = %+v, want the MR shown with its jobs unread", p)
	}
	if got[k7] != nil {
		t.Fatalf("7 = %+v, want it asked again after the hold", got[k7])
	}
}

// A host that rate-limits at the same point of every refresh, with a hold longer than the TTL,
// still reaches the keys it cut off: the next refresh reads them first, not the same head of the
// list again.
func TestForgeRateLimitRotatesPastTheCutOff(t *testing.T) {
	routes := map[string]string{}
	var keys []Key
	for n := 1; n <= 4; n++ {
		routes[glBase+"/merge_requests/"+strconv.Itoa(n)] = `{"id":` + strconv.Itoa(900+n) + `,"iid":` + strconv.Itoa(n) + `,"project_id":1,"source_project_id":1,"state":"merged"}`
		keys = append(keys, Key{Repo: "grp/sub/proj", Number: n})
	}
	budget := 2
	stub := &forgeStub{routes: routes, budget: &budget}
	c := newForgeCache(t, "gitlab", stub)
	now := time.Now()
	c.Lookup(keys, now)
	if !c.Holding(time.Now()) {
		t.Fatal("not held after the 429")
	}
	// The hold outlasts the TTL: every key is due again when it ends.
	stub.mu.Lock()
	budget = 2
	stub.asked = nil
	stub.mu.Unlock()
	c.mu.Lock()
	c.holdUntil = time.Time{}
	c.mu.Unlock()
	c.Lookup(keys, now.Add(time.Hour))
	stub.mu.Lock()
	first := append([]string(nil), stub.asked...)
	stub.mu.Unlock()
	if len(first) < 2 || !strings.HasSuffix(first[0], "/merge_requests/3") || !strings.HasSuffix(first[1], "/merge_requests/4") {
		t.Fatalf("after the hold asked %v, want the keys cut off last time first", stub.asked)
	}
	got := c.Lookup(keys, now.Add(time.Hour))
	for _, k := range keys {
		if got[k] == nil {
			t.Fatalf("%v never read: %v", k, got)
		}
	}
}

// Keys a held-off refresh tried, answered or failed, go after the ones it never reached: a 403 on
// the first MR and a hold inside the second leave the third to be read first next time.
func TestForgeRotationCountsTriedKeys(t *testing.T) {
	stub := &forgeStub{
		routes: map[string]string{
			glBase + "/merge_requests/2": `{"id":902,"iid":2,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc2",
				"detailed_merge_status":"mergeable","head_pipeline":{"id":62,"status":"success"}}`,
			glBase + "/merge_requests/3": `{"id":903,"iid":3,"project_id":1,"source_project_id":1,"state":"merged"}`,
		},
		codes: map[string]int{
			glBase + "/merge_requests/1":                      http.StatusForbidden,
			glBase + "/pipelines/62/jobs?per_page=100&page=1": http.StatusTooManyRequests,
		},
	}
	c := newForgeCache(t, "gitlab", stub)
	keys := []Key{{Repo: "grp/sub/proj", Number: 1}, {Repo: "grp/sub/proj", Number: 2}, {Repo: "grp/sub/proj", Number: 3}}
	now := time.Now()
	c.Lookup(keys, now)
	if !c.Holding(time.Now()) || stub.count("/merge_requests/3") != 0 {
		t.Fatalf("held=%v asked %v", c.Holding(time.Now()), stub.asked)
	}
	stub.mu.Lock()
	stub.asked = nil
	stub.mu.Unlock()
	c.mu.Lock()
	c.holdUntil = time.Time{}
	c.mu.Unlock()
	c.Lookup(keys, now.Add(time.Hour))
	stub.mu.Lock()
	first := append([]string(nil), stub.asked...)
	stub.mu.Unlock()
	if len(first) == 0 || !strings.HasSuffix(first[0], "/merge_requests/3") {
		t.Fatalf("after the hold asked %v, want the key never reached first", first)
	}
}

// A Gitea PR whose statuses the host cuts off is still shown; the settings read the review paging
// needs is not spent on a PR whose reviews came back whole.
func TestForgeGiteaHeldStatusesKeepThePR(t *testing.T) {
	stub := &forgeStub{
		routes: map[string]string{
			gtList("1"): `[{"id":2,"number":2,"state":"open","draft":false,"mergeable":true,"head":{"ref":"x","sha":"abcd","repo":{"full_name":"own/demo"}}}]`,
			gtBase + "/pulls/2/reviews?limit=50&page=1": `[]`,
		},
		header: map[string]http.Header{gtBase + "/pulls/2/reviews?limit=50&page=1": {"X-Total-Count": {"0"}}},
		codes:  map[string]int{gtBase + "/commits/abcd/status?limit=50&page=1": http.StatusTooManyRequests},
	}
	c := newForgeCache(t, "gitea", stub)
	k := Key{Repo: "own/demo", Branch: "x"}
	c.Lookup([]Key{k}, time.Now())
	if !c.Holding(time.Now()) {
		t.Fatal("not held after the 429")
	}
	got := c.Lookup([]Key{k}, time.Now())
	if p := got[k]; p == nil || p.Number != 2 || !p.ChecksCount.ReadFailed {
		t.Fatalf("x = %+v, want the PR with its statuses unread", p)
	}
	if n := stub.count("/settings/api"); n != 0 {
		t.Fatalf("read the settings %d times for a review list that was whole", n)
	}
}

// A branch's MR found in the list stays on the row when the MR's own read is held off; its head
// pipeline is unread until the hold is over.
func TestForgeGitLabListMRSurvivesAHeldDetail(t *testing.T) {
	stub := &forgeStub{
		routes: map[string]string{
			glBase:         `{"default_branch":"main"}`,
			glList("feat"): `[{"id":907,"iid":7,"project_id":1,"source_project_id":1,"title":"F","state":"opened","source_branch":"feat","sha":"c0ffee","detailed_merge_status":"mergeable"}]`,
		},
		codes: map[string]int{glBase + "/merge_requests/7": http.StatusTooManyRequests},
	}
	c := newForgeCache(t, "gitlab", stub)
	k := Key{Repo: "grp/sub/proj", Branch: "feat"}
	c.Lookup([]Key{k}, time.Now())
	if !c.Holding(time.Now()) {
		t.Fatal("not held after the 429")
	}
	if p := c.Lookup([]Key{k}, time.Now())[k]; p == nil || p.Number != 7 || p.State != "open" || !p.ChecksCount.ReadFailed {
		t.Fatalf("feat = %+v, want the list's MR with its pipeline unread", p)
	}
}

// A PR found on Gitea's first page is answered when a later page, looked at for another branch,
// is held off; that branch is asked again after the hold.
func TestForgeGiteaFirstPageSurvivesAHeldSecond(t *testing.T) {
	stub := &forgeStub{
		routes: map[string]string{
			gtList("1"): `[{"id":3,"number":3,"state":"closed","merged":true,"head":{"ref":"a","sha":"","repo":{"full_name":"own/demo"}}}]`,
		},
		header: map[string]http.Header{gtList("1"): nextLink()},
		codes:  map[string]int{gtList("2"): http.StatusTooManyRequests},
	}
	c := newForgeCache(t, "gitea", stub)
	ka, kb := Key{Repo: "own/demo", Branch: "a"}, Key{Repo: "own/demo", Branch: "b"}
	c.Lookup([]Key{ka, kb}, time.Now())
	if !c.Holding(time.Now()) {
		t.Fatal("not held after the 429")
	}
	c.mu.Lock()
	eb := c.entries[kb]
	bTried := eb != nil && !eb.fetched.IsZero()
	bWaits := eb != nil && !eb.retryAt.IsZero() // a failure's own backoff: b was never tried
	c.mu.Unlock()
	got := c.Lookup([]Key{ka, kb}, time.Now())
	if p := got[ka]; p == nil || p.Number != 3 || p.State != "merged" {
		t.Fatalf("a = %+v, want the first page's PR kept", p)
	}
	if bTried || bWaits {
		t.Fatalf("b stored=%v waits=%v, want it untouched: the page it needed was held off", bTried, bWaits)
	}
}

// A key read by a watch's Fetch does not go ahead of keys never read when it falls due again.
func TestForgeRotationCountsFetchedKeys(t *testing.T) {
	routes := map[string]string{}
	for n := 1; n <= 2; n++ {
		routes[glBase+"/merge_requests/"+strconv.Itoa(n)] = `{"id":` + strconv.Itoa(900+n) + `,"iid":` + strconv.Itoa(n) + `,"project_id":1,"source_project_id":1,"state":"merged"}`
	}
	stub := &forgeStub{routes: routes}
	c := newForgeCache(t, "gitlab", stub)
	k1, k2 := Key{Repo: "grp/sub/proj", Number: 1}, Key{Repo: "grp/sub/proj", Number: 2}
	if _, err := c.Fetch(t.Context(), []Key{k1}); err != nil {
		t.Fatal(err)
	}
	stub.mu.Lock()
	stub.asked = nil
	stub.mu.Unlock()
	c.Lookup([]Key{k1, k2}, time.Now().Add(time.Hour))
	stub.mu.Lock()
	first := append([]string(nil), stub.asked...)
	stub.mu.Unlock()
	if len(first) == 0 || !strings.HasSuffix(first[0], "/merge_requests/2") {
		t.Fatalf("asked %v, want the key never read first", first)
	}
}

// A 403 on one project's follow-up read (CI or merge requests turned off there) is that read's
// failure, not the host's: the MR still shows, and the host is not held.
func TestForgeForbiddenFollowUpIsThatReadsFailure(t *testing.T) {
	stub := &forgeStub{
		routes: map[string]string{
			glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
				"detailed_merge_status":"mergeable","head_pipeline":{"id":61,"status":"success"}}`,
		},
		codes: map[string]int{glBase + "/pipelines/61/jobs?per_page=100&page=1": http.StatusForbidden},
	}
	c := newForgeCache(t, "gitlab", stub)
	k := Key{Repo: "grp/sub/proj", Number: 5}
	got := c.Lookup([]Key{k}, time.Now())
	if c.Holding(time.Now()) {
		t.Fatal("a 403 on one read held the whole host")
	}
	got = c.Lookup([]Key{k}, time.Now())
	if p := got[k]; p == nil || p.Checks != "success" || !p.ChecksCount.ReadFailed {
		t.Fatalf("5 = %+v", p)
	}
}

// A branch's own MR behind a full page of forks' MRs of the same branch name is still found.
func TestForgeGitLabBranchMRPastForksPage(t *testing.T) {
	var forks []string
	for i := 0; i < 3; i++ {
		forks = append(forks, `{"id":`+strconv.Itoa(950+i)+`,"iid":`+strconv.Itoa(50+i)+`,"project_id":1,"source_project_id":2,"state":"opened","source_branch":"feat"}`)
	}
	stub := &forgeStub{
		routes: map[string]string{
			glBase:                `{"default_branch":"main"}`,
			glListPage("feat", 1): `[` + strings.Join(forks, ",") + `]`,
			glListPage("feat", 2): `[{"id":904,"iid":4,"project_id":1,"source_project_id":1,"state":"merged","source_branch":"feat"}]`,
		},
		header: map[string]http.Header{glListPage("feat", 1): {"X-Next-Page": {"2"}}},
	}
	k := Key{Repo: "grp/sub/proj", Branch: "feat"}
	got, err := newForgeCache(t, "gitlab", stub).Fetch(t.Context(), []Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; p == nil || p.Number != 4 || p.State != "merged" {
		t.Fatalf("feat = %+v, want !4 from the second page", p)
	}
}

func TestForgeUnauthorizedHoldsTheHost(t *testing.T) {
	stub := &forgeStub{status: http.StatusUnauthorized}
	c := newForgeCache(t, "gitlab", stub)
	c.Lookup([]Key{{Repo: "grp/proj", Branch: "x"}}, time.Now())
	if !c.Holding(time.Now()) {
		t.Fatal("a rejected token must hold the host off")
	}
	n := len(stub.asked)
	c.Lookup([]Key{{Repo: "grp/proj", Branch: "y"}}, time.Now())
	if len(stub.asked) != n {
		t.Fatalf("asked again while held: %v", stub.asked)
	}
}

func TestForgeNotConnectedAnswersNothing(t *testing.T) {
	c := NewForge("gone.example", func() (ForgeSite, error) { return ForgeSite{}, nil })
	c.Async = func(f func()) { f() }
	k := Key{Repo: "o/r", Branch: "b"}
	if got := c.Lookup([]Key{k}, time.Now()); got[k] != nil {
		t.Fatalf("got %+v", got[k])
	}
	// A watch's read of a fresh cache says so rather than reading as "no PR".
	fresh := NewForge("gone.example", func() (ForgeSite, error) { return ForgeSite{}, nil })
	if _, err := fresh.Fetch(t.Context(), []Key{{Repo: "o/r", Number: 1}}); !ErrNotConnected(err) {
		t.Fatalf("Fetch err = %v", err)
	}
}

const gtBase = "/sub/api/v1/repos/own/demo"

func gtList(page string) string { return gtBase + "/pulls?limit=50&page=" + page + "&state=all" }

// Before Gitea 1.22 a draft is only a title with a WIP prefix, which Gitea matches without case.
func TestGiteaDraftReadsThePreviousTitlePrefixesWithoutCase(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		field *bool
		title string
		want  bool
	}{
		{nil, "WIP: fix", true}, {nil, "wip: fix", true}, {nil, " [Wip] fix", true},
		{nil, "fix wip:", false}, {nil, "wipe the cache", false},
		{&no, "wip: fix", false}, {&yes, "fix", true},
	} {
		if got := (&gtPull{Draft: c.field, Title: c.title}).draft(); got != c.want {
			t.Errorf("draft(%v, %q) = %v, want %v", c.field, c.title, got, c.want)
		}
	}
}

func TestForgeGiteaBranches(t *testing.T) {
	// Newest first, the list's default order.
	list := `[
		{"id":13,"number":6,"state":"open","draft":false,"mergeable":false,"head":{"ref":"feat/r","sha":"9999","repo":{"full_name":"own/demo"}}},
		{"id":12,"number":5,"state":"open","draft":false,"mergeable":true,"head":{"ref":"feat/d","sha":"eeee","repo":{"full_name":"fork/demo"}}},
		{"id":11,"number":4,"state":"open","draft":false,"mergeable":false,"title":"conflicting",
		 "head":{"ref":"feat/c","sha":"cccc","repo":{"full_name":"own/demo"}}},
		{"id":10,"number":3,"state":"open","draft":true,"mergeable":false,"title":"draft",
		 "head":{"ref":"feat/d","sha":"dddd","repo":{"full_name":"own/demo"}}},
		{"id":8,"number":1,"state":"closed","merged":true,"merged_at":"2026-12-02T00:00:00Z",
		 "head":{"label":"feat/m","ref":"refs/pull/1/head","sha":"ffff","repo":{"full_name":"own/demo"}}}]`
	stub := &forgeStub{routes: map[string]string{
		gtList("1"):         list,
		gtBase + "/pulls/4": `{"id":11,"number":4,"state":"open","draft":false,"mergeable":false,"head":{"ref":"feat/c","sha":"cccc","repo":{"full_name":"own/demo"}}}`,
		// Read false while Gitea re-tested it after its base moved; the second read says it merges.
		gtBase + "/pulls/6":                             `{"id":13,"number":6,"state":"open","draft":false,"mergeable":true,"head":{"ref":"feat/r","sha":"9999","repo":{"full_name":"own/demo"}}}`,
		gtBase + "/pulls/6/reviews?limit=50&page=1":     `[]`,
		gtBase + "/pulls/4/reviews?limit=50&page=1":     `[{"id":1,"state":"APPROVED","user":{"id":7}},{"id":2,"state":"REQUEST_CHANGES","user":{"id":8}},{"id":3,"state":"APPROVED","user":{"id":8}}]`,
		gtBase + "/commits/cccc/status?limit=50&page=1": `{"state":"pending","total_count":2,"statuses":[{"status":"success","context":"ci/build"},{"status":"pending","context":"ci/test"}]}`,
		gtBase + "/pulls/3/reviews?limit=50&page=1":     `[{"id":4,"state":"REQUEST_CHANGES","user":{"id":7}},{"id":5,"state":"REQUEST_CHANGES","user":{"id":9},"dismissed":true}]`,
		gtBase + "/commits/dddd/status?limit=50&page=1": `{"state":"error","total_count":1,"statuses":[{"status":"error","context":"ci/lint","target_url":"https://ci/l"}]}`,
	}}
	c := newForgeCache(t, "gitea", stub)
	kc := Key{Repo: "own/demo", Branch: "feat/c"}
	kd := Key{Repo: "own/demo", Branch: "feat/d"}
	km := Key{Repo: "own/demo", Branch: "feat/m"}
	kn := Key{Repo: "own/demo", Branch: "feat/none"}
	kr := Key{Repo: "own/demo", Branch: "feat/r"}
	got, err := c.Fetch(t.Context(), []Key{kc, kd, km, kn, kr})
	if err != nil {
		t.Fatal(err)
	}
	// A first "cannot merge" may be a test still running: unknown until a later read agrees.
	if p := got[kc]; p == nil || p.Conflict || p.Mergeable != "UNKNOWN" {
		t.Fatalf("c on the first read = %+v", p)
	}
	listCalls := stub.count("/pulls?")
	if got, err = c.FetchSince(t.Context(), []Key{kc, kd, km, kn, kr}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if p := got[kc]; p == nil || p.Number != 4 || !p.Conflict || p.Mergeable != "CONFLICTING" || p.ReviewDecision != "APPROVED" ||
		p.Checks != "pending" || p.Provider != "gitea" || p.URL != "https://forge.example:8443/sub/own/demo/pulls/4" {
		t.Fatalf("c = %+v", p)
	}
	// The fork's newer PR #5 shares the branch name and is not ours; the draft's false mergeable is no
	// conflict.
	if p := got[kd]; p == nil || p.Number != 3 || !p.Draft || p.Conflict || p.Mergeable != "UNKNOWN" ||
		!p.ChangesRequested || p.Checks != "failure" || len(p.FailingChecks) != 1 {
		t.Fatalf("d = %+v", p)
	}
	// Its branch was deleted by the merge: matched by head.label.
	if p := got[km]; p == nil || p.State != "merged" || p.ClosedAt != "2026-12-02T00:00:00Z" {
		t.Fatalf("m = %+v", p)
	}
	if got[kn] != nil {
		t.Fatalf("none = %+v", got[kn])
	}
	if p := got[kr]; p == nil || p.Conflict || p.Mergeable != "MERGEABLE" {
		t.Fatalf("r = %+v, want the second read's mergeable", p)
	}
	if n := stub.count("/pulls?"); n != 2*listCalls || listCalls != 1 {
		t.Fatalf("one list call per repository when the list ends, got %d: %v", listCalls, stub.asked)
	}
}

// A server whose page is shorter than asked (MAX_RESPONSE_ITEMS) still has its next page read,
// found by the Link header, and a branch's answer is the same whether or not other branches ride
// along.
func TestForgeGiteaListFollowsLinkAndIsStable(t *testing.T) {
	routes := map[string]string{
		gtList("1"): `[
			{"id":3,"number":3,"state":"open","mergeable":true,"head":{"ref":"feat/b","sha":"","repo":{"full_name":"own/demo"}}},
			{"id":2,"number":2,"state":"open","mergeable":true,"head":{"ref":"feat/a","sha":"","repo":{"full_name":"own/demo"}}}]`,
		gtList("2"): `[
			{"id":1,"number":1,"state":"open","mergeable":true,"head":{"ref":"feat/a","sha":"","repo":{"full_name":"own/demo"}}},
			{"id":7,"number":7,"state":"closed","merged":true,"head":{"ref":"feat/old","sha":"","repo":{"full_name":"own/demo"}}}]`,
		gtBase + "/pulls/2/reviews?limit=50&page=1": `[]`,
		gtBase + "/pulls/3/reviews?limit=50&page=1": `[]`,
	}
	header := map[string]http.Header{gtList("1"): nextLink()}
	ka := Key{Repo: "own/demo", Branch: "feat/a"}
	kb := Key{Repo: "own/demo", Branch: "feat/b"}
	kold := Key{Repo: "own/demo", Branch: "feat/old"}
	alone, err := newForgeCache(t, "gitea", &forgeStub{routes: routes, header: header}).Fetch(t.Context(), []Key{ka})
	if err != nil {
		t.Fatal(err)
	}
	together, err := newForgeCache(t, "gitea", &forgeStub{routes: routes, header: header}).Fetch(t.Context(), []Key{ka, kb, kold})
	if err != nil {
		t.Fatal(err)
	}
	if alone[ka] == nil || together[ka] == nil || alone[ka].Number != 2 || together[ka].Number != 2 {
		t.Fatalf("feat/a alone %+v, together %+v; want the newest, #2, both times", alone[ka], together[ka])
	}
	if p := together[kold]; p == nil || p.Number != 7 || p.State != "merged" {
		t.Fatalf("feat/old = %+v, want #7 from the second page", p)
	}
}

// The combined status's state and total_count describe the page alone: a failure on a later page,
// found by Link or by X-Total-Count, is a failure, and statuses left unread are no success.
func TestForgeGiteaChecksAcrossPages(t *testing.T) {
	var page1 []string
	for i := 0; i < 50; i++ {
		page1 = append(page1, `{"status":"success","context":"ctx/`+string(rune('a'+i%26))+string(rune('a'+i/26))+`"}`)
	}
	p1 := gtBase + "/commits/abcd/status?limit=50&page=1"
	p2 := gtBase + "/commits/abcd/status?limit=50&page=2"
	routes := func() map[string]string {
		return map[string]string{
			gtBase + "/pulls/2":                         `{"id":2,"number":2,"state":"open","draft":false,"mergeable":true,"head":{"ref":"x","sha":"abcd","repo":{"full_name":"own/demo"}}}`,
			gtBase + "/pulls/2/reviews?limit=50&page=1": `[]`,
			p1: `{"state":"success","total_count":50,"statuses":[` + strings.Join(page1, ",") + `]}`,
			p2: `{"state":"failure","total_count":1,"statuses":[{"status":"failure","context":"zz/last","target_url":"https://ci/z"}]}`,
		}
	}
	k := Key{Repo: "own/demo", Number: 2}
	for name, h := range map[string]http.Header{
		"link":        nextLink(),
		"total count": {"X-Total-Count": {"51"}}, // Gitea 1.24: no Link on this endpoint
	} {
		got, err := newForgeCache(t, "gitea", &forgeStub{routes: routes(), header: map[string]http.Header{p1: h}}).Fetch(t.Context(), []Key{k})
		if err != nil {
			t.Fatal(err)
		}
		if p := got[k]; p == nil || p.Checks != "failure" || len(p.FailingChecks) != 1 || p.FailingChecks[0].Name != "zz/last" ||
			p.ChecksCount != (ChecksCount{Total: 51, Failed: 1, Complete: true}) {
			t.Fatalf("%s: pr = %+v", name, p)
		}
	}
	// The second page cannot be read: the first page's "success" is not the verdict.
	r := routes()
	delete(r, p2)
	got, err := newForgeCache(t, "gitea", &forgeStub{routes: r, header: map[string]http.Header{p1: nextLink()}}).Fetch(t.Context(), []Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; p == nil || p.Checks != "pending" || p.ChecksCount.Complete || !p.ChecksCount.ReadFailed {
		t.Fatalf("pr = %+v, want pending on statuses left unread", p)
	}
}

// Reviews past the first page count: a later request for changes is the reviewer's latest word,
// and a page that cannot be read approves nothing.
func TestForgeGiteaReviewsAcrossPages(t *testing.T) {
	routes := map[string]string{
		gtBase + "/pulls/2":                         `{"id":2,"number":2,"state":"open","draft":false,"mergeable":true,"head":{"ref":"x","sha":"","repo":{"full_name":"own/demo"}}}`,
		gtBase + "/pulls/2/reviews?limit=50&page=1": `[{"id":1,"state":"APPROVED","user":{"id":7}}]`,
		gtBase + "/pulls/2/reviews?limit=50&page=2": `[{"id":2,"state":"REQUEST_CHANGES","user":{"id":7}}]`,
	}
	header := map[string]http.Header{gtBase + "/pulls/2/reviews?limit=50&page=1": {"X-Total-Count": {"2"}}}
	k := Key{Repo: "own/demo", Number: 2}
	got, err := newForgeCache(t, "gitea", &forgeStub{routes: routes, header: header}).Fetch(t.Context(), []Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; p == nil || p.ReviewDecision != "CHANGES_REQUESTED" || !p.ChangesRequested {
		t.Fatalf("pr = %+v", p)
	}
	delete(routes, gtBase+"/pulls/2/reviews?limit=50&page=2")
	got, err = newForgeCache(t, "gitea", &forgeStub{routes: routes, header: header}).Fetch(t.Context(), []Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; p == nil || p.ReviewDecision != "REVIEW_REQUIRED" || !p.ReviewUnread {
		t.Fatalf("pr = %+v, want no approval, and the reviews marked unread, on a page left unread", p)
	}
	// A server paging one review at a time leaves another's pending review out of the body: the
	// first page is empty, and the request for changes behind it still counts.
	routes[gtBase+"/pulls/2/reviews?limit=50&page=1"] = `[]`
	routes[gtBase+"/pulls/2/reviews?limit=50&page=2"] = `[{"id":3,"state":"REQUEST_CHANGES","user":{"id":7}}]`
	header[gtBase+"/pulls/2/reviews?limit=50&page=2"] = http.Header{"X-Total-Count": {"2"}}
	got, err = newForgeCache(t, "gitea", &forgeStub{routes: routes, header: header}).Fetch(t.Context(), []Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; p == nil || p.ReviewDecision != "CHANGES_REQUESTED" {
		t.Fatalf("pr = %+v, want the request for changes behind an empty page", p)
	}
	// With the server's page length known, one page that covers the total is the whole list, however
	// many pending reviews the body left out.
	routes["/sub/api/v1/settings/api"] = `{"max_response_items":50}`
	routes[gtBase+"/pulls/2/reviews?limit=50&page=1"] = `[{"id":3,"state":"REQUEST_CHANGES","user":{"id":7}}]`
	delete(routes, gtBase+"/pulls/2/reviews?limit=50&page=2")
	header[gtBase+"/pulls/2/reviews?limit=50&page=1"] = http.Header{"X-Total-Count": {"9"}}
	stub := &forgeStub{routes: routes, header: header}
	got, err = newForgeCache(t, "gitea", stub).Fetch(t.Context(), []Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; p == nil || p.ReviewDecision != "CHANGES_REQUESTED" {
		t.Fatalf("pr = %+v, want the request for changes with 8 pending reviews left out", p)
	}
	if n := stub.count("/reviews"); n != 1 {
		t.Fatalf("read %d review pages, want 1: %v", n, stub.asked)
	}
	// The server lowers its limit to 20 between two refreshes of one cache: the second reads it
	// again, so a list of 30 is not taken as whole after 20, and the request for changes on the
	// second page counts.
	c := newForgeCache(t, "gitea", stub)
	if _, err = c.FetchSince(t.Context(), []Key{k}, time.Now()); err != nil {
		t.Fatal(err)
	}
	stub.mu.Lock()
	routes["/sub/api/v1/settings/api"] = `{"max_response_items":20}`
	routes[gtBase+"/pulls/2/reviews?limit=50&page=1"] = `[{"id":4,"state":"APPROVED","user":{"id":8}}]`
	routes[gtBase+"/pulls/2/reviews?limit=50&page=2"] = `[{"id":5,"state":"REQUEST_CHANGES","user":{"id":9}}]`
	header[gtBase+"/pulls/2/reviews?limit=50&page=1"] = http.Header{"X-Total-Count": {"30"}}
	header[gtBase+"/pulls/2/reviews?limit=50&page=2"] = http.Header{"X-Total-Count": {"30"}}
	stub.mu.Unlock()
	got, err = c.FetchSince(t.Context(), []Key{k}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; p == nil || p.ReviewDecision != "CHANGES_REQUESTED" {
		t.Fatalf("pr = %+v, want the request for changes on the page the lowered limit pushed out", p)
	}
}

// A PR the list says cannot merge is read on its own, which starts Gitea's check: a failed read
// leaves it unknown, and a false is a conflict only once a later read, for the same head and merge
// base, agrees after giteaConfirmAfter.
func TestForgeGiteaConflictNeedsTwoReads(t *testing.T) {
	stub := &forgeStub{
		routes: map[string]string{
			gtList("1"): `[
				{"id":2,"number":2,"state":"open","draft":false,"mergeable":false,"head":{"ref":"a","sha":"","repo":{"full_name":"own/demo"}}},
				{"id":1,"number":1,"state":"open","draft":false,"mergeable":false,"merge_base":"b1","head":{"ref":"b","sha":"h1","repo":{"full_name":"own/demo"}}}]`,
			gtBase + "/pulls/1":                         `{"id":1,"number":1,"state":"open","draft":false,"mergeable":false,"merge_base":"b1","head":{"ref":"b","sha":"h1","repo":{"full_name":"own/demo"}}}`,
			gtBase + "/pulls/1/reviews?limit=50&page=1": `[]`,
			gtBase + "/pulls/2/reviews?limit=50&page=1": `[]`,
		},
		codes: map[string]int{gtBase + "/pulls/2": http.StatusBadGateway},
	}
	c := newForgeCache(t, "gitea", stub)
	giteaConfirmAfter = time.Hour
	ka, kb := Key{Repo: "own/demo", Branch: "a"}, Key{Repo: "own/demo", Branch: "b"}
	for i := 0; i < 2; i++ {
		got, err := c.FetchSince(t.Context(), []Key{ka, kb}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if p := got[ka]; p == nil || p.Conflict || p.Mergeable != "UNKNOWN" {
			t.Fatalf("a = %+v, want unknown after a failed read", p)
		}
		if p := got[kb]; p == nil || p.Conflict || p.Mergeable != "UNKNOWN" {
			t.Fatalf("read %d: b = %+v, want unknown within giteaConfirmAfter", i, p)
		}
	}
	giteaConfirmAfter = 0
	got, err := c.FetchSince(t.Context(), []Key{ka, kb}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if p := got[kb]; p == nil || !p.Conflict || p.Mergeable != "CONFLICTING" {
		t.Fatalf("b = %+v, want the confirmed conflict", p)
	}
	// The list's false is never the evidence: a PR whose own read keeps failing stays unknown.
	if p := got[ka]; p == nil || p.Conflict || p.Mergeable != "UNKNOWN" {
		t.Fatalf("a = %+v, want unknown while its own read fails", p)
	}
	// A target that moved under the same merge base starts over.
	stub.mu.Lock()
	stub.routes[gtBase+"/pulls/1"] = strings.Replace(stub.routes[gtBase+"/pulls/1"], `"merge_base":"b1",`, `"merge_base":"b1","base":{"sha":"t2"},`, 1)
	stub.mu.Unlock()
	if got, err = c.FetchSince(t.Context(), []Key{kb}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if p := got[kb]; p == nil || p.Conflict {
		t.Fatalf("b = %+v, want unknown on a moved target", p)
	}
	// A read as a draft forgets the earlier one: back out of draft, the first false is unknown.
	stub.mu.Lock()
	ready := stub.routes[gtBase+"/pulls/1"]
	stub.routes[gtBase+"/pulls/1"] = strings.Replace(ready, `"draft":false`, `"draft":true`, 1)
	stub.mu.Unlock()
	if _, err = c.FetchSince(t.Context(), []Key{kb}, time.Now()); err != nil {
		t.Fatal(err)
	}
	stub.mu.Lock()
	stub.routes[gtBase+"/pulls/1"] = ready
	stub.mu.Unlock()
	if got, err = c.FetchSince(t.Context(), []Key{kb}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if p := got[kb]; p == nil || p.Conflict {
		t.Fatalf("b = %+v, want unknown on the first read after a draft", p)
	}
	// A new head starts over.
	stub.mu.Lock()
	stub.routes[gtBase+"/pulls/1"] = strings.Replace(stub.routes[gtBase+"/pulls/1"], `"h1"`, `"h2"`, 1)
	stub.mu.Unlock()
	if got, err = c.FetchSince(t.Context(), []Key{kb}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if p := got[kb]; p == nil || p.Conflict {
		t.Fatalf("b = %+v, want unknown on a new head", p)
	}
}

// Before Gitea 1.22 a PR has no draft field: a WIP title prefix is a draft, and its false
// mergeable no conflict.
func TestForgeGiteaDraftWithoutTheField(t *testing.T) {
	stub := &forgeStub{routes: map[string]string{
		gtBase + "/pulls/2":                         `{"id":2,"number":2,"title":"WIP: x","state":"open","mergeable":false,"head":{"ref":"x","sha":"","repo":{"full_name":"own/demo"}}}`,
		gtBase + "/pulls/2/reviews?limit=50&page=1": `[]`,
	}}
	k := Key{Repo: "own/demo", Number: 2}
	got, err := newForgeCache(t, "gitea", stub).Fetch(t.Context(), []Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; p == nil || !p.Draft || p.Conflict {
		t.Fatalf("pr = %+v", p)
	}
	if n := stub.count("/pulls/2"); n != 2 { // the PR and its reviews; no recheck of a draft
		t.Fatalf("asked %v", stub.asked)
	}
}

func TestForgeGiteaByNumber(t *testing.T) {
	stub := &forgeStub{routes: map[string]string{
		gtBase + "/pulls/2": `{"id":22,"number":2,"state":"closed","merged":false,"closed_at":"2026-12-03T00:00:00Z","head":{"ref":"x","sha":"abcd"}}`,
	}}
	c := newForgeCache(t, "gitea", stub)
	k := Key{Repo: "own/demo", Number: 2}
	gone := Key{Repo: "own/demo", Number: 99}
	got, err := c.Fetch(t.Context(), []Key{k, gone})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; p == nil || p.State != "closed" || p.ClosedAt != "2026-12-03T00:00:00Z" || p.NodeID != "gitea:22" {
		t.Fatalf("2 = %+v", p)
	}
	if got[gone] != nil {
		t.Fatalf("99 = %+v", got[gone])
	}
}

// The default branch is the base of everyone's MRs: a release MR from it is no session's work. The
// project is asked for it once an MR of a branch turned up, and once an hour.
func TestForgeGitLabDefaultBranchHasNoMR(t *testing.T) {
	mr := func(iid, branch string) string {
		return `[{"id":9` + iid + `,"iid":` + iid + `,"project_id":1,"source_project_id":1,"state":"merged","source_branch":"` + branch + `"}]`
	}
	stub := &forgeStub{routes: map[string]string{
		glBase:         `{"default_branch":"main"}`,
		glList("main"): mr("3", "main"),
		glList("feat"): mr("4", "feat"),
		glList("none"): `[]`,
	}}
	c := newForgeCache(t, "gitlab", stub)
	key := func(b string) Key { return Key{Repo: "grp/sub/proj", Branch: b} }
	if _, err := c.Fetch(t.Context(), []Key{key("none")}); err != nil || len(stub.asked) != 1 {
		t.Fatalf("err=%v asked=%v, want no project read for a branch with no MR", err, stub.asked)
	}
	got, err := c.Fetch(t.Context(), []Key{key("main"), key("feat")})
	if err != nil {
		t.Fatal(err)
	}
	if pr, ok := got[key("main")]; !ok || pr != nil {
		t.Fatalf("main = %+v (answered %v), want an answered none", pr, ok)
	}
	if pr := got[key("feat")]; pr == nil || pr.Number != 4 {
		t.Fatalf("feat = %+v, want !4", pr)
	}
	if n := len(stub.asked); n != 4 {
		t.Fatalf("asked %v, want the project once", stub.asked)
	}
}

// A project that cannot be read just now, a passing 404 included, leaves the branch unanswered
// rather than guessed, and nothing is remembered of it.
func TestForgeGitLabUnreadProjectIsNoAnswer(t *testing.T) {
	k := Key{Repo: "grp/sub/proj", Branch: "feat"}
	for _, code := range []int{http.StatusBadGateway, http.StatusNotFound} {
		stub := &forgeStub{
			routes: map[string]string{
				glBase:         `{"default_branch":"feat"}`,
				glList("feat"): `[{"id":94,"iid":4,"project_id":1,"source_project_id":1,"state":"merged","source_branch":"feat"}]`},
			codes: map[string]int{glBase: code},
		}
		c := newForgeCache(t, "gitlab", stub)
		if got, err := c.Fetch(t.Context(), []Key{k}); err != nil || len(got) != 0 {
			t.Fatalf("%d: got %+v, %v, want no answer for the branch", code, got, err)
		}
		stub.mu.Lock()
		stub.codes = nil
		stub.mu.Unlock()
		if got, err := c.Fetch(t.Context(), []Key{k}); err != nil || len(got) != 1 || got[k] != nil {
			t.Fatalf("%d, then readable: got %+v, %v, want none for the default branch", code, got, err)
		}
	}
}

func TestForgeGiteaDefaultBranchHasNoPR(t *testing.T) {
	pr := func(n, branch string) string {
		return `{"id":9` + n + `,"number":` + n + `,"state":"closed","merged":true,"head":{"ref":"` + branch +
			`","label":"` + branch + `","repo":{"full_name":"o/r"}},"base":{"repo":{"default_branch":"main"}}}`
	}
	stub := &forgeStub{routes: map[string]string{
		"/sub/api/v1/repos/o/r/pulls?limit=50&page=1&state=all": "[" + pr("3", "main") + "," + pr("4", "feat") + "]",
	}}
	c := newForgeCache(t, "gitea", stub)
	main, feat := Key{Repo: "o/r", Branch: "main"}, Key{Repo: "o/r", Branch: "feat"}
	got, err := c.Fetch(t.Context(), []Key{main, feat})
	if err != nil {
		t.Fatal(err)
	}
	if pr, ok := got[main]; !ok || pr != nil {
		t.Fatalf("main = %+v (answered %v), want an answered none", pr, ok)
	}
	if pr := got[feat]; pr == nil || pr.Number != 4 {
		t.Fatalf("feat = %+v, want #4", pr)
	}
}

// GitLab answers 403 for the merge requests of a project that has them turned off, and for a token
// that may not read them. Only the first is "no MR".
func TestForgeGitLabMergeRequestsTurnedOff(t *testing.T) {
	k := Key{Repo: "grp/sub/proj", Branch: "feat"}
	for _, tc := range []struct {
		project  string
		answered bool
	}{
		{`{"merge_requests_access_level":"disabled"}`, true},
		{`{"merge_requests_access_level":"private"}`, false},
		{"", false}, // the project is refused too
	} {
		stub := &forgeStub{routes: map[string]string{glBase: tc.project}, codes: map[string]int{glList("feat"): http.StatusForbidden}}
		if tc.project == "" {
			stub.codes[glBase] = http.StatusForbidden
		}
		got, err := newForgeCache(t, "gitlab", stub).Fetch(t.Context(), []Key{k})
		if err != nil {
			t.Fatal(err)
		}
		if pr, ok := got[k]; ok != tc.answered || pr != nil {
			t.Errorf("project %q: %+v (answered %v), want answered %v with no MR", tc.project, pr, ok, tc.answered)
		}
	}
	// Several branches of one project cost one read of it.
	stub := &forgeStub{routes: map[string]string{glBase: `{"merge_requests_access_level":"disabled"}`},
		codes: map[string]int{glList("feat"): http.StatusForbidden, glList("other"): http.StatusForbidden}}
	got, err := newForgeCache(t, "gitlab", stub).Fetch(t.Context(), []Key{k, {Repo: k.Repo, Branch: "other"}})
	if err != nil || len(got) != 2 || len(stub.asked) != 3 {
		t.Fatalf("got %+v, %v after %v, want two answers and one project read", got, err, stub.asked)
	}
}

// GitLab locks an MR while it merges it: that is not a close, which a reader takes as final.
func TestForgeGitLabLockedMRIsOpen(t *testing.T) {
	stub := &forgeStub{routes: map[string]string{
		glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"locked","sha":"abc1","detailed_merge_status":"not_open"}`,
	}}
	k := Key{Repo: "grp/sub/proj", Number: 5}
	got, err := newForgeCache(t, "gitlab", stub).Fetch(t.Context(), []Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if pr := got[k]; pr == nil || pr.State != "open" || pr.Ready() {
		t.Fatalf("locked = %+v, want open and not ready", pr)
	}
	// By its branch too, with the MR's own read behind the list as for any open one.
	stub = &forgeStub{routes: map[string]string{
		glBase:         `{"default_branch":"main"}`,
		glList("feat"): `[{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"locked","source_branch":"feat"}]`,
		glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"locked","source_branch":"feat",
			"detailed_merge_status":"not_open","head_pipeline":{"id":61,"status":"success"}}`,
		glBase + "/pipelines/61/jobs?per_page=100&page=1": `[{"name":"t","status":"success"}]`,
	}}
	b := Key{Repo: "grp/sub/proj", Branch: "feat"}
	if got, err = newForgeCache(t, "gitlab", stub).Fetch(t.Context(), []Key{b}); err != nil {
		t.Fatal(err)
	}
	if pr := got[b]; pr == nil || pr.State != "open" || pr.Checks != "success" {
		t.Fatalf("locked by branch = %+v, want open with its pipeline read", pr)
	}
}

// A forge writes a close in its own time zone, which an administrator can change; the close stays the
// same one.
func TestAForgesCloseTimeIsReadInOneSpelling(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-01T09:00:00+09:00": "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z": "2026-12-01T00:00:00Z",
		"2026-12-01T09:00:00.250+09:00": "2026-12-01T00:00:00.25Z", "2026-12-01T00:00:00.250Z": "2026-12-01T00:00:00.25Z",
		"": "", "yesterday": "",
	} {
		if got := forgeTime(in); got != want {
			t.Errorf("forgeTime(%q) = %q, want %q", in, got, want)
		}
	}
}

// A head pipeline that ran for an older commit says nothing about the new head; a merged-results
// pipeline is the head's when the commit it ran on has the head for a parent, which is read once.
func TestForgeGitLabPipelineOfAnotherHead(t *testing.T) {
	mr := func(n int, pipeline string) string {
		id := strconv.Itoa(n)
		return `{"id":90` + id + `,"iid":` + id + `,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
			"detailed_merge_status":"mergeable","head_pipeline":{"id":61,"status":"failed",` + pipeline + `}}`
	}
	stub := &forgeStub{routes: map[string]string{
		glBase + "/pipelines/61/jobs?per_page=100&page=1": `[{"name":"unit","status":"failed"}]`,
		glBase + "/merge_requests/1":                      mr(1, `"sha":"abc1","ref":"feat"`),
		glBase + "/merge_requests/2":                      mr(2, `"sha":"abc0","ref":"feat"`),
		glBase + "/merge_requests/3":                      mr(3, `"sha":"abc0","ref":"refs/merge-requests/3/head"`),
		glBase + "/merge_requests/4":                      mr(4, `"sha":"fee4","ref":"refs/merge-requests/4/merge"`),
		glBase + "/merge_requests/5":                      mr(5, `"sha":"fee5","ref":"refs/merge-requests/5/merge"`),
		glBase + "/merge_requests/6":                      mr(6, `"sha":"fee6","ref":"refs/merge-requests/6/merge"`),
		glBase + "/merge_requests/7":                      mr(7, `"sha":"fee7","ref":"refs/merge-requests/7/train"`),
		glBase + "/repository/commits/fee4":               `{"parent_ids":["d00d","abc1"]}`,
		glBase + "/repository/commits/fee5":               `{"parent_ids":["d00d","abc0"]}`,
		glBase + "/repository/commits/fee6":               `not json`,
	}}
	c := newForgeCache(t, "gitlab", stub)
	for range 2 {
		for n, want := range map[int]struct {
			checks string
			unread bool
		}{1: {"failure", false}, 2: {"", false}, 3: {"", false}, 4: {"failure", false}, 5: {"", false}, 6: {"", true}, 7: {"failure", false}} {
			k := Key{Repo: "grp/sub/proj", Number: n}
			got, err := c.FetchSince(t.Context(), []Key{k}, time.Now())
			if err != nil || got[k] == nil {
				t.Fatalf("%d: %v %v", n, got[k], err)
			}
			if p := got[k]; p.Checks != want.checks || p.ChecksCount.ReadFailed != want.unread || (p.Checks == "") != (len(p.FailingChecks) == 0) {
				t.Errorf("%d: checks %q unread %v failing %v, want %+v", n, p.Checks, p.ChecksCount.ReadFailed, p.FailingChecks, want)
			}
		}
	}
	if n := stub.count("/repository/commits/fee4"); n != 1 {
		t.Errorf("read the merged-results commit %d times, want once", n)
	}
}

// Without a reviewers list (here: a 404), the merge status is all there is. It names one reason a
// merge is blocked: those GitLab checks before the requested changes hide a request, and only the
// ones past it say there is none.
func TestForgeGitLabMergeStatusThatHidesAChangeRequest(t *testing.T) {
	for status, unread := range map[string]bool{
		"requested_changes": false, "mergeable": false, "not_approved": false, "ci_still_running": false, "conflict": false,
		"checking": true, "unchecked": true, "preparing": true, "draft_status": true, "status_checks_must_pass": true,
		"merge_request_blocked": true, "": true, "added_later": true,
	} {
		stub := &forgeStub{routes: map[string]string{glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,
			"state":"opened","sha":"abc1","detailed_merge_status":"` + status + `"}`}}
		k := Key{Repo: "grp/sub/proj", Number: 5}
		got, err := newForgeCache(t, "gitlab", stub).Fetch(t.Context(), []Key{k})
		if err != nil || got[k] == nil {
			t.Fatalf("%q: %v %v", status, got[k], err)
		}
		if p := got[k]; p.ReviewUnread != unread || p.ChangesRequested != (status == "requested_changes") {
			t.Errorf("%q: unread %v requested %v, want unread %v", status, p.ReviewUnread, p.ChangesRequested, unread)
		}
	}
}

func glReviewers(iid, page int) string {
	return glBase + "/merge_requests/" + strconv.Itoa(iid) + "/reviewers?per_page=100&page=" + strconv.Itoa(page)
}

// glReviewStates is a reviewers answer with one reviewer per state.
func glReviewStates(states ...string) string {
	rs := make([]string, len(states))
	for i, s := range states {
		rs[i] = `{"user":{"id":` + strconv.Itoa(i+1) + `},"state":"` + s + `"}`
	}
	return "[" + strings.Join(rs, ",") + "]"
}

// The reviewers' states answer for a change request beside the merge status: Free never blocks on
// one, an earlier merge check hides one, and Premium keeps blocking after the state moved on.
func TestForgeGitLabReviewerStates(t *testing.T) {
	const asked, silent = `[{"id":1}]`, `null` // the MR's reviewers list; null: the answer has none
	for name, tc := range map[string]struct {
		status, reviewers string
		states            string // the reviewers endpoint's answer; "": code, or 404
		code              int
		requested, unread bool
		decision          string
	}{
		"not blocking the merge":       {status: "mergeable", states: glReviewStates("approved", "requested_changes"), requested: true, decision: "CHANGES_REQUESTED"},
		"hidden by a draft":            {status: "draft_status", states: glReviewStates("requested_changes"), requested: true, decision: "CHANGES_REQUESTED"},
		"approval owed as well":        {status: "not_approved", states: glReviewStates("requested_changes"), requested: true, decision: "CHANGES_REQUESTED"},
		"blocks after a new request":   {status: "requested_changes", states: glReviewStates("unreviewed"), requested: true, decision: "CHANGES_REQUESTED"},
		"blocks with no reviewer left": {status: "requested_changes", reviewers: `[]`, requested: true, decision: "CHANGES_REQUESTED"},
		"no request":                   {status: "mergeable", states: glReviewStates("unreviewed", "reviewed")},
		"approval owed":                {status: "not_approved", states: glReviewStates("reviewed"), decision: "REVIEW_REQUIRED"},
		"hidden, maybe still standing": {status: "checking", states: glReviewStates("unreviewed"), unread: true},
		"hidden, commented since":      {status: "draft_status", states: glReviewStates("approved", "reviewed"), unread: true},
		"hidden, review in progress":   {status: "draft_status", states: glReviewStates("review_started"), unread: true},
		"hidden, nobody seen asking":   {status: "draft_status", states: glReviewStates("approved", "unapproved"), unread: true},
		"hidden, no reviewer":          {status: "draft_status", reviewers: `[]`, unread: true},
		"hidden, list empty by now":    {status: "draft_status", reviewers: silent, states: `[]`, unread: true},
		"an answer without the list":   {status: "mergeable", reviewers: silent, states: glReviewStates("requested_changes"), requested: true, decision: "CHANGES_REQUESTED"},
		"no endpoint":                  {status: "mergeable"},
		"no endpoint, hidden":          {status: "draft_status", unread: true},
		"not allowed":                  {status: "mergeable", code: http.StatusForbidden},
		"not allowed, blocking":        {status: "requested_changes", code: http.StatusForbidden, requested: true, decision: "CHANGES_REQUESTED"},
		"failed read":                  {status: "mergeable", code: http.StatusBadGateway, unread: true, decision: "REVIEW_REQUIRED"},
		"failed read, blocking":        {status: "requested_changes", code: http.StatusBadGateway, requested: true, decision: "CHANGES_REQUESTED"},
		"unreadable answer":            {status: "mergeable", states: `{}`, unread: true, decision: "REVIEW_REQUIRED"},
	} {
		reviewers := cmp.Or(tc.reviewers, asked)
		stub := &forgeStub{routes: map[string]string{
			glMRPath(5): `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1","reviewers":` + reviewers + `,
				"detailed_merge_status":"` + tc.status + `","head_pipeline":{"id":61,"status":"success"}}`,
			glBase + "/pipelines/61/jobs?per_page=100&page=1": `[{"name":"test","status":"success"}]`,
		}}
		if reviewers == silent {
			stub.routes[glMRPath(5)] = strings.Replace(stub.routes[glMRPath(5)], `"reviewers":null,`, "", 1)
		}
		if tc.states != "" {
			stub.routes[glReviewers(5, 1)] = tc.states
		}
		if tc.code != 0 {
			stub.codes = map[string]int{glReviewers(5, 1): tc.code}
		}
		k := glKey(5)
		got, err := newForgeCache(t, "gitlab", stub).Fetch(t.Context(), []Key{k})
		if err != nil || got[k] == nil {
			t.Fatalf("%s: %v %v", name, got[k], err)
		}
		p := got[k]
		if p.ChangesRequested != tc.requested || p.ReviewUnread != tc.unread || p.ReviewDecision != tc.decision {
			t.Errorf("%s: requested %v unread %v decision %q, want %v %v %q",
				name, p.ChangesRequested, p.ReviewUnread, p.ReviewDecision, tc.requested, tc.unread, tc.decision)
		}
		if want := tc.status == "mergeable" && tc.decision == ""; p.Ready() != want {
			t.Errorf("%s: ready %v, want %v", name, p.Ready(), want)
		}
		if want := reviewers != `[]`; (stub.count("/reviewers") == 1) != want {
			t.Errorf("%s: asked for the reviewers %d times", name, stub.count("/reviewers"))
		}
	}
}

// A request on a later page of reviewers counts, and pages left unread are no "nobody asked".
func TestForgeGitLabReviewerPages(t *testing.T) {
	for name, tc := range map[string]struct {
		pages, requestOn  int
		second            int // non-zero: the second page answers this
		requested, unread bool
		decision          string
	}{
		"on the second page":   {pages: 2, requestOn: 2, requested: true, decision: "CHANGES_REQUESTED"},
		"second page fails":    {pages: 2, second: http.StatusBadGateway, unread: true, decision: "REVIEW_REQUIRED"},
		"second page gone":     {pages: 2, second: http.StatusNotFound, unread: true, decision: "REVIEW_REQUIRED"},
		"second page refused":  {pages: 2, second: http.StatusForbidden, unread: true, decision: "REVIEW_REQUIRED"},
		"more than are read":   {pages: forgeStatusPages + 1, requestOn: forgeStatusPages + 1, unread: true, decision: "REVIEW_REQUIRED"},
		"seen before the rest": {pages: forgeStatusPages + 1, requestOn: 1, requested: true, decision: "CHANGES_REQUESTED"},
	} {
		stub := &forgeStub{routes: map[string]string{glMRPath(5): `{"id":905,"iid":5,"project_id":1,"source_project_id":1,
			"state":"opened","sha":"abc1","detailed_merge_status":"mergeable"}`}, header: map[string]http.Header{},
			codes: map[string]int{}}
		for page := 1; page <= tc.pages; page++ {
			state := "reviewed"
			if page == tc.requestOn {
				state = "requested_changes"
			}
			stub.routes[glReviewers(5, page)] = glReviewStates(state)
			if page < tc.pages {
				stub.header[glReviewers(5, page)] = http.Header{"X-Next-Page": {strconv.Itoa(page + 1)}}
			}
		}
		if tc.second != 0 {
			stub.codes[glReviewers(5, 2)] = tc.second
		}
		k := glKey(5)
		got, err := newForgeCache(t, "gitlab", stub).Fetch(t.Context(), []Key{k})
		if err != nil || got[k] == nil {
			t.Fatalf("%s: %v %v", name, got[k], err)
		}
		if p := got[k]; p.ChangesRequested != tc.requested || p.ReviewUnread != tc.unread || p.ReviewDecision != tc.decision {
			t.Errorf("%s: requested %v unread %v decision %q, want %v %v %q",
				name, p.ChangesRequested, p.ReviewUnread, p.ReviewDecision, tc.requested, tc.unread, tc.decision)
		}
	}
}

// Under a status that hides the check, a request is withdrawn only when each reviewer seen asking
// for it has approved since.
func TestForgeGitLabRequestWithdrawnUnderAHidingStatus(t *testing.T) {
	// reviewers is a reviewers answer from "user:state" pairs.
	reviewers := func(pairs ...string) string {
		rs := make([]string, len(pairs))
		for i, p := range pairs {
			user, state, _ := strings.Cut(p, ":")
			rs[i] = `{"user":{"id":` + user + `},"state":"` + state + `"}`
		}
		return "[" + strings.Join(rs, ",") + "]"
	}
	type read struct {
		status, reviewers string
		requested, unread bool
	}
	asks := read{"mergeable", reviewers("1:requested_changes", "2:unreviewed"), true, false}
	for name, reads := range map[string][]read{
		"the one who asked approved": {asks, {"draft_status", reviewers("1:approved", "2:unreviewed"), false, false},
			{"checking", reviewers("1:unapproved", "2:unreviewed"), false, false}},
		"asked again after approving": {asks, {"draft_status", reviewers("1:approved"), false, false},
			{"draft_status", reviewers("1:requested_changes"), true, false}},
		"removed, another approved": {{"requested_changes", reviewers("1:requested_changes"), true, false},
			{"checking", reviewers("2:approved"), false, true}},
		"one of two approved": {{"mergeable", reviewers("1:requested_changes", "2:requested_changes"), true, false},
			{"draft_status", reviewers("1:approved", "2:unreviewed"), false, true}},
		"one seen earlier is gone": {{"mergeable", reviewers("1:requested_changes"), true, false},
			{"requested_changes", reviewers("2:requested_changes"), true, false},
			{"draft_status", reviewers("2:approved"), false, true}},
		"asked to review again": {asks, {"requested_changes", reviewers("1:unreviewed"), true, false},
			{"checking", reviewers("1:unreviewed"), false, true},
			{"checking", reviewers("1:approved"), false, false}},
		"an earlier one, gone while nothing blocked": {asks, {"mergeable", reviewers("2:unreviewed"), false, false},
			{"mergeable", reviewers("2:requested_changes"), true, false},
			{"draft_status", reviewers("2:approved"), false, false}},
		"seen only by the status": {{"requested_changes", reviewers("1:unreviewed"), true, false},
			{"draft_status", reviewers("1:approved"), false, true}},
	} {
		stub := &forgeStub{routes: map[string]string{}}
		c := newForgeCache(t, "gitlab", stub)
		k := glKey(5)
		for i, rd := range reads {
			stub.mu.Lock()
			stub.routes[glMRPath(5)] = `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
				"detailed_merge_status":"` + rd.status + `"}`
			stub.routes[glReviewers(5, 1)] = rd.reviewers
			stub.mu.Unlock()
			time.Sleep(time.Millisecond)
			got, err := c.FetchSince(t.Context(), []Key{k}, time.Now())
			if err != nil || got[k] == nil {
				t.Fatalf("%s, read %d: %v %v", name, i+1, got[k], err)
			}
			if p := got[k]; p.ChangesRequested != rd.requested || p.ReviewUnread != rd.unread {
				t.Errorf("%s, read %d: requested %v unread %v, want %v %v", name, i+1, p.ChangesRequested, p.ReviewUnread, rd.requested, rd.unread)
			}
		}
	}
}

// A failed pipeline is over though it has more jobs than are read; one stopped at a blocking manual
// job is not, and waits for a person.
func TestForgeGitLabPipelinesThatStandStill(t *testing.T) {
	stub := &forgeStub{routes: map[string]string{
		glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
			"detailed_merge_status":"ci_must_pass","head_pipeline":{"id":61,"status":"failed"}}`,
		glBase + "/merge_requests/6": `{"id":906,"iid":6,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc2",
			"detailed_merge_status":"ci_must_pass","head_pipeline":{"id":62,"status":"manual"}}`,
		glBase + "/pipelines/62/jobs?per_page=100&page=1": `[{"name":"deploy","status":"manual","allow_failure":false}]`,
	}, header: map[string]http.Header{}}
	for page := 1; page <= forgeStatusPages; page++ {
		path := glBase + "/pipelines/61/jobs?per_page=100&page=" + strconv.Itoa(page)
		stub.routes[path] = `[{"name":"unit` + strconv.Itoa(page) + `","status":"failed"}]`
		stub.header[path] = http.Header{"X-Next-Page": {strconv.Itoa(page + 1)}}
	}
	five, six := Key{Repo: "grp/sub/proj", Number: 5}, Key{Repo: "grp/sub/proj", Number: 6}
	got, err := newForgeCache(t, "gitlab", stub).Fetch(t.Context(), []Key{five, six})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[five]; p == nil || p.Checks != "failure" || p.ChecksPending || p.ChecksCount.Complete || len(p.FailingChecks) != forgeStatusPages {
		t.Errorf("failed = %+v, want it finished with an open count", p)
	}
	if p := got[six]; p == nil || !p.ChecksPending || !p.ChecksBlocked {
		t.Errorf("manual = %+v, want it pending and blocked", p)
	}
}

// An MR from a fork has its pipeline in the fork's project, unless one was run in the target's. Jobs
// the account may not see leave a failure told without its names; jobs not read this time hold it.
func TestForgeGitLabPipelineOfAFork(t *testing.T) {
	mr := func(n int, status string, project int) string {
		id := strconv.Itoa(n)
		return `{"id":90` + id + `,"iid":` + id + `,"project_id":1,"source_project_id":2,"state":"opened","sha":"abc1",
			"detailed_merge_status":"ci_must_pass","head_pipeline":{"id":6` + id + `,"project_id":` + strconv.Itoa(project) + `,"status":"` + status + `","sha":"abc1"}}`
	}
	jobs := func(project string, n int) string {
		return "/sub/api/v4/projects/" + project + "/pipelines/6" + strconv.Itoa(n) + "/jobs?per_page=100&page=1"
	}
	stub := &forgeStub{routes: map[string]string{
		glBase + "/merge_requests/1": mr(1, "failed", 2), jobs("2", 1): `[{"name":"fork","status":"failed"}]`,
		glBase + "/merge_requests/2": mr(2, "failed", 1), jobs("grp%2Fsub%2Fproj", 2): `[{"name":"target","status":"failed"}]`,
		glBase + "/merge_requests/3": mr(3, "failed", 2), // 404: a private fork
		glBase + "/merge_requests/4": mr(4, "failed", 2),
		glBase + "/merge_requests/5": mr(5, "failed", 2), jobs("2", 5): `not json`,
		glBase + "/merge_requests/6": mr(6, "running", 2),
	}, codes: map[string]int{jobs("2", 4): http.StatusForbidden}}
	c := newForgeCache(t, "gitlab", stub)
	for n, want := range map[int]struct {
		name    string
		pending bool
	}{1: {"fork", false}, 2: {"target", false}, 3: {"", false}, 4: {"", false}, 5: {"", true}, 6: {"", true}} {
		k := Key{Repo: "grp/sub/proj", Number: n}
		got, err := c.Fetch(t.Context(), []Key{k})
		if err != nil || got[k] == nil {
			t.Fatalf("%d: %v %v", n, got[k], err)
		}
		name := ""
		if fc := got[k].FailingChecks; len(fc) > 0 {
			name = fc[0].Name
		}
		if p := got[k]; name != want.name || p.ChecksPending != want.pending || (p.Checks == "failure") != (n != 6) {
			t.Errorf("%d: checks %q pending %v failing %q, want %+v", n, p.Checks, p.ChecksPending, name, want)
		}
	}
}

// A merged-results commit answered without its parents is read again, not remembered.
func TestForgeGitLabMergeCommitWithoutParentsIsReadAgain(t *testing.T) {
	commit := glBase + "/repository/commits/fee4"
	stub := &forgeStub{routes: map[string]string{
		glBase + "/merge_requests/4": `{"id":904,"iid":4,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
			"detailed_merge_status":"ci_must_pass","head_pipeline":{"id":61,"status":"failed","sha":"fee4","ref":"refs/merge-requests/4/merge"}}`,
		glBase + "/pipelines/61/jobs?per_page=100&page=1": `[{"name":"unit","status":"failed"}]`,
	}}
	c := newForgeCache(t, "gitlab", stub)
	k := Key{Repo: "grp/sub/proj", Number: 4}
	for _, step := range []struct{ body, checks string }{{`{}`, ""}, {`null`, ""}, {`{"parent_ids":["d00d","abc1"]}`, "failure"}} {
		stub.routes[commit] = step.body
		got, err := c.FetchSince(t.Context(), []Key{k}, time.Now())
		if err != nil || got[k] == nil || got[k].Checks != step.checks || got[k].ChecksCount.ReadFailed != (step.checks == "") {
			t.Fatalf("%s: %+v %v, want checks %q", step.body, got[k], err, step.checks)
		}
	}
}

// A failed pipeline whose jobs stay unreadable while the MR itself answers is final without their
// names after unreadChecksWait.
func TestForgeGitLabFailureOutlivesUnreadableJobs(t *testing.T) {
	old := unreadChecksWait
	t.Cleanup(func() { unreadChecksWait = old })
	mr := func(pipeline string) string {
		return `{"id":904,"iid":4,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
			"detailed_merge_status":"ci_must_pass","head_pipeline":{"id":` + pipeline + `,"status":"failed","sha":"abc1"}}`
	}
	jobs := func(pipeline string) string { return glBase + "/pipelines/" + pipeline + "/jobs?per_page=100&page=1" }
	stub := &forgeStub{routes: map[string]string{}, codes: map[string]int{}}
	c := newForgeCache(t, "gitlab", stub)
	k := Key{Repo: "grp/sub/proj", Number: 4}
	for i, step := range []struct {
		pipeline string
		wait     time.Duration
		code     int
		pending  bool
		names    int
	}{
		{"61", time.Hour, 503, true, 0},
		{"61", 0, 503, false, 0},         // the wait is over
		{"61", time.Hour, 200, false, 1}, // read after all
	} {
		unreadChecksWait = step.wait
		stub.routes[glBase+"/merge_requests/4"] = mr(step.pipeline)
		stub.routes[jobs(step.pipeline)] = `[{"name":"unit","status":"failed"}]`
		delete(stub.codes, jobs(step.pipeline))
		if step.code != 200 {
			stub.codes[jobs(step.pipeline)] = step.code
		}
		got, err := c.FetchSince(t.Context(), []Key{k}, time.Now())
		if err != nil || got[k] == nil {
			t.Fatalf("step %d: %v %v", i, got[k], err)
		}
		if p := got[k]; p.Checks != "failure" || p.ChecksPending != step.pending || len(p.FailingChecks) != step.names {
			t.Fatalf("step %d: checks %q pending %v names %v, want failure %v %d", i, p.Checks, p.ChecksPending, p.FailingChecks, step.pending, step.names)
		}
	}
}

// A wait for unread checks is its run's own and starts over once the checks were read or ran. A result
// that was read whole stands through failed reads that contradict nothing of it.
func TestForgeChecksUnread(t *testing.T) {
	whole := folded{rollup: rollup{state: "failure"}, parts: []string{"a", "b"}}
	for _, c := range []struct {
		name          string
		before        func(*forge)
		run           string
		seen          []string
		broke         bool
		last, awaited bool
	}{
		{"still left out", nil, "1", nil, true, false, false},
		{"another run", nil, "2", nil, true, false, true},
		{"ran between", func(f *forge) { f.checksMoving("p") }, "1", nil, true, false, true},
		{"known", func(f *forge) { f.checksKnown("p", "1", whole, true) }, "1", []string{"b"}, true, true, false},
		{"known of another run", func(f *forge) { f.checksKnown("p", "1", whole, true) }, "2", nil, true, false, true},
		{"known in part", func(f *forge) { f.checksKnown("p", "1", whole, false) }, "1", []string{"b"}, true, true, false},
		{"known in part, over the page bound", func(f *forge) { f.checksKnown("p", "1", whole, false) }, "1", []string{"a"}, false, false, false},
		{"changed since", func(f *forge) { f.checksKnown("p", "1", whole, true) }, "1", []string{"c"}, true, false, true},
		{"changed since it was known in part", func(f *forge) { f.checksKnown("p", "1", whole, false) }, "1", []string{"c"}, true, false, true},
		{"over the page bound", func(f *forge) { f.checksKnown("p", "1", whole, true) }, "1", []string{"a"}, false, false, true},
	} {
		f := &forge{checks: map[string]checksRead{"p": {run: "1", since: time.Now().Add(-2 * unreadChecksWait)}}}
		if c.before != nil {
			c.before(f)
		}
		last, awaited := f.checksUnread("p", c.run, c.seen, c.broke)
		if (last != nil) != c.last || awaited != c.awaited {
			t.Errorf("%s: last %v awaited %v, want %v %v", c.name, last, awaited, c.last, c.awaited)
		}
	}
}

// A result read whole outlives a jobs or statuses call that fails after it; a GitLab pipeline retried
// under its ID is read anew.
func TestForgeKnownFailureOutlivesAFailedRead(t *testing.T) {
	mr := func(finished string) string {
		return `{"id":904,"iid":4,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
			"detailed_merge_status":"ci_must_pass","head_pipeline":{"id":61,"status":"failed","sha":"abc1","finished_at":"` + finished + `"}}`
	}
	jobs := glBase + "/pipelines/61/jobs?per_page=100&page=1"
	stub := &forgeStub{routes: map[string]string{glBase + "/merge_requests/4": mr("t1"), jobs: `[{"name":"unit","status":"failed"}]`}, codes: map[string]int{}}
	c := newForgeCache(t, "gitlab", stub)
	k := Key{Repo: "grp/sub/proj", Number: 4}
	read := func(pending bool, names int) {
		t.Helper()
		got, err := c.FetchSince(t.Context(), []Key{k}, time.Now())
		if err != nil || got[k] == nil || got[k].Checks != "failure" || got[k].ChecksPending != pending || len(got[k].FailingChecks) != names {
			t.Fatalf("%+v %v, want a failure, pending %v with %d names", got[k], err, pending, names)
		}
	}
	read(false, 1)
	stub.codes[jobs] = 503
	read(false, 1)
	stub.routes[glBase+"/merge_requests/4"] = mr("t2")
	read(true, 0)
	stub.routes[glBase+"/merge_requests/4"] = mr("t3")
	stub.codes[jobs] = http.StatusForbidden // the failure is final without its names, and stays so
	read(false, 0)
	stub.codes[jobs] = 503
	read(false, 0)
}

// Statuses past the pages read, or on a page that stays unreadable, put a Gitea PR's result off for
// unreadChecksWait only: then the failure seen is told, and passed ones are pending but held by nothing.
// A result read whole before stands as long as what is read agrees with it.
func TestForgeGiteaStatusesLeftUnread(t *testing.T) {
	old := unreadChecksWait
	t.Cleanup(func() { unreadChecksWait = old })
	k := Key{Repo: "own/demo", Number: 4}
	page := func(n int) string {
		return "/sub/api/v1/repos/own/demo/commits/cccc/status?limit=50&page=" + strconv.Itoa(n)
	}
	statuses := func(name, status string) string {
		return `{"statuses":[{"status":"` + status + `","context":"` + name + `"}]}`
	}
	setup := func(first string, pages int) (*forgeStub, func(time.Duration) *PR) {
		stub := &forgeStub{routes: map[string]string{
			"/sub/api/v1/repos/own/demo/pulls/4": `{"id":44,"number":4,"state":"open","mergeable":true,"head":{"ref":"f","sha":"cccc"},"base":{"ref":"main","sha":"bbbb"}}`,
			"/sub/api/v1/settings/api":           `{"max_response_items":50}`,
		}, header: map[string]http.Header{}, codes: map[string]int{}}
		for n := 1; n <= pages; n++ {
			stub.routes[page(n)] = statuses("p"+strconv.Itoa(n), first)
			first = "success"
			stub.header[page(n)] = http.Header{"X-Total-Count": {strconv.Itoa(pages)}}
		}
		c := newForgeCache(t, "gitea", stub)
		return stub, func(wait time.Duration) *PR {
			t.Helper()
			unreadChecksWait = wait
			got, err := c.FetchSince(t.Context(), []Key{k}, time.Now())
			if err != nil || got[k] == nil {
				t.Fatalf("%v %v", got[k], err)
			}
			return got[k]
		}
	}
	want := func(what string, p *PR, checks string, pending, blocked bool, names int) {
		t.Helper()
		if p.Checks != checks || p.ChecksPending != pending || p.ChecksBlocked != blocked || len(p.FailingChecks) != names {
			t.Errorf("%s: %q pending %v blocked %v names %v, want %q %v %v %d", what, p.Checks, p.ChecksPending, p.ChecksBlocked, p.FailingChecks, checks, pending, blocked, names)
		}
	}
	_, read := setup("failure", forgeStatusPages+1)
	want("failure over the bound", read(time.Hour), "failure", true, false, 1)
	want("failure over the bound, waited", read(0), "failure", false, false, 1)
	_, read = setup("success", forgeStatusPages+1)
	want("passed over the bound", read(time.Hour), "pending", true, false, 0)
	want("passed over the bound, waited", read(0), "pending", true, true, 0)
	stub, read := setup("pending", forgeStatusPages+1)
	want("running over the bound", read(0), "pending", true, false, 0)

	stub, read = setup("success", forgeStatusPages+1)
	stub.routes[page(2)] = statuses("p2", "failure")
	want("failure on the second page", read(0), "failure", false, false, 1)
	stub.codes[page(2)] = 503
	want("failure on the second page, unread now", read(time.Hour), "failure", false, false, 1)
	delete(stub.codes, page(2))
	want("failure on the second page, read again", read(0), "failure", false, false, 1)

	stub, read = setup("failure", 2)
	stub.codes[page(2)] = 503
	want("second page unread", read(time.Hour), "failure", true, false, 1)
	want("second page unread, waited", read(0), "failure", false, false, 1)
	delete(stub.codes, page(2))
	stub.routes[page(2)] = statuses("p2", "failure")
	want("whole", read(time.Hour), "failure", false, false, 2)
	stub.codes[page(2)] = 503
	want("known", read(time.Hour), "failure", false, false, 2)
	stub.routes[page(1)] = statuses("p1", "success")
	want("changed since", read(time.Hour), "pending", true, false, 0)
}

// Every record of a PR goes once it was last read as open forgeRecordTTL ago, on the next open read
// of any PR; one read within it stays.
func TestForgeReadOpenDropsOldRecords(t *testing.T) {
	now := time.Now()
	f := &forge{openReadAt: map[string]time.Time{}, unmergeable: map[string]unmergeableSeen{}, statusesFirst: map[string]bool{},
		mergeRefs: map[string]mergeRef{}, checks: map[string]checksRead{}, requesters: map[string]map[int64]bool{}}
	for id, at := range map[string]time.Time{"old": now.Add(-forgeRecordTTL), "recent": now.Add(-forgeRecordTTL / 2)} {
		f.openReadAt[id], f.unmergeable[id], f.statusesFirst[id] = at, unmergeableSeen{}, true
		f.mergeRefs[id], f.checks[id], f.requesters[id] = mergeRef{}, checksRead{}, map[int64]bool{}
	}
	f.readOpen("new", now)
	for _, c := range []struct {
		id   string
		kept bool
	}{{"old", false}, {"recent", true}} {
		_, read := f.openReadAt[c.id]
		_, unmergeable := f.unmergeable[c.id]
		_, statusesFirst := f.statusesFirst[c.id]
		_, mergeRefs := f.mergeRefs[c.id]
		_, checks := f.checks[c.id]
		_, requesters := f.requesters[c.id]
		if read != c.kept || unmergeable != c.kept || statusesFirst != c.kept || mergeRefs != c.kept || checks != c.kept || requesters != c.kept {
			t.Errorf("%s: read %v unmergeable %v statusesFirst %v mergeRefs %v checks %v requesters %v, want all %v",
				c.id, read, unmergeable, statusesFirst, mergeRefs, checks, requesters, c.kept)
		}
	}
}

// A read of a merged or closed PR does not keep its records, so they go even while a session
// still shows it.
func TestForgeOnlyOpenReadsKeepRecords(t *testing.T) {
	f := &forge{openReadAt: map[string]time.Time{}, unmergeable: map[string]unmergeableSeen{}}
	r := &forgeRun{f: f, s: ForgeSite{Kind: "gitlab"}}
	r.gitlabPR("grp/proj", &glMR{IID: 4, State: "merged"})
	r.gitlabPR("grp/proj", &glMR{IID: 5, State: "closed"})
	r.giteaPR("own/demo", &gtPull{Number: 6, State: "closed"})
	r.gitlabPR("grp/proj", &glMR{IID: 7, State: "opened"})
	if _, ok := f.openReadAt["grp/proj#7"]; !ok || len(f.openReadAt) != 1 {
		t.Fatalf("stamped %v, want the open PR only", f.openReadAt)
	}
}

// The known result of a PR's checks stands while the PR is read, however long ago its last read was,
// and goes once other PRs are read forgeRecordTTL after it.
func TestForgeGitLabForgetsTheChecksOfAPRNoLongerRead(t *testing.T) {
	old := forgeRecordTTL
	t.Cleanup(func() { forgeRecordTTL = old })
	jobs := glBase + "/pipelines/61/jobs?per_page=100&page=1"
	stub := &forgeStub{routes: map[string]string{
		glBase + "/merge_requests/4": `{"id":904,"iid":4,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
			"detailed_merge_status":"ci_must_pass","head_pipeline":{"id":61,"status":"failed","sha":"abc1"}}`,
		glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc2"}`,
		jobs:                         `[{"name":"unit","status":"failed"}]`,
	}, codes: map[string]int{}}
	c := newForgeCache(t, "gitlab", stub)
	read := func(n int) *PR {
		t.Helper()
		k := Key{Repo: "grp/sub/proj", Number: n}
		got, err := c.FetchSince(t.Context(), []Key{k}, time.Now())
		if err != nil || got[k] == nil {
			t.Fatalf("%d: %v %v", n, got[k], err)
		}
		return got[k]
	}
	known := func(what string, want bool) {
		t.Helper()
		if p := read(4); p.ChecksPending == want || (len(p.FailingChecks) == 1) != want {
			t.Fatalf("%s: pending %v names %v, want known %v", what, p.ChecksPending, p.FailingChecks, want)
		}
	}
	known("read whole", true)
	stub.codes[jobs] = 503
	read(5)
	known("another PR read within the time", true)
	forgeRecordTTL = time.Nanosecond
	known("read again after the time", true)
	read(5)
	forgeRecordTTL = old
	known("not read for the time", false)
}

// A Gitea PR's first "cannot merge" read is forgotten with its other records.
func TestForgeGiteaForgetsTheMergeReadOfAPRNoLongerRead(t *testing.T) {
	old := forgeRecordTTL
	t.Cleanup(func() { forgeRecordTTL = old })
	pull := func(n, mergeable string) string {
		return `{"id":` + n + `,"number":` + n + `,"state":"open","mergeable":` + mergeable + `,"head":{"ref":"f","sha":"cccc"},"base":{"ref":"main","sha":"bbbb"}}`
	}
	stub := &forgeStub{routes: map[string]string{
		"/sub/api/v1/repos/own/demo/pulls/4": pull("4", "false"),
		"/sub/api/v1/repos/own/demo/pulls/5": pull("5", "true"),
	}}
	c := newForgeCache(t, "gitea", stub)
	read := func(n int) *PR {
		t.Helper()
		k := Key{Repo: "own/demo", Number: n}
		got, err := c.FetchSince(t.Context(), []Key{k}, time.Now())
		if err != nil || got[k] == nil {
			t.Fatalf("%d: %v %v", n, got[k], err)
		}
		return got[k]
	}
	read(4)
	read(5)
	if p := read(4); p.Mergeable != "CONFLICTING" {
		t.Fatalf("confirmed: %q", p.Mergeable)
	}
	forgeRecordTTL = time.Nanosecond
	read(5)
	forgeRecordTTL = old
	if p := read(4); p.Mergeable != "UNKNOWN" {
		t.Fatalf("after the time: %q, want the first read over again", p.Mergeable)
	}
}
