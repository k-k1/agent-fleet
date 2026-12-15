package branchpr

import (
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"
)

// heldWindows drives one cache through successive rate-limit windows: each lets window calls
// through, then answers 429. The hold is taken as over, and every key as due, at the next one.
type heldWindows struct {
	t    *testing.T
	c    *Cache
	stub *forgeStub
	keys []Key
	n    int
}

// next runs a refresh in a new window and returns the paths asked, the refused ones included.
func (w *heldWindows) next(window int) []string {
	w.t.Helper()
	w.stub.mu.Lock()
	w.stub.budget, w.stub.asked = &window, nil
	w.stub.mu.Unlock()
	w.c.mu.Lock()
	w.c.holdUntil = time.Time{}
	w.c.mu.Unlock()
	w.n++
	w.c.Lookup(w.keys, time.Now().Add(time.Duration(w.n)*time.Hour))
	w.stub.mu.Lock()
	defer w.stub.mu.Unlock()
	return slices.Clone(w.stub.asked)
}

func (w *heldWindows) pr(k Key) *PR {
	w.t.Helper()
	p := w.c.Peek([]Key{k})[k]
	if p == nil {
		w.t.Fatalf("%v: no PR", k)
	}
	return p
}

// wantCalls fails unless the window's first calls are want, in order.
func wantCalls(t *testing.T, window string, asked []string, want ...string) {
	t.Helper()
	if len(asked) < len(want) || !slices.Equal(asked[:len(want)], want) {
		t.Fatalf("%s asked %v, want it to start with %v", window, asked, want)
	}
}

func gtReviews(n int) string {
	return gtBase + "/pulls/" + strconv.Itoa(n) + "/reviews?limit=50&page=1"
}

func gtStatuses(n int) string {
	return gtBase + "/commits/abc" + strconv.Itoa(n) + "/status?limit=50&page=1"
}

func gtBranch(name string) Key { return Key{Repo: "own/demo", Branch: name} }

// gtTwoStub serves PR 2 on branch x and PR 3 on branch y, each approved with a green status.
// unmergeable makes PR 2 say it cannot merge, which costs a read of its own. pending gives PR 2
// someone else's pending review: counted in X-Total-Count and left out of the body, so the page
// length is read too.
func gtTwoStub(unmergeable, pending bool) *forgeStub {
	pull := func(n int, branch string, mergeable bool) string {
		return `{"id":` + strconv.Itoa(n) + `,"number":` + strconv.Itoa(n) + `,"state":"open","draft":false,"mergeable":` +
			strconv.FormatBool(mergeable) + `,"head":{"ref":"` + branch + `","sha":"abc` + strconv.Itoa(n) + `","repo":{"full_name":"own/demo"}}}`
	}
	s := &forgeStub{
		routes: map[string]string{
			gtList("1"):                `[` + pull(3, "y", true) + `,` + pull(2, "x", !unmergeable) + `]`,
			gtBase + "/pulls/2":        pull(2, "x", !unmergeable),
			"/sub/api/v1/settings/api": `{"max_response_items":50}`,
		},
		header: map[string]http.Header{},
	}
	for _, n := range []int{2, 3} {
		s.routes[gtReviews(n)] = `[{"id":1,"state":"APPROVED","user":{"id":7}}]`
		s.header[gtReviews(n)] = http.Header{"X-Total-Count": {"1"}}
		s.routes[gtStatuses(n)] = `{"statuses":[{"status":"success","context":"ci"}]}`
	}
	if pending {
		s.header[gtReviews(2)] = http.Header{"X-Total-Count": {"2"}}
	}
	return s
}

// The first window reads both PR bodies and the first PR's follow-ups; the next one starts with the
// PR that was cut off, and the one after that with the other again.
func TestForgeGiteaHeldFollowUpsGoFirst(t *testing.T) {
	stub := gtTwoStub(false, false)
	x, y := gtBranch("x"), gtBranch("y")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x, y}}
	wantCalls(t, "window 1", w.next(3), gtList("1"), gtReviews(2), gtStatuses(2))
	if p := w.pr(y); !p.ReviewUnread || !p.ChecksCount.ReadFailed {
		t.Fatalf("y = %+v, want the body with its follow-ups unread", p)
	}
	wantCalls(t, "window 2", w.next(3), gtList("1"), gtReviews(3), gtStatuses(3))
	if p := w.pr(y); p.ReviewDecision != "APPROVED" || p.ReviewUnread || p.Checks != "success" {
		t.Fatalf("y = %+v, want its reviews and statuses read", p)
	}
	wantCalls(t, "window 3", w.next(3), gtList("1"), gtReviews(2), gtStatuses(2))
}

