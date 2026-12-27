package enginedial

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
)

// Only "it did not answer" is remembered, and only for the window.
func TestDownCacheRemembersOnlyAFailureAndOnlyForTheWindow(t *testing.T) {
	var d DownCache
	if d.Recently() {
		t.Fatal("a row nobody has asked is reported down")
	}
	d.Note(false)
	if !d.Recently() {
		t.Fatal("a row that just failed is not remembered")
	}
	d.at = time.Now().Add(-downTTL - time.Second)
	if d.Recently() {
		t.Error("the failure outlived its window")
	}
	d.Note(false)
	d.Note(true)
	if d.Recently() {
		t.Error("a healthy answer did not clear the failure")
	}
}

// The panel's health answer is asked once per window, with the row's bearer, and asked again after.
func TestWarmCacheAsksOncePerWindow(t *testing.T) {
	var calls atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusOK)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/system_stats" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("asked %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	to := Target{Def: engine.Def{URL: srv.URL + "/", Health: "/system_stats"}, APIKey: "k"}

	var w WarmCache
	if !w.Get(context.Background(), to) {
		t.Fatal("an answering engine is not warm")
	}
	status.Store(http.StatusServiceUnavailable)
	if !w.Get(context.Background(), to) || calls.Load() != 1 {
		t.Fatalf("asked %d times inside the window, want 1 and the same answer", calls.Load())
	}
	w.at = time.Now().Add(-warmTTL - time.Second)
	if w.Get(context.Background(), to) || calls.Load() != 2 {
		t.Errorf("after the window: %d calls, want a second one and its 503 read as not warm", calls.Load())
	}
}

// The panel waits 2 s for a machine that never answers, not the health check's own 5 s.
func TestWarmCacheGivesUpWithinItsBudget(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	var w WarmCache
	start := time.Now()
	if w.Get(context.Background(), Target{Def: engine.Def{URL: srv.URL}}) {
		t.Error("an engine that never answered is warm")
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("gave up after %s, want about 2s", d)
	}
}
