package branchpr

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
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
	w.keeps(true) // neither of a PR's follow-ups read: the same one goes first again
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

// Several PRs cut at once take turns: one cut again stays ahead of one cut for the first time.
func TestForgeGiteaCutPRsTakeTurns(t *testing.T) {
	stub := gtTwoStub(false, false)
	stub.routes[gtList("1")] = strings.TrimSuffix(stub.routes[gtList("1")], "]") +
		`,{"id":4,"number":4,"state":"open","draft":false,"mergeable":true,"head":{"ref":"z","sha":"abc4","repo":{"full_name":"own/demo"}}}]`
	stub.routes[gtReviews(4)] = `[]`
	stub.routes[gtStatuses(4)] = `{"statuses":[{"status":"success","context":"ci"}]}`
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{gtBranch("x"), gtBranch("y"), gtBranch("z")}}
	w.keeps(true)
	for i, n := range []int{2, 3, 4, 2, 3, 4} {
		wantCalls(t, "window "+strconv.Itoa(i+1), w.next(3), gtList("1"), gtReviews(n), gtStatuses(n))
	}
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

// Windows whose sizes repeat still let every follow-up of every PR be read, again and again, with
// the random choice Cache.keepFront makes. pages is how many calls the statuses take; both fit a
// window of three when read first.
func TestForgeGiteaRepeatingWindowsReadEverything(t *testing.T) {
	for _, keys := range [][]Key{{gtBranch("x")}, {gtBranch("x"), gtBranch("y")}} {
		for _, pages := range []int{1, 2} {
			for _, sizes := range [][]int{{2, 3}, {2, 2, 3}, {3, 2, 2, 2}, {1, 1, 1, 3}} {
				t.Run(fmt.Sprint(len(keys), pages, sizes), func(t *testing.T) {
					stub := gtTwoStub(false, true)
					for _, n := range []int{2, 3} {
						if pages == 2 {
							p := gtBase + "/commits/abc" + strconv.Itoa(n) + "/status?limit=50&page="
							stub.header[p+"1"] = http.Header{"X-Total-Count": {"2"}}
							stub.routes[p+"2"] = `{"statuses":[{"status":"success","context":"b"}]}`
							stub.header[p+"2"] = http.Header{"X-Total-Count": {"2"}}
						}
					}
					w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: keys}
					rng := rand.New(rand.NewPCG(1, 2))
					w.c.keepFront = func() bool { return rng.IntN(2) == 0 }
					for half := range 2 {
						read := map[string]bool{}
						for i := range 40 * len(sizes) {
							w.next(sizes[i%len(sizes)])
							for _, k := range keys {
								if p := w.c.Peek([]Key{k})[k]; p != nil {
									read[k.Branch+" reviews"] = read[k.Branch+" reviews"] || !p.ReviewUnread
									whole := !p.ChecksCount.ReadFailed && p.ChecksCount.Total == pages
									read[k.Branch+" statuses"] = read[k.Branch+" statuses"] || whole
								}
							}
						}
						for _, k := range keys {
							if !read[k.Branch+" reviews"] || !read[k.Branch+" statuses"] {
								t.Fatalf("half %d: read %v", half, read)
							}
						}
					}
				})
			}
		}
	}
}

// A refresh that reads the PR whole and is not held starts its order over.
func TestForgeGiteaWholeRefreshResetsTheFollowUpOrder(t *testing.T) {
	stub := gtTwoStub(false, true)
	x := gtBranch("x")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x}}
	settings := "/sub/api/v1/settings/api"
	wantCalls(t, "window 1", w.next(3), gtList("1"), gtReviews(2), settings, gtStatuses(2))
	wantCalls(t, "window 2", w.next(10), gtList("1"), gtStatuses(2), gtReviews(2), settings)
	wantCalls(t, "window 3", w.next(3), gtList("1"), gtReviews(2), settings, gtStatuses(2))
}

