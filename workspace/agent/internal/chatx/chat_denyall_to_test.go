package chatx

import (
	"context"
	"errors"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// The route is read again for the call itself: what was agreed on may have moved since.
func TestOneShotDenyAllToSendsOnlyWhereItWasAgreed(t *testing.T) {
	const route = "anthropic-subscription"
	for name, c := range map[string]struct {
		to   Destination
		no   error
		runs int // the probe, and the call
		ok   bool
	}{
		"the agreed one":                {Destination{session.KindClaude, route}, nil, 2, true},
		"another route":                 {Destination{session.KindClaude, "anthropic-api"}, nil, 1, false},
		"another kind":                  {Destination{session.KindCodex, route}, nil, 1, false},
		"none":                          {Destination{}, nil, 0, false},
		"forbidden while the probe ran": {Destination{session.KindClaude, route}, ErrDenyAllUnavailable, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			denyAllEnv(t)
			launchesOn(t, map[string]string{session.KindClaude: route})
			logDir := fakeDenyAllClaude(t, cleanProbe, cleanRun)
			allowed := func() error {
				if n := invocations(t, logDir); n != 1 {
					t.Errorf("asked after %d runs, want it between the probe and the call", n)
				}
				return c.no
			}
			reply, err := OneShotDenyAllTo(context.Background(), c.to, allowed, usagex.FeatureAssistantSummary, OneShotProse, "persona", secretPrompt)
			if (err == nil) != c.ok || (reply != "") != c.ok || !c.ok && !errors.Is(err, ErrDenyAllUnavailable) {
				t.Errorf("reply %q, err %v", reply, err)
			}
			if n := invocations(t, logDir); n != c.runs {
				t.Errorf("claude ran %d times, want %d", n, c.runs)
			}
		})
	}
}

func TestDenyAllDestinationCached(t *testing.T) {
	denyAllEnv(t)
	launchesOn(t, map[string]string{session.KindClaude: "bedrock"})
	if d, ok := DenyAllDestinationCached(usagex.FeatureAssistantSummary, OneShotProse); !ok || d != (Destination{session.KindClaude, "bedrock"}) {
		t.Errorf("%+v %v", d, ok)
	}
	launchesOn(t, nil)
	if d, ok := DenyAllDestinationCached(usagex.FeatureAssistantSummary, OneShotProse); !ok || d.Whole() {
		t.Errorf("a route that cannot be told: %+v %v", d, ok)
	}
}
