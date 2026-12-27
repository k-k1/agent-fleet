package egresssrv

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// The batcher posts with the ingest token, so a redirect must not carry a batch to another origin.
func TestEgressBatcherRefusesARedirectedPost(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		var stolen, first atomic.Int32
		other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { stolen.Add(1) }))
		src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			first.Add(1)
			http.Redirect(w, r, other.URL+"/stolen", code)
		}))
		err := newEgressBatcher(src.URL, "tok").post([]egressEvent{{Host: "a.example", Count: 1}}, 0)
		if err == nil || first.Load() != 1 || stolen.Load() != 0 {
			t.Errorf("%d: err %v, %d requests to the ingest URL and %d past the redirect", code, err, first.Load(), stolen.Load())
		}
		src.Close()
		other.Close()
	}
}