// A follow-up cut although it went first keeps the front or yields it, as Cache.keepFront says.
func TestForgeGiteaOversizedFollowUpYields(t *testing.T) {
	stub := gtTwoStub(false, false)
	// The statuses take four pages, the reviews one call.
	for page := 1; page <= 4; page++ {
		p := gtBase + "/commits/abc2/status?limit=50&page=" + strconv.Itoa(page)
		stub.routes[p] = `{"statuses":[{"status":"success","context":"ci` + strconv.Itoa(page) + `"}]}`
		stub.header[p] = http.Header{"X-Total-Count": {"4"}}
	}
	x := gtBranch("x")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x}}
	// In turn: window 1's key at the head, window 2's statuses (keep), its key, window 3's
	// statuses (yield).
	w.scripted(false, true, false, false)
	wantCalls(t, "window 1", w.next(3), gtList("1"), gtReviews(2), gtStatuses(2))
	wantCalls(t, "window 2", w.next(3), gtList("1"), gtStatuses(2))
	wantCalls(t, "window 3", w.next(3), gtList("1"), gtStatuses(2))
	wantCalls(t, "window 4", w.next(3), gtList("1"), gtReviews(2), gtStatuses(2))
	if p := w.pr(x); p.ReviewUnread {
		t.Fatalf("x = %+v, want its reviews read", p)
	}
}

// Only a refresh moves the follow-up order: a watch's read that succeeds leaves it too.
func TestForgeGiteaFetchLeavesTheFollowUpOrder(t *testing.T) {
	stub := gtTwoStub(false, true)
	x := gtBranch("x")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x}}
	w.next(3)
	stub.mu.Lock()
	stub.budget = nil
	stub.mu.Unlock()
	w.c.mu.Lock()
	w.c.holdUntil = time.Time{}
	w.c.mu.Unlock()
	if _, err := w.c.Fetch(t.Context(), []Key{{Repo: "own/demo", Number: 2}}); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, "window 2", w.next(3), gtList("1"), gtStatuses(2))
}

// A limit on the statuses alone, the rest answering: the statuses that go first are cut at their
// own first call, and yield the front to the reviews again.
func TestForgeGiteaLimitedStatusesDoNotHideTheReviews(t *testing.T) {
	stub := gtTwoStub(false, false)
	stub.codes = map[string]int{gtStatuses(2): http.StatusTooManyRequests}
	x := gtBranch("x")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x}}
	wantCalls(t, "window 1", w.next(10), gtList("1"), gtReviews(2), gtStatuses(2))
	wantCalls(t, "window 2", w.next(10), gtList("1"), gtStatuses(2))
	wantCalls(t, "window 3", w.next(10), gtList("1"), gtReviews(2), gtStatuses(2))
	if p := w.pr(x); p.ReviewUnread || p.ReviewDecision != "APPROVED" {
		t.Fatalf("x = %+v, want its reviews read", p)
	}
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

// The same when the failed read had read this PR whole and lost a later key.
func TestForgeGiteaHeldFetchOfTwoKeepsTheFollowUpOrder(t *testing.T) {
	stub := gtTwoStub(false, true)
	x := gtBranch("x")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x}}
	w.next(3)
	window := 4
	stub.mu.Lock()
	stub.budget, stub.asked = &window, nil
	stub.mu.Unlock()
	w.c.mu.Lock()
	w.c.holdUntil = time.Time{}
	w.c.mu.Unlock()
	keys := []Key{{Repo: "own/demo", Number: 2}, {Repo: "own/other", Number: 1}}
	if _, err := w.c.Fetch(t.Context(), keys); err == nil {
		t.Fatalf("the fetch was not held: %v", stub.asked)
	}
	wantCalls(t, "window 2", w.next(3), gtList("1"), gtStatuses(2))
}

// keeps fixes the answer of Cache.keepFront.
func (w *heldWindows) keeps(v bool) { w.c.keepFront = func() bool { return v } }

// scripted answers Cache.keepFront from vals, then false.
func (w *heldWindows) scripted(vals ...bool) {
	w.c.keepFront = func() bool {
		if len(vals) == 0 {
			return false
		}
		v := vals[0]
		vals = vals[1:]
		return v
	}
}

// heads runs n windows and names, for each, which of the two keys was read first after the list.
func (w *heldWindows) heads(n, window int, names map[string]string) string {
	w.t.Helper()
	var out strings.Builder
	for range n {
		asked := w.next(window)
		name := "?"
		for part, v := range names {
			if strings.Contains(strings.Join(asked[:2], " "), part) {
				name = v
			}
		}
		out.WriteString(name)
	}
	return out.String()
}

