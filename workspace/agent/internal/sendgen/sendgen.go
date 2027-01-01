// Package sendgen keeps, in memory, the writes that can take back what the Assistant is about to
// send to an MCP server or a model (ADR 0159). A sender takes a Mark, reads everything that can wait,
// asks the Control Plane last, and refuses when the Mark has not stayed: nothing is read again after
// that answer. A writer brackets its write, so that one under way is never mistaken for no change.
package sendgen

import "sync"

// count is the writes of one kind: those finished and those under way.
type count struct {
	done   uint64
	active int
}

var (
	mu        sync.Mutex // held for the counting alone, never over a write
	quiet     = sync.NewCond(&mu)
	decisions count
	writes    count
)

// Decide is for a write of what the member or the administrator decides: a switch, a hide, a source
// saved or deleted. Call it before the write and what it returns after.
func Decide() func() { return begin(&decisions) }

// Write is for any write of the sources' store or results, a read's own bookkeeping included.
func Write() func() { return begin(&writes) }

func begin(c *count) func() {
	mu.Lock()
	defer mu.Unlock()
	c.active++
	return func() {
		mu.Lock()
		defer mu.Unlock()
		c.active--
		c.done++
		quiet.Broadcast()
	}
}

// Mark is what had been written when it was taken.
type Mark struct {
	decisions, writes uint64
	all               bool
}

// Decisions is what a read of one source is held against: the reads beside it write their results.
// It waits for a decision under way, so not to be called inside one.
func Decisions() Mark { return take(false) }

// All is what records on their way to a model are held against. It waits for any write under way.
func All() Mark { return take(true) }

func take(all bool) Mark {
	mu.Lock()
	defer mu.Unlock()
	for decisions.active > 0 || all && writes.active > 0 {
		quiet.Wait()
	}
	return Mark{decisions.done, writes.done, all}
}

// Stayed reports whether nothing the mark covers was written or is being written. It does not wait.
func (m Mark) Stayed() bool {
	mu.Lock()
	defer mu.Unlock()
	if decisions.active > 0 || decisions.done != m.decisions {
		return false
	}
	return !m.all || writes.active == 0 && writes.done == m.writes
}
