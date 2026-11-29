package main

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

// #5503: the Agent's watch source posts its reads of a watched PR, and the CP writes them into the
// member's cached rail rows of it with the panel's live-read rules.

func (f *wiFixture) postReads(mv store.MembershipView, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/internal/watch-reads", strings.NewReader(body))
	if token == "" {
		token = f.token(mv)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func (f *wiFixture) seedPR(mv store.MembershipView, key string, readAt time.Time, checks, mergeable, head string) {
	f.t.Helper()
	w := store.WorkItem{ID: store.NewID(), MembershipID: mv.MembershipID, QueryID: "q1", Provider: "github", Kind: "pr", Key: key,
		Title: "listed", State: "open", Labels: "needs-live-run", Checks: checks, Mergeable: mergeable, CIHead: head,
		FetchedAt: "2026-11-29T07:00:00Z", ReadAt: readAt}
	if err := f.st.ReplaceWorkItems(context.Background(), mv.MembershipID, []string{"q1"}, []store.WorkItem{w}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *wiFixture) row(mv store.MembershipView, key string) store.WorkItem {
	f.t.Helper()
	items, err := f.st.ListWorkItems(context.Background(), mv.MembershipID)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, it := range items {
		if it.Key == key {
			return it
		}
	}
	f.t.Fatalf("no row %s", key)
	return store.WorkItem{}
}

const watchReadPassed = `{"reads":[{"subject":"github:acme/web#7","title":"watched","state":"open","merge":"mergeable",
	"checks":{"state":"passed","total":3},"head":"ABCDEF1234567890","age_ms":200}]}`

func TestWatchReadsWriteTheMembersCachedRows(t *testing.T) {
	f := newWIFixture(t, "")
	a := f.member("t1", "a@t1.example", "running")
	b := f.member("t1", "b@t1.example", "running")
	old := f.now.Add(-time.Minute)
	f.seedPR(a, "Acme/Web#7", old, `{"state":"pending","total":3,"failed":0,"pending":2}`, "unknown", "0000000")
	f.seedPR(b, "Acme/Web#7", old, `{"state":"pending","total":3,"failed":0,"pending":2}`, "unknown", "0000000")

	w := f.postReads(a, "", watchReadPassed)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	got := f.row(a, "Acme/Web#7")
	if got.Title != "watched" || got.Checks != `{"state":"success","total":3,"failed":0,"pending":0}` || got.Mergeable != "clean" ||
		got.Labels != "needs-live-run" || got.ChecksHead != "abcdef123456" || got.State != "open" {
		t.Errorf("row = %+v, want the watch's view, the list's labels and head 12 lower-case chars", got)
	}
	if want := store.LiveTS(f.now.Add(-200*time.Millisecond - 5*time.Second)); got.ChecksAt != want {
		t.Errorf("checks_at = %s, want the CP's now minus the read's age and the transit margin %s", got.ChecksAt, want)
	}
	if other := f.row(b, "Acme/Web#7"); other.Title != "listed" {
		t.Errorf("another member's row was written: %+v", other)
	}
	// A pull request nobody cached is not added.
	w = f.postReads(a, "", strings.Replace(watchReadPassed, "acme/web#7", "acme/web#99", 1))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"accepted":0`) {
		t.Errorf("a read that changed no row was acknowledged as applied: %s", w.Body.String())
	}
	items, _ := f.st.ListWorkItems(context.Background(), a.MembershipID)
	if len(items) != 1 {
		t.Errorf("a read of an uncached pull request added a row: %d rows", len(items))
	}
}

// An age that is huge, or whose multiplication into a Duration would wrap to a negative one, must
// not become a stamp in the future: it is skipped (and answered as nothing applied), never written.
func TestWatchReadAgeCannotOverflowIntoTheFuture(t *testing.T) {
	f := newWIFixture(t, "")
	a := f.member("t1", "a@t1.example", "running")
	f.seedPR(a, "acme/web#7", f.now.Add(-time.Minute), `{"state":"pending","total":3,"failed":0,"pending":2}`, "unknown", "")
	read := func(age string) *httptest.ResponseRecorder {
		return f.postReads(a, "", strings.Replace(watchReadPassed, `"age_ms":200`, `"age_ms":`+age, 1))
	}
	if w := read("-1"); w.Code != http.StatusBadRequest {
		t.Errorf("a negative age got %d", w.Code)
	}
	for _, age := range []string{"600001", "9223372036855", "9223372036854775807"} {
		if w := read(age); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"accepted":0`) {
			t.Errorf("age %s: %d %s, want it skipped", age, w.Code, w.Body.String())
		}
		if got := f.row(a, "acme/web#7"); got.Title != "listed" {
			t.Fatalf("age %s wrote a row: %+v", age, got)
		}
	}
	if w := read("600000"); !strings.Contains(w.Body.String(), `"accepted":1`) {
		t.Errorf("the largest allowed age: %d %s", w.Code, w.Body.String())
	}
}

// A read posted late (its request waited) is stamped conservatively: a refresh of the newer head
// that began after the read, while the request was in flight, still outranks it.
func TestWatchReadOfAnOlderHeadDelayedBehindARefreshIsSuppressed(t *testing.T) {
	f := newWIFixture(t, "")
	a := f.member("t1", "a@t1.example", "running")
	const ciB = `{"state":"pending","total":4,"failed":0,"pending":2}`
	// A refresh read head B three seconds ago.
	f.seedPR(a, "acme/web#7", f.now.Add(-3*time.Second), ciB, "unknown", "bbbbbbbbbbbb")
	// The watch read head A one second before its request left, and the request took a while.
	body := strings.Replace(strings.Replace(watchReadPassed, `"age_ms":200`, `"age_ms":1000`, 1), "ABCDEF1234567890", "AAAAAAAAAAAA", 1)
	f.postReads(a, "", body)
	if got := f.row(a, "acme/web#7"); got.Checks != ciB || got.ChecksHead != "bbbbbbbbbbbb" {
		t.Errorf("a delayed read of head A rolled head B's CI back: %+v", got)
	}
}

func TestWatchReadsAreValidatedWholeAndCostOneTokenEach(t *testing.T) {
	f := newWIFixture(t, "")
	a := f.member("t1", "a@t1.example", "running")
	f.seedPR(a, "acme/web#7", f.now.Add(-time.Minute), "", "unknown", "")
	one := strings.TrimSuffix(strings.TrimPrefix(watchReadPassed, `{"reads":[`), `]}`)
	// The second read is bad: the first is not written either.
	bad := `{"reads":[` + one + `,` + strings.Replace(one, `"open"`, `"gone"`, 1) + `]}`
	if w := f.postReads(a, "", bad); w.Code != http.StatusBadRequest {
		t.Fatalf("status %d", w.Code)
	}
	if got := f.row(a, "acme/web#7"); got.Title != "listed" {
		t.Errorf("a request with a bad read was half applied: %+v", got)
	}
	// Anything after the JSON value is refused.
	if w := f.postReads(a, "", watchReadPassed+` {"reads":[]}`); w.Code != http.StatusBadRequest {
		t.Errorf("trailing JSON got %d", w.Code)
	}
	// Twenty reads cost twenty tokens: the burst of 40 is gone after two such requests.
	twenty := `{"reads":[` + strings.TrimSuffix(strings.Repeat(one+",", 20), ",") + `]}`
	codes := []int{}
	for i := 0; i < 3; i++ {
		codes = append(codes, f.postReads(a, "", twenty).Code)
	}
	if codes[0] != http.StatusOK || codes[1] != http.StatusOK || codes[2] != http.StatusTooManyRequests {
		t.Errorf("codes = %v, want 200 200 429", codes)
	}
}

func TestWatchReadOlderThanTheRowChangesNothing(t *testing.T) {
	f := newWIFixture(t, "")
	a := f.member("t1", "a@t1.example", "running")
	f.seedPR(a, "acme/web#7", f.now.Add(-time.Second), `{"state":"pending","total":3,"failed":0,"pending":2}`, "unknown", "")
	// Read two seconds ago, the row's list read was one second ago.
	f.postReads(a, "", strings.Replace(watchReadPassed, `"age_ms":200`, `"age_ms":2000`, 1))
	if got := f.row(a, "acme/web#7"); got.Title != "listed" {
		t.Errorf("an older read rolled a newer row back: %+v", got)
	}
}

func TestLiveOfWatchRead(t *testing.T) {
	read := func(mod func(*watchingress.PRRead)) watchingress.PRRead {
		r := watchingress.PRRead{}
		r.Title, r.State, r.Merge, r.Head = "t", "open", "mergeable", "abc"
		r.Checks.State, r.Checks.Total = "passed", 3
		mod(&r)
		return r
	}
	const passed = `{"state":"success","total":3,"failed":0,"pending":0}`
	for name, tc := range map[string]struct {
		r                                    watchingress.PRRead
		state, checks, mergeable             string
		keepChecks, keepMergeable, keepLabel bool
	}{
		"whole":   {read(func(*watchingress.PRRead) {}), "open", passed, "clean", false, false, true},
		"draft":   {read(func(r *watchingress.PRRead) { r.State = "draft" }), "in_progress", passed, "clean", false, false, true},
		"running": {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Pending = "running", 2 }), "open", `{"state":"pending","total":3,"failed":0,"pending":2}`, "clean", false, false, true},
		"no CI":   {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Total = "", 0 }), "open", "", "clean", false, false, true},
		"partial": {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Partial = "partial", true }), "open", "", "clean", true, false, true},
		"partial but red": {read(func(r *watchingress.PRRead) {
			r.Checks.State, r.Checks.Partial, r.Checks.Failed, r.Checks.Observed = "failed", true, 1, 2
		}),
			"open", `{"state":"failure","total":2,"failed":1,"pending":0}`, "clean", false, false, true},
		"stale": {read(func(r *watchingress.PRRead) { r.Stale = true }), "open", "", "", true, true, true},
		// The watch bar says "running" while a check has already failed; the rail says failure.
		"failed and running": {read(func(r *watchingress.PRRead) {
			r.Checks.State, r.Checks.Pending, r.Checks.Failed = "running", 1, 1
		}), "open", `{"state":"failure","total":3,"failed":1,"pending":1}`, "clean", false, false, true},
		"partial red with pending, observed counts": {read(func(r *watchingress.PRRead) {
			r.Checks.State, r.Checks.Partial, r.Checks.Pending, r.Checks.Failed, r.Checks.Total, r.Checks.Observed = "running", true, 1, 1, 150, 2
		}), "open", `{"state":"failure","total":2,"failed":1,"pending":1}`, "clean", false, false, true},
		"unverified": {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Total, r.Checks.Unverified = "", 0, true }), "open", "", "clean", true, false, true},
		"unverified but red": {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Failed, r.Checks.Unverified = "failed", 1, true }),
			"open", `{"state":"failure","total":1,"failed":1,"pending":0}`, "clean", false, false, true},
		"mergeability not read": {read(func(r *watchingress.PRRead) { r.Merge, r.MergeUnread = "unknown", true }), "open", passed, "", false, true, true},
		"computing":             {read(func(r *watchingress.PRRead) { r.Merge = "unknown" }), "open", passed, "unknown", false, false, true},
		"conflict":              {read(func(r *watchingress.PRRead) { r.Merge = "conflict" }), "open", passed, "conflict", false, false, true},
		"merged":                {read(func(r *watchingress.PRRead) { r.State, r.Merge, r.Head = "merged", "", "" }), "done", "", "", false, false, true},
		"closed":                {read(func(r *watchingress.PRRead) { r.State = "closed" }), "done", "", "", false, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			l := liveOfWatchRead(tc.r)
			if l.State != tc.state || l.Checks != tc.checks || l.Mergeable != tc.mergeable ||
				l.KeepChecks != tc.keepChecks || l.KeepMergeable != tc.keepMergeable || l.KeepLabels != tc.keepLabel {
				t.Errorf("live = %+v", l)
			}
			if tc.state == "done" && l.Head != "" {
				t.Errorf("a finished PR carries a head: %+v", l)
			}
		})
	}
}