// A PR too big for the window yields the front or keeps it, as Cache.keepFront says: whenever it
// yields, the other one is read.
func TestForgeGiteaOversizedPRDoesNotStarveTheOther(t *testing.T) {
	for keep, want := range map[bool]string{false: "xyxyxyxy", true: "xxxxxxxx"} {
		stub := gtTwoStub(false, true)
		w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{gtBranch("x"), gtBranch("y")}}
		w.keeps(keep)
		names := map[string]string{"/pulls/2/": "x", "abc2": "x", "/pulls/3/": "y", "abc3": "y"}
		if got := w.heads(8, 3, names); got != want {
			t.Fatalf("keep %v: heads = %s, want %s", keep, got, want)
		}
	}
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

// A key behind another repository's closed PR starts with the window part spent, so a cut leaves
// it its place.
func TestForgeGiteaKeyBehindAnotherRepositoryGoesFirst(t *testing.T) {
	stub := gtTwoStub(false, false)
	other := "/sub/api/v1/repos/own/other/pulls/1"
	stub.routes[other] = `{"id":1,"number":1,"state":"closed","merged":false,"head":{"ref":"z","sha":"","repo":{"full_name":"own/other"}}}`
	a, b := Key{Repo: "own/other", Number: 1}, Key{Repo: "own/demo", Number: 2}
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{a, b}}
	wantCalls(t, "window 1", w.next(3), other, gtBase+"/pulls/2", gtReviews(2), gtStatuses(2))
	wantCalls(t, "window 2", w.next(3), gtBase+"/pulls/2", gtStatuses(2), gtReviews(2), other)
	if p := w.pr(b); p.Checks != "success" || p.ReviewUnread {
		t.Fatalf("b = %+v, want read whole", p)
	}
}

// gtNumbered serves PR n of own/demo by its number only, approved with a green status.
func gtNumbered(stub *forgeStub, n int) Key {
	i := strconv.Itoa(n)
	stub.routes[gtBase+"/pulls/"+i] = `{"id":` + i + `,"number":` + i + `,"state":"open","draft":false,"mergeable":true,` +
		`"head":{"ref":"n` + i + `","sha":"abc` + i + `","repo":{"full_name":"own/demo"}}}`
	stub.routes[gtReviews(n)] = `[{"id":1,"state":"APPROVED","user":{"id":7}}]`
	stub.header[gtReviews(n)] = http.Header{"X-Total-Count": {"1"}}
	stub.routes[gtStatuses(n)] = `{"statuses":[{"status":"success","context":"ci"}]}`
	return Key{Repo: "own/demo", Number: n}
}

// The branch list is read at the place of the first branch in the refresh order, not after every
// PR asked by number: a window no larger than their number still reaches a branch that is due.
func TestForgeGiteaBranchListTakesItsPlaceAmongNumbers(t *testing.T) {
	stub := gtTwoStub(false, false)
	y := gtBranch("y")
	keys := []Key{y, gtNumbered(stub, 2), gtNumbered(stub, 5), gtNumbered(stub, 6)}
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: keys}
	wantCalls(t, "window 1", w.next(2), gtList("1"), gtBase+"/pulls/2")
	if p := w.pr(y); p.Number != 3 {
		t.Fatalf("y = %+v, want PR 3 from the list", p)
	}
}

// With the list in the middle of the order, every key is reached in turn although no window holds
// the bodies of all the numbers.
func TestForgeGiteaBranchListAndNumbersTakeTurns(t *testing.T) {
	stub := gtTwoStub(false, false)
	y := gtBranch("y")
	keys := []Key{gtNumbered(stub, 2), y, gtNumbered(stub, 5), gtNumbered(stub, 6)}
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: keys}
	w.keeps(false)
	wantCalls(t, "window 1", w.next(2), gtBase+"/pulls/2", gtList("1"))
	// The two keys the first window never reached go first.
	wantCalls(t, "window 2", w.next(2), gtBase+"/pulls/5", gtBase+"/pulls/6")
	for _, k := range keys {
		if w.c.Peek([]Key{k})[k] == nil {
			t.Fatalf("%v: no answer after the %d keys were each read", k, len(keys))
		}
	}
}

