package sessionx

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// The wait a Terminal send does for a CLI that is still starting. Two kinds of CLI need it:
// agents.PaneModeReader.SendWaitsForComposer (the composer is not drawn yet) and
// agents.SendBootProbe (the pane positively shows a boot). Text typed into such a screen (agy's
// sign-in, copilot before its tab UI) vanishes without a trace, and create returns long before.

var (
	// bootWaitBudget bounds a send's wait by the clock: one tmux call can itself take 30 s.
	bootWaitBudget     = 15 * time.Second
	initialReadyBudget = 30 * time.Second
	bootPollEvery      = 500 * time.Millisecond
	// bootPause sleeps between two looks; false when ctx ended first. Tests replace it to act
	// between a look that saw a boot and the next one.
	bootPause = func(ctx context.Context, d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	// sendBlocker is promptBlocker, as a variable so a test can raise a modal mid-wait.
	sendBlocker = promptBlocker
)

// sendRefused is why a send that waited for a boot was not typed.
type sendRefused struct {
	status  int
	code    string
	msg     string
	blocked string // promptBlocker's state, for writeBlockedErr
}

func (e *sendRefused) Error() string { return "send refused: " + e.code + e.blocked }

var errStillBooting = &sendRefused{status: http.StatusConflict, code: "session_starting",
	msg: "セッションの CLI がまだ起動中か、モデルのプロバイダーが未設定のため、送信していません。少し待ってから送り直してください / " +
		"the session's CLI is still starting or has no model provider, so nothing was sent; send again in a moment"}

func writeSendRefusal(w http.ResponseWriter, err error, kind string) {
	var r *sendRefused
	if !errors.As(err, &r) {
		return
	}
	if r.blocked != "" {
		writeBlockedErr(w, r.blocked, kind)
		return
	}
	httpx.WriteErr(w, r.status, r.code, r.msg)
}

// stops counts the stops delivered to each Terminal session since the Agent started.
var stops = struct {
	sync.Mutex
	n map[string]uint64
}{n: map[string]uint64{}}

func noteStop(name string) {
	stops.Lock()
	defer stops.Unlock()
	stops.n[name]++
}

func stopCount(name string) uint64 {
	stops.Lock()
	defer stops.Unlock()
	return stops.n[name]
}

func bootProbe(kind string) (agents.SendBootProbe, bool) {
	a, _ := RegisteredAgent(kind)
	p, ok := a.(agents.SendBootProbe)
	return p, ok
}

// gatesOnBoot reports that a send to a Terminal session of kind looks for a boot first.
func gatesOnBoot(kind string) bool {
	_, probes := bootProbe(kind)
	return probes || sendWaitsForComposer(kind)
}

// paneBooting reports that pane positively shows a CLI that is still starting. False for a kind
// without a probe, and for a capture that failed ("": a blank pane is a screenful of newlines).
func paneBooting(kind, pane string) bool {
	p, ok := bootProbe(kind)
	if !ok {
		return false
	}
	s := tmuxx.CapturePaneID(pane)
	return s != "" && p.PaneBooting(s)
}

// waitForBoot returns once a send need not wait any longer: the CLI is up, a modal is pending,
// ctx ended or bootWaitBudget ran out. It judges nothing; sendRefusal does.
func waitForBoot(ctx context.Context, name, pane, kind string) {
	mustWait := func() bool {
		if sendWaitsForComposer(kind) {
			return PaneMode(kind, session.TmuxName(name)) == ""
		}
		return paneBooting(kind, pane)
	}
	for deadline := time.Now().Add(bootWaitBudget); ctx.Err() == nil && time.Now().Before(deadline); {
		if sendBlocker(name) != "" || !mustWait() || !bootPause(ctx, bootPollEvery) {
			return
		}
	}
}

// sendRefusal is what stops a send after its boot wait. stopsBefore is stopCount from before the
// wait: a stop delivered since must not be undone by the pending send. last adds the check for a
// boot still going, made right before the keys; a kind that only waits for its composer is typed
// into anyway, since an unreadable composer is no proof of a boot.
func sendRefusal(ctx context.Context, name, pane, kind string, stopsBefore uint64, last bool) error {
	switch {
	case ctx.Err() != nil:
		return &sendRefused{status: http.StatusRequestTimeout, code: "send_cancelled",
			msg: "The request ended before the prompt was sent."}
	case stopCount(name) != stopsBefore:
		return &sendRefused{status: http.StatusConflict, code: "send_stopped",
			msg: "送信を待っている間に停止されたため、送信していません / " +
				"the session was stopped while this message was waiting, so it was not sent"}
	}
	if st := sendBlocker(name); st != "" {
		return &sendRefused{blocked: st}
	}
	if last && paneBooting(kind, pane) {
		return errStillBooting
	}
	return nil
}
