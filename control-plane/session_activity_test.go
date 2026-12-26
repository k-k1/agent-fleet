package main

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
)

// Which clock applies follows from the classification (idle side: session, human wait:
// interaction). Swap them and a "wait 4 hours on a question" setting applies to idle too.
func TestTierClocksTier1For(t *testing.T) {
	cl := tierClocks{session: 1, sessionOn: true, interaction: 2, interactionOn: true}
	for _, c := range []struct {
		state string
		want  time.Duration
	}{
		{agentsession.StateIdle, 1}, {agentsession.StateLimited, 1},
		{agentsession.StateQuestion, 2}, {agentsession.StatePlan, 2}, {agentsession.StatePermission, 2}, {agentsession.StateBlocked, 2}, {agentsession.StateAuth, 2}, {agentsession.StateSpendLimit, 2},
	} {
		got, on := cl.tier1For(agentsession.Session{Alive: true, State: c.state})
		if !on || got != c.want {
			t.Errorf("tier1For(%q) = (%v,%v), want (%v,true)", c.state, got, on, c.want)
		}
	}
	// Either side can be disabled alone: human waits not folded while idle still is.
	off := tierClocks{session: 1, sessionOn: true}
	if _, on := off.tier1For(agentsession.Session{Alive: true, State: agentsession.StateQuestion}); on {
		t.Error("interaction_idle_timeout=0, yet a human wait was about to be folded")
	}
	if _, on := off.tier1For(agentsession.Session{Alive: true, State: agentsession.StateIdle}); !on {
		t.Error("idle stopped being folded as well")
	}
	if _, on := cl.tier1For(agentsession.Session{Alive: true, State: agentsession.StateWorking}); on {
		t.Error("working was about to be folded")
	}
}

// A tenant that sets only session gets that value for human waits too, so the number on
// screen is not a lie. Explicit value > the tenant's session > deployment default.
func TestInteractionTimeoutFallbackChain(t *testing.T) {
	def := 9 * time.Minute
	cases := []struct {
		name    string
		lim     tenantLimits
		wantDur time.Duration
		wantOn  bool
	}{
		{"unset falls back to the deployment default", tenantLimits{}, def, true},
		{"with only session set, follow that", tenantLimits{SessionIdleTimeout: "5m"}, 5 * time.Minute, true},
		{"an explicit value wins", tenantLimits{SessionIdleTimeout: "5m", InteractionIdleTimeout: "4h"}, 4 * time.Hour, true},
		{"an explicit 0 disables human waits alone", tenantLimits{SessionIdleTimeout: "5m", InteractionIdleTimeout: "0"}, 0, false},
		{"session = 0 makes human waits 0 too", tenantLimits{SessionIdleTimeout: "0"}, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sessTO, sessOn := idleTimeout(c.lim.SessionIdleTimeout, time.Hour)
			got, on := interactionTimeout(c.lim, sessTO, sessOn, def)
			if on != c.wantOn || (on && got != c.wantDur) {
				t.Errorf("interactionTimeout = (%v,%v), want (%v,%v)", got, on, c.wantDur, c.wantOn)
			}
		})
	}
}
