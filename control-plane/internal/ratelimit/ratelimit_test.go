package ratelimit

import (
	"strconv"
	"testing"
	"time"
)

// When every key slot is taken, a new key does not make the limiter forget the busy ones, and the
// new keys share one bucket that still lets some through.
func TestRateLimiterKeepsBusyKeysWhenFull(t *testing.T) {
	rl := New(2, time.Hour, 2)
	now := time.Now()
	for _, k := range []string{"a", "b"} {
		if !rl.Allow(k, now) || !rl.Allow(k, now) {
			t.Fatalf("%s: the first two were refused", k)
		}
	}
	if rl.Allow("a", now) {
		t.Fatal("a busy key was not limited")
	}
	// New keys share one bucket of the same size: two pass, then they are refused together.
	var passed int
	for i := 0; i < 6; i++ {
		if rl.Allow("new-"+strconv.Itoa(i), now) {
			passed++
		}
	}
	if passed != 2 {
		t.Errorf("%d new keys passed, want the shared bucket's 2", passed)
	}
	if rl.Allow("a", now) || rl.Allow("b", now) {
		t.Error("a flood of new keys made the limiter forget a busy key")
	}
	// Once the window has gone by, the idle keys are swept and a new key has a bucket of its own.
	later := now.Add(2 * time.Hour)
	if !rl.Allow("fresh", later) || !rl.Allow("fresh", later) || rl.Allow("fresh", later) {
		t.Error("a new key after the window did not get its own bucket of two")
	}
}

// A full table is swept now and then, not on every call: keys that expire just after a sweep are
// dropped at the next one, and until then a new key meets the shared bucket.
func TestRateLimiterSweepsAFullTableOnlyNowAndThen(t *testing.T) {
	rl := New(1, time.Hour, 2)
	t0 := time.Now()
	rl.Allow("a", t0)
	rl.Allow("b", t0)
	// Just before they expire the table is full of busy keys: a sweep finds nothing, and the next
	// one is scheduled a minute out.
	t1 := t0.Add(time.Hour - time.Second)
	if !rl.Allow("new-1", t1) {
		t.Fatal("the shared bucket refused its first caller")
	}
	if !rl.nextSweep.After(t1) {
		t.Fatal("no sweep was scheduled")
	}
	scheduled := rl.nextSweep
	// "a" and "b" have expired, but the next sweep is not due: a new key still meets the shared
	// bucket, which is spent.
	t2 := t0.Add(time.Hour + 10*time.Second)
	if rl.Allow("new-2", t2) {
		t.Error("a new key had its own bucket before the sweep was due")
	}
	if !rl.nextSweep.Equal(scheduled) {
		t.Error("the table was swept before it was due")
	}
	// Once it is due the idle keys go and the new key has a bucket of its own.
	t3 := scheduled.Add(time.Second)
	if !rl.Allow("new-3", t3) {
		t.Error("a new key still shared the bucket after the sweep was due")
	}
	if rl.nextSweep.Equal(scheduled) {
		t.Error("the sweep did not move its schedule")
	}
}
