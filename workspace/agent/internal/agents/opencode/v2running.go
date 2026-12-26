package opencode

// What of a conversation read from the store can still be writing.
//
// The daemon lists what runs; the store does not. Without the mark a running subagent's turn is
// counted by the /output cursor (sessionx.outputTurnCursor) and what it writes later is never
// returned, and the usage ledger records it, and the answer of the caller waiting on it, as they
// stand, never to fold them again. So a store read marks a conversation running when it is
// unfinished and the process that could be writing it was already running then. A row held back
// by the mark is recorded once the execution ends or that process is gone, or by the settle.

import (
	"os"
	"strconv"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/listenports"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// markStoreRunning sets Running on a store reading's subagents that may still be writing, and on
// the conversation itself while its own execution may be: v2TurnsBound then marks its answer,
// which a caller of a subagent can still be adding steps to.
//
// The stamp has to follow: turnsFor keeps the turns of an unchanged stamp, and a process that
// exits changes the answer without changing a row.
func markStoreRunning(c *v2Conv, m session.Meta) {
	if !c.T.offline {
		return
	}
	var start time.Time
	var asked, running bool
	live := func(since int64, open bool) bool {
		if !open {
			return false
		}
		if !asked {
			start, running = storeWriterStart(m)
			asked = true
		}
		return running && since >= start.UnixMilli()
	}
	var marked []int
	for i := range c.Kids {
		// Not busySince: a subagent's mark is on the transcript's reading too, where a compaction
		// adds nothing and would only have /output re-send the turn on every poll.
		if live(unendedSince(c.Kids[i].Msgs)) {
			c.Kids[i].Running = true
			marked = append(marked, i)
		}
	}
	// Only a subagent's turn can sort after the conversation's own answer, as for a daemon read.
	c.Running = len(c.Kids) > 0 && live(busySince(c.Msgs))
	if (len(marked) > 0 || c.Running) && c.stamp != 0 {
		c.stamp = stampOf(c.stamp, c.Running, marked)
	}
}

// unendedSince is the creation time (unix ms) of the message that leaves a conversation's execution
// unfinished: its newest prompt or assistant step with no idle message after it. Every execution
// that ends writes one (succeeded, failed or interrupted). A background subagent's caller does not
// say: its tool call reads "completed" while the subagent still runs (measured 2.6.7).
func unendedSince(msgs []v2Msg) (int64, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		switch msgs[i].Type {
		case "idle":
			return 0, false
		case "user", "assistant":
			return msgs[i].Time.Created, true
		}
	}
	return 0, false
}

// busySince is unendedSince with a compaction being written counted too: a manual one runs after
// the idle message, and what it cost is on its message only once it ends. Only the newest message
// can be one: a compaction is an execution of its own and the daemon lists it as running (measured
// 2.6.7), so what is behind it means a killed server left it "running".
func busySince(msgs []v2Msg) (int64, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		switch msgs[i].Type {
		case "compaction":
			if msgs[i].Status == "running" {
				return msgs[i].Time.Created, true
			}
			return unendedSince(msgs[:i])
		case "idle", "user", "assistant":
			return unendedSince(msgs[:i+1])
		}
	}
	return 0, false
}

// storeWriterStart is when the process that can be writing slot m's conversation started; false
// when none is running.
//
// An unfinished conversation alone proves nothing: a server killed mid-turn never writes the idle
// message, not after a restart and not after later turns (measured 2.6.7), and waiting on such a
// row would re-send it on every /output read for good. A row older than the writer is not its own.
var storeWriterStart = func(m session.Meta) (time.Time, bool) {
	pid, ok := storeWriterPID(m)
	if !ok {
		return time.Time{}, false
	}
	return tmuxx.ProcessStart(pid)
}

// storeWriterPID is the process whose server writes slot m's conversation: the launch pane of a
// --standalone Terminal session (its private server is a child of it), the session's own route
// server, or whatever listens on the shared serve's port (a daemon that is hung or cut off).
func storeWriterPID(m session.Meta) (int, bool) {
	if m.DriverKind() != session.DriverManaged && !sharedSlot(m) {
		return tmuxx.LaunchPanePID(m.Name)
	}
	if m.DriverKind() == session.DriverManaged && m.Route != nil {
		if pids := routeServeRoots(m.Name); len(pids) > 0 {
			return pids[0], true
		}
		return 0, false
	}
	return portOwner(serveAddr())
}

// portOwner is the process holding every socket listening on the port of addr (an http URL).
func portOwner(addr string) (int, bool) {
	_, p, err := splitServeAddr(addr)
	if err != nil {
		return 0, false
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		return 0, false
	}
	inodes := listenports.Inodes("/proc", port)
	if len(inodes) == 0 {
		return 0, false
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return 0, false
	}
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil && holdsSockets(pid, inodes) {
			return pid, true
		}
	}
	return 0, false
}
