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
	value      *agents.LiveContext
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
	g.value = &agents.LiveContext{Unknown: true}
}

func (g *contextGauge) turnSettled() {
	g.mu.Lock()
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
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := rpc.call(ctx, rpcCommand{Type: "get_session_stats"}, &stats); err != nil {
		return
	}
	var value *agents.LiveContext
	if c := stats.ContextUsage; c != nil && c.ContextWindow > 0 {
		value = &agents.LiveContext{Unknown: true, Window: c.ContextWindow, WindowSource: "recorded", Model: model}
		if c.Tokens != nil && *c.Tokens >= 0 && c.Percent != nil && *c.Percent >= 0 {
			value.Tokens, value.Pct, value.Unknown = *c.Tokens, *c.Percent, false
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// A reply queued before compaction must not restore the old gauge.
	if g.revision == revision {
		g.value = value
	}
}

func (agentImpl) LiveContext(name string) (agents.LiveContext, bool) {
	h, ok := lifecycle.Get(name)
	if !ok {
		return agents.LiveContext{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.availableLocked() || h.child.contextGauge == nil {
		return agents.LiveContext{}, false
	}
	g := h.child.contextGauge
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.value == nil {
		return agents.LiveContext{}, false
	}
	return *g.value, true
}

func (a agentImpl) ContextFill(m session.Meta) *transcript.Context {
	c, ok := a.LiveContext(m.Name)
	if !ok {
		return nil
	}
	return &transcript.Context{Tokens: c.Tokens, Window: c.Window, Preferred: true}
}
