package branchpr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// answer is a GraphQL body for one aliased repository.
func answer(alias, owner, defBranch string, nodes string) string {
	return `"` + alias + `":{"owner":{"login":"` + owner + `"},"defaultBranchRef":{"name":"` + defBranch +
		`"},"pullRequests":{"nodes":[` + nodes + `]}}`
}

func prNode(number int, state string, draft bool, headOwner, rollup string) string {
	r := "null"
	if rollup != "" {
		r = `{"state":"` + rollup + `"}`
	}
	d := "false"
	if draft {
		d = "true"
	}
	return `{"number":` + itoa(number) + `,"state":"` + state + `","isDraft":` + d +
		`,"url":"https://github.com/o/r/pull/` + itoa(number) + `","headRepositoryOwner":{"login":"` + headOwner +
		`"},"commits":{"nodes":[{"commit":{"statusCheckRollup":` + r + `}}]}}`
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestParsePicksTheRepositoryOwnBranchPR(t *testing.T) {
	keys := []Key{
		{Repo: "o/r", Branch: "feature/a"},
		{Repo: "o/r", Branch: "develop"},
		{Repo: "o/r", Branch: "fix/b"},
		{Repo: "o/gone", Branch: "x"},
		{Repo: "o/r", Branch: "none"},
	}
	body := `{"data":{` +
		// The newest PR is a fork's that reuses the branch name; the repository's own is next.
		answer("r0", "o", "develop", prNode(9, "OPEN", false, "someone", "FAILURE")+","+prNode(7, "OPEN", true, "O", "EXPECTED")) + "," +
		// A session on the default branch: the release PR whose head it is must not show.
		answer("r1", "o", "develop", prNode(8, "OPEN", false, "o", "SUCCESS")) + "," +
		answer("r2", "o", "develop", prNode(5, "MERGED", false, "o", "")) + "," +
		`"r3":null,` +
		answer("r4", "o", "develop", "") +
		`},"errors":[{"type":"NOT_FOUND","path":["r3"]}]}`
	got, failed, limited, err := parse([]byte(body), keys)
	if limited || err != nil || len(failed) != 0 {
		t.Fatalf("limited=%v err=%v failed=%v for a NOT_FOUND error", limited, err, failed)
	}
	if pr := got[keys[0]]; pr == nil || pr.Number != 7 || pr.State != "open" || !pr.Draft || pr.Checks != "pending" {
		t.Errorf("feature/a = %+v, want #7 open draft pending (the fork's #9 skipped)", pr)
	}
	if pr := got[keys[1]]; pr != nil {
		t.Errorf("develop = %+v, want none: it is the default branch", pr)
	}
	if pr := got[keys[2]]; pr == nil || pr.Number != 5 || pr.State != "merged" || pr.Checks != "" {
		t.Errorf("fix/b = %+v, want #5 merged with no checks", pr)
	}
	if _, ok := got[keys[3]]; ok {
		t.Errorf("unresolvable repository answered %+v, want none", got[keys[3]])
	}
	if _, ok := got[keys[4]]; ok {
		t.Errorf("branch with no PR answered %+v, want none", got[keys[4]])
	}
}

func TestParseReportsTheGraphQLRateLimit(t *testing.T) {
	if _, _, limited, _ := parse([]byte(`{"data":null,"errors":[{"type":"RATE_LIMITED"}]}`), []Key{{Repo: "o/r", Branch: "b"}}); !limited {
		t.Fatal("limited = false for RATE_LIMITED")
	}
}

func TestQueryPassesValuesAsVariables(t *testing.T) {
	q, vars := query([]Key{{Repo: "o/r", Branch: `x"){evil}`}})
	if strings.Contains(q, "evil") {
		t.Fatalf("branch name spliced into the query: %s", q)
	}
	if vars["o0"] != "o" || vars["n0"] != "r" || vars["b0"] != `x"){evil}` {
		t.Fatalf("vars = %v", vars)
	}
}

// server answers every call with one open PR per asked repository and counts the calls.
func server(t *testing.T, calls *atomic.Int32, status int, hdr map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		var in struct {
			Variables map[string]any `json:"variables"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		var parts []string
		if body := os.Getenv("BRANCHPR_TEST_BODY"); body != "" {
			_, _ = io.WriteString(w, body)
			return
		}
		for i := 0; ; i++ {
			if _, ok := in.Variables["o"+itoa(i)]; !ok {
				break
			}
			parts = append(parts, answer("r"+itoa(i), "o", "main", prNode(100+i, "OPEN", false, "o", "SUCCESS")))
		}
		_, _ = io.WriteString(w, `{"data":{`+strings.Join(parts, ",")+`}}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestCache(url, token string) *Cache {
	c := New(func() (string, error) { return token, nil })
	c.Endpoint = url
	c.Async = func(f func()) { f() }
	return c
}

func TestLookupNeverWaitsAndBatchesOneCall(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil)
	c := newTestCache(srv.URL, "tok")
	keys := []Key{{Repo: "o/r", Branch: "a"}, {Repo: "o/r", Branch: "b"}, {Repo: "o/r", Branch: "a"}}
	now := time.Now()
	// The first lookup has nothing to answer yet; it starts the refresh.
	if got := c.Lookup(keys, now); len(got) != 0 {
		t.Fatalf("first Lookup = %v, want empty", got)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls = %d, want one batched call", n)
	}
	got := c.Lookup(keys, now.Add(time.Second))
	if got[keys[0]] == nil || got[keys[1]] == nil || got[keys[0]].Checks != "success" {
		t.Fatalf("second Lookup = %v, want both answered", got)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls = %d after a fresh lookup, want still 1", n)
	}
	// An open PR is re-read once openTTL has passed: a merge shows within it.
	c.Lookup(keys, now.Add(openTTL+time.Second))
	if n := calls.Load(); n != 2 {
		t.Fatalf("calls = %d after openTTL, want 2", n)
	}
}

func TestPeekAnswersWithoutAskingOrRefreshing(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil)
	c := newTestCache(srv.URL, "tok")
	keys := []Key{{Repo: "o/r", Branch: "a"}}
	if got := c.Peek(keys); len(got) != 0 || calls.Load() != 0 {
		t.Fatalf("Peek = %v, calls %d: a key never looked up answers nothing and asks nothing", got, calls.Load())
	}
	now := time.Now()
	c.Lookup(keys, now)
	want := c.Peek(keys)[keys[0]]
	if want == nil {
		t.Fatal("Peek answered nothing, want the answer Lookup stored")
	}
	// Stale, and peeked: the same answer, nothing asked, the key not counted as asked.
	e := c.entries[keys[0]]
	e.fetched = e.fetched.Add(-2 * settledTTL)
	asked := e.asked
	if got := c.Peek(keys)[keys[0]]; got != want {
		t.Fatalf("Peek of a stale entry = %v, want the stored answer", got)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls = %d, want Peek to start no refresh of a stale entry", n)
	}
	if !e.asked.Equal(asked) {
		t.Error("Peek counted the key as asked")
	}
	// Lookup of the same stale entry does refresh: the check above can fail.
	c.Lookup(keys, now.Add(time.Second))
	if n := calls.Load(); n != 2 {
		t.Fatalf("calls = %d after a Lookup of the stale entry, want 2", n)
	}
}

func TestLookupHoldsOffAfterTheRateLimit(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusForbidden, map[string]string{"Retry-After": "600"})
	c := newTestCache(srv.URL, "tok")
	keys := []Key{{Repo: "o/r", Branch: "a"}}
	c.Lookup(keys, time.Now())
	c.Lookup(keys, time.Now())
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls = %d, want 1: the second lookup must wait out Retry-After", n)
	}
}

