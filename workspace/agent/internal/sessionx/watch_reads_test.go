package sessionx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

type readPosts struct {
	mu      sync.Mutex
	got     []watchReadWire
	status  int
	applied int
	err     error
}

func (p *readPosts) post(_ context.Context, r watchReadWire) (int, int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, r)
	return p.status, p.applied, p.err
}

func (p *readPosts) n() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.got) }

func newTestReadSender(p *readPosts) (*watchReadSender, *time.Time) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	s := newWatchReadSender()
	s.now = func() time.Time { return now }
	s.post = p.post
	return s, &now
}

func view(checks string) watch.SubjectView {
	return watch.SubjectView{Title: "t", State: watch.ViewOpen, Merge: watch.MergeMergeable, Head: "abc",
		Checks: watch.ViewChecks{State: checks, Total: 3}}
}

// #5503: only a view that differs from the last one the Control Plane accepted is sent (a 304 gives
// the same view, so a quiet PR sends nothing), and the read time is sent as an age.
func TestWatchReadSenderSendsOnlyChanges(t *testing.T) {
	p := &readPosts{status: http.StatusOK, applied: 1}
	s, _ := newTestReadSender(p)
	const sub = "github:acme/web#7"
	v := view(watch.ChecksRunning)
	s.observe("github", sub, v, 1500*time.Millisecond)
	s.wg.Wait()
	// The engine stamps ReadAt on every read: it is not a change.
	v.ReadAt = time.Now()
	s.observe("github", sub, v, time.Second)
	s.wg.Wait()
	if p.n() != 1 || p.got[0].AgeMS != 1500 || p.got[0].Head != "abc" || p.got[0].Subject != sub {
		t.Fatalf("posts = %+v, want one with the age and head", p.got)
	}
	s.observe("github", sub, view(watch.ChecksPassed), 0)
	s.wg.Wait()
	if p.n() != 2 {
		t.Fatalf("a changed view was not sent: %d posts", p.n())
	}
}

func TestWatchReadSenderIgnoresOtherSourcesAndRepeatsAFailedSend(t *testing.T) {
	p := &readPosts{status: http.StatusServiceUnavailable}
	s, _ := newTestReadSender(p)
	s.observe("bitbucket", "bitbucket:acme/web#7", view(""), 0)
	s.observe("github-actions", "github:acme/web/runs/5", view(""), 0)
	s.observe("github", "github:acme/web#7", watch.SubjectView{State: watch.ViewOpen}, 0) // no title
	s.wg.Wait()
	if p.n() != 0 {
		t.Fatalf("posts = %+v for subjects the rail does not hold", p.got)
	}
	s.observe("github", "github:acme/web#7", view(""), 0)
	s.wg.Wait()
	s.observe("github", "github:acme/web#7", view(""), 0) // the same view again: the first send failed, so it is sent again
	s.wg.Wait()
	if p.n() != 2 {
		t.Fatalf("posts = %d, want the failed send repeated by the next read", p.n())
	}
}

func TestWatchReadSenderStopsAskingAnOlderControlPlane(t *testing.T) {
	p := &readPosts{status: http.StatusNotFound}
	s, now := newTestReadSender(p)
	s.observe("github", "github:acme/web#7", view(""), 0)
	s.wg.Wait()
	s.observe("github", "github:acme/web#8", view(""), 0)
	s.wg.Wait()
	if p.n() != 1 {
		t.Fatalf("posts = %d, want the 404 to switch sending off", p.n())
	}
	*now = now.Add(watchReadsOffFor + time.Second)
	s.observe("github", "github:acme/web#8", view(""), 0)
	s.wg.Wait()
	if p.n() != 2 {
		t.Fatalf("posts = %d, want sending to resume after the pause", p.n())
	}
}

