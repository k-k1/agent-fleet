package pi

import (
	"context"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

type contextGauge struct {
	refresh    chan struct{}
	mu         sync.Mutex
	revision   uint64
	compacting bool
	value      agents.LiveContext
}

func (g *contextGauge) request() {
	select {
	case g.refresh <- struct{}{}:
	default:
	}
}

func (g *contextGauge) compactionStarted() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.revision++
	g.compacting = true
	g.value = agents.LiveContext{Unknown: true}
}

func (g *contextGauge) turnSettled() {
	g.mu.Lock()
	g.revision++
	g.compacting = false
	g.mu.Unlock()
	g.request()
}

// The Agent's read endpoints share the cached sample. Only the subprocess
// worker calls RPC, so neither the transcript poll nor bulk usage can stall it.
func (g *contextGauge) run(rpc *rpcClient, model string) {
	for {
		select {
		case <-rpc.done:
			return
		case <-g.refresh:
			g.sample(rpc, model)
		}
	}
}

func (g *contextGauge) sample(rpc *rpcClient, model string) {
	g.mu.Lock()
	revision, compacting := g.revision, g.compacting
	g.mu.Unlock()
	if compacting {
		return
	}
	var stats struct {
		ContextUsage *struct {
			Tokens        *int
			ContextWindow int
			Percent       *float64
		}
	}
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := rpc.call(ctx, rpcCommand{Type: "get_session_stats"}, &stats)
		cancel()
		if err == nil {
			break
		}
		stats.ContextUsage = nil
	}
	value := agents.LiveContext{Unknown: true, Model: model}
	if c := stats.ContextUsage; c != nil && c.ContextWindow > 0 {
		value.Window, value.WindowSource = c.ContextWindow, "recorded"
		if c.Tokens != nil && *c.Tokens >= 0 && c.Percent != nil && *c.Percent >= 0 {
			value.Tokens, value.Pct, value.Unknown = *c.Tokens, *c.Percent, false
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// A reply queued before compaction or a later turn must not restore the old gauge.
	if g.revision == revision {
		g.value = value
	}
}

func (agentImpl) TryLiveContext(name string) (agents.LiveContext, bool) {
	if !handlesMu.TryLock() {
		return agents.LiveContext{Unknown: true}, true
	}
	h, ok := handles[name]
	handlesMu.Unlock()
	if !ok {
		return unavailableContext(name)
	}
	if !h.mu.TryLock() {
		// The pump can hold this lock across transcript or queue disk reads.
		return agents.LiveContext{Unknown: true}, true
	}
	defer h.mu.Unlock()
	if !h.availableLocked() || h.child.contextGauge == nil {
		if h.historyMayGrowLocked() {
			return agents.LiveContext{Unknown: true}, true
		}
		return unavailableContext(name)
	}
	g := h.child.contextGauge
	if !g.mu.TryLock() {
		return agents.LiveContext{Unknown: true}, true
	}
	defer g.mu.Unlock()
	return g.value, true
}

func unavailableContext(name string) (agents.LiveContext, bool) {
	if agents.ManagedChildMayBeRunning(name) {
		return agents.LiveContext{Unknown: true}, true
	}
	return agents.LiveContext{}, false
}

func historyMayGrow(name string) bool {
	if agents.ManagedChildMayBeRunning(name) {
		return true
	}
	if !handlesMu.TryLock() {
		return true
	}
	h := handles[name]
	handlesMu.Unlock()
	if h == nil {
		return false
	}
	if !h.mu.TryLock() {
		return true
	}
	defer h.mu.Unlock()
	return h.historyMayGrowLocked()
}

// A retired child may still be flushing its final JSONL entry. Wait for the
// process, independently of whether it still accepts RPC or new input.
func (h *threadHandle) historyMayGrowLocked() bool {
	if h.child != nil {
		select {
		case <-h.child.done:
		default:
			return true
		}
	}
	if !h.launchMu.TryLock() {
		return true
	}
	h.launchMu.Unlock()
	return false
}

func (a agentImpl) ContextFill(m session.Meta) *transcript.Context {
	c, ok := a.TryLiveContext(m.Name)
	if !ok {
		return nil
	}
	return &transcript.Context{Tokens: c.Tokens, Window: c.Window, Preferred: true, Unknown: c.Unknown}
}