// A refresh that a hold cut does not apply its follow-up order to a PR that a newer read answered
// while it ran.
func TestForgeGiteaHeldRefreshSkipsTheOrderOfANewerRead(t *testing.T) {
	stub := gtTwoStub(false, true)
	x := gtBranch("x")
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x}}
	settings := "/sub/api/v1/settings/api"
	fetch := w.c.fetch
	w.c.fetch = func(ctx context.Context, token string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		got, failed, wait, err := fetch(ctx, token, keys)
		// A watch reads PR 2 by its number and stores it after this call was sent.
		time.Sleep(time.Millisecond)
		number := Key{Repo: "own/demo", Number: 2}
		w.c.mu.Lock()
		w.c.entries[number] = &entry{asked: time.Now()}
		w.c.storeLocked(number, w.c.entries[number], &PR{Number: 2, State: "open"}, time.Now())
		w.c.mu.Unlock()
		return got, failed, wait, err
	}
	// The statuses are cut: without the newer read the next window would start with them.
	wantCalls(t, "window 1", w.next(3), gtList("1"), gtReviews(2), settings, gtStatuses(2))
	w.c.fetch = fetch
	wantCalls(t, "window 2", w.next(3), gtList("1"), gtReviews(2))
}

// A PR left statuses-first stays so while the hold is already on, even when its body has no head SHA
// and the statuses send nothing.
func TestForgeGiteaHeldBeforeThePRKeepsTheOrder(t *testing.T) {
	f := &forge{statusesFirst: map[string]bool{"own/demo#3": true}, keepFront: func() bool { return false }}
	r := &forgeRun{f: f, held: errForgeHeld, failed: map[Key]bool{}}
	p := &gtPull{Number: 3, State: "open"}
	r.giteaFollowUps("own/demo", p, &PR{Number: 3})
	r.keepOrder(nil)
	if !f.statusesFirst["own/demo#3"] {
		t.Fatal("the order went back to the default with no read of the PR at all")
	}
}

// gtOtherPull is a PR of own/demo on branch ref that no key asks about.
func gtOtherPull(n int, ref string) string {
	i := strconv.Itoa(n)
	return `{"id":` + i + `,"number":` + i + `,"state":"open","draft":false,"mergeable":true,` +
		`"head":{"ref":"` + ref + `","sha":"abc` + i + `","repo":{"full_name":"own/demo"}}}`
}

// A branch list too long for the window (its second page is always refused) does not keep the keys
// behind it from being read: cut after a page got through, it yields the front like a cut key.
func TestForgeGiteaBranchListTooLongForTheWindowYields(t *testing.T) {
	newStub := func() (*forgeStub, []Key) {
		stub := gtTwoStub(false, false)
		stub.routes[gtList("1")] = `[` + gtOtherPull(9, "o") + `]`
		stub.header[gtList("1")] = http.Header{"X-Total-Count": {"2"}}
		stub.routes[gtList("2")] = `[` + gtOtherPull(2, "x") + `]`
		return stub, []Key{gtBranch("x"), gtNumbered(stub, 5)}
	}
	t.Run("yields", func(t *testing.T) {
		stub, keys := newStub()
		w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: keys}
		w.keeps(false)
		wantCalls(t, "window 1", w.next(1), gtList("1"), gtList("2"))
		wantCalls(t, "window 2", w.next(1), gtBase+"/pulls/5")
		if p := w.pr(keys[1]); p.Number != 5 {
			t.Fatalf("#5 = %+v, want its body read", p)
		}
	})
	t.Run("random", func(t *testing.T) {
		stub, keys := newStub()
		w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: keys}
		rng := rand.New(rand.NewPCG(3, 4))
		w.c.keepFront = func() bool { return rng.IntN(2) == 0 }
		read := 0
		for range 20 {
			if slices.Contains(w.next(1), gtBase+"/pulls/5") {
				read++
			}
		}
		if read == 0 {
			t.Fatal("#5 was never read behind a list that never fits")
		}
	})
	// The first page itself refused is a list that was sent and cut too.
	t.Run("first page refused", func(t *testing.T) {
		stub, keys := newStub()
		stub.codes = map[string]int{gtList("1"): http.StatusTooManyRequests}
		w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: keys}
		w.keeps(false)
		wantCalls(t, "window 1", w.next(10), gtList("1"))
		wantCalls(t, "window 2", w.next(10), gtBase+"/pulls/5")
	})
	// A list that the hold kept from being sent at all keeps the branch where it was.
	t.Run("not sent", func(t *testing.T) {
		stub, keys := newStub()
		x := keys[0]
		w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{keys[1], gtNumbered(stub, 6), x}}
		w.keeps(false)
		if asked := w.next(1); !slices.Equal(asked, []string{gtBase + "/pulls/5", gtBase + "/pulls/6"}) {
			t.Fatalf("window 1 asked %v, want the two bodies and no list", asked)
		}
		w.c.mu.Lock()
		defer w.c.mu.Unlock()
		if e := w.c.entries[x]; !e.tried.IsZero() || !e.place.IsZero() {
			t.Fatalf("x = %+v, want it left as it was", e)
		}
	})
}