// LookupHeld says when keys that were due got no refresh: a caller taking turns over its keys
// must not count that ask as a turn.
func TestLookupHeldReportsADueAskThatStartedNoRefresh(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusForbidden, map[string]string{"Retry-After": "600"})
	c := newTestCache(srv.URL, "tok")
	a, b := []Key{{Repo: "o/r", Branch: "a"}}, []Key{{Repo: "o/r", Branch: "b"}}
	now := time.Now()
	if _, held := c.LookupHeld(a, now); held {
		t.Fatal("held = true for the ask that started the refresh")
	}
	if !c.Holding(now) {
		t.Fatal("Holding = false during the backoff")
	}
	if _, held := c.LookupHeld(b, now); !held || calls.Load() != 1 {
		t.Fatalf("held = %v, calls %d: a due key asked during the backoff is held", held, calls.Load())
	}
	c.mu.Lock()
	c.holdUntil = time.Time{}
	c.inflight = true
	c.mu.Unlock()
	if _, held := c.LookupHeld(b, now); !held || !c.Holding(now) {
		t.Fatal("held = false while a refresh is in flight")
	}
	c.mu.Lock()
	c.inflight = false
	c.entries[b[0]].fetched, c.entries[b[0]].pr = now, &PR{State: "open"}
	c.holdUntil = now.Add(time.Hour)
	c.mu.Unlock()
	if _, held := c.LookupHeld(b, now); held {
		t.Fatal("held = true for a fresh key: nothing was due")
	}
	if c.Holding(now.Add(2 * time.Hour)) {
		t.Fatal("Holding = true once the backoff has passed")
	}
}

// PeekAsked keeps an entry a backoff keeps from being asked: a Lookup of another key an hour on
// would otherwise forget it.
func TestPeekAskedKeepsTheEntryAndStartsNothing(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil)
	c := newTestCache(srv.URL, "tok")
	a, b := []Key{{Repo: "o/r", Branch: "a"}}, []Key{{Repo: "o/r", Branch: "b"}}
	now := time.Now()
	c.Lookup(a, now)
	want := c.Peek(a)[a[0]]
	if want == nil || calls.Load() != 1 {
		t.Fatalf("Lookup stored %v, calls %d", want, calls.Load())
	}
	later := now.Add(forgetAfter - time.Minute)
	if got := c.PeekAsked(append(a, b...), later)[a[0]]; got != want {
		t.Fatalf("PeekAsked = %v, want the stored answer", got)
	}
	if calls.Load() != 1 || c.entries[b[0]] != nil {
		t.Fatalf("calls %d, entry for b %v: PeekAsked starts no refresh and makes no entry", calls.Load(), c.entries[b[0]])
	}
	c.Lookup(b, now.Add(forgetAfter+time.Minute))
	if c.Peek(a)[a[0]] == nil {
		t.Fatal("the entry PeekAsked counted as asked was forgotten")
	}
}

func TestLookupWithoutATokenAsksNothing(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil)
	c := newTestCache(srv.URL, "")
	if got := c.Lookup([]Key{{Repo: "o/r", Branch: "a"}}, time.Now()); len(got) != 0 {
		t.Fatalf("Lookup = %v", got)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("calls = %d without a GitHub connection, want 0", n)
	}
}

func TestRateWait(t *testing.T) {
	now := time.Unix(1000, 0)
	h := http.Header{}
	h.Set("X-RateLimit-Remaining", "0")
	h.Set("X-RateLimit-Reset", "1300")
	if d := rateWait(h, now); d != 301*time.Second {
		t.Errorf("reset wait = %v", d)
	}
	if d := rateWait(http.Header{}, now); d != rateBackoff {
		t.Errorf("default wait = %v", d)
	}
}

func TestParseFailsAliasesWithAnErrorOtherThanNotFound(t *testing.T) {
	keys := []Key{{Repo: "o/r", Branch: "a"}, {Repo: "o/r", Branch: "b"}}
	body := `{"data":{` + answer("r0", "o", "main", prNode(3, "OPEN", false, "o", "SUCCESS")) +
		`,"r1":null},"errors":[{"type":"INTERNAL","path":["r1","pullRequests"]}]}`
	got, failed, _, err := parse([]byte(body), keys)
	if err != nil || got[keys[0]] == nil || !failed[keys[1]] || failed[keys[0]] {
		t.Fatalf("got=%v failed=%v err=%v, want r0 answered and r1 failed", got, failed, err)
	}
	for _, b := range []string{
		`{"data":null,"errors":[{"type":"INTERNAL","message":"service unavailable"}]}`,
		`{"data":{"r0":{"owner":{"login":"o"},"pullReq`, // cut off mid-answer
		`{"data":{},"errors":[{"type":"SERVICE_UNAVAILABLE"}]}`,
		`{"data":null}`,
	} {
		if _, _, _, err := parse([]byte(b), keys); err == nil {
			t.Errorf("parse(%s) err = nil, want a failure", b)
		}
	}
}

// seed answers keys once from the stub server and returns the cache.
func seeded(t *testing.T, keys []Key) (*Cache, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil)
	c := newTestCache(srv.URL, "tok")
	c.Lookup(keys, time.Now())
	if got := c.Lookup(keys, time.Now()); got[keys[0]] == nil {
		t.Fatalf("seed: %v", got)
	}
	return c, &calls
}

func TestATransientGraphQLFailureKeepsTheLastAnswer(t *testing.T) {
	keys := []Key{{Repo: "o/r", Branch: "a"}}
	for _, body := range []string{
		`{"data":null,"errors":[{"type":"INTERNAL","message":"service unavailable"}]}`,
		`{"data":{"r0":{"owner":`,
		`{"data":{"r0":null},"errors":[{"type":"INTERNAL","path":["r0"]}]}`,
	} {
		c, calls := seeded(t, keys)
		t.Setenv("BRANCHPR_TEST_BODY", body)
		later := time.Now().Add(openTTL + time.Second)
		c.Lookup(keys, later) // refresh: fails
		if got := c.Lookup(keys, later); got[keys[0]] == nil || got[keys[0]].Number != 100 {
			t.Errorf("%s: after the failed refresh Lookup = %v, want the PR kept", body, got)
		}
		n := calls.Load()
		c.Lookup(keys, later.Add(time.Second))
		if calls.Load() != n {
			t.Errorf("%s: asked again at once, want failBackoff", body)
		}
		os.Unsetenv("BRANCHPR_TEST_BODY")
	}
}