func TestWatchReadsRejectBadInputAndOtherSources(t *testing.T) {
	f := newWIFixture(t, "")
	a := f.member("t1", "a@t1.example", "running")
	for name, body := range map[string]string{
		"bitbucket subject":             strings.Replace(watchReadPassed, "github:acme/web#7", "bitbucket:acme/web#7", 1),
		"actions run":                   strings.Replace(watchReadPassed, "github:acme/web#7", "github:acme/web/runs/55", 1),
		"bad state":                     strings.Replace(watchReadPassed, `"open"`, `"gone"`, 1),
		"negative age":                  strings.Replace(watchReadPassed, `"age_ms":200`, `"age_ms":-1`, 1),
		"bad head":                      strings.Replace(watchReadPassed, "ABCDEF1234567890", "../x", 1),
		"no title":                      strings.Replace(watchReadPassed, `"watched"`, `""`, 1),
		"unknown field":                 strings.Replace(watchReadPassed, `"head"`, `"extra":1,"head"`, 1),
		"failed over total":             strings.Replace(watchReadPassed, `"total":3`, `"total":1,"failed":2`, 1),
		"pending and failed over total": strings.Replace(watchReadPassed, `"total":3`, `"total":3,"pending":2,"failed":2`, 1),
		"huge counts":                   strings.Replace(watchReadPassed, `"total":3`, `"total":3,"pending":9223372036854775807,"failed":9223372036854775807`, 1),
		"empty":                         `{"reads":[]}`,
		"too many":                      `{"reads":[` + strings.Repeat(strings.TrimSuffix(strings.TrimPrefix(watchReadPassed, `{"reads":[`), `]}`)+",", 21) + `{}]}`,
	} {
		if w := f.postReads(a, "", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, w.Code)
		}
	}
	if w := f.postReads(a, "afw_bogus.token", watchReadPassed); w.Code != http.StatusUnauthorized {
		t.Errorf("a bad token got %d", w.Code)
	}
	// Older than the bound is skipped, not an error.
	if w := f.postReads(a, "", strings.Replace(watchReadPassed, `"age_ms":200`, `"age_ms":3600000`, 1)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"accepted":0`) {
		t.Errorf("a stale read: %d %s", w.Code, w.Body.String())
	}
}