// A PR read by its own GET and again by the list, with the same commits, costs one GET whichever
// came first: the merge check the first one started is not started again.
func TestForgeGiteaOwnGetAndListReadOnePRWithOneGet(t *testing.T) {
	x, n := gtBranch("x"), Key{Repo: "own/demo", Number: 2}
	for name, keys := range map[string][]Key{"number first": {n, x}, "branch first": {x, n}} {
		t.Run(name, func(t *testing.T) {
			stub := gtTwoStub(true, false) // PR 2 says it cannot merge
			w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: keys}
			asked := w.next(4)
			own := gtBase + "/pulls/2"
			want := []string{own, gtList("1"), gtReviews(2), gtStatuses(2)}
			if keys[0] == x {
				want[0], want[1] = want[1], want[0]
			}
			if !slices.Equal(asked, want) {
				t.Fatalf("asked %v, want %v: one GET of the PR, the list and both follow-ups", asked, want)
			}
			for _, k := range keys {
				if p := w.pr(k); p.ReviewUnread || p.Checks != "success" {
					t.Fatalf("%v = %+v, want read whole", k, p)
				}
			}
		})
	}
}

// A PR whose own GET said it can merge keeps that when the list, read later, still says false: the
// list's false may be a check not yet run, and no GET is spent to ask again.
func TestForgeGiteaOwnGetTrueStandsOverALaterListFalse(t *testing.T) {
	stub := gtTwoStub(false, false)
	stub.routes[gtList("1")] = `[` + gtOtherPull(3, "y") + `,` +
		strings.Replace(gtOtherPull(2, "x"), `"mergeable":true`, `"mergeable":false`, 1) + `]`
	x, n := gtBranch("x"), Key{Repo: "own/demo", Number: 2}
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{n, x}}
	// Twice: a false that two reads agree on is taken as a conflict.
	for window := 1; window <= 2; window++ {
		asked := w.next(4)
		want := []string{gtBase + "/pulls/2", gtList("1"), gtReviews(2), gtStatuses(2)}
		if !slices.Equal(asked, want) {
			t.Fatalf("window %d asked %v, want %v", window, asked, want)
		}
		for _, k := range []Key{n, x} {
			if p := w.pr(k); p.Mergeable != "MERGEABLE" || p.Conflict {
				t.Fatalf("window %d: %v = %+v, want MERGEABLE", window, k, p)
			}
		}
	}
}

// Two bodies of one PR, by its branch and by its number: the later read answers both keys.
func TestForgeGiteaTheLaterBodyOfAPRAnswersBothKeys(t *testing.T) {
	stub := gtTwoStub(false, false)
	// The PR is merged between the list and its own GET.
	stub.onAsk = map[string]func(){gtList("1"): func() {
		stub.routes[gtBase+"/pulls/2"] = `{"id":2,"number":2,"state":"closed","merged":true,` +
			`"head":{"ref":"x","sha":"abc2","repo":{"full_name":"own/demo"}}}`
	}}
	x, n := gtBranch("x"), Key{Repo: "own/demo", Number: 2}
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x, n}}
	w.next(20)
	for _, k := range []Key{x, n} {
		if p := w.pr(k); p.State != "merged" {
			t.Fatalf("%v = %+v, want the later read, merged", k, p)
		}
	}
}

