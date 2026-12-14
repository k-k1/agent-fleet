package sessionx

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// A `watch` subscribe whose PR read gets no answer returns at its deadline with an error and
// stores no subscription.
func TestWatchSubscribeEndsAtItsDeadline(t *testing.T) {
	newWatchFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: t.TempDir()})
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		// Lets go on its own, so a request without the caller's context fails instead of hanging.
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	c := branchpr.NewBitbucket(func() (string, error) { return "Bearer t", nil })
	c.Endpoint = srv.URL
	old := sessionBBPRs
	sessionBBPRs = c
	defer func() { sessionBBPRs = old }()
	e := watch.New(watchDiskStore{}, newWatchSink(), stubSource{}, &watch.Bitbucket{Read: watchBitbucketPR})
	useWatchEngine(t, e)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/watches", HandleWatchCreate)

	// The request's own deadline is the nearer one, so the handler's 30 s is not waited out.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req := httptest.NewRequest("POST", "/sessions/a/watches",
		strings.NewReader(`{"source":"bitbucket","ref":"w/r#4","types":["pr.merged"]}`)).WithContext(ctx)
	rec := httptest.NewRecorder()
	started := time.Now()
	mux.ServeHTTP(rec, req)
	took := time.Since(started)

	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusBadGateway || !strings.Contains(string(body), "did not answer in time") {
		t.Fatalf("subscribe: %d %s", rec.Code, body)
	}
	if asked.Load() == 0 {
		t.Fatal("the deadline passed before the provider was asked")
	}
	if took > 8*time.Second {
		t.Fatalf("subscribe returned after %s, past its deadline", took)
	}
	if held := e.List("a"); len(held) != 0 {
		t.Fatalf("a subscription was stored: %+v", held)
	}
	if st, ok := watchStateStore.Read(watchStateKey); ok && len(st.Subs) != 0 {
		t.Fatalf("a subscription is on disk: %+v", st.Subs)
	}
}
