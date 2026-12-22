package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// noWait replaces the real wait: it records each interval and returns at once.
func noWait(t *testing.T, a *app) *[]time.Duration {
	var waits []time.Duration
	a.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		if len(waits) > 40 { // far past any bound: fail instead of looping for ever
			t.Fatalf("still waiting after %d waits: no bound", len(waits))
		}
		return nil
	}
	return &waits
}

// hostKeyReqs are the GET /ssh/hostkey requests made since skip earlier ones (the sign-in's own).
func hostKeyReqs(f *fakeServer, skip int) []seenRequest { return f.requests("/ssh/hostkey")[skip:] }

func distinctNonces(t *testing.T, reqs []seenRequest) {
	t.Helper()
	seen := map[string]bool{}
	for _, r := range reqs {
		if r.nonce == "" || seen[r.nonce] {
			t.Fatalf("nonce %q is empty or was used before: %+v", r.nonce, reqs)
		}
		seen[r.nonce] = true
	}
}

func TestTrustRetriesWhileTheHostKeyIsUnverified(t *testing.T) {
	f, a, d := signedInUnpinned(t)
	skip := len(f.requests("/ssh/hostkey"))
	waits := noWait(t, a)
	f.unverified = 2
	if rc := a.runArgs("trust", f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if got, has, _ := a.store.pinned(d.Alias); !has || got != f.hostKey {
		t.Fatalf("pinned %q (%v)", got, has)
	}
	reqs := hostKeyReqs(f, skip)
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(reqs))
	}
	distinctNonces(t, reqs)
	if len(*waits) != 2 || (*waits)[0] != 5*time.Second || (*waits)[1] != 5*time.Second {
		t.Errorf("waits = %v, want the server's 5s twice", *waits)
	}
	if n := strings.Count(a.out().String(), "still starting"); n != 1 {
		t.Errorf("the one-line explanation was printed %d times, want once:\n%s", n, a.out())
	}
}

func TestTrustGivesUpAfterTheBoundWithNotReady(t *testing.T) {
	f, a, d := signedInUnpinned(t)
	skip := len(f.requests("/ssh/hostkey"))
	waits := noWait(t, a)
	f.unverified = -1
	if rc := a.runArgs("trust", f.origin); rc != exitNotReady {
		t.Fatalf("rc=%d, want %d (stderr=%s)", rc, exitNotReady, a.stderr)
	}
	if !strings.Contains(a.stderr.(fmt.Stringer).String(), "still starting") {
		t.Errorf("no explanation:\n%s", a.stderr)
	}
	var total time.Duration
	for _, w := range *waits {
		total += w
	}
	if total > hostKeyWaitBudget {
		t.Errorf("waited %v, more than the %v bound", total, hostKeyWaitBudget)
	}
	// 30 s in steps of 5 s: the first ask and six more.
	reqs := hostKeyReqs(f, skip)
	if len(reqs) != 7 {
		t.Fatalf("%d requests, want 7", len(reqs))
	}
	distinctNonces(t, reqs)
	if _, has, _ := a.store.pinned(d.Alias); has {
		t.Fatal("something was pinned")
	}
}

// stallUntilGone blocks a request until the client gives up on it, with a cap so a missing
// deadline fails the test instead of hanging it.
func stallUntilGone(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(10 * time.Second):
	}
}

// Ctrl-C is one kind of interruption wherever it lands: in the wait or while a request is out.
func TestTrustInterruptIsTheSameWhereverItLands(t *testing.T) {
	for _, where := range []string{"in the wait", "in a request"} {
		t.Run(where, func(t *testing.T) {
			f, a, _ := signedInUnpinned(t)
			skip := len(f.requests("/ssh/hostkey"))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.unverified = -1
			if where == "in the wait" {
				a.sleep = func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }
			} else {
				noWait(t, a)
				f.hostHook = func(r *http.Request) {
					if len(f.requests("/ssh/hostkey")) > skip+1 {
						cancel()
						stallUntilGone(r)
					}
				}
			}
			rc := a.run(ctx, []string{"trust", f.origin})
			if rc != exitFailed || !strings.Contains(a.stderr.(fmt.Stringer).String(), "interrupted") || strings.Contains(a.stderr.(fmt.Stringer).String(), "cannot reach") {
				t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
			}
		})
	}
}

// The deadline covers the requests too: a request that stalls after an unverified answer ends
// the wait with "not ready" when the budget is spent, not when the server finally answers.
func TestTrustDeadlineCoversASlowRequest(t *testing.T) {
	f, a, _ := signedInUnpinned(t)
	skip := len(f.requests("/ssh/hostkey"))
	noWait(t, a)
	a.hostKeyWait = 1500 * time.Millisecond
	f.unverified = -1
	f.retryAfter = "1"
	f.hostHook = func(r *http.Request) {
		if len(f.requests("/ssh/hostkey")) > skip+1 {
			stallUntilGone(r)
		}
	}
	start := time.Now()
	rc := a.runArgs("trust", f.origin)
	if rc != exitNotReady || !strings.Contains(a.stderr.(fmt.Stringer).String(), "still starting") {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("took %v: the stalled request outlived the budget", el)
	}
}

