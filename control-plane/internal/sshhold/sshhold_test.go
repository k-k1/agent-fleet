package sshhold

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func holdCounter(fail *atomic.Bool) (h *Hold, live, acquired *atomic.Int32) {
	live, acquired = new(atomic.Int32), new(atomic.Int32)
	return New(func(time.Time) (func(), error) {
		acquired.Add(1)
		if fail != nil && fail.Load() {
			return nil, errors.New("stopping")
		}
		live.Add(1)
		return func() { live.Add(-1) }, nil
	}), live, acquired
}

func TestHoldFollowsTheLease(t *testing.T) {
	later := func() time.Time { return time.Now().Add(time.Hour) }
	t.Run("nothing before the hand-off has registered", func(t *testing.T) {
		h, _, acquired := holdCounter(nil)
		h.Follow(later(), time.Now())
		if acquired.Load() != 0 {
			t.Error("a second registration beside the hand-off's")
		}
	})
	t.Run("a renewal during the hand-off is not lost", func(t *testing.T) {
		h, live, acquired := holdCounter(nil)
		defer h.Close()
		read := time.Now()
		h.Follow(later(), read.Add(time.Millisecond))
		if acquired.Load() != 0 {
			t.Error("registered before the hand-off was done")
		}
		h.Start(nil, time.Unix(1, 0), read, func() {})
		waitFor(t, "the renewed hold", func() bool { return live.Load() == 1 })
	})
	t.Run("a release during the hand-off is not lost", func(t *testing.T) {
		h, live, acquired := holdCounter(nil)
		defer h.Close()
		live.Store(1)
		read := time.Now()
		h.Follow(time.Unix(1, 0), read.Add(time.Millisecond))
		h.Start(func() { live.Add(-1) }, later(), read, func() {})
		if live.Load() != 0 || acquired.Load() != 0 {
			t.Errorf("live %d, acquired %d after a release", live.Load(), acquired.Load())
		}
	})
	t.Run("a lease read after the last change wins", func(t *testing.T) {
		h, live, _ := holdCounter(nil)
		defer h.Close()
		live.Store(1)
		read := time.Now()
		h.Follow(time.Unix(1, 0), read.Add(-time.Second))
		h.Start(func() { live.Add(-1) }, later(), read, func() {})
		if live.Load() != 1 {
			t.Error("an older release undid the lease admission read")
		}
	})
	t.Run("it lapses at the lease's end", func(t *testing.T) {
		h, live, _ := holdCounter(nil)
		defer h.Close()
		live.Store(1)
		h.Start(func() { live.Add(-1) }, time.Now().Add(30*time.Millisecond), time.Now(), func() {})
		if live.Load() != 1 {
			t.Error("dropped at the start")
		}
		waitFor(t, "the lapse", func() bool { return live.Load() == 0 })
	})
	t.Run("a renewal outlives the first end", func(t *testing.T) {
		h, live, acquired := holdCounter(nil)
		defer h.Close()
		live.Store(1)
		h.Start(func() { live.Add(-1) }, time.Now().Add(40*time.Millisecond), time.Now(), func() {})
		h.Follow(later(), time.Now())
		h.lapse() // the overtaken timer, had it fired already
		time.Sleep(80 * time.Millisecond)
		if live.Load() != 1 || acquired.Load() != 1 {
			t.Errorf("live %d, acquired %d; want one registration, made anew", live.Load(), acquired.Load())
		}
	})
	t.Run("a renewal registers until the new end, once", func(t *testing.T) {
		first, second := time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
		ends := make(chan time.Time, 8)
		var live atomic.Int32
		live.Store(1)
		h := New(func(end time.Time) (func(), error) {
			if live.Load() == 0 {
				t.Error("the old registration went before the new one was made")
			}
			ends <- end
			live.Add(1)
			return func() { live.Add(-1) }, nil
		})
		defer h.Close()
		h.Start(func() { live.Add(-1) }, first, time.Now(), func() {})
		h.Follow(first, time.Now())
		h.Follow(second, time.Now())
		if end := <-ends; !end.Equal(second) {
			t.Errorf("registered until %s, want %s", end, second)
		}
		waitFor(t, "the old registration to go", func() bool { return live.Load() == 1 })
		h.Follow(time.Unix(second.Unix(), 0), time.Now()) // the same end, as the database keeps it
		time.Sleep(20 * time.Millisecond)
		if len(ends) != 0 {
			t.Error("registered again for an end that did not move")
		}
	})
	t.Run("an end that moves while a registration waits is caught up with", func(t *testing.T) {
		ends, gate := make(chan time.Time, 8), make(chan struct{})
		h := New(func(end time.Time) (func(), error) {
			ends <- end
			<-gate
			return func() {}, nil
		})
		defer h.Close()
		last := time.Now().Add(3 * time.Hour)
		h.Start(nil, time.Unix(1, 0), time.Now(), func() {})
		h.Follow(later(), time.Now())
		<-ends
		h.Follow(last, time.Now())
		close(gate)
		if end := <-ends; !end.Equal(last) {
			t.Errorf("registered until %s, want %s", end, last)
		}
	})
	t.Run("a read that began before the last change does not undo it", func(t *testing.T) {
		h, live, acquired := holdCounter(nil)
		defer h.Close()
		live.Store(1)
		h.Start(func() { live.Add(-1) }, later(), time.Now(), func() {})
		before := time.Now()
		h.Follow(time.Unix(1, 0), before.Add(time.Millisecond)) // released
		waitFor(t, "the release", func() bool { return live.Load() == 0 })
		h.Follow(later(), before)
		time.Sleep(20 * time.Millisecond)
		if live.Load() != 0 || acquired.Load() != 0 {
			t.Error("a stale re-check took the hold up again")
		}
	})
	t.Run("a failed registration is tried again", func(t *testing.T) {
		var fail atomic.Bool
		fail.Store(true)
		h, live, acquired := holdCounter(&fail)
		defer h.Close()
		h.Start(nil, time.Unix(1, 0), time.Now(), func() {})
		h.Follow(later(), time.Now())
		waitFor(t, "the failed try", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return acquired.Load() == 1 && !h.acquiring })
		fail.Store(false)
		h.Follow(later(), time.Now())
		waitFor(t, "the hold", func() bool { return live.Load() == 1 })
	})
	t.Run("a registration that returns after the end is undone", func(t *testing.T) {
		h, live, _ := holdCounter(nil)
		inner, entered, gate := h.acquire, make(chan struct{}), make(chan struct{})
		var returned atomic.Bool
		h.acquire = func(end time.Time) (func(), error) {
			close(entered)
			<-gate
			defer returned.Store(true)
			return inner(end)
		}
		h.Start(nil, time.Unix(1, 0), time.Now(), func() {})
		h.Follow(later(), time.Now())
		<-entered
		h.Close()
		close(gate)
		waitFor(t, "the late registration to be undone", func() bool { return returned.Load() && live.Load() == 0 })
		h.Follow(later(), time.Now())
		if h.release != nil || live.Load() != 0 {
			t.Error("a closed hold was taken up again")
		}
	})
}