// The order a refresh learned stands when its answer for the PR was kept by a sibling key, although
// a newer read of the refreshed key itself stored another answer.
func TestForgeGiteaHeldRefreshKeepsTheOrderWhenASiblingHoldsTheAnswer(t *testing.T) {
	stub := gtTwoStub(false, false)
	x, number := gtBranch("x"), Key{Repo: "own/demo", Number: 2}
	w := &heldWindows{t: t, c: newForgeCache(t, "gitea", stub), stub: stub, keys: []Key{x}}
	w.c.mu.Lock()
	// Asked later than any window of the test, so the cache does not forget it.
	w.c.entries[number] = &entry{asked: time.Now().Add(100 * time.Hour)}
	w.c.mu.Unlock()
	fetch := w.c.fetch
	w.c.fetch = func(ctx context.Context, token string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		got, failed, wait, err := fetch(ctx, token, keys)
		// A direct read of the branch, sent after this call, finds no PR.
		time.Sleep(time.Millisecond)
		w.c.mu.Lock()
		w.c.storeLocked(x, w.c.entries[x], nil, time.Now())
		w.c.mu.Unlock()
		return got, failed, wait, err
	}
	wantCalls(t, "window 1", w.next(2), gtList("1"), gtReviews(2), gtStatuses(2))
	w.c.fetch = fetch
	w.c.mu.Lock()
	handed := w.c.entries[number].pr
	w.c.mu.Unlock()
	if handed == nil || handed.Number != 2 {
		t.Fatalf("#2 = %+v, want the refresh's answer handed to it", handed)
	}
	wantCalls(t, "window 2", w.next(2), gtList("1"), gtStatuses(2))
}

func glMRPath(n int) string { return glBase + "/merge_requests/" + strconv.Itoa(n) }

func glJobs(n int) string {
	return glBase + "/pipelines/" + strconv.Itoa(60+n) + "/jobs?per_page=100&page=1"
}

