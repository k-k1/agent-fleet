package sessionx

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// watchBitbucketPR is the seam the Bitbucket watch source relies on: only a definite "no such
// pull request" (404) may come back as (nil, nil), which ends the watch; every failed read must
// be an error, or a transient outage would end a healthy watch after three reads.
func TestWatchBitbucketPRSeparatesGoneFromFailed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		wantNil bool // (nil, nil): the PR is gone
	}{
		{"404 is gone", http.StatusNotFound, true},
		{"500 is a failed read", http.StatusInternalServerError, false},
		{"429 is a failed read", http.StatusTooManyRequests, false},
		{"403 is a failed read", http.StatusForbidden, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			c := branchpr.NewBitbucket(func() (string, error) { return "Bearer t", nil })
			c.Endpoint = srv.URL
			old := sessionBBPRs
			sessionBBPRs = c
			defer func() { sessionBBPRs = old }()
			pr, err := watchBitbucketPR(context.Background(), "w/r", 4)
			if tc.wantNil && (pr != nil || err != nil) {
				t.Fatalf("got (%v, %v), want (nil, nil)", pr, err)
			}
			if !tc.wantNil && (pr != nil || err == nil) {
				t.Fatalf("got (%v, %v), want an error", pr, err)
			}
		})
	}
}

// A cached "open" answer is fresh for minutes; a read a poke brought forward must still reach
// Bitbucket, or the declined PR is reported only when the entry expires.
func TestWatchBitbucketPRAfterAPokeSkipsTheCachedAnswer(t *testing.T) {
	var state atomic.Value
	state.Store("OPEN")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		fmt.Fprintf(w, `{"id":4,"title":"t","state":%q,"links":{"html":{"href":"https://bitbucket.org/w/r/pull-requests/4"}}}`, state.Load())
	}))
	defer srv.Close()
	c := branchpr.NewBitbucket(func() (string, error) { return "Bearer t", nil })
	c.Endpoint = srv.URL
	old := sessionBBPRs
	sessionBBPRs = c
	defer func() { sessionBBPRs = old }()

	pr, err := watchBitbucketPR(context.Background(), "w/r", 4)
	if err != nil || pr == nil || pr.State != "open" {
		t.Fatalf("first read = %+v, %v", pr, err)
	}
	state.Store("DECLINED")
	if pr, _ = watchBitbucketPR(context.Background(), "w/r", 4); pr == nil || pr.State != "open" || calls.Load() != 1 {
		t.Fatalf("a scheduled read should still use the cache: %+v calls=%d", pr, calls.Load())
	}
	time.Sleep(2 * time.Millisecond)
	ctx := watch.WithPokedSince(context.Background(), time.Now())
	pr, err = watchBitbucketPR(ctx, "w/r", 4)
	if err != nil || pr == nil || pr.State == "open" || calls.Load() != 2 {
		t.Fatalf("poked read = %+v, %v, calls=%d: answered from the cache", pr, err, calls.Load())
	}
}

// A single 404 right after a cached "open" must not be confirmed by the cached nil it left
// behind: the engine's confirming read asks past the time of the read that said "gone".
func TestWatchBitbucketPRGoneIsConfirmedByARealRequest(t *testing.T) {
	var calls atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusOK)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if s := int(status.Load()); s != http.StatusOK {
			w.WriteHeader(s)
			return
		}
		fmt.Fprint(w, `{"id":4,"title":"t","state":"OPEN","links":{"html":{"href":"https://bitbucket.org/w/r/pull-requests/4"}}}`)
	}))
	defer srv.Close()
	c := branchpr.NewBitbucket(func() (string, error) { return "Bearer t", nil })
	c.Endpoint = srv.URL
	old := sessionBBPRs
	sessionBBPRs = c
	defer func() { sessionBBPRs = old }()

	if pr, err := watchBitbucketPR(context.Background(), "w/r", 4); err != nil || pr == nil {
		t.Fatalf("first read = %+v, %v", pr, err)
	}
	time.Sleep(2 * time.Millisecond)
	status.Store(http.StatusNotFound)
	poked := watch.WithPokedSince(context.Background(), time.Now())
	if pr, err := watchBitbucketPR(poked, "w/r", 4); pr != nil || err != nil {
		t.Fatalf("the 404 read = %+v, %v, want gone", pr, err)
	}
	readAt := time.Now()
	time.Sleep(2 * time.Millisecond)
	status.Store(http.StatusOK)
	n := calls.Load()
	pr, err := watchBitbucketPR(watch.WithPokedSince(context.Background(), readAt), "w/r", 4)
	if err != nil || pr == nil || calls.Load() == n {
		t.Fatalf("confirming read = %+v, %v, calls %d -> %d: the cached gone answer was reused", pr, err, n, calls.Load())
	}
}

