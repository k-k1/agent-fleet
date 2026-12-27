package enginerun

import (
	"testing"
	"time"
)

// TestEngineInFlightCountedSecsGrace is the wire shape pinned in decision 6 (commit e68fece6):
// `queue.counted_secs` rides while a freshly started process cannot yet vouch for the whole
// count, and disappears — rather than settling on a large, ever-climbing number — once
// inFlightGrace has passed. The fresh case is the positive control for the expired one.
func TestEngineInFlightCountedSecsGrace(t *testing.T) {
	f := NewInFlight()
	if secs, ok := f.CountedSecs(); !ok || secs < 0 {
		t.Fatalf("counted_secs = %d, ok = %v — a freshly started counter must carry it", secs, ok)
	}

	f.since = time.Now().Add(-2 * inFlightGrace)
	if secs, ok := f.CountedSecs(); ok {
		t.Errorf("counted_secs = %d after the grace window, want it omitted (ok=false)", secs)
	}

	var nilCounter *InFlight
	if _, ok := nilCounter.CountedSecs(); ok {
		t.Error("a nil counter must report ok=false, not a fabricated value")
	}
}