// A PR cut between its two follow-ups goes first next time, the unread one first.
func TestForgeGiteaHeldStatusesAreReadFirst(t *testing.T) {
	stub := gtTwoStub(false, false)
	x, y := gtBranch("x"), gtBranch("y")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x, y}}
	wantCalls(t, "window 1", w.next(4), gtList("1"), gtReviews(2), gtStatuses(2), gtReviews(3))
	wantCalls(t, "window 2", w.next(4), gtList("1"), gtStatuses(3), gtReviews(3), gtReviews(2))
	if p := w.pr(y); p.Checks != "success" || p.ReviewDecision != "APPROVED" {
		t.Fatalf("y = %+v, want read whole", p)
	}
}

// With a pending review a PR costs one call more than the window holds: the follow-up cut off is
// the first one read next time, so both are reached in turn.
func TestForgeGiteaPendingReviewReachesBothFollowUps(t *testing.T) {
	stub := gtTwoStub(false, true)
	x := gtBranch("x")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x}}
	settings := "/sub/api/v1/settings/api"
	wantCalls(t, "window 1", w.next(3), gtList("1"), gtReviews(2), settings, gtStatuses(2))
	if p := w.pr(x); p.ReviewDecision != "APPROVED" || !p.ChecksCount.ReadFailed {
		t.Fatalf("x = %+v, want the reviews read and the statuses cut off", p)
	}
	wantCalls(t, "window 2", w.next(3), gtList("1"), gtStatuses(2), gtReviews(2), settings)
	if p := w.pr(x); p.Checks != "success" || !p.ReviewUnread {
		t.Fatalf("x = %+v, want the statuses read and the reviews cut off", p)
	}
	wantCalls(t, "window 3", w.next(3), gtList("1"), gtReviews(2), settings, gtStatuses(2))
}

// A watch's read that a hold fails stores nothing, so it leaves the order the refresh learned.
func TestForgeGiteaHeldFetchKeepsTheFollowUpOrder(t *testing.T) {
	stub := gtTwoStub(false, true)
	x := gtBranch("x")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x}}
	w.next(3)
	window := 3
	stub.mu.Lock()
	stub.budget, stub.asked = &window, nil
	stub.mu.Unlock()
	w.c.mu.Lock()
	w.c.holdUntil = time.Time{}
	w.c.mu.Unlock()
	if _, err := w.c.Fetch(t.Context(), []Key{{Repo: "own/demo", Number: 2}}); err == nil {
		t.Fatalf("the fetch was not held: %v", stub.asked)
	}
	wantCalls(t, "window 2", w.next(3), gtList("1"), gtStatuses(2))
}

// A PR too big for the window has its turn and yields: the other one is still read, and the big one
// comes back after it.
func TestForgeGiteaOversizedPRDoesNotStarveTheOther(t *testing.T) {
	stub := gtTwoStub(false, true)
	x, y := gtBranch("x"), gtBranch("y")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x, y}}
	wantCalls(t, "window 1", w.next(3), gtList("1"), gtReviews(2))
	wantCalls(t, "window 2", w.next(3), gtList("1"), gtReviews(3), gtStatuses(3))
	wantCalls(t, "window 3", w.next(3), gtList("1"), gtStatuses(2))
	if p := w.pr(x); p.Checks != "success" {
		t.Fatalf("x = %+v, want its statuses read", p)
	}
	wantCalls(t, "window 4", w.next(3), gtList("1"), gtReviews(3), gtStatuses(3))
}

// The first PR of a window has had its turn even when none of its follow-ups got through.
func TestForgeGiteaFirstPRYieldsWithNothingRead(t *testing.T) {
	stub := gtTwoStub(true, false)
	x, y := gtBranch("x"), gtBranch("y")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x, y}}
	wantCalls(t, "window 1", w.next(2), gtList("1"), gtBase+"/pulls/2", gtReviews(2))
	wantCalls(t, "window 2", w.next(2), gtList("1"), gtReviews(3))
	if p := w.pr(y); p.ReviewDecision != "APPROVED" {
		t.Fatalf("y = %+v, want its reviews read", p)
	}
}