// The Bitbucket watch row's view costs no request of its own: Poll through the real cache asks
// for the pull request, its head's statuses and its conflicts, once each, and the next Poll is
// answered from the cache with no request at all and the same view.
func TestWatchBitbucketViewMakesNoRequestOfItsOwn(t *testing.T) {
	var paths []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch p := r.URL.Path; {
		case p == "/2.0/repositories/w/r/pullrequests/4":
			fmt.Fprint(w, `{"id":4,"title":"A title","state":"OPEN","links":{"html":{"href":"https://bitbucket.org/w/r/pull-requests/4"}},`+
				`"source":{"branch":{"name":"a"},"commit":{"hash":"c0ffee4"}}}`)
		case strings.HasSuffix(p, "/commit/c0ffee4/statuses"):
			fmt.Fprint(w, `{"values":[{"state":"FAILED","name":"unit","key":"u"},{"state":"INPROGRESS","key":"l"},{"state":"SUCCESSFUL","key":"b"}]}`)
		case strings.HasSuffix(p, "/pullrequests/4/conflicts"):
			http.Redirect(w, r, "/2.0/repositories/w/r/file-conflicts/c0ffee4..main", http.StatusFound)
		case strings.Contains(p, "/file-conflicts/"):
			fmt.Fprint(w, `{"values":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := branchpr.NewBitbucket(func() (string, error) { return "Bearer t", nil })
	c.Endpoint = srv.URL
	old := sessionBBPRs
	sessionBBPRs = c
	defer func() { sessionBBPRs = old }()

	src := &watch.Bitbucket{Read: watchBitbucketPR}
	_, cur, hint, err := src.Poll(context.Background(), "bitbucket:w/r#4", nil, nil)
	if err != nil || hint.View == nil {
		t.Fatalf("poll: %v %+v", err, hint.View)
	}
	want := watch.ViewChecks{State: watch.ChecksRunning, Total: 3, Pending: 1, Failed: 1}
	if v := hint.View; v.Title != "A title" || v.State != watch.ViewOpen || v.Merge != watch.MergeMergeable || v.Checks != want || v.ReadAt.IsZero() {
		t.Fatalf("view = %+v", v)
	}
	mu.Lock()
	first := append([]string(nil), paths...)
	mu.Unlock()
	if len(first) != 4 {
		t.Fatalf("first poll asked %v, want the pull request, its statuses and its conflicts (one redirect) only", first)
	}
	_, _, again, err := src.Poll(context.Background(), "bitbucket:w/r#4", cur, nil)
	mu.Lock()
	n := len(paths)
	mu.Unlock()
	if err != nil || n != len(first) || !reflect.DeepEqual(again.View, hint.View) {
		t.Fatalf("second poll: err=%v requests %d -> %d view=%+v", err, len(first), n, again.View)
	}
}

// The whole path of a Bitbucket outage: the watch's errors name Bitbucket's status watch, a read
// held back after a background refresh failed included, and the Console's cut keeps the hint.
func TestWatchBitbucketPRHintsTheStatusWatchOnA5xx(t *testing.T) {
	const hint = "watch source=status ref=bitbucket types=status.recovered"
	for _, tc := range []struct {
		status    int
		refreshed bool // the session rows' refresh met the failure first
		want      bool
	}{
		{http.StatusServiceUnavailable, false, true},
		{http.StatusServiceUnavailable, true, true},
		{http.StatusConflict, false, false},
		{http.StatusForbidden, false, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) }))
		defer srv.Close()
		c := branchpr.NewBitbucket(func() (string, error) { return "Bearer t", nil })
		c.Endpoint = srv.URL
		c.Async = func(f func()) { f() }
		old := sessionBBPRs
		sessionBBPRs = c
		defer func() { sessionBBPRs = old }()
		if tc.refreshed {
			c.Lookup([]branchpr.Key{{Repo: "w/r", Number: 4}}, time.Now())
		}
		src := &watch.Bitbucket{Read: watchBitbucketPR}
		_, rerr := src.Resolve(context.Background(), "w/r#4", "")
		_, _, _, perr := src.Poll(context.Background(), "bitbucket:w/r#4", nil, nil)
		for what, err := range map[string]error{"resolve": rerr, "poll": perr} {
			if err == nil {
				t.Errorf("%s on %+v: no error", what, tc)
				continue
			}
			if got := watchRowOf(watch.Listed{LastErr: err.Error()}).Error; strings.Contains(got, hint) != tc.want {
				t.Errorf("%s on %+v = %q, hint wanted %v", what, tc, got, tc.want)
			}
		}
	}
}
