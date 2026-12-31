package opencode

import (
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

			s := &Supervisor{}
			defer StopServeLoopsForTest()
			// Runs before the stop above: a monitor that ignores it must not hang the package.
			defer func() {
				free()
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
			if !tc.open {
				time.Sleep(200 * time.Millisecond) // the refusal is read and the wait has begun
			}
			// A stop is not a loss even when the daemon would no longer answer the probe.
			gone.Store(true)
			stopped := make(chan struct{})
			go func() { StopServeLoopsForTest(); close(stopped) }()
			select {
			case <-stopped:
			case <-time.After(10 * time.Second):
				t.Fatal("the monitor did not end")
			}
			if n := eventMonitors.live.Load(); n != 0 {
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
