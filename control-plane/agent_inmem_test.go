package main

import (
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/inmemagent"
)

// The Control Plane's Agent clients reach the in-memory Agents of internal/inmemagent.
func init() {
	// The answerTransport wrapper stays outermost, so the CP's liveness bookkeeping still sees
	// the in-memory answers.
	for _, c := range []*http.Client{agentHTTPClient, agentLongCallClient, agentRelayClient, healthzClient, agentStatsClient} {
		if at, ok := c.Transport.(answerTransport); ok {
			at.base = inmemagent.Transport{Next: at.base}
			c.Transport = at
		}
	}
}
