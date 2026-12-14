package branchpr

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// forgeStub answers GET paths (query included, as sent) from a table; anything else is a 404.
type forgeStub struct {
	mu     sync.Mutex
	routes map[string]string
	header map[string]http.Header
	status int // non-zero: every call answers this
	asked  []string
	auth   []string
}

func (f *forgeStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		p += "?" + r.URL.RawQuery
	}
	f.asked = append(f.asked, p)
	f.auth = append(f.auth, r.Header.Get("PRIVATE-TOKEN")+r.Header.Get("Authorization"))
	if f.status != 0 {
		w.WriteHeader(f.status)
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

func newForgeCache(t *testing.T, kind string, stub *forgeStub) *Cache {
	t.Helper()
	old := giteaRecheckDelay
	giteaRecheckDelay = 0
	t.Cleanup(func() { giteaRecheckDelay = old })
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	api := "/api/v4"
	if kind == "gitea" {
		api = "/api/v1"
	}
	base := srv.URL + "/sub"
	site := ForgeSite{Kind: kind, BaseURL: "https://forge.example:8443/sub", APIBase: base + api, Client: srv.Client(),
		Authorize: func(r *http.Request) { r.Header.Set("PRIVATE-TOKEN", "pat") }}
	c := NewForge("forge.example:8443", func() (ForgeSite, error) { return site, nil })
	c.Async = func(f func()) { f() }
	return c
}

const glBase = "/sub/api/v4/projects/grp%2Fsub%2Fproj"

func TestForgeGitLabBranchMR(t *testing.T) {
	stub := &forgeStub{routes: map[string]string{
		glBase + "/merge_requests?order_by=created_at&per_page=20&sort=desc&source_branch=feat%2Fa&state=all": `[
			{"id":900,"iid":8,"project_id":1,"source_project_id":2,"title":"fork","state":"opened","source_branch":"feat/a","sha":"aaaa"},
			{"id":901,"iid":7,"project_id":1,"source_project_id":1,"title":"Fix A","state":"opened","draft":true,"source_branch":"feat/a",
			 "sha":"c0ffee","has_conflicts":false,"detailed_merge_status":"not_approved"}]`,
		glBase + "/repository/commits/c0ffee/statuses?per_page=100&page=1": `[
			{"name":"lint","status":"failed","allow_failure":true,"target_url":"https://ci/lint"},
			{"name":"test","status":"failed","target_url":"https://ci/test","finished_at":"t1"},
			{"name":"build","status":"running"},
			{"name":"deploy","status":"manual"}]`,
		glBase + "/merge_requests?order_by=created_at&per_page=20&sort=desc&source_branch=old&state=all": `[
			{"id":800,"iid":3,"project_id":1,"source_project_id":1,"title":"Old","state":"merged","source_branch":"old","sha":"bbbb","merged_at":"2026-12-01T00:00:00Z"}]`,
		glBase + "/merge_requests?order_by=created_at&per_page=20&sort=desc&source_branch=none&state=all": `[]`,
	}}
	c := newForgeCache(t, "gitlab", stub)
	a := Key{Repo: "grp/sub/proj", Branch: "feat/a"}
	old := Key{Repo: "grp/sub/proj", Branch: "old"}
	none := Key{Repo: "grp/sub/proj", Branch: "none"}
	c.Lookup([]Key{a, old, none}, time.Now())
	got := c.Lookup([]Key{a, old, none}, time.Now())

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
	if pr.ReviewDecision != "REVIEW_REQUIRED" || pr.Mergeable != "MERGEABLE" || pr.Conflict || pr.Ready() {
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
	// A merged MR costs no status read.
	for _, p := range stub.asked {
		if strings.Contains(p, "/commits/bbbb/") {
			t.Fatalf("read statuses of a merged MR: %s", p)
		}
	}
}

func TestForgeGitLabByNumberAndConflict(t *testing.T) {
	stub := &forgeStub{routes: map[string]string{
		glBase + "/merge_requests/5": `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc1",
			"has_conflicts":true,"detailed_merge_status":"conflict"}`,
		glBase + "/repository/commits/abc1/statuses?per_page=100&page=1": `[{"name":"test","status":"success"}]`,
		glBase + "/merge_requests/6": `{"id":906,"iid":6,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc2",
			"detailed_merge_status":"requested_changes"}`,
		glBase + "/repository/commits/abc2/statuses?per_page=100&page=1": `[]`,
	}}
	c := newForgeCache(t, "gitlab", stub)
	k5, k6 := Key{Repo: "grp/sub/proj", Number: 5}, Key{Repo: "grp/sub/proj", Number: 6}
	got, err := c.Fetch(t.Context(), []Key{k5, k6})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k5]; p == nil || !p.Conflict || p.Mergeable != "CONFLICTING" || p.Checks != "success" {
		t.Fatalf("5 = %+v", p)
	}
	if p := got[k6]; p == nil || !p.ChangesRequested || p.ReviewDecision != "CHANGES_REQUESTED" || p.Checks != "" || p.ChecksDigest != "" {
		t.Fatalf("6 = %+v", p)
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

func TestForgeGiteaBranches(t *testing.T) {
	list := `[
		{"id":13,"number":6,"state":"open","mergeable":false,"head":{"ref":"feat/r","sha":"9999","repo":{"full_name":"own/demo"}}},
		{"id":11,"number":4,"state":"open","draft":false,"mergeable":false,"title":"conflicting",
		 "head":{"ref":"feat/c","sha":"cccc","repo":{"full_name":"own/demo"}}},
		{"id":10,"number":3,"state":"open","draft":true,"mergeable":false,"title":"draft",
		 "head":{"ref":"feat/d","sha":"dddd","repo":{"full_name":"own/demo"}}},
		{"id":12,"number":5,"state":"open","mergeable":true,"head":{"ref":"feat/d","sha":"eeee","repo":{"full_name":"fork/demo"}}},
		{"id":8,"number":1,"state":"closed","merged":true,"merged_at":"2026-12-02T00:00:00Z",
		 "head":{"ref":"feat/m","sha":"ffff","repo":{"full_name":"own/demo"}}}]`
	stub := &forgeStub{routes: map[string]string{
		gtBase + "/pulls?limit=50&page=1&sort=recentupdate&state=all": list,
		gtBase + "/pulls/4": `{"id":11,"number":4,"state":"open","mergeable":false,"head":{"ref":"feat/c","sha":"cccc","repo":{"full_name":"own/demo"}}}`,
		// Read false while Gitea re-tested it after its base moved; the second read says it merges.
		gtBase + "/pulls/6":                  `{"id":13,"number":6,"state":"open","mergeable":true,"head":{"ref":"feat/r","sha":"9999","repo":{"full_name":"own/demo"}}}`,
		gtBase + "/pulls/6/reviews?limit=50": `[]`,
		gtBase + "/pulls/4/reviews?limit=50": `[
			{"id":1,"state":"APPROVED","user":{"id":7}},
			{"id":2,"state":"REQUEST_CHANGES","user":{"id":8}},
			{"id":3,"state":"APPROVED","user":{"id":8}}]`,
		gtBase + "/commits/cccc/status?limit=50&page=1": `{"total_count":2,"statuses":[
			{"status":"success","context":"ci/build"},{"status":"pending","context":"ci/test"}]}`,
		gtBase + "/pulls/3/reviews?limit=50":            `[{"id":4,"state":"REQUEST_CHANGES","user":{"id":7}},{"id":5,"state":"REQUEST_CHANGES","user":{"id":9},"dismissed":true}]`,
		gtBase + "/commits/dddd/status?limit=50&page=1": `{"total_count":1,"statuses":[{"status":"error","context":"ci/lint","target_url":"https://ci/l"}]}`,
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
	if p := got[km]; p == nil || p.State != "merged" || p.ClosedAt != "2026-12-02T00:00:00Z" {
		t.Fatalf("m = %+v", p)
	}
	if got[kn] != nil {
		t.Fatalf("none = %+v", got[kn])
	}
	if p := got[kr]; p == nil || p.Conflict || p.Mergeable != "MERGEABLE" {
		t.Fatalf("r = %+v, want the second read's mergeable", p)
	}
	lists := 0
	for _, p := range stub.asked {
		if strings.Contains(p, "/pulls?") {
			lists++
		}
	}
	if lists != 1 {
		t.Fatalf("one list call per repository, got %d: %v", lists, stub.asked)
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
