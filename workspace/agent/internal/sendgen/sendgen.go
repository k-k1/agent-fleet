// Package sendgen counts, in memory, the writes that can take back what the Assistant is about to
// send to an MCP server or a model (ADR 0159). A sender reads a count, then everything that can wait,
// asks the Control Plane last, and refuses when the count moved: nothing is read again after that
// answer. A writer raises it around the write, under whatever lock the write holds.
package sendgen

import "sync/atomic"

var decisions, writes atomic.Uint64

// Decide is for a write of what the member or the administrator decides: a switch, a hide, a source
// saved or deleted. Call it before the write and what it returns after.
func Decide() func() { return raise(&decisions) }

// Write is for any write of the sources' store or results, a read's own bookkeeping included.
func Write() func() { return raise(&writes) }

// Decisions is what a read of one source is held against: the reads beside it write their results.
func Decisions() uint64 { return decisions.Load() }

// All is what records on their way to a model are held against.
func All() uint64 { return decisions.Load() + writes.Load() }

func raise(c *atomic.Uint64) func() {
	c.Add(1)
	return func() { c.Add(1) }
}
