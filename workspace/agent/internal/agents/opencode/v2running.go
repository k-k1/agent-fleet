package opencode

// Which subagents of a conversation read from the store can still be writing.
//
// The daemon lists what runs; the store does not. Without the mark a running subagent's turn is
// counted by the /output cursor (sessionx.outputTurnCursor) and what it writes later is never
// returned. So for the transcript a store read marks a subagent running when its conversation is
// unfinished and the process that could be writing it was already running then. The usage ledger
// reads the store without this: holding a row back there is a decision about spend, not about
// output.

import (
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/listenports"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// markStoreRunning sets Running on the subagents of a store reading that may still be writing.
//
// The stamp has to follow: turnsFor keeps the turns of an unchanged stamp, and a process that
// exits changes the answer without changing a row.
func markStoreRunning(c *v2Conv, m session.Meta) {
	if !c.T.offline {
		return
	}
	var start time.Time
	var asked, running bool
	var marked []int
	for i := range c.Kids {
		since, open := unendedSince(c.Kids[i].Msgs)
		if !open {
			continue
		}
		if !asked {
			start, running = storeWriterStart(m)
			asked = true
		}
		if running && since >= start.UnixMilli() {
			c.Kids[i].Running = true
			marked = append(marked, i)
		}
	}
	if len(marked) > 0 && c.stamp != 0 {
		c.stamp = stampOf(c.stamp, marked)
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
	_, p, err := net.SplitHostPort(strings.TrimPrefix(addr, "http://"))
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