func TestDisconnectingGitHubDropsTheHeldAnswers(t *testing.T) {
	keys := []Key{{Repo: "o/r", Branch: "a"}}
	c, _ := seeded(t, keys)
	c.Token = func() (string, error) { return "", nil }
	later := time.Now().Add(openTTL + time.Second)
	c.Lookup(keys, later)
	if got := c.Lookup(keys, later); len(got) != 0 {
		t.Fatalf("Lookup after disconnecting = %v, want nothing", got)
	}
}

func TestAStoreReadErrorKeepsTheHeldAnswers(t *testing.T) {
	keys := []Key{{Repo: "o/r", Branch: "a"}}
	c, _ := seeded(t, keys)
	c.Token = func() (string, error) { return "", errors.New("locked") }
	later := time.Now().Add(openTTL + time.Second)
	c.Lookup(keys, later)
	if got := c.Lookup(keys, later); got[keys[0]] == nil {
		t.Fatalf("Lookup after an unreadable store = %v, want the PR kept", got)
	}
}

func TestLookupAsksOnceForAKeyManySessionsShare(t *testing.T) {
	var calls atomic.Int32
	var aliases atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in struct {
			Variables map[string]any `json:"variables"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		aliases.Add(int32(len(in.Variables) / 3))
		_, _ = io.WriteString(w, `{"data":{`+answer("r0", "o", "main", prNode(1, "OPEN", false, "o", ""))+`}}`)
	}))
	t.Cleanup(srv.Close)
	c := newTestCache(srv.URL, "tok")
	keys := make([]Key, batchSize+1)
	for i := range keys {
		keys[i] = Key{Repo: "o/r", Branch: "shared"}
	}
	c.Lookup(keys, time.Now())
	if calls.Load() != 1 || aliases.Load() != 1 {
		t.Fatalf("calls=%d aliases=%d, want one call with one alias", calls.Load(), aliases.Load())
	}
}

// A 401 for a token whose recorded expiry is still in the future (clock skew, or a renewal
// by another process) is renewed once and the batch asked again.
func TestA401RenewsTheTokenAndRetriesTheBatchOnce(t *testing.T) {
	var calls atomic.Int32
	var seen []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "Bearer old" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"r0":{"owner":{"login":"o"},"defaultBranchRef":{"name":"main"},"pullRequests":{"nodes":[]}}}}`))
	}))
	t.Cleanup(srv.Close)
	c := newTestCache(srv.URL, "old")
	renewals := 0
	c.Renew = func(rejected string) (string, error) {
		renewals++
		if rejected != "old" {
			t.Errorf("rejected = %q", rejected)
		}
		return "new", nil
	}
	c.Lookup([]Key{{Repo: "o/r", Branch: "a"}}, time.Now())
	if renewals != 1 || calls.Load() != 2 || strings.Join(seen, ",") != "Bearer old,Bearer new" {
		t.Fatalf("renewals=%d calls=%d seen=%v", renewals, calls.Load(), seen)
	}
}

func TestA401WithoutRenewAsksOnce(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusUnauthorized, nil)
	c := newTestCache(srv.URL, "tok")
	c.Lookup([]Key{{Repo: "o/r", Branch: "a"}}, time.Now())
	if calls.Load() != 1 {
		t.Fatalf("calls = %d", calls.Load())
	}
}

func TestParseReadsTheTitleAndTheIssuesAPRCloses(t *testing.T) {
	keys := []Key{{Repo: "o/r", Branch: "f"}}
	node := `{"number":7,"title":"PROJ-12 fix the thing","state":"OPEN","isDraft":false,"url":"https://github.com/o/r/pull/7",` +
		`"headRepositoryOwner":{"login":"o"},"closingIssuesReferences":{"nodes":[` +
		`{"number":45,"repository":{"nameWithOwner":"o/r"}},{"number":3,"repository":{"nameWithOwner":"o/other"}},` +
		`{"number":0,"repository":{"nameWithOwner":"o/r"}}]},"commits":{"nodes":[]}}`
	got, _, _, err := parse([]byte(`{"data":{`+answer("r0", "o", "main", node)+`}}`), keys)
	if err != nil {
		t.Fatal(err)
	}
	pr := got[keys[0]]
	if pr == nil || pr.Title != "PROJ-12 fix the thing" || len(pr.Closes) != 2 || pr.Closes[0] != "o/r#45" || pr.Closes[1] != "o/other#3" {
		t.Fatalf("pr = %+v, want the title and o/r#45, o/other#3", pr)
	}
	// Neither leaves the Agent: the row does not draw them.
	b, _ := json.Marshal(pr)
	if strings.Contains(string(b), "PROJ-12") || strings.Contains(string(b), "o/r#45") {
		t.Fatalf("wire = %s, want no title or closing issues", b)
	}
}

func TestQueryAsksForTheTitleAndClosingIssues(t *testing.T) {
	q, _ := query([]Key{{Repo: "o/r", Branch: "b"}})
	if !strings.Contains(q, " title ") || !strings.Contains(q, "closingIssuesReferences(first:3)") {
		t.Fatalf("query = %s", q)
	}
}

func TestParseReadsWhatReadinessNeeds(t *testing.T) {
	keys := []Key{{Repo: "o/r", Branch: "a"}, {Repo: "o/r", Branch: "b"}}
	node := func(n int, review string) string {
		return `{"number":` + itoa(n) + `,"title":"t","state":"OPEN","isDraft":false,"url":"https://github.com/o/r/pull/` + itoa(n) + `",` +
			`"mergeable":"MERGEABLE","reviewDecision":` + review + `,"headRepositoryOwner":{"login":"o"},` +
			`"commits":{"nodes":[{"commit":{"oid":"abc` + itoa(n) + `","statusCheckRollup":{"state":"SUCCESS"}}}]}}`
	}
	body := `{"data":{` + answer("r0", "o", "main", node(1, "null")) + "," + answer("r1", "o", "main", node(2, `"REVIEW_REQUIRED"`)) + `}}`
	got, _, _, err := parse([]byte(body), keys)
	if err != nil {
		t.Fatal(err)
	}
	a, b := got[keys[0]], got[keys[1]]
	if a.Mergeable != "MERGEABLE" || a.ReviewDecision != "" || a.Head != "abc1" || !a.Ready() {
		t.Errorf("a = %+v, want ready (no review required)", a)
	}
	if b.ReviewDecision != "REVIEW_REQUIRED" || b.Ready() {
		t.Errorf("b = %+v, want not ready while a review is required", b)
	}
	q, _ := query(keys[:1])
	for _, f := range []string{" mergeable ", " reviewDecision ", "commit{oid "} {
		if !strings.Contains(q, f) {
			t.Errorf("query lacks %q", f)
		}
	}
}