func glMRPath(n int) string { return glBase + "/merge_requests/" + strconv.Itoa(n) }

func glJobs(n int) string {
	return glBase + "/pipelines/" + strconv.Itoa(60+n) + "/jobs?per_page=100&page=1"
}

// glOpenStub serves open MRs !5 and !6 with a green pipeline, and !7 as the branch feat.
func glOpenStub() *forgeStub {
	s := &forgeStub{routes: map[string]string{}}
	for _, n := range []int{5, 6, 7} {
		mr := `{"id":` + strconv.Itoa(900+n) + `,"iid":` + strconv.Itoa(n) + `,"project_id":1,"source_project_id":1,"state":"opened",
			"source_branch":"feat","sha":"abc` + strconv.Itoa(n) + `","head_pipeline":{"id":` + strconv.Itoa(60+n) + `,"status":"success"}}`
		s.routes[glMRPath(n)] = mr
		s.routes[glJobs(n)] = `[{"name":"test","status":"success"}]`
		if n == 7 {
			s.routes[glList("feat")] = `[` + mr + `]`
		}
	}
	return s
}

func glKey(n int) Key { return Key{Repo: "grp/sub/proj", Number: n} }

// An MR whose jobs a hold cut off behind another one goes first next time.
func TestForgeGitLabHeldJobsGoFirst(t *testing.T) {
	stub := glOpenStub()
	w := &heldWindows{t: t, c: newForgeCache(t, "gitlab", stub), stub: stub, keys: []Key{glKey(5), glKey(6)}}
	wantCalls(t, "window 1", w.next(3), glMRPath(5), glJobs(5), glMRPath(6), glJobs(6))
	wantCalls(t, "window 2", w.next(3), glMRPath(6), glJobs(6))
	if p := w.pr(glKey(6)); p.ChecksCount.ReadFailed || p.ChecksCount.Total != 1 {
		t.Fatalf("6 = %+v, want its jobs read", p)
	}
	wantCalls(t, "window 3", w.next(3), glMRPath(5), glJobs(5))
}

// A branch's MR whose three calls never fit the window yields to the others every time.
func TestForgeGitLabOversizedMRDoesNotStarveTheOther(t *testing.T) {
	stub := glOpenStub()
	branch := Key{Repo: "grp/sub/proj", Branch: "feat"}
	w := &heldWindows{t: t, c: newForgeCache(t, "gitlab", stub), stub: stub, keys: []Key{branch, glKey(6)}}
	for round := range 3 {
		wantCalls(t, "odd window "+strconv.Itoa(round), w.next(2), glList("feat"), glMRPath(7), glJobs(7))
		wantCalls(t, "even window "+strconv.Itoa(round), w.next(2), glMRPath(6), glJobs(6))
	}
}

// A kept place is given up once the key is read whole by a watch.
func TestForgeFetchGivesUpAKeptPlace(t *testing.T) {
	stub := glOpenStub()
	w := &heldWindows{t: t, c: newForgeCache(t, "gitlab", stub), stub: stub, keys: []Key{glKey(5), glKey(6)}}
	w.next(3)
	stub.mu.Lock()
	stub.budget = nil
	stub.mu.Unlock()
	w.c.mu.Lock()
	w.c.holdUntil = time.Time{}
	w.c.mu.Unlock()
	// Newer than the held refresh's answer, so the entry is not fresh for this read.
	if _, err := w.c.FetchSince(t.Context(), []Key{glKey(6)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, "window 2", w.next(3), glMRPath(5), glJobs(5))
}

// A kept place is given up when the key then fails, held refresh or not: kept, it would stay at the
// head of every refresh.
func TestForgeFailedKeyGivesUpItsPlace(t *testing.T) {
	for name, window := range map[string]int{"held": 2, "not held": 10} {
		t.Run(name, func(t *testing.T) {
			stub := glOpenStub()
			w := &heldWindows{t: t, c: newForgeCache(t, "gitlab", stub), stub: stub, keys: []Key{glKey(5), glKey(6)}}
			w.next(3)
			stub.codes = map[string]int{glMRPath(6): http.StatusForbidden}
			wantCalls(t, "window 2", w.next(window), glMRPath(6), glMRPath(5))
			stub.codes = nil
			wantCalls(t, "window 3", w.next(10), glMRPath(5), glJobs(5), glMRPath(6))
		})
	}
}
