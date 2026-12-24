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
// An agents.PaneInstaller launch can put minutes of CLI install before all that, and nothing is
// typed while it runs.

var (
	// bootWaitBudget bounds a send's wait by the clock, the pane reads in it included.
	bootWaitBudget     = 15 * time.Second
	initialReadyBudget = 30 * time.Second
	bootPollEvery      = 500 * time.Millisecond
	// finalLookTimeout bounds the pane read right before the keys: it runs under the terminal
	// lock, where a stop waits no longer than stopLockWait.
	finalLookTimeout = 3 * time.Second
	// initialInstallBudget bounds how long a launch prompt waits for an install in its pane
	// (kiro's download is about 554 MB). Past it the prompt is given up visibly.
	initialInstallBudget = 20 * time.Minute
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
	// sendBlocker is promptBlocker, captureBootPane the pane read and paneLaunchOf the launch
	// read, as variables so a test can act inside them.
	sendBlocker     = promptBlocker
	captureBootPane = tmuxx.CapturePaneIDContext
	// captureStyledPane keeps the escape sequences (agents.EmptyComposerReader).
	captureStyledPane = tmuxx.CapturePaneStyledContext
	paneLaunchOf      = tmuxx.PaneLaunchOf
)

// sendRefused is why a send that waited for a boot was not typed.
type sendRefused struct {
	status  int
	code    string
	msg     string
	blocked string // promptBlocker's state, for writeBlockedErr
	gate    bool   // an agents.SubmitGate refusal
}

func (e *sendRefused) Error() string { return "send refused: " + e.code + e.blocked }

// errNotRunning is a send whose launch ended while it waited for the CLI to start.
var errNotRunning = &sendRefused{status: http.StatusConflict, code: "not_running",
	msg: "session is not running; start it first"}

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

// stops counts the stops delivered to each Terminal session since the Agent started (n), and the
// stop requests received, delivered or not (asked).
var stops = struct {
	sync.Mutex
	n, asked map[string]uint64
}{n: map[string]uint64{}, asked: map[string]uint64{}}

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

// noteStopAsked records a stop request before it waits for the pane or is turned down: a send
// that would press Enter again must not wait for noteStop, since it may itself be holding the
// pane the stop is waiting for.
func noteStopAsked(name string) {
	stops.Lock()
	defer stops.Unlock()
	stops.asked[name]++
}

// stopMark is where name's stops stand now, for stopAsked.
func stopMark(name string) uint64 {
	stops.Lock()
	defer stops.Unlock()
	return stops.n[name] + stops.asked[name]
}

// stopAsked reports a stop delivered or requested since mark, or one still on its way.
func stopAsked(name string, mark uint64) bool {
	_, pending := interruptsInFlight.Load(name)
	return pending || stopMark(name) != mark
}

// bootScreenProbe is kind's positive boot-screen reading, for a kind that only waits for its composer.
func bootScreenProbe(kind string) (agents.BootScreenProbe, bool) {
	a, _ := RegisteredAgent(kind)
	p, ok := a.(agents.BootScreenProbe)
	return p, ok
}

func bootProbe(kind string) (agents.SendBootProbe, bool) {
	a, _ := RegisteredAgent(kind)
	p, ok := a.(agents.SendBootProbe)
	return p, ok
}

// paneInstalling reports that the launch in pane is still installing kind's CLI.
func paneInstalling(kind, pane string) bool {
	a, _ := RegisteredAgent(kind)
	p, ok := a.(agents.PaneInstaller)
	return ok && p.PaneInstalling(pane)
}

// gatesOnBoot reports that a send to a Terminal session of kind looks for a boot first.
func gatesOnBoot(kind string) bool {
	_, probes := bootProbe(kind)
	a, _ := RegisteredAgent(kind)
	_, installs := a.(agents.PaneInstaller)
	return probes || installs || sendWaitsForComposer(kind)
}

// bootWatch is one send's looks at the pane its keys go to.
type bootWatch struct {
	name, pane, kind string
	seen             bool // a probe has shown a boot
	waited           bool // the send paused for it
	// Set for a launch prompt only: the launch it is for (tmuxx.PaneLaunch), and that an
	// install was seen in it.
	launch    string
	installed bool
	// Set by wait: the launch the send started with (tmuxx.PaneLaunchOf, not the pane id: a new
	// tmux server hands the same id out again), and why the wait ended early.
	started string
	ended   error
}

// screen reads the pane; false when it could not be read ("" too: a blank pane is a screenful
// of newlines).
func (b *bootWatch) screen(ctx context.Context) (string, bool) {
	s, err := captureBootPane(ctx, b.pane)
	return s, err == nil && s != ""
}

