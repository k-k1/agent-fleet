package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// StopServeLoopsForTest ends a monitor wherever it is, without taking the stop for a lost daemon:
// reading a stream the daemon holds open, or waiting to subscribe again after a refused one.
func TestStopServeLoopsForTestEndsTheEventMonitor(t *testing.T) {
	for _, tc := range []struct {
		name string
		open bool
	}{
		{"reading a held stream", true},
		{"waiting to resubscribe", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatedHome(t)
			asked := make(chan struct{}, 1)
			release := make(chan struct{})
			free := sync.OnceFunc(func() { close(release) })
			var gone atomic.Bool // the daemon stops answering probes
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != eventURL("") {
					if gone.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"version":"2.0.28"}`))
					return
				}
				select {
				case asked <- struct{}{}:
				default:
				}
				if !tc.open {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			t.Cleanup(srv.Close)
			t.Setenv(serveAddrEnv, srv.URL)

			waiting := make(chan struct{}, 1)
			resume := make(chan time.Time)
			s := &Supervisor{resubscribeAfter: func() <-chan time.Time {
				select {
				case waiting <- struct{}{}:
				default:
				}
				return resume // only the stop, or a failed test, ends the wait
			}}
			defer StopServeLoopsForTest()
			// Runs before the stop above: a monitor that ignores it must not hang the package.
			defer func() {
				free()
				defer close(resume) // after the generation moves on, so a released monitor returns
				s.mu.Lock()
				defer s.mu.Unlock()
				s.gen++
			}()
			if _, _, err := s.Ensure(); err != nil {
				t.Fatalf("Ensure did not adopt the daemon: %v", err)
			}
			select {
			case <-asked:
			case <-time.After(10 * time.Second):
				t.Fatal("the monitor never subscribed")
			}
			if tc.open {
				// A stop is not a loss even when the daemon would no longer answer the probe.
				// Nothing probes while the stream is held, so only the stop can reach this.
				gone.Store(true)
			} else {
				select {
				case <-waiting:
				case <-time.After(10 * time.Second):
					t.Fatal("the monitor never reached its resubscribe wait")
				}
			}
			stopped := make(chan struct{})
			go func() { StopServeLoopsForTest(); close(stopped) }()
			select {
			case <-stopped:
			case <-time.After(10 * time.Second):
				t.Fatal("the monitor did not end")
			}
			if n := eventMonitors.running(); n != 0 {
				t.Errorf("%d monitor(s) still running after the stop", n)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if !s.up {
				t.Error("the stop was handled as a lost daemon")
			}
		})
	}
}

// A reconcile can adopt a daemon while the monitors are being stopped: the loop it starts must not
// hold up the stop, whether an older loop is still returning or all of them have ended.
func TestServeLoopsStartedDuringAStopAreCanceled(t *testing.T) {
	var loops serveLoops
	canceled := make(chan struct{})
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	loops.start(func(ctx context.Context) {
		<-ctx.Done()
		close(canceled)
		<-release // still returning
	})
	var late atomic.Int32
	lateLoop := func(ctx context.Context) {
		if ctx.Err() != nil {
			late.Add(1)
		}
		<-ctx.Done()
	}
	stopped := make(chan struct{})
	go func() {
		loops.stopAround(func() { loops.start(lateLoop) })
		close(stopped)
	}()
	wait := func(c chan struct{}, what string) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(10 * time.Second):
			t.Fatal(what)
		}
	}
	wait(canceled, "the running loop was not canceled")
	loops.start(lateLoop) // the stop is waiting for the first loop
	free()
	wait(stopped, "the stop did not return")
	if n := late.Load(); n != 2 {
		t.Errorf("%d of 2 loops started during the stop got a canceled context", n)
	}
	if n := loops.running(); n != 0 {
		t.Errorf("%d loop(s) still running", n)
	}
	// The next generation runs again.
	ran := make(chan error, 1)
	loops.start(func(ctx context.Context) { ran <- ctx.Err() })
	if err := <-ran; err != nil {
		t.Errorf("a loop started after the stop was canceled: %v", err)
	}
	loops.stop()
}
