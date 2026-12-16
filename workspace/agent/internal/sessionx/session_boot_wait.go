package sessionx

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// The wait a Terminal send does for a CLI that is still starting. Two kinds of CLI need it:
// agents.PaneModeReader.SendWaitsForComposer (the composer is not drawn yet) and
// agents.SendBootProbe (the pane positively shows a boot). Text typed into such a screen (agy's
// sign-in, copilot before its tab UI) vanishes without a trace, and create returns long before.

var (
	// bootWaitBudget bounds a send's wait by the clock, the pane reads in it included.
	bootWaitBudget     = 15 * time.Second
	initialReadyBudget = 30 * time.Second
	bootPollEvery      = 500 * time.Millisecond
	// finalLookTimeout bounds the pane read right before the keys: it runs under the terminal
	// lock, where a stop waits no longer than stopLockWait.
	finalLookTimeout = 3 * time.Second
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
	// sendBlocker is promptBlocker, and captureBootPane the pane read, as variables so a test
	// can act inside them.
	sendBlocker     = promptBlocker
	captureBootPane = tmuxx.CapturePaneIDContext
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

// bootWatch is one send's looks at the pane its keys go to.
type bootWatch struct {
	name, pane, kind string
	seen             bool // a probe has shown a boot
	waited           bool // the send paused for it
}

// screen reads the pane; false when it could not be read ("" too: a blank pane is a screenful
// of newlines).
func (b *bootWatch) screen(ctx context.Context) (string, bool) {
	s, err := captureBootPane(ctx, b.pane)
	return s, err == nil && s != ""
}

// booting reports that typing into the pane now would lose the text. A pane that cannot be read
// stays booting once a probe has seen it boot, and is not held against a send before that. A
// kind that only waits for its composer counts as booting while the composer cannot be read.
func (b *bootWatch) booting(ctx context.Context) bool {
	s, ok := b.screen(ctx)
	if sendWaitsForComposer(b.kind) {
		r, _ := paneModeReader(b.kind)
		return !ok || r.PaneMode(s) == ""
	}
	p, probes := bootProbe(b.kind)
	if !probes {
		return false
	}
	if !ok {
		return b.seen
	}
	booting := p.PaneBooting(s)
	b.seen = b.seen || booting
	return booting
}

// wait returns once a send need not wait any longer: the CLI is up, a modal is pending, ctx
// ended or bootWaitBudget ran out. It judges nothing; refusal does.
func (b *bootWatch) wait(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, bootWaitBudget)
	defer cancel()
	for ctx.Err() == nil && b.booting(ctx) {
		b.waited = true
		// The blocker can be slow (opencode asks its serve), so it is read only while waiting.
		if sendBlocker(b.name) != "" || !bootPause(ctx, bootPollEvery) {
			return
		}
	}
}

// refusal is what stops a send once the caller has gone or a stop was delivered since
// stopsBefore (stopCount from before the wait): a pending send must not undo it.
func (b *bootWatch) refusal(ctx context.Context, stopsBefore uint64) error {
	switch {
	case ctx.Err() != nil:
		return &sendRefused{status: http.StatusRequestTimeout, code: "send_cancelled",
			msg: "The request ended before the prompt was sent."}
	case stopCount(b.name) != stopsBefore:
		return &sendRefused{status: http.StatusConflict, code: "send_stopped",
			msg: "送信を待っている間に停止されたため、送信していません / " +
				"the session was stopped while this message was waiting, so it was not sent"}
	}
	return nil
}

// lastLook is refusal right before the keys, under the terminal lock. It also reads again what
// a wait may have outlasted. A kind that only waits for its composer is typed into anyway: an
// unreadable composer is no proof of a boot.
func (b *bootWatch) lastLook(ctx context.Context, stopsBefore uint64) error {
	var err error
	if b.waited {
		if st := sendBlocker(b.name); st != "" {
			err = &sendRefused{blocked: st}
		}
	}
	if _, probes := bootProbe(b.kind); probes && err == nil {
		look, cancel := context.WithTimeout(ctx, finalLookTimeout)
		if b.booting(look) {
			err = errStillBooting
		}
		cancel()
	}
	// Last, because both checks above can take long enough for the caller to leave.
	if gone := b.refusal(ctx, stopsBefore); gone != nil {
		return gone
	}
	return err
}
