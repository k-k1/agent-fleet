package sessionx

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// The sessionx half of agents.SubmitGate: a send to a CLI that cannot run it is refused instead
// of answered 200. typeLineAndSubmitGuarded asks it, so /input, /turn, the launch prompt and the
// server-side injections all do.

var (
	// submitCheckWindow is how long a submit is watched before what is still in the composer
	// counts as not submitted. The terminal lock is held meanwhile, so with the submit delay it
	// has to stay under sendLockWait, or a second send is refused as if a stop were running.
	// Variables so tests can shorten them.
	submitCheckWindow = 2 * time.Second
	submitCheckEvery  = 200 * time.Millisecond
	// submitSettle is how long an empty composer is not yet taken as a submit: a starting CLI
	// draws the typed text after the Enter (agents/copilot/startup.go).
	submitSettle = time.Second
	// heldEnterEvery spaces the further Enters for a prompt the CLI is holding.
	heldEnterEvery = 700 * time.Millisecond
	// A launch prompt has nobody to send it again, so it is typed again this often and this long
	// while the CLI keeps holding it.
	initialHeldPause  = 2 * time.Second
	initialHeldBudget = time.Minute
)

// maxEraseRounds bounds eraseComposer; one round deletes one line.
const maxEraseRounds = 50

// errSubmitHeld ends a send whose prompt the CLI, still starting up, did not take.
var errSubmitHeld = &sendRefused{status: http.StatusConflict, code: "session_starting",
	msg: errStillBooting.msg, gate: true}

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

// submitLook is what lookBeforeSubmit read off the pane for after the Enter.
type submitLook struct {
	doubtful bool // the sign-in may fail this submit
	emptyBox bool // the composer held nothing, so what is in it afterwards is this send's
}

// lookBeforeSubmit judges the pane right before text is typed: err refuses it. An unreadable pane
// refuses nothing.
func lookBeforeSubmit(g agents.SubmitGate, pane, text string) (look submitLook, err error) {
	s, ok := gatePane(pane)
	if !ok {
		return submitLook{}, nil
	}
	slash := slashCmdRe.MatchString(strings.TrimSpace(text))
	if g.PromptStuck(s) || (g.SignedOut(s) && !slash) {
		return submitLook{}, gateRefusal(g)
	}
	draft, read := g.ComposerDraft(s)
	return submitLook{doubtful: g.SubmitDoubtful(s), emptyBox: read && draft == ""}, nil
}

type submitResult int

const (
	submitWent      submitResult = iota // taken, or nothing on screen says it was not
	submitStuck                         // kept in the composer under a sign-in failure
	submitHeld                          // still held by a CLI that is starting up
	submitAbandoned                     // held, and a stop arrived: no further Enter may go
)

// watchSubmit follows a prompt after its Enter, pressing Enter again while the CLI holds it. It
// answers as soon as a turn runs or the composer has settled empty, and also when the window ends
// without a failure on screen: text the CLI is merely keeping is not reported as lost. stops is
// stopCount from before the keys went in.
func watchSubmit(g agents.SubmitGate, name, pane string, doubtful bool, stops uint64) submitResult {
	start := time.Now()
	entered := start
	for {
		time.Sleep(submitCheckEvery)
		last := time.Since(start) >= submitCheckWindow
		s, ok := gatePane(pane)
		if ok {
			if g.TurnRunning(s) {
				return submitWent
			}
			if g.SubmitHeld(s) {
				switch {
				case stopCount(name) != stops:
					return submitAbandoned
				case last:
					return submitHeld
				case time.Since(entered) >= heldEnterEvery:
					// A failed key press shows as a prompt still held at the next look.
					_ = tmuxx.Run("send-keys", "-t", pane, "Enter")
					entered = time.Now()
				}
			} else if draft, read := g.ComposerDraft(s); read && draft == "" && time.Since(start) >= submitSettle {
				return submitWent
			}
		}
		if last {
			if ok && doubtful && g.PromptStuck(s) {
				return submitStuck
			}
			return submitWent
		}
	}
}

// eraseComposer deletes the composer's text, which the caller knows to be its own, and reports
// whether the composer reads empty. It stops as soon as no composer is on screen: the keys would
// go to something else.
func eraseComposer(g agents.SubmitGate, pane string) bool {
	args := append([]string{"send-keys", "-t", pane}, g.EraseKeys()...)
	for range maxEraseRounds {
		if tmuxx.Run(args...) != nil {
			return false
		}
		time.Sleep(submitCheckEvery)
		s, ok := gatePane(pane)
		if !ok {
			continue
		}
		draft, read := g.ComposerDraft(s)
		if !read {
			return false
		}
		if draft == "" {
			return true
		}
	}
	return false
}