func TestParseReadsWhenAPRWasClosed(t *testing.T) {
	keys := []Key{{Repo: "o/r", Branch: "a"}}
	node := `{"number":3,"state":"CLOSED","isDraft":false,"url":"https://github.com/o/r/pull/3","closedAt":"2026-11-01T02:03:04Z",` +
		`"headRepositoryOwner":{"login":"o"},"commits":{"nodes":[]}}`
	got, _, _, err := parse([]byte(`{"data":{`+answer("r0", "o", "main", node)+`}}`), keys)
	if err != nil || got[keys[0]] == nil || got[keys[0]].ClosedAt != "2026-11-01T02:03:04Z" {
		t.Fatalf("got %+v err %v, want closedAt read", got[keys[0]], err)
	}
	if q, _ := query(keys); !strings.Contains(q, " closedAt ") {
		t.Fatalf("query lacks closedAt: %s", q)
	}
}

func TestParseReadsWhatFeedbackNeeds(t *testing.T) {
	keys := []Key{{Repo: "o/r", Branch: "a"}}
	var contexts []string
	// Twelve failures, given out of order and one name twice: the notice quotes ten, by name.
	for i := 12; i >= 1; i-- {
		contexts = append(contexts, `{"__typename":"CheckRun","name":"job-`+fmt2(i)+`","conclusion":"FAILURE","detailsUrl":"https://ci/`+itoa(i)+`"}`)
	}
	contexts = append(contexts,
		`{"__typename":"CheckRun","name":"job-01","conclusion":"FAILURE","detailsUrl":"https://ci/dup"}`,
		`{"__typename":"CheckRun","name":"lint","conclusion":"SUCCESS"}`,
		`{"__typename":"CheckRun","name":"running","conclusion":null}`,
		`{"__typename":"StatusContext","context":"ext/deploy","state":"ERROR","targetUrl":"https://ext/1"}`,
		`{"__typename":"StatusContext","context":"ext/ok","state":"SUCCESS"}`)
	node := `{"id":"PR_node1","number":4,"state":"OPEN","isDraft":false,"url":"https://github.com/o/r/pull/4",` +
		`"mergeable":"CONFLICTING","reviewDecision":"CHANGES_REQUESTED","headRepositoryOwner":{"login":"o"},` +
		`"reviewThreads":{"nodes":[{"isResolved":false},{"isResolved":true},{"isResolved":false}]},` +
		`"commits":{"nodes":[{"commit":{"oid":"h1","statusCheckRollup":{"state":"FAILURE","contexts":{"nodes":[` +
		strings.Join(contexts, ",") + `]}}}}]}}`
	got, _, _, err := parse([]byte(`{"data":{`+answer("r0", "o", "main", node)+`}}`), keys)
	if err != nil {
		t.Fatal(err)
	}
	pr := got[keys[0]]
	if pr.NodeID != "PR_node1" || !pr.Conflict || !pr.ChangesRequested || pr.UnresolvedThreads != 2 {
		t.Fatalf("pr = %+v, want node id, conflict, changes requested and 2 unresolved threads", pr)
	}
	if len(pr.FailingChecks) != maxFailingChecks {
		t.Fatalf("failing = %v, want %d", pr.FailingChecks, maxFailingChecks)
	}
	if f := pr.FailingChecks[0]; f.Name != "ext/deploy" || f.URL != "https://ext/1" {
		t.Errorf("first failing = %+v, want the status context, sorted first", f)
	}
	if f := pr.FailingChecks[1]; f.Name != "job-01" || f.URL != "https://ci/1" {
		t.Errorf("second failing = %+v, want job-01 once, with its first link", f)
	}
	seen := map[string]bool{}
	for _, f := range pr.FailingChecks {
		if seen[f.Name] {
			t.Errorf("%q listed twice", f.Name)
		}
		seen[f.Name] = true
		if f.Name == "lint" || f.Name == "running" || f.Name == "ext/ok" {
			t.Errorf("%q is not a failure", f.Name)
		}
	}
	// The chip's two fields are on the wire; the notice's are not.
	b, _ := json.Marshal(pr)
	for _, want := range []string{`"changesRequested":true`, `"conflict":true`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("wire %s lacks %s", b, want)
		}
	}
	for _, never := range []string{"PR_node1", "job-01", "Unresolved"} {
		if strings.Contains(string(b), never) {
			t.Errorf("wire %s carries %s", b, never)
		}
	}
	q, _ := query(keys)
	for _, f := range []string{"{id number ", "reviewThreads(last:50){nodes{isResolved}}", "contexts(first:50)", "... on CheckRun{name status conclusion detailsUrl}", "... on StatusContext{context state targetUrl}"} {
		if !strings.Contains(q, f) {
			t.Errorf("query lacks %q", f)
		}
	}
}

func TestAMergeablePRWithoutReviewIsNeitherConflictingNorChangesRequested(t *testing.T) {
	keys := []Key{{Repo: "o/r", Branch: "a"}}
	node := `{"number":4,"state":"OPEN","isDraft":false,"url":"https://github.com/o/r/pull/4","mergeable":"UNKNOWN",` +
		`"reviewDecision":"APPROVED","headRepositoryOwner":{"login":"o"},"commits":{"nodes":[]}}`
	got, _, _, _ := parse([]byte(`{"data":{`+answer("r0", "o", "main", node)+`}}`), keys)
	if pr := got[keys[0]]; pr == nil || pr.Conflict || pr.ChangesRequested || pr.FailingChecks != nil {
		t.Fatalf("pr = %+v: UNKNOWN is no conflict and APPROVED asks for nothing", pr)
	}
}

func fmt2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}

func TestAPRAskedByNumberIsAnsweredWhateverItsBranch(t *testing.T) {
	keys := []Key{{Repo: "o/r", Number: 7}, {Repo: "o/r", Branch: "b"}, {Repo: "o/gone", Number: 9}, {Repo: "o/r", Number: 8}}
	q, vars := query(keys)
	if !strings.Contains(q, "$b0:Int!") || !strings.Contains(q, "pullRequest(number:$b0){id number ") || vars["b0"] != 7 {
		t.Fatalf("query %s vars %v: a number key asks pullRequest(number:) with an Int variable", q, vars)
	}
	if !strings.Contains(q, "$b1:String!") || !strings.Contains(q, "pullRequests(headRefName:$b1") {
		t.Fatalf("query %s: a branch key still asks by head", q)
	}
	// From a fork, on the default branch: neither matters for a PR the caller holds by number.
	fork := `{"number":7,"state":"OPEN","isDraft":false,"url":"https://github.com/o/r/pull/7","mergeable":"MERGEABLE",` +
		`"headRepositoryOwner":{"login":"someone"},"commits":{"nodes":[]}}`
	other := `{"number":3,"state":"OPEN","isDraft":false,"url":"https://github.com/o/r/pull/3","headRepositoryOwner":{"login":"o"},"commits":{"nodes":[]}}`
	body := `{"data":{"r0":{"owner":{"login":"o"},"pullRequest":` + fork + `},` + answer("r1", "o", "main", "") +
		`,"r2":null,"r3":{"owner":{"login":"o"},"pullRequest":` + other + `}},"errors":[{"type":"NOT_FOUND","path":["r2"]}]}`
	got, failed, _, err := parse([]byte(body), keys)
	if err != nil || len(failed) != 0 {
		t.Fatalf("err %v failed %v", err, failed)
	}
	if pr := got[keys[0]]; pr == nil || pr.Number != 7 || pr.State != "open" {
		t.Fatalf("pr #7 = %+v, want it answered", pr)
	}
	if got[keys[2]] != nil {
		t.Errorf("a repository not found answers no PR")
	}
	if got[keys[3]] != nil {
		t.Errorf("an answer for another number is not PR #8")
	}
}