// A view is recorded as sent only when the CP applied it to a row. Otherwise (no cached row yet, or
// the row is newer) it is asked again after a pause, not on every poll and not never.
func TestWatchReadSenderRetriesAViewTheControlPlaneDidNotApply(t *testing.T) {
	p := &readPosts{status: http.StatusOK, applied: 0}
	s, now := newTestReadSender(p)
	const sub = "github:acme/web#7"
	s.observe("github", sub, view(watch.ChecksPassed), 0)
	s.wg.Wait()
	s.observe("github", sub, view(watch.ChecksPassed), 0) // the next poll, unchanged: within the pause
	s.wg.Wait()
	if p.n() != 1 {
		t.Fatalf("posts = %d, want the unapplied view not resent every poll", p.n())
	}
	*now = now.Add(watchReadsRetryAfter + time.Second)
	p.mu.Lock()
	p.applied = 1
	p.mu.Unlock()
	s.observe("github", sub, view(watch.ChecksPassed), 0)
	s.wg.Wait()
	s.observe("github", sub, view(watch.ChecksPassed), 0)
	s.wg.Wait()
	if p.n() != 2 {
		t.Fatalf("posts = %d, want one retry after the pause and nothing once applied", p.n())
	}
}

// The age sent is the read's age as the request leaves, so a wait for the goroutine or the
// connection does not make an old read look new to the Control Plane.
func TestWatchReadSenderMeasuresTheAgeWhenTheRequestLeaves(t *testing.T) {
	p := &readPosts{status: http.StatusOK, applied: 1}
	s, now := newTestReadSender(p)
	s.beforeSend = func() { *now = now.Add(4 * time.Second) } // the send waits 4 s before the request leaves
	s.observe("github", "github:acme/web#7", view(watch.ChecksPassed), 1500*time.Millisecond)
	s.wg.Wait()
	if p.n() != 1 || p.got[0].AgeMS < 5500 {
		t.Fatalf("posts = %+v, want an age of at least 5500 ms (1.5 s old when observed plus the 4 s wait)", p.got)
	}
}

// #5503 review round 2: a held-back (unapplied) view does not hold back a different one, and a
// view that arrives while its subject is being sent is kept and sent afterwards.
func TestWatchReadSenderKeepsADifferentViewAfterAnUnappliedOne(t *testing.T) {
	p := &readPosts{status: http.StatusOK, applied: 0}
	s, _ := newTestReadSender(p)
	const sub = "github:acme/web#7"
	s.observe("github", sub, view(watch.ChecksRunning), 0) // not cached yet: unapplied, held back for 2 min
	s.wg.Wait()
	p.mu.Lock()
	p.applied = 1
	p.mu.Unlock()
	closed := watch.SubjectView{Title: "t", State: watch.ViewClosed}
	s.observe("github", sub, closed, 0) // the cache is in, the PR closed: a different view goes at once
	s.wg.Wait()
	if p.n() != 2 || p.got[1].State != watch.ViewClosed {
		t.Fatalf("posts = %+v, want the closed view sent without waiting for the pause", p.got)
	}
}

