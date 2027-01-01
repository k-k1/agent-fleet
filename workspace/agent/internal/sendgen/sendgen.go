// Package sendgen keeps, in memory, the writes that can take back what the Assistant is about to
// send to an MCP server or a model (ADR 0159). A sender takes a Mark, reads everything that can wait,
// asks the Control Plane last, and refuses when the Mark has not stayed: nothing is read again after
// that answer. A writer brackets its write, so that one under way is never mistaken for no change.
package sendgen

import (
	"context"
	"sync"
	"sync/atomic"
)

// count is the writes of one kind: those finished and those under way.
type count struct {
	done   atomic.Uint64
	active atomic.Int64
}

var (
	decisions count
	writes    count

	mu sync.Mutex // guards ended alone, and no mark is judged under it
	// ended is closed and replaced as a write ends.
	ended = make(chan struct{})
)

// Decide is for a write of what the member or the administrator decides: a switch, a hide, a source
// saved or deleted. Call it before the write and what it returns after.
func Decide() func() { return begin(&decisions) }

// Write is for any write of the sources' store or results, a read's own bookkeeping included.
func Write() func() { return begin(&writes) }

func begin(c *count) func() {
	c.active.Add(1)
	return func() {
		// Counted before it stops being under way: whoever sees none under way sees it counted.
		c.done.Add(1)
		c.active.Add(-1)
		mu.Lock()
		defer mu.Unlock()
		close(ended)
		ended = make(chan struct{})
	}
}

// Mark is what had been written when it was taken.
type Mark struct {
	decisions, writes uint64
	all               bool
}

// Decisions is what a read of one source is held against: the reads beside it write their results.
// It waits for a decision under way for as long as ctx lasts, so not to be called inside one.
func Decisions(ctx context.Context) (Mark, error) { return take(ctx, false) }

// All is what records on their way to a model are held against. It waits for any write under way.
func All(ctx context.Context) (Mark, error) { return take(ctx, true) }

func take(ctx context.Context, all bool) (Mark, error) {
	for {
		mu.Lock()
		next := ended // before the look, so that an end after it wakes
		mu.Unlock()
		if err := ctx.Err(); err != nil {
			return Mark{}, err
		}
		if decisions.active.Load() == 0 && (!all || writes.active.Load() == 0) {
			return Mark{decisions.done.Load(), writes.done.Load(), all}, nil
		}
		select {
		case <-next:
		case <-ctx.Done():
		}
	}
}

// Now is All for a caller that must not wait: a write under way fails Stayed until it is through,
// and after that too.
func Now() Mark { return Mark{decisions.done.Load(), writes.done.Load(), true} }

// Stayed reports whether nothing the mark covers was written or is being written. It waits for
// nothing, not even a lock: it follows the Control Plane's answer.
func (m Mark) Stayed() bool {
	// Under way first: a write that ends between the two looks is then seen counted.
	if decisions.active.Load() != 0 || decisions.done.Load() != m.decisions {
		return false
	}
	return !m.all || writes.active.Load() == 0 && writes.done.Load() == m.writes
}