func TestChecksStillRunningArePending(t *testing.T) {
	ctx := func(nodes string) string {
		return `{"number":4,"state":"OPEN","isDraft":false,"url":"https://github.com/o/r/pull/4","headRepositoryOwner":{"login":"o"},` +
			`"commits":{"nodes":[{"commit":{"oid":"c1","statusCheckRollup":{"state":"FAILURE","contexts":{"nodes":[` + nodes + `]}}}}]}}`
	}
	failed := `{"__typename":"CheckRun","name":"a","status":"COMPLETED","conclusion":"FAILURE"}`
	for _, tc := range []struct {
		other   string
		pending bool
	}{
		{`{"__typename":"CheckRun","name":"b","status":"COMPLETED","conclusion":"SUCCESS"}`, false},
		{`{"__typename":"CheckRun","name":"b","status":"IN_PROGRESS","conclusion":null}`, true},
		{`{"__typename":"CheckRun","name":"b","status":"QUEUED","conclusion":null}`, true},
		{`{"__typename":"StatusContext","context":"b","state":"PENDING"}`, true},
		{`{"__typename":"StatusContext","context":"b","state":"EXPECTED"}`, true},
		{`{"__typename":"StatusContext","context":"b","state":"SUCCESS"}`, false},
	} {
		keys := []Key{{Repo: "o/r", Branch: "a"}}
		got, _, _, err := parse([]byte(`{"data":{`+answer("r0", "o", "main", ctx(failed+","+tc.other))+`}}`), keys)
		if pr := got[keys[0]]; err != nil || pr == nil || pr.ChecksPending != tc.pending || pr.Checks != "failure" {
			t.Errorf("%s: pr %+v err %v, want pending=%v", tc.other, pr, err, tc.pending)
		}
	}
}

func TestChecksPastTheContextsReadStillHoldTheFailure(t *testing.T) {
	node := `{"number":4,"state":"OPEN","isDraft":false,"url":"https://github.com/o/r/pull/4","headRepositoryOwner":{"login":"o"},` +
		`"commits":{"nodes":[{"commit":{"oid":"c1","statusCheckRollup":{"state":"FAILURE","contexts":{` +
		`"checkRunCountsByState":[{"state":"FAILURE","count":1},{"state":"IN_PROGRESS","count":%d}],` +
		`"statusContextCountsByState":[{"state":"EXPECTED","count":%d}],` +
		`"nodes":[{"__typename":"CheckRun","name":"a","status":"COMPLETED","conclusion":"FAILURE"}]}}}}]}}`
	for _, tc := range []struct {
		runs, statuses int
		pending        bool
	}{{0, 0, false}, {3, 0, true}, {0, 1, true}} {
		keys := []Key{{Repo: "o/r", Branch: "a"}}
		body := `{"data":{` + answer("r0", "o", "main", fmt.Sprintf(node, tc.runs, tc.statuses)) + `}}`
		got, _, _, err := parse([]byte(body), keys)
		if pr := got[keys[0]]; err != nil || pr == nil || pr.ChecksPending != tc.pending {
			t.Errorf("%+v: pr %+v err %v", tc, pr, err)
		}
	}
	q, _ := query([]Key{{Repo: "o/r", Branch: "a"}})
	if !strings.Contains(q, "checkRunCountsByState{state count} statusContextCountsByState{state count}") {
		t.Errorf("query %s lacks the counts", q)
	}
}

func TestFetchWaitsAndSharesTheAnswerWithTheBranchEntry(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil) // answers r0 with PR #100 on branch lookups
	c := newTestCache(srv.URL, "tok")
	branch := Key{Repo: "o/r", Branch: "a"}
	now := time.Now()
	c.Lookup([]Key{branch}, now) // the row's entry learns it is PR #100
	if calls.Load() != 1 {
		t.Fatalf("calls = %d", calls.Load())
	}

	byNumber := Key{Repo: "O/R", Number: 100}
	t.Setenv("BRANCHPR_TEST_BODY", `{"data":{"r0":{"owner":{"login":"o"},"pullRequest":`+
		strings.Replace(prNode(100, "MERGED", false, "o", "SUCCESS"), `"number"`, `"reviewThreads":{"nodes":[{"isResolved":false},{"isResolved":true}]},"number"`, 1)+`}}}`)
	got, err := c.Fetch(context.Background(), []Key{byNumber})
	if err != nil || got[byNumber] == nil || got[byNumber].State != "merged" || got[byNumber].UnresolvedThreads != 1 {
		t.Fatalf("Fetch = %+v, %v", got[byNumber], err)
	}
	if calls.Load() != 2 {
		t.Fatalf("Fetch did not ask GitHub: calls = %d", calls.Load())
	}
	// The row's entry got the same answer and is fresh: its next lookup asks nothing.
	row := c.Lookup([]Key{branch}, time.Now())
	if row[branch] == nil || row[branch].State != "merged" || calls.Load() != 2 {
		t.Fatalf("branch entry = %+v, calls = %d", row[branch], calls.Load())
	}
}