// glOpenStub serves open MRs !5 and !6 with a green pipeline, and !7 as the branch feat.
func glOpenStub() *forgeStub {
	s := &forgeStub{routes: map[string]string{glBase: `{"default_branch":"main"}`}}
	for _, n := range []int{5, 6, 7} {
		mr := `{"id":` + strconv.Itoa(900+n) + `,"iid":` + strconv.Itoa(n) + `,"project_id":1,"source_project_id":1,"state":"opened",
			"source_branch":"feat","sha":"abc` + strconv.Itoa(n) + `","reviewers":[],"head_pipeline":{"id":` + strconv.Itoa(60+n) + `,"status":"success"}}`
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

// The head is the refresh's, not the batch's: a key cut in a later batch goes first next time.
func TestForgeGitLabKeyCutInALaterBatchGoesFirst(t *testing.T) {
	stub := glOpenStub()
	w := &heldWindows{t: t, c: newForgeCache(t, "gitlab", stub), stub: stub, keys: []Key{glKey(5), glKey(6)}}
	w.c.batch = 1
	wantCalls(t, "window 1", w.next(3), glMRPath(5), glJobs(5), glMRPath(6), glJobs(6))
	wantCalls(t, "window 2", w.next(3), glMRPath(6), glJobs(6))
}

// A key the hold kept from being read at all still goes before the ones it cut short.
func TestForgeUnreachedKeyGoesBeforeACutOne(t *testing.T) {
	stub := glOpenStub()
	w := &heldWindows{t: t, c: newForgeCache(t, "gitlab", stub), stub: stub, keys: []Key{glKey(5), glKey(6), glKey(7)}}
	wantCalls(t, "window 1", w.next(10), glMRPath(5), glJobs(5), glMRPath(6), glJobs(6), glMRPath(7), glJobs(7))
	// !7 is not reached, !6 is cut: !7 keeps its older turn and goes first.
	wantCalls(t, "window 2", w.next(3), glMRPath(5), glJobs(5), glMRPath(6), glJobs(6))
	wantCalls(t, "window 3", w.next(10), glMRPath(7), glJobs(7), glMRPath(6), glJobs(6), glMRPath(5))
}

// A cut key whose PR a newer read answered meanwhile keeps no place.
func TestForgeNewerReadLeavesNoPlace(t *testing.T) {
	c := newForgeCache(t, "gitlab", &forgeStub{})
	head, branch, number := glKey(5), Key{Repo: "grp/sub/proj", Branch: "feat"}, glKey(7)
	c.fetch = func(context.Context, string, []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		time.Sleep(time.Millisecond)
		c.mu.Lock()
		c.entries[number] = &entry{asked: time.Now()}
		c.storeLocked(number, c.entries[number], &PR{Number: 7, State: "open"}, time.Now())
		c.mu.Unlock()
		done := map[Key]bool{head: true, branch: true}
		return map[Key]*PR{branch: {Number: 7, State: "open"}}, nil, time.Minute,
			&partialHold{err: errForgeHeld, done: done, cut: done}
	}
	c.Lookup([]Key{head, branch}, time.Now())
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[branch]; !e.place.IsZero() {
		t.Fatalf("place = %v, want none", e.place)
	}
}

// A limit that runs out before the reviewers leaves what was read: the checks, and no answer on a
// request.
func TestForgeGitLabHeldReviewersKeepTheChecks(t *testing.T) {
	stub := glOpenStub()
	stub.routes[glMRPath(5)] = `{"id":905,"iid":5,"project_id":1,"source_project_id":1,"state":"opened","sha":"abc5",
		"detailed_merge_status":"mergeable","reviewers":[{"id":1}],"head_pipeline":{"id":65,"status":"success"}}`
	w := &heldWindows{t: t, c: newForgeCache(t, "gitlab", stub), stub: stub, keys: []Key{glKey(5)}}
	wantCalls(t, "window 1", w.next(2), glMRPath(5), glJobs(5), glReviewers(5, 1))
	if p := w.pr(glKey(5)); p.Checks != "success" || !p.ReviewUnread || p.Ready() {
		t.Fatalf("5 = %+v, want its checks, the reviews unread and not ready", p)
	}
}

// A branch's MR whose three calls never fit the window keeps the front or yields it in the same way.
func TestForgeGitLabOversizedMRDoesNotStarveTheOther(t *testing.T) {
	// A key never read at all still goes ahead of one that keeps the front.
	for keep, want := range map[bool]string{false: "f6f6f6f6", true: "f6ffffff"} {
		stub := glOpenStub()
		branch := Key{Repo: "grp/sub/proj", Branch: "feat"}
		w := &heldWindows{t: t, c: newForgeCache(t, "gitlab", stub), stub: stub, keys: []Key{branch, glKey(6)}}
		w.keeps(keep)
		names := map[string]string{"source_branch=feat": "f", "/merge_requests/6": "6"}
		if got := w.heads(8, 2, names); got != want {
			t.Fatalf("keep %v: heads = %s, want %s", keep, got, want)
		}
	}
}

// A branch whose list is answered and whose project read is not, in a window of one call, keeps the
// front or yields it like any key that does not fit: it must not head every refresh.
func TestForgeGitLabCutProjectReadDoesNotStarveTheOther(t *testing.T) {
	for name, code := range map[string]int{"default branch": 0, "merge requests off": http.StatusForbidden} {
		t.Run(name, func(t *testing.T) {
			stub := glOpenStub()
			if code != 0 {
				stub.codes = map[string]int{glList("feat"): code}
			}
			branch := Key{Repo: "grp/sub/proj", Branch: "feat"}
			w := &heldWindows{t: t, c: newForgeCache(t, "gitlab", stub), stub: stub, keys: []Key{branch, glKey(6)}}
			w.keeps(false)
			names := map[string]string{"source_branch=feat": "f", "/merge_requests/6": "6"}
			if got := w.heads(6, 1, names); !strings.Contains(got, "f") || !strings.Contains(got, "6") {
				t.Fatalf("heads = %s, want both keys to get a turn", got)
			}
		})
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
