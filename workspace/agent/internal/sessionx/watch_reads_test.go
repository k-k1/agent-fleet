package sessionx

import (
	"context"
	"net/http"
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