func TestFetchNotConnected(t *testing.T) {
	c := newTestCache("http://127.0.0.1:1", "")
	if _, err := c.Fetch(context.Background(), []Key{{Repo: "o/r", Number: 1}}); !ErrNotConnected(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchAnswersFromFreshEntriesAndRespectsTheHold(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil)
	c := newTestCache(srv.URL, "tok")
	k := Key{Repo: "o/r", Number: 100}
	t.Setenv("BRANCHPR_TEST_BODY", `{"data":{"r0":{"owner":{"login":"o"},"pullRequest":`+prNode(100, "OPEN", false, "o", "SUCCESS")+`}}}`)
	if _, err := c.Fetch(context.Background(), []Key{k}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Fetch(context.Background(), []Key{k}); err != nil || calls.Load() != 1 {
		t.Fatalf("a fresh entry was asked again: calls=%d err=%v", calls.Load(), err)
	}
	c.mu.Lock()
	c.entries[k].fetched = time.Time{}
	c.holdUntil = time.Now().Add(time.Minute)
	c.mu.Unlock()
	if _, err := c.Fetch(context.Background(), []Key{k}); err == nil || calls.Load() != 1 {
		t.Fatalf("Fetch ignored the hold: calls=%d err=%v", calls.Load(), err)
	}
}

// A "no PR" cached before the lower bound is asked again however fresh it is, and the answer after
// it is the one returned: a queue's PR snapshot never counts a "no PR" read before the close.
func TestFetchSinceAsksAgainForAnEntryOlderThanTheBound(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil)
	c := newTestCache(srv.URL, "tok")
	k := Key{Repo: "o/r", Branch: "a"}
	t.Setenv("BRANCHPR_TEST_BODY", `{"data":{`+answer("r0", "o", "main", "")+`}}`)
	c.Lookup([]Key{k}, time.Now()) // the row's entry learns "no PR", fresh for settledTTL
	if calls.Load() != 1 {
		t.Fatalf("calls = %d", calls.Load())
	}
	closed := time.Now().Add(time.Millisecond)
	time.Sleep(2 * time.Millisecond)
	if got, err := c.FetchSince(context.Background(), []Key{k}, time.Time{}); err != nil || got[k] != nil || calls.Load() != 1 {
		t.Fatalf("without a bound the fresh entry answers: %+v %v calls=%d", got, err, calls.Load())
	}
	t.Setenv("BRANCHPR_TEST_BODY", `{"data":{`+answer("r0", "o", "main", prNode(7, "OPEN", false, "o", ""))+`}}`)
	got, err := c.FetchSince(context.Background(), []Key{k}, closed)
	if err != nil || calls.Load() != 2 || got[k] == nil || got[k].Number != 7 {
		t.Fatalf("FetchSince = %+v, %v, calls=%d: a no-PR from before the bound was used", got[k], err, calls.Load())
	}
	// The new answer is after the bound: a second read is served from the cache.
	if _, err := c.FetchSince(context.Background(), []Key{k}, closed); err != nil || calls.Load() != 2 {
		t.Fatalf("an answer after the bound was asked again: calls=%d err=%v", calls.Load(), err)
	}
}

// An answer counts from when its call was sent: a "no PR" whose call was in flight when the
// bound passed is asked again, however late it arrived.
func TestFetchSinceCountsFromTheCallNotTheAnswer(t *testing.T) {
	c := newTestCache("http://unused", "tok")
	k := Key{Repo: "o/r", Branch: "a"}
	var closed time.Time
	calls := 0
	c.fetch = func(_ context.Context, _ string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		calls++
		if calls == 1 {
			time.Sleep(2 * time.Millisecond)
			closed = time.Now() // the delivery closes while the call is in flight
			time.Sleep(2 * time.Millisecond)
			return map[Key]*PR{}, nil, 0, nil
		}
		return map[Key]*PR{k: {Number: 3, State: "open"}}, nil, 0, nil
	}
	c.Lookup([]Key{k}, time.Now())
	got, err := c.FetchSince(context.Background(), []Key{k}, closed)
	if err != nil || calls != 2 || got[k] == nil {
		t.Fatalf("FetchSince = %+v, %v, calls=%d: an answer sent before the bound was used", got[k], err, calls)
	}
}

// A branch entry handed a PR's answer by a read of that PR's number is not a fresh read of the
// branch: the branch may have a newer PR.
func TestFetchSinceAsksTheBranchItselfAgain(t *testing.T) {
	c := newTestCache("http://unused", "tok")
	branch, old := Key{Repo: "o/r", Branch: "a"}, Key{Repo: "o/r", Number: 10}
	calls := 0
	c.fetch = func(_ context.Context, _ string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		calls++
		out := map[Key]*PR{}
		for _, k := range keys {
			if k == branch && calls > 2 {
				out[k] = &PR{Number: 11, State: "open"}
			} else {
				out[k] = &PR{Number: 10, State: "merged"}
			}
		}
		return out, nil, 0, nil
	}
	c.Lookup([]Key{branch}, time.Now()) // the branch's entry holds #10
	time.Sleep(2 * time.Millisecond)
	closed := time.Now()
	time.Sleep(2 * time.Millisecond)
	if _, err := c.Fetch(context.Background(), []Key{old}); err != nil { // a watch reads #10 by number
		t.Fatal(err)
	}
	got, err := c.FetchSince(context.Background(), []Key{branch}, closed)
	if err != nil || calls != 3 || got[branch] == nil || got[branch].Number != 11 {
		t.Fatalf("FetchSince = %+v, %v, calls=%d: the branch was answered by another key's read", got[branch], err, calls)
	}
}

// A stored answer carries when its call was sent, not when it arrived or was looked up: a PR link
// records its facts "as of" this time, and a cached answer served later is no newer.
func TestStoredAnswerCarriesWhenItsCallWasSent(t *testing.T) {
	c := newTestCache("http://unused", "tok")
	branch, num := Key{Repo: "o/r", Branch: "a"}, Key{Repo: "o/r", Number: 3}
	var sentAfter, answeredBefore time.Time
	c.fetch = func(_ context.Context, _ string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		time.Sleep(2 * time.Millisecond)
		answeredBefore = time.Now()
		pr := &PR{Number: 3, State: "open"}
		out := map[Key]*PR{}
		for _, k := range keys {
			out[k] = pr // one answer for both keys: stamped once, on its first store
		}
		return out, nil, 0, nil
	}
	sentAfter = time.Now()
	c.Lookup([]Key{branch, num}, time.Now())
	got := c.Lookup([]Key{branch, num}, time.Now().Add(time.Minute))
	pr := got[branch]
	if pr == nil || got[num] == nil {
		t.Fatalf("answers=%v, want both keys answered", got)
	}
	if pr.ObservedAt.IsZero() || pr.ObservedAt.Before(sentAfter) || !pr.ObservedAt.Before(answeredBefore) {
		t.Fatalf("ObservedAt=%v, want the send time in [%v, %v)", pr.ObservedAt, sentAfter, answeredBefore)
	}
	if !got[num].ObservedAt.Equal(pr.ObservedAt) {
		t.Fatalf("by number ObservedAt=%v, want the same read's time %v", got[num].ObservedAt, pr.ObservedAt)
	}
}

// Two calls for one PR answering out of order: the background refresh sent first arrives last,
// and must not put its older read back over the Fetch that was sent after it.
func TestAnOlderAnswerArrivingLateDoesNotReplaceANewerOne(t *testing.T) {
	c := newTestCache("http://unused", "tok")
	branch, num := Key{Repo: "o/r", Branch: "a"}, Key{Repo: "o/r", Number: 3}
	inA, releaseA, doneA := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	c.fetch = func(_ context.Context, _ string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		out := map[Key]*PR{}
		if calls.Add(1) == 2 { // A: the background refresh, read while CI re-ran
			close(inA)
			<-releaseA
			for _, k := range keys {
				out[k] = &PR{Number: 3, State: "open", Checks: "pending"}
			}
			return out, nil, 0, nil
		}
		for _, k := range keys { // the first read, and B: the watch's fetch after the re-run passed
			out[k] = &PR{Number: 3, State: "open", Checks: "success"}
		}
		return out, nil, 0, nil
	}
	c.Lookup([]Key{branch}, time.Now()) // the branch holds #3, green
	c.Async = func(f func()) {
		go func() { f(); close(doneA) }()
	}
	c.Lookup([]Key{branch}, time.Now().Add(openTTL)) // stale: A starts
	<-inA
	time.Sleep(2 * time.Millisecond)
	got, err := c.FetchSince(context.Background(), []Key{num}, time.Time{})
	if err != nil || got[num] == nil || got[num].Checks != "success" {
		t.Fatalf("FetchSince = %+v, %v, want B's success", got[num], err)
	}
	close(releaseA)
	<-doneA
	now := time.Now()
	for _, k := range []Key{branch, num} {
		if pr := c.Lookup([]Key{k}, now)[k]; pr == nil || pr.Checks != "success" {
			t.Fatalf("%+v answers %+v, want B's newer success kept over A's late pending", k, pr)
		}
	}
}

// outOfOrderFetch answers a call that names slow after release is closed (signalling in once it
// is inside), and any other call at once; answer gives each key's PR.
func outOfOrderFetch(c *Cache, slow Key, in, release chan struct{}, answer func(k Key, slow bool) *PR) {
	c.fetch = func(_ context.Context, _ string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		isSlow := len(keys) == 1 && keys[0] == slow
		if isSlow {
			close(in)
			<-release
		}
		out := map[Key]*PR{}
		for _, k := range keys {
			out[k] = answer(k, isSlow)
		}
		return out, nil, 0, nil
	}
}

// A branch's own read says which PR it names: a later read of the old PR by number, answering
// first, must not hide the new PR the branch's slower read found.
func TestABranchsOwnLateReadOfANewPRIsKept(t *testing.T) {
	c := newTestCache("http://unused", "tok")
	branch, old := Key{Repo: "o/r", Branch: "a"}, Key{Repo: "o/r", Number: 10}
	in, release := make(chan struct{}), make(chan struct{})
	outOfOrderFetch(c, branch, in, release, func(k Key, slow bool) *PR {
		if slow {
			return &PR{Number: 11, State: "open"} // the branch has a new PR
		}
		return &PR{Number: 10, State: "merged"}
	})
	c.mu.Lock() // the branch already names #10, read a while ago
	e := &entry{asked: time.Now()}
	c.entries[branch] = e
	c.storeLocked(branch, e, &PR{Number: 10, State: "merged"}, time.Now().Add(-time.Hour))
	c.mu.Unlock()
	time.Sleep(2 * time.Millisecond)
	since := time.Now()
	type res struct {
		got map[Key]*PR
		err error
	}
	done := make(chan res)
	go func() {
		got, err := c.FetchSince(context.Background(), []Key{branch}, since)
		done <- res{got, err}
	}()
	<-in
	time.Sleep(2 * time.Millisecond)
	if _, err := c.Fetch(context.Background(), []Key{old}); err != nil { // a watch reads #10, answering first
		t.Fatal(err)
	}
	close(release)
	r := <-done
	if r.err != nil || r.got[branch] == nil || r.got[branch].Number != 11 {
		t.Fatalf("FetchSince = %+v, %v, want the branch's own answer #11", r.got[branch], r.err)
	}
	if pr := c.Lookup([]Key{branch}, time.Now())[branch]; pr == nil || pr.Number != 11 {
		t.Fatalf("branch answers %+v, want #11", pr)
	}
}

// A key not yet bound to the PR takes the newest read of it another key already holds, in both
// directions: a slow branch read after a faster number read, and a slow number read after a
// faster branch read.
func TestALateReadOfAColdKeyTakesTheNewestSnapshotOfItsPR(t *testing.T) {
	branch, num := Key{Repo: "o/r", Branch: "a"}, Key{Repo: "o/r", Number: 3}
	answer := func(_ Key, slow bool) *PR {
		if slow {
			return &PR{Number: 3, State: "open", Checks: "pending"}
		}
		return &PR{Number: 3, State: "open", Checks: "success"}
	}
	for _, tc := range []struct {
		name       string
		slow, fast Key
	}{{"slow branch", branch, num}, {"slow number", num, branch}} {
		c := newTestCache("http://unused", "tok")
		in, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		outOfOrderFetch(c, tc.slow, in, release, answer)
		go func() {
			defer close(done)
			_, _ = c.Fetch(context.Background(), []Key{tc.slow})
		}()
		<-in
		time.Sleep(2 * time.Millisecond)
		if _, err := c.Fetch(context.Background(), []Key{tc.fast}); err != nil {
			t.Fatal(err)
		}
		close(release)
		<-done
		for _, k := range []Key{branch, num} {
			if pr := c.Lookup([]Key{k}, time.Now())[k]; pr == nil || pr.Checks != "success" {
				t.Errorf("%s: %+v answers %+v, want the newer success", tc.name, k, pr)
			}
		}
	}
}

// Two reads of the branch itself answering out of order: the one sent later says which PR the
// branch names now, and the older one's newer news of the old PR still reaches that PR's number key.
func TestABranchsOlderReadArrivingLateDoesNotRenameItsPR(t *testing.T) {
	c := newTestCache("http://unused", "tok")
	branch, old := Key{Repo: "o/r", Branch: "a"}, Key{Repo: "o/r", Number: 10}
	c.mu.Lock() // a watch holds #10 by number, open, read a while ago
	e := &entry{asked: time.Now()}
	c.entries[old] = e
	c.storeLocked(old, e, &PR{Number: 10, State: "open"}, time.Now().Add(-time.Hour))
	c.mu.Unlock()
	in, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	c.fetch = func(_ context.Context, _ string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
		n := &PR{Number: 11, State: "open"}
		if calls.Add(1) == 1 {
			close(in)
			<-release
			n = &PR{Number: 10, State: "merged"} // read after #10 merged, before #11 opened
		}
		return map[Key]*PR{branch: n}, nil, 0, nil
	}
	c.Async = func(f func()) { go func() { f(); close(done) }() }
	c.Lookup([]Key{branch}, time.Now())
	<-in
	time.Sleep(2 * time.Millisecond)
	if got, err := c.FetchSince(context.Background(), []Key{branch}, time.Now()); err != nil || got[branch].Number != 11 {
		t.Fatalf("FetchSince = %+v, %v, want #11", got[branch], err)
	}
	close(release)
	<-done
	// Inspect the hand-off without letting a stale entry schedule another refresh.
	c.mu.Lock()
	currentPR, oldPR := c.entries[branch].pr, c.entries[old].pr
	c.mu.Unlock()
	if currentPR == nil || currentPR.Number != 11 {
		t.Fatalf("branch answers %+v, want #11 kept over the older read of #10", currentPR)
	}
	if oldPR == nil || oldPR.State != "merged" {
		t.Fatalf("#10 by number answers %+v, want the branch's late read of its merge", oldPR)
	}
}

// A PR a session row read by branch is the same PR a held link names by number: the link's first
// read starts from it, with no call of its own and whatever hold the cache is under (#5658).
func TestANumberKeyStartsFromAnotherKeysReadOfThatPR(t *testing.T) {
	branch := []Key{{Repo: "o/r", Branch: "a"}} // the server answers it with PR #100
	c, calls := seeded(t, branch)
	n := calls.Load()
	c.holdUntil = time.Now().Add(time.Hour) // a backoff after some other key's failure
	byNumber := []Key{{Repo: "O/R", Number: 100}}

	if got := c.Peek(byNumber)[byNumber[0]]; got == nil || got.Number != 100 {
		t.Errorf("Peek of a number key with no entry = %v, want the branch read of #100", got)
	}
	if got := c.PeekAsked(byNumber, time.Now())[byNumber[0]]; got == nil || got.Number != 100 {
		t.Errorf("PeekAsked of a number key with no entry = %v, want the branch read of #100", got)
	}
	if c.entries[byNumber[0]] != nil {
		t.Error("Peek and PeekAsked made an entry for a key nothing looked up")
	}
	got, held := c.LookupHeld(byNumber, time.Now())
	if got[byNumber[0]] == nil || got[byNumber[0]].Number != 100 || !held {
		t.Errorf("LookupHeld = %v held=%v, want the branch read at once, and the key's own read held back by the hold", got, held)
	}
	if calls.Load() != n {
		t.Errorf("calls = %d, want none while the cache is held", calls.Load()-n)
	}
	// Once the hold is over the key is read on its own: the other read may predate the link that
	// asks, so it is an answer to show, not a fresh read.
	c.holdUntil = time.Time{}
	if got, _ := c.LookupHeld(byNumber, time.Now()); got[byNumber[0]] == nil || calls.Load() != n+1 {
		t.Errorf("after the hold: %v, %d calls, want the seeded answer kept and one call of the key's own", got, calls.Load()-n)
	}
	// Another PR's number, and a branch key, get no such start.
	if got := c.Peek([]Key{{Repo: "o/r", Number: 101}}); len(got) != 0 {
		t.Errorf("Peek of another PR = %v, want nothing", got)
	}
	if got := c.Peek([]Key{{Repo: "o/r", Branch: "b"}}); len(got) != 0 {
		t.Errorf("Peek of a branch key with no entry = %v, want nothing", got)
	}
}

// One alias the provider cannot answer puts that key off for failBackoff, not every key: a link
// asked for the first time meanwhile is read at once (#5658).
func TestAKeyTheProviderCouldNotAnswerWaitsAlone(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil)
	c := newTestCache(srv.URL, "tok")
	bad := Key{Repo: "o/r", Number: 5}
	t.Setenv("BRANCHPR_TEST_BODY", `{"data":{"r0":null},"errors":[{"type":"FORBIDDEN","path":["r0"]}]}`)
	now := time.Now()
	c.Lookup([]Key{bad}, now) // fails
	if c.Holding(now) {
		t.Fatal("Holding = true after one key failed: the cache must go on serving the others")
	}
	n := calls.Load()
	c.Lookup([]Key{bad}, now.Add(time.Second))
	if calls.Load() != n {
		t.Errorf("the failed key was asked again at once, want failBackoff")
	}

	fresh := Key{Repo: "o/r", Number: 6}
	t.Setenv("BRANCHPR_TEST_BODY", `{"data":{"r0":{"owner":{"login":"o"},"pullRequest":`+prNode(6, "OPEN", false, "o", "SUCCESS")+`}}}`)
	c.Lookup([]Key{bad, fresh}, now.Add(2*time.Second))
	if calls.Load() != n+1 {
		t.Fatalf("calls = %d, want the new key read at once", calls.Load()-n)
	}
	if got := c.Lookup([]Key{fresh}, now.Add(3*time.Second)); got[fresh] == nil {
		t.Errorf("the new key has no answer after its first read: %v", got)
	}
	// The failed key was left out of that call, and comes back after its own wait.
	n = calls.Load()
	c.Lookup([]Key{bad}, now.Add(failBackoff+time.Second))
	if calls.Load() != n+1 {
		t.Errorf("calls = %d after failBackoff, want the failed key asked again", calls.Load()-n)
	}
}