// A first request that gets no answer at all is still a network problem, not "not ready".
func TestTrustFirstRequestWithNoAnswerIsStillANetworkError(t *testing.T) {
	f, a, _ := signedInUnpinned(t)
	a.hostKeyWait = 300 * time.Millisecond
	f.hostHook = stallUntilGone
	if rc := a.runArgs("trust", f.origin); rc != exitNetwork {
		t.Fatalf("rc=%d, want %d (stderr=%s)", rc, exitNetwork, a.stderr)
	}
}

func TestLoginKeepsTheDeviceWhenInterruptedWhilePinning(t *testing.T) {
	f := newFake(t, false)
	a, out, _ := testApp(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.hostHook = func(r *http.Request) { cancel(); stallUntilGone(r) }
	if rc := a.run(ctx, []string{"login", f.origin}); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	d, err := a.store.loadDevice(f.origin)
	if err != nil {
		t.Fatalf("the device was not kept: %v", err)
	}
	if _, has, _ := a.store.pinned(d.Alias); has {
		t.Fatal("something was pinned")
	}
	if !strings.Contains(out.String(), "interrupted") || !strings.Contains(out.String(), "Next:\n\n1. ") {
		t.Errorf("stdout:\n%s", out)
	}
}

func TestTrustWaitsForTheRealTimerOnlyUntilTheContextEnds(t *testing.T) {
	f, a, _ := signedInUnpinned(t)
	f.unverified = -1
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if rc := a.run(ctx, []string{"trust", f.origin}); rc == 0 {
		t.Fatal("rc=0")
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("the 5s Retry-After was waited out despite the cancelled context (%v)", el)
	}
}

func TestOtherUnavailableAnswersAreNotRetried(t *testing.T) {
	f, a, _ := signedInUnpinned(t)
	skip := len(f.requests("/ssh/hostkey"))
	waits := noWait(t, a)
	f.mu.Lock()
	f.hostSt = "trusted"
	f.mu.Unlock()
	f.srvFail(http.StatusServiceUnavailable)
	if rc := a.runArgs("trust", f.origin); rc != exitRefused {
		t.Fatalf("rc=%d, want %d", rc, exitRefused)
	}
	if n := len(hostKeyReqs(f, skip)); n != 1 || len(*waits) != 0 {
		t.Fatalf("%d requests, waits %v", n, *waits)
	}
}

func TestRetryAfterIsReadInSecondsAndBounded(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"5": 5 * time.Second, "1": time.Second, "0": time.Second, "-3": time.Second, "999": 10 * time.Second,
		"10000000000": 10 * time.Second, "99999999999999999999999": 10 * time.Second, "-99999999999999999999": time.Second,
		"99999999999999999999999s": 5 * time.Second, "99999999999999999999999 1": 5 * time.Second, "-99999999999999999999x": 5 * time.Second,
		"--99999999999999999999": 5 * time.Second, "+99999999999999999999999": 10 * time.Second,
		"": 5 * time.Second, "soon": 5 * time.Second, "Wed, 21 Oct 2026 07:28:00 GMT": 5 * time.Second,
	} {
		h := http.Header{}
		if in != "" {
			h.Set("Retry-After", in)
		}
		if got := retryAfterOf(h); got != want {
			t.Errorf("Retry-After %q: %v, want %v", in, got, want)
		}
	}
}

func TestLoginPinsAfterTheHostKeyIsChecked(t *testing.T) {
	f := newFake(t, false)
	f.unverified = 2
	a, out, _ := testApp(t, f)
	waits := noWait(t, a)
	d := loginOK(t, a, f)
	if got, has, _ := a.store.pinned(d.Alias); !has || got != f.hostKey {
		t.Fatalf("pinned %q (%v)", got, has)
	}
	reqs := f.requests("/ssh/hostkey")
	if len(reqs) != 3 || len(*waits) != 2 {
		t.Fatalf("%d requests, waits %v", len(reqs), *waits)
	}
	distinctNonces(t, reqs)
	if !strings.Contains(out.String(), "Host key pinned: SHA256:") {
		t.Errorf("stdout:\n%s", out)
	}
}

func TestLoginStillSucceedsWhenTheHostKeyStaysUnverified(t *testing.T) {
	f := newFake(t, false)
	f.unverified = -1
	a, out, _ := testApp(t, f)
	noWait(t, a)
	d := loginOK(t, a, f)
	if _, has, _ := a.store.pinned(d.Alias); has {
		t.Fatal("something was pinned")
	}
	if n := strings.Count(out.String(), "is still starting"); n != 2 {
		// once while waiting, once as the reason nothing was pinned
		t.Errorf("explanation printed %d times, want 2:\n%s", n, out)
	}
	if !strings.Contains(out.String(), "Next:\n\n1. ") {
		t.Errorf("no next step:\n%s", out)
	}
}