// booting reports that typing into the pane now would lose the text.
func (b *bootWatch) booting(ctx context.Context) bool {
	return b.judge(b.screen(ctx))
}

// judge is booting's reading of one screen, for the wait and the initial prompt's readiness. A
// pane that cannot be read stays booting once a probe has seen it boot; before that it starts no
// wait. A kind that only waits for its composer counts as booting while the composer cannot be
// read.
func (b *bootWatch) judge(s string, ok bool) bool {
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

// composerUp is the initial prompt's readiness: PaneMode answering on the target pane.
func (b *bootWatch) composerUp(ctx context.Context) bool {
	s, ok := b.screen(ctx)
	b.judge(s, ok) // records a boot, so that a later unreadable pane is not taken for a booted one
	r, reads := paneModeReader(b.kind)
	return ok && reads && r.PaneMode(s) != ""
}

// blocker is sendBlocker bounded by ctx; false when it did not answer in time. Its tmux calls
// and serve requests have longer limits of their own, and the call is left to finish by them.
func (b *bootWatch) blocker(ctx context.Context) (string, bool) {
	read, name := sendBlocker, b.name
	ch := make(chan string, 1)
	go func() { ch <- read(name) }()
	select {
	case st := <-ch:
		return st, true
	case <-ctx.Done():
		return "", false
	}
}

var (
	// errStopWhileInstalling, errLaunchGone and errInstallTooLong end a launch prompt that had an
	// install to wait for.
	errStopWhileInstalling = errors.New("the session was stopped while this prompt waited for its CLI install")
	errLaunchGone          = errors.New("the launch this prompt waited for has ended")
	errInstallTooLong      = errors.New("the CLI install did not end in time")
)

// abandoned is why a launch prompt that sat through an install must not be typed anymore: a stop
// was delivered since stopsBefore, or its launch is gone. The launch, not the pane id: a halt of
// the last session ends the tmux server, and the next one hands the same id to another session.
func (b *bootWatch) abandoned(stopsBefore uint64) error {
	if !b.installed {
		return nil
	}
	if stopCount(b.name) != stopsBefore {
		return errStopWhileInstalling
	}
	if id, _, ok := tmuxx.PaneLaunch(session.TmuxName(b.name)); !ok || id != b.launch {
		return errLaunchGone
	}
	return nil
}

// awaitComposer is a launch prompt's wait for the composer of a session just created: ready is
// false when initialReadyBudget ran out, and the caller then types best-effort. The budget does
// not run while the pane installs the CLI, and starts again once the install is over, since the
// TUI has yet to boot. An error means nothing may be typed: the install outlasted
// initialInstallBudget, or abandoned says so.
func (b *bootWatch) awaitComposer(stopsBefore uint64) (ready bool, err error) {
	installDeadline := time.Now().Add(initialInstallBudget)
	readyBy := time.Now().Add(initialReadyBudget)
	for {
		// Ahead of the install check: an install still running must not keep a dropped prompt
		// waiting, and the next launch may be installing under the same pane id.
		if err := b.abandoned(stopsBefore); err != nil {
			return false, err
		}
		if paneInstalling(b.kind, b.pane) {
			if !time.Now().Before(installDeadline) {
				return false, errInstallTooLong
			}
			b.installed = true
			bootPause(context.Background(), bootPollEvery)
			readyBy = time.Now().Add(initialReadyBudget)
			continue
		}
		if !time.Now().Before(readyBy) {
			return false, nil
		}
		ctx, cancel := context.WithDeadline(context.Background(), readyBy)
		up := b.composerUp(ctx)
		if !up {
			bootPause(ctx, bootPollEvery)
		}
		cancel()
		if up {
			return true, nil
		}
	}
}

// launchEnded reports that the launch this send is waiting on is gone: its session no longer
// exists (errNotRunning), or the pane the keys go to is closed or now belongs to another launch
// (errStillBooting, since the next one is starting). The launch is that pane's own, whichever pane
// of its window is selected, so a helper pane beside it opening or closing changes nothing. The
// first look takes the launch the send started with. A tmux that does not answer in ctx is no
// proof either way.
func (b *bootWatch) launchEnded(ctx context.Context) error {
	// Its own, shorter deadline: a tmux that stalls on this one read must not use up the wait's
	// budget before the composer is read, which main's send never had to do.
	ctx, cancel := context.WithTimeout(ctx, finalLookTimeout)
	defer cancel()
	id, live, err := paneLaunchOf(ctx, session.TmuxName(b.name), b.pane)
	switch {
	case err != nil:
		return nil
	case !live:
		return errNotRunning
	case id == "" || (b.started != "" && id != b.started):
		return errStillBooting
	}
	b.started = id
	return nil
}

// screenRefusal judges one snapshot of the pane the keys go to, for both a modal and a boot, so
// that neither answer is older than the other. A pane that cannot be read is refused, boot seen
// or not: a permission prompt may be on it. A probe kind only; a kind that only waits for its
// composer is refused on a screen it positively knows to be a boot (bootScreenRefusal).
func (b *bootWatch) screenRefusal(ctx context.Context) error {
	p, probes := bootProbe(b.kind)
	if !probes {
		return b.bootScreenRefusal(ctx)
	}
	s, ok := b.screen(ctx)
	if !ok {
		return errStillBooting
	}
	if st := p.ScreenModal(s); st != "" {
		return &sendRefused{blocked: st}
	}
	if b.judge(s, ok) {
		return errStillBooting
	}
	return nil
}

// bootScreenRefusal refuses a screen that is positively a boot or sign-in step, for a kind that
// only waits for its composer: past the wait it is otherwise typed into, and an unreadable
// composer is no proof of a boot. A pane that cannot be read is no proof either.
func (b *bootWatch) bootScreenRefusal(ctx context.Context) error {
	p, ok := bootScreenProbe(b.kind)
	if !ok || !sendWaitsForComposer(b.kind) {
		return nil
	}
	if s, ok := b.screen(ctx); ok && p.PaneBootScreen(s) {
		return errStillBooting
	}
	return nil
}

// wait returns once a send need not wait any longer: the CLI is up, a modal is pending, the
// launch it waits on has ended, ctx ended or bootWaitBudget ran out. It judges nothing; refusal
// and lastLook do.
func (b *bootWatch) wait(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, bootWaitBudget)
	defer cancel()
	for ctx.Err() == nil {
		// Before the pane look: a dead launch reads as an unreadable pane, which a kind that only
		// waits for its composer takes for a boot. The send holds the session's lifecycle lease
		// meanwhile, so waiting out the cap on a launch that is gone keeps a stop of it away.
		if b.ended = b.launchEnded(ctx); b.ended != nil || !b.booting(ctx) {
			return
		}
		b.waited = true
		// The blocker can be slow (opencode asks its serve), so it is read only while waiting.
		if st, ok := b.blocker(ctx); !ok || st != "" || !bootPause(ctx, bootPollEvery) {
			return
		}
	}
}