// Fetch leaves a key the provider could not answer out of the call until its own wait is over, and
// still answers the others (#5658).
func TestFetchSinceLeavesAKeyWaitingOutItsOwnBackoffOutOfTheCall(t *testing.T) {
	var calls atomic.Int32
	srv := server(t, &calls, http.StatusOK, nil)
	c := newTestCache(srv.URL, "tok")
	bad, good := Key{Repo: "o/r", Number: 5}, Key{Repo: "o/r", Number: 6}
	t.Setenv("BRANCHPR_TEST_BODY", `{"data":{"r0":null},"errors":[{"type":"FORBIDDEN","path":["r0"]}]}`)
	now := time.Now()
	c.Lookup([]Key{bad}, now) // the background refresh fails the key
	n := calls.Load()
	if _, err := c.Fetch(context.Background(), []Key{bad}); err == nil || calls.Load() != n {
		t.Fatalf("Fetch of the waiting key: err %v, %d calls, want a refusal and no call", err, calls.Load()-n)
	}
	t.Setenv("BRANCHPR_TEST_BODY", `{"data":{"r0":{"owner":{"login":"o"},"pullRequest":`+prNode(6, "OPEN", false, "o", "SUCCESS")+`}}}`)
	got, err := c.Fetch(context.Background(), []Key{bad, good})
	if err != nil || calls.Load() != n+1 || got[good] == nil || got[good].Number != 6 {
		t.Fatalf("Fetch = %v, %v, %d calls, want the other key answered in one call", got, err, calls.Load()-n)
	}
	if _, ok := got[bad]; ok {
		t.Errorf("the waiting key is in the result: %v", got[bad])
	}
}

func TestFetchSinceReportsTheHTTPStatus(t *testing.T) {
	var calls atomic.Int32
	c := newTestCache(server(t, &calls, http.StatusServiceUnavailable, nil).URL, "tok")
	_, err := c.FetchSince(context.Background(), []Key{{Repo: "o/r", Number: 1}}, time.Time{})
	var st *StatusError
	if !errors.As(err, &st) || st.HTTPStatus() != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want a 503 StatusError", err)
	}
}

// A background refresh's 503 puts the cache on hold; a watch refused by the hold still learns it.
func TestFetchSinceHeldOffKeepsTheHTTPStatus(t *testing.T) {
	var calls atomic.Int32
	c := newTestCache(server(t, &calls, http.StatusServiceUnavailable, nil).URL, "tok")
	c.Lookup([]Key{{Repo: "o/r", Branch: "main"}}, time.Now())
	before := calls.Load()
	_, err := c.FetchSince(context.Background(), []Key{{Repo: "o/r", Number: 1}}, time.Time{})
	var st *StatusError
	if !errors.As(err, &st) || st.Code != http.StatusServiceUnavailable || calls.Load() != before {
		t.Fatalf("err = %v after %d calls, want the held 503 without a call", err, calls.Load()-before)
	}
}
