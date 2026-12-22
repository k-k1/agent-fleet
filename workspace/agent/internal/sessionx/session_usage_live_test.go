package sessionx

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// liveStub is a kind with a live handle: the real agent with LiveContext answered by the test.
type liveStub struct {
	agents.Agent
	lc agents.LiveContext
	ok bool
}

func (s liveStub) LiveContext(string) (agents.LiveContext, bool) { return s.lc, s.ok }

func TestOverlayLiveUsage(t *testing.T) {
	zero, five := 0.0, 5.0
	base, _ := agentreg.Lookup(session.KindKiro)
	cases := []struct {
		name        string
		lc          agents.LiveContext
		ok          bool
		previous    *usagex.ContextUsage
		wantCtx     bool
		wantCredits float64
	}{
		{"no live handle leaves usage unchanged", agents.LiveContext{}, false, nil, false, 7},
		{"metered credits replace, even a live 0", agents.LiveContext{Tokens: 10, Window: 100, Pct: 10, WindowSource: "estimated", Model: "kiro-m", Credits: &zero}, true, nil, true, 0},
		{"a reported figure replaces", agents.LiveContext{Tokens: 10, Window: 100, Pct: 10, WindowSource: "recorded", Credits: &five}, true, &usagex.ContextUsage{Tokens: 8}, true, 5},
		{"an unmetered kind keeps the existing credits", agents.LiveContext{Tokens: 10, Window: 100, Pct: 10}, true, nil, true, 7},
		{"unknown live context clears a stale reading", agents.LiveContext{Unknown: true, Credits: &five}, true, &usagex.ContextUsage{Tokens: 8}, false, 5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer agentreg.SwapForTest(session.KindKiro, liveStub{Agent: base, lc: c.lc, ok: c.ok})()
			var u sessionUsage
			u.Context = c.previous
			u.Cumulative.Credits = 7
			overlayLiveUsage(session.Meta{Kind: session.KindKiro, Name: "n"}, &u)
			if (u.Context != nil) != c.wantCtx {
				t.Fatalf("context = %v, want present=%v", u.Context, c.wantCtx)
			}
			if u.Cumulative.Credits != c.wantCredits {
				t.Errorf("credits = %v, want %v", u.Cumulative.Credits, c.wantCredits)
			}
			if c.wantCtx && (u.Context.Tokens != c.lc.Tokens || u.Context.Fresh != c.lc.Tokens ||
				u.Context.Window != c.lc.Window || u.Context.Pct != c.lc.Pct ||
				u.Context.WindowSource != c.lc.WindowSource || u.Context.Model != c.lc.Model) {
				t.Errorf("context = %+v, want the live figures %+v", u.Context, c.lc)
			}
		})
	}
}

type nonblockingContextStub struct{ agents.Agent }

func (nonblockingContextStub) TryLiveContext(string) (agents.LiveContext, bool) {
	return agents.LiveContext{Unknown: true}, true
}

func TestOverlayNonblockingLiveUsage(t *testing.T) {
	m := session.Meta{Kind: session.KindPi, Name: "n"}
	base, _ := agentreg.Lookup(m.Kind)
	defer agentreg.SwapForTest(m.Kind, nonblockingContextStub{Agent: base})()
	u := sessionUsage{Context: &usagex.ContextUsage{Tokens: 25}}
	overlayLiveUsage(m, &u)
	if u.Context == nil {
		t.Fatal("the shared pass read the response-time snapshot")
	}
	overlayNonblockingLiveUsage(m, &u)
	if u.Context != nil {
		t.Fatalf("response retained an unknown context: %+v", u.Context)
	}
}
