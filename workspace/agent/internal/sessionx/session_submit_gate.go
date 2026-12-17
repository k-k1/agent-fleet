package sessionx

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// The sessionx half of agents.SubmitGate: a send to a CLI that cannot run it is refused instead
// of answered 200. typeLineAndSubmitGuarded asks it, so /input, /turn, the launch prompt and the
// server-side injections all do.

var (
	// submitCheckWindow is how long a doubtful submit may keep its text in the composer before
	// it counts as not submitted. The terminal lock is held meanwhile, so with the submit delay
	// it has to stay under sendLockWait, or a second send is refused as if a stop were running.
	// Variables so tests can shorten them.
	submitCheckWindow = 2 * time.Second
	submitCheckEvery  = 200 * time.Millisecond
)

func submitGate(kind string) (agents.SubmitGate, bool) {
	a, _ := RegisteredAgent(kind)
	g, ok := a.(agents.SubmitGate)
	return g, ok
}

func gateRefusal(g agents.SubmitGate) *sendRefused {
	code, msg := g.SubmitRefusal()
	return &sendRefused{status: http.StatusConflict, code: code, msg: msg, gate: true}
}

// isGateRefusal reports a send refused by a kind's agents.SubmitGate.
func isGateRefusal(err error) bool {
	var r *sendRefused
	return errors.As(err, &r) && r.gate
}

// gatePane reads the pane for a gate; false when it could not be read.
func gatePane(pane string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), finalLookTimeout)
	defer cancel()
	s, err := captureBootPane(ctx, pane)
	return s, err == nil && s != ""
}

// lookBeforeSubmit judges the pane right before text is typed: err refuses it, doubtful asks for
// submitFailed after the Enter. An unreadable pane refuses nothing.
func lookBeforeSubmit(g agents.SubmitGate, pane, text string) (doubtful bool, err error) {
	s, ok := gatePane(pane)
	if !ok {
		return false, nil
	}
	// A slash command is copilot's own and starts no turn: nothing to check after it.
	slash := slashCmdRe.MatchString(strings.TrimSpace(text))
	if g.PromptStuck(s) || (g.SignedOut(s) && !slash) {
		return false, gateRefusal(g)
	}
	return !slash && g.SubmitDoubtful(s), nil
}

// submitFailed reports that a doubtful submit stayed in the composer. It answers false as soon as
// the composer reads empty, and also when the window ends without a failure on screen: text the
// CLI is merely holding back is not reported as lost.
func submitFailed(g agents.SubmitGate, pane string) bool {
	for deadline := time.Now().Add(submitCheckWindow); ; {
		time.Sleep(submitCheckEvery)
		s, ok := gatePane(pane)
		if ok {
			if draft, read := g.ComposerDraft(s); read && draft == "" {
				return false
			}
		}
		if !time.Now().Before(deadline) {
			return ok && g.PromptStuck(s)
		}
	}
}
