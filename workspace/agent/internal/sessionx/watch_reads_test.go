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
	mu     sync.Mutex
	got    []watchReadWire
	status int
	err    error
}

func (p *readPosts) post(_ context.Context, r watchReadWire) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, r)
	return p.status, p.err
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
	p := &readPosts{status: http.StatusOK}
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