func TestWatchReadSenderSendsTheLatestViewThatArrivedDuringASend(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var got []string
	s, _ := newTestReadSender(&readPosts{})
	s.post = func(_ context.Context, r watchReadWire) (int, int, error) {
		mu.Lock()
		got = append(got, r.Checks.State)
		first := len(got) == 1
		mu.Unlock()
		if first {
			<-release
		}
		return http.StatusOK, 1, nil
	}
	const sub = "github:acme/web#7"
	s.observe("github", sub, view(watch.ChecksRunning), 0)
	for i := 0; i < 50; i++ { // wait until the first send is in flight
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.observe("github", sub, view(watch.ChecksFailed), 0) // overtaken by the next one
	s.observe("github", sub, view(watch.ChecksPassed), 0)
	close(release)
	s.wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[1] != watch.ChecksPassed {
		t.Fatalf("sent states = %v, want running then only the latest, passed", got)
	}
}

// Through HTTP: only a whole, valid acknowledgement of 0 or 1 counts, and a bad one is never
// recorded as applied.
func TestWatchReadAckIsValidatedThroughHTTP(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_WATCH_TOKEN", "afw_x")
	for name, tc := range map[string]struct {
		body    string
		applied int
		bad     bool
	}{
		"applied":        {`{"accepted":1}`, 1, false},
		"not applied":    {`{"accepted":0}`, 0, false},
		"duplicate key":  {`{"accepted":1,"accepted":"bad"}`, 0, true},
		"too many":       {`{"accepted":2}`, 0, true},
		"negative":       {`{"accepted":-1}`, 0, true},
		"trailing value": {`{"accepted":1} {"accepted":1}`, 0, true},
		"unknown field":  {`{"accepted":1,"x":1}`, 0, true},
		"not JSON":       {`ok`, 0, true},
		"empty":          {``, 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			body = tc.body
			status, applied, err := postWatchRead(context.Background(), watchReadWire{Subject: "github:acme/web#7"})
			if status != http.StatusOK || applied != tc.applied || (err != nil) != tc.bad {
				t.Fatalf("status=%d applied=%d err=%v, want 200 / %d / bad=%v", status, applied, err, tc.applied, tc.bad)
			}
		})
	}
	// A sender over the real post: a bad acknowledgement leaves nothing in sent, so the view is offered again.
	body = `{"accepted":1,"accepted":"bad"}`
	s := newWatchReadSender()
	s.observe("github", "github:acme/web#7", view(watch.ChecksPassed), 0)
	s.wg.Wait()
	s.mu.Lock()
	n := len(s.sent)
	s.mu.Unlock()
	if n != 0 {
		t.Fatalf("a bad acknowledgement was recorded as applied")
	}
}

// A view that arrives during a send replaces whatever waited behind it, and is judged against what
// the Control Plane applied once the send is over: A, B, A leaves A, not the B in between.
func TestWatchReadSenderJudgesTheLatestViewAfterTheSend(t *testing.T) {
	const sub = "github:acme/web#7"
	// run observes `first`, waits until its send is in flight and blocked, then observes `during`
	// in order, releases the send and returns the states sent.
	run := func(t *testing.T, s *watchReadSender, first string, during ...string) []string {
		release := make(chan struct{})
		var mu sync.Mutex
		var got []string
		inflight := make(chan struct{}, 1)
		blockNext := true
		s.post = func(_ context.Context, r watchReadWire) (int, int, error) {
			mu.Lock()
			got = append(got, r.Checks.State)
			block := blockNext
			blockNext = false
			mu.Unlock()
			if block {
				inflight <- struct{}{}
				<-release
			}
			return http.StatusOK, 1, nil
		}
		s.observe("github", sub, view(first), 0)
		<-inflight
		for _, st := range during {
			s.observe("github", sub, view(st), 0)
		}
		close(release)
		s.wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
	t.Run("A, B, A in flight sends A once", func(t *testing.T) {
		s, _ := newTestReadSender(&readPosts{})
		got := run(t, s, watch.ChecksRunning, watch.ChecksFailed, watch.ChecksRunning)
		if len(got) != 1 || got[0] != watch.ChecksRunning {
			t.Fatalf("sent = %v, want only running: the intermediate failed view is gone and the latest one was just applied", got)
		}
	})
	t.Run("sent A, B in flight, latest A sends A again", func(t *testing.T) {
		s, _ := newTestReadSender(&readPosts{})
		s.sent["github:acme/web#7"] = fingerprintOf(view(watch.ChecksRunning))
		got := run(t, s, watch.ChecksFailed, watch.ChecksRunning)
		if len(got) != 2 || got[0] != watch.ChecksFailed || got[1] != watch.ChecksRunning {
			t.Fatalf("sent = %v, want failed then running (the Control Plane holds failed by then)", got)
		}
	})
}

func fingerprintOf(v watch.SubjectView) string {
	v.ReadAt = time.Time{}
	b, _ := json.Marshal(v)
	return string(b)
}
