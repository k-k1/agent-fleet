package enginerun

import (
	"sync/atomic"
	"time"
)

// inFlightGrace is how long a freshly started process's count carries `counted_secs`
// before the field is dropped (decision 6). Not pinned to a specific number in the ADR; chosen
// comfortably longer than an ECS rolling deployment's own drain window (30-ingress's ALB
// deregistration delay), which is the situation the field exists to flag — two CP processes
// briefly splitting one row's traffic.
const inFlightGrace = 60 * time.Second

// InFlight is "how many requests is the CP gateway holding open for this row right now",
// counted in the gateway's own memory (⚠️ decision 6): a CP replaced mid-rolling-deployment
// starts this back at 0, which under-counts for as long as the old process still holds the other
// half of the traffic. CountedSecs is how a reader tells that window apart from "nobody is
// waiting" — the same honesty internal/engineadmin/row.go's window_counted_secs already carries for the
// demand window, but shaped to disappear (see inFlightGrace) rather than tick forever.
type InFlight struct {
	n     int64
	since time.Time // when THIS PROCESS started counting
}

func NewInFlight() *InFlight {
	return &InFlight{since: time.Now()}
}

// Begin/End bracket one held request. nil-safe like enginectl.Demand's methods, for the test
// helpers across this package that build a row by hand without wiring one.
func (f *InFlight) Begin() {
	if f != nil {
		atomic.AddInt64(&f.n, 1)
	}
}

func (f *InFlight) End() {
	if f != nil {
		atomic.AddInt64(&f.n, -1)
	}
}

func (f *InFlight) Count() int {
	if f == nil {
		return 0
	}
	return int(atomic.LoadInt64(&f.n))
}

// CountedSecs is how long this process has been counting, and ok is false once that has run
// long enough to be trusted (inFlightGrace) — the point at which decision 6 says the
// field must disappear rather than settle on a large, permanently climbing number.
func (f *InFlight) CountedSecs() (secs int, ok bool) {
	if f == nil || f.since.IsZero() {
		return 0, false
	}
	d := time.Since(f.since)
	if d >= inFlightGrace {
		return 0, false
	}
	return int(d.Seconds()), true
}