// refusal is what stops a send once the caller has gone, a stop was delivered since
// stopsBefore (stopCount from before the wait) or the launch ended during it: a pending send
// must not undo a stop.
func (b *bootWatch) refusal(ctx context.Context, stopsBefore uint64) error {
	switch {
	case ctx.Err() != nil:
		return &sendRefused{status: http.StatusRequestTimeout, code: "send_cancelled",
			msg: "The request ended before the prompt was sent."}
	case stopCount(b.name) != stopsBefore:
		return &sendRefused{status: http.StatusConflict, code: "send_stopped",
			msg: "送信を待っている間に停止されたため、送信していません / " +
				"the session was stopped while this message was waiting, so it was not sent"}
	case b.ended != nil:
		return b.ended
	}
	return nil
}

// lastLook is refusal right before the keys, under the terminal lock, where finalLookTimeout
// covers all of it. It also reads again what a wait may have outlasted: the blocker (a form the
// shared serve holds is on no screen), then the pane. A kind that only waits for its composer is
// typed into anyway, unless its launch is still installing or its pane is positively a boot screen
// (agents.BootScreenProbe): an unreadable composer is no proof of a boot.
func (b *bootWatch) lastLook(ctx context.Context, stopsBefore uint64) error {
	look, cancel := context.WithTimeout(ctx, finalLookTimeout)
	defer cancel()
	var err error
	// A composer-wait kind reads it again even without a wait: a permission prompt that opened
	// since the first read is on a screen no probe judges, and the Enter would answer it.
	if b.waited || sendWaitsForComposer(b.kind) {
		switch st, ok := b.blocker(look); {
		case !ok:
			err = errStillBooting
		case st != "":
			err = &sendRefused{blocked: st}
		}
	}
	if err == nil {
		err = b.screenRefusal(look)
	}
	// A kind that only waits for its composer is otherwise typed into past the wait, and an
	// install outlasts any wait: the text would be lost and the send answered as delivered.
	if err == nil && paneInstalling(b.kind, b.pane) {
		err = errStillBooting
	}
	// The launch the wait followed, read again after the screen: a relaunch between the wait's
	// last look and the keys would otherwise show a composer that is the new launch's.
	if err == nil && b.started != "" {
		err = b.launchEnded(look)
	}
	// Last, because the checks above can take long enough for the caller to leave.
	if gone := b.refusal(ctx, stopsBefore); gone != nil {
		return gone
	}
	return err
}
