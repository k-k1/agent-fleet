package sessionx

// Peer messages to a session waiting on its user (#1031). A peer send whose target shows a
// question, a plan approval or a permission prompt is not refused with 409: typed text would
// land in that dialog, but only the user can clear it, so the sender could do nothing but poll
// and resend. The message is validated as any peer send (policy, intent, rate limit), written
// to the target's pending spool (agents/pendingpeers.go) and answered 202 queued. A per-target
// delivery loop sends the spool, oldest first, once the blocker is gone AND the turn the answer
// unblocked has ended, so a message never interleaves with the work the answer started.
//
// Delivery goes through HandleSessionInput itself, so injection records, the fleet graph,
// delivery confirmation and the peer policy are the ordinary ones. The request carries a
// context mark the wire cannot set: it skips the duplicate check (the message was counted when
// it was queued) and never queues again.
//
// auth_expired and the usage-limit menu keep refusing: they can last hours, and the sender
// should know rather than wait. Console, send_to_session and scheduled sends keep every 409:
// only peer messages queue.
//
// A message is claimed by removing its file before it is sent, and written back with its place
// kept when the send fails in a way that leaves it undelivered. A crash between those two
// steps loses that one message; the alternative, removing after the send, would deliver it
// twice after a crash, and a peer acting twice on one request is the worse failure.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

const (
	// pendingPeerTTL is how long a queued message waits for the user before it is dropped.
	pendingPeerTTL = 24 * time.Hour
	// pendingPeerCap bounds one target's spool; past it a send is refused like the rate limit.
	pendingPeerCap = 20
)

var (
	// pendingPeerPoll is the delivery loop's tick while the target runs, pendingPeerIdlePoll
	// while it is stopped (a halt keeps the spool; only a start can let it go). Variables so
	// tests run in milliseconds.
	pendingPeerPoll     = 2 * time.Second
	pendingPeerIdlePoll = 10 * time.Second
	pendingPeerNow      = time.Now
	// pendingPeerWait is the loop's pause between two looks at the target. Tests replace it
	// to step the loop one look at a time.
	pendingPeerWait = time.Sleep
	// pendingWrittenBack runs after a refused delivery is back in the spool, before the delivery
	// returns. Tests read the session row there.
	pendingWrittenBack = func(string) {}
)

// queueableBlocker reports whether a peer send to a target in state st waits instead of being
// refused.
func queueableBlocker(st string) bool {
	return st == "question" || st == "plan" || st == "permission" || st == peerBlockedStarting
}

// peerQueueBlocker is promptBlocker plus a Managed handle's pending interaction: Managed
// codex keeps its question on the handle, where promptBlocker does not look (its Send refuses
// with ErrQuestionPending instead). It also holds a message for a claude session that is still
// booting (peer_boot.go). A variable so tests stub the blocker.
var peerQueueBlocker = func(m session.Meta) string {
	// claude's usage-limit menu is guarded by /input itself, not by promptBlocker; it has to be
	// seen here too, or a target with a waiting queue would take the message instead of refusing.
	if m.DriverKind() != session.DriverManaged && NormalizeKind(m.Kind) == session.KindClaude &&
		tmuxx.AtRateLimitModal(m.Name) {
		return agents.StateBlocked
	}
	if st := promptBlocker(m.Name); st != "" {
		return st
	}
	if st := peerBootBlocker(m); st != "" {
		return st
	}
	if m.DriverKind() != session.DriverManaged {
		// Unknown in a running session waits as a question does: /input would refuse the message,
		// and the queue looks again. A stopped one has no pane to ask, and /input says it is stopped.
		if id, known := openQuestion(m); id != "" || !known && SessionAlive(m) {
			return "question"
		}
		return ""
	}
	d, ok := driverOf(m)
	if !ok {
		return ""
	}
	lh, ok := d.(agents.LiveHandles)
	if !ok {
		return ""
	}
	h, ok := lh.LiveHandle(m)
	if !ok || h == nil {
		return ""
	}
	snap, err := h.Snapshot()
	if err != nil || snap.Interaction == nil {
		return ""
	}
	if snap.Interaction.Kind == agents.InteractionApproval {
		return "permission"
	}
	return "question"
}

// openQuestion is TerminalTraits.OpenQuestion, for a kind that has none too.
func openQuestion(m session.Meta) (id string, known bool) {
	if read := terminalTraits(m.Kind).OpenQuestion; read != nil {
		return read(m)
	}
	return "", true
}

// openQuestionOf is openQuestion by sid, status.UnreadQuestion when it could not be read.
func openQuestionOf(sid string) string {
	for _, m := range session.ListMetas() {
		if session.UUID(m.Dir, m.Name) == sid {
			id, known := openQuestion(m)
			if !known {
				return status.UnreadQuestion
			}
			return id
		}
	}
	return status.UnreadQuestion // the list leaves out a meta that cannot be read
}

// paneAsksMember reports that m's live pane may take typed text as the answer to a question put
// to the member: it has one open, or the read that would tell failed. No dialog is up, so
// promptBlocker lets the member's own text through.
func paneAsksMember(m session.Meta) bool {
	id, known := openQuestion(m)
	return id != "" || !known
}

// holdsAutomaticText is paneAsksMember by name. A meta that cannot be read tells nothing about the
// pane, so it holds the text too.
func holdsAutomaticText(name string) bool {
	m, st := session.ReadMetaState(name)
	return st == session.MetaUnreadable || st == session.MetaOK && paneAsksMember(m)
}

// errPaneAsksMember refuses an automatic text on paneAsksMember, before anything is typed.
var errPaneAsksMember = &sendRefused{status: http.StatusConflict, code: "question_pending",
	msg: "the session waits for its user's answer to a question, and text typed now would be taken as that answer; " +
		"send again once the user has answered in the session"}

// beforeEnter is dialogBeforeEnter, and for an automatic text paneAsksMember too: the question can
// open between the text and its Enter.
func beforeEnter(name, pane, plan string, byMember bool) error {
	if err := dialogBeforeEnter(name, pane, plan); err != nil {
		return err
	}
	if !byMember && holdsAutomaticText(name) {
		return enterBehindDialog(name, "question")
	}
	return nil
}

// peerDeliveryReady reports whether the target can take a queued message now (alive, nothing
// to answer, the turn ended) and whether it runs at all. A variable so tests stub it.
var peerDeliveryReady = func(m session.Meta) (ready, alive bool) {
	if !SessionAlive(m) {
		return false, false
	}
	if peerQueueBlocker(m) != "" {
		return false, true
	}
	if m.DriverKind() == session.DriverManaged && managedBusy(m) {
		return false, true
	}
	// heal=true: the pane, not only the hook cache, decides. A cached idle with claude's spinner
	// on screen (no working hook yet, or a prompt frame mid-answer) reads working there, and a
	// message typed then would land in the turn the answer started.
	st := DriveState(m, true, true)
	// A PolledTurnEnd kind reads limited only over its own idle, off a banner that can stay on
	// screen long after the reset: holding on it would keep the message until its TTL drops it.
	ended := st == "idle" || (st == agents.StateLimited && liveStateTraits(m.Kind).PolledTurnEnd)
	return ended && sessionInputReady(m, true), true
}

// pendingTarget serialises one target's queue decisions. mu is held for the enqueue decision
// (is anything waiting or in flight, the cap, the write), the claim, the write-back and the
// drops, never across the delivery's /input call. inflight is the claimed message on its way:
// while it is out the spool can read empty, and a new send must still queue behind it. gen
// moves on every drop (archive, trash, recreate, a gone session), so a delivery that was in
// flight across one does not write its message back.
//
// view is taken inside mu, around the two-step moves of a message between the spool and
// inflight (the claim, the write-back, the clear), so pendingPeersOf sees each message in one
// place. The session list takes view alone: mu is held across enqueueDecision's pane checks,
// which run tmux (up to 30 s), and the list must not wait for them.
type pendingTarget struct {
	mu       sync.Mutex
	view     sync.Mutex
	inflight *agents.PendingPeer
	gen      uint64
}

var (
	pendingTargetsMu sync.Mutex
	pendingTargets   = map[string]*pendingTarget{}
)

func pendingTargetOf(name string) *pendingTarget {
	pendingTargetsMu.Lock()
	defer pendingTargetsMu.Unlock()
	t := pendingTargets[name]
	if t == nil {
		t = &pendingTarget{}
		pendingTargets[name] = t
	}
	return t
}

// dropPendingPeers is every drop of a target's spool: it invalidates a delivery in flight.
func dropPendingPeers(name, reason string) {
	t := pendingTargetOf(name)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gen++
	agents.DropPendingPeers(name, reason)
	if t.inflight != nil {
		log.Printf("pending peer message: %s: %s in flight will not be written back (%s)", name, t.inflight.ID, reason)
	}
}

// pendingDelivery is the context mark on a delivery's /input request.
type pendingDeliveryKey struct{}

type pendingDelivery struct {
	id       string
	queuedAt time.Time
	out      *deliveryOutcome
}

// deliveryOutcome is what the typing knows of a delivery that its answer does not tell.
type deliveryOutcome struct {
	entered bool // the Enter went out, so no later refusal says that the message did not arrive
	unsent  bool // the text did not go in
	left    bool // it went in and no Enter followed, and its pane remembers that (peerLeftOption)
}

// peerLeftOption names, on a pane, the queued message whose text a pause left in its input box. What
// becomes of that text is up to the member: the message must not go in again beside it, nor after it
// was submitted there. It ends with the pane, and the text with it.
const peerLeftOption = "@af_peer_left"

// noteUndelivered records how the typing of a queued message ended.
func noteUndelivered(ctx context.Context, name, pane string, err error) {
	d, ok := ctx.Value(pendingDeliveryKey{}).(pendingDelivery)
	if !ok || d.out == nil {
		return
	}
	switch {
	case err == nil:
		d.out.entered = true
	case errors.Is(err, errPromptNotTyped):
		d.out.unsent = true
	case errors.Is(err, errLeftByPause):
		out, err := newBoxMark(name, pane).option("set-option", "-p", "-t", pane, peerLeftOption, d.id)
		if err != nil {
			log.Printf("pending peer message: %s: %s stays in the input box only: %v: %s", name, d.id, err, out)
		}
		d.out.left = err == nil
	}
}

func pendingDeliveryOf(r *http.Request) (pendingDelivery, bool) {
	d, ok := r.Context().Value(pendingDeliveryKey{}).(pendingDelivery)
	return d, ok
}

// leftPane answers the pane the session has now, and whether it is the one the text of the message was
// left in. When in doubt it is.
func leftPane(m session.Meta, id string) (pane string, same bool) {
	pane = tmuxx.SessionPaneID(session.TmuxName(m.Name))
	if pane == "" {
		return "", false
	}
	out, err := newBoxMark(m.Name, pane).option("show-options", "-p", "-q", "-v", "-t", pane, peerLeftOption)
	return pane, err != nil || strings.TrimSpace(string(out)) == id
}

// settleLeft decides about a message with Left. It waits while its text can still be in the box. After
// that the text was submitted or cleared there, or its pane ended with nobody seeing which, and the
// message is dropped: a request that runs twice is worse than one that its sender has to repeat.
func settleLeft(m session.Meta, p agents.PendingPeer) {
	defer holdBox(m.Name)()
	pane, same := leftPane(m, p.ID)
	if pane == "" {
		return
	}
	if same {
		if empty, _ := boxEmpty(m.Name, pane); !empty {
			return
		}
	}
	if agents.TakePendingPeer(m.Name, p.ID) {
		log.Printf("pending peer message: %s: dropped %s from %s (its text was left in the terminal, and may have been submitted there)", m.Name, p.ID, p.From)
	}
}

// leftWait bounds a stop's wait for a delivery that is ending.
const leftWait = 3 * time.Second

// proveLeftUnsent takes Left off the messages whose text is seen in the input box of the pane that is
// about to end: they were not submitted, and go out again in the next one.
func proveLeftUnsent(m session.Meta) {
	if len(projectsOver(m)) == 0 {
		return
	}
	t := pendingTargetOf(m.Name)
	ctx, cancel := context.WithTimeout(context.Background(), leftWait)
	defer cancel()
	tryUntil(ctx, func() bool { // one that this pause has cut off may not be back in the spool yet
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.inflight == nil
	})
	defer holdBox(m.Name)()
	for _, p := range agents.PendingPeers(m.Name) {
		if !p.Left {
			continue
		}
		pane, same := leftPane(m, p.ID)
		if pane == "" || !same {
			continue
		}
		empty, reads := boxEmpty(m.Name, pane)
		if empty || !reads || !promptDraftVisible(tmuxx.CapturePaneID(pane), p.Message) {
			continue
		}
		t.mu.Lock()
		if agents.TakePendingPeer(m.Name, p.ID) { // not dropped meanwhile
			p.Left = false
			if err := agents.PutPendingPeer(m.Name, p); err != nil {
				log.Printf("pending peer message: %s: lost %s from %s: write back: %v", m.Name, p.ID, p.From, err)
			}
		}
		t.mu.Unlock()
	}
}

// pendingQueueFull is the refusal past pendingPeerCap.
func pendingQueueFull() error {
	return peerReject("peer_queue_full",
		"宛先は利用者の回答待ちで、届けられていないメッセージが上限（%d 通）に達しています", pendingPeerCap)
}

// enqueueDecision is what a peer send to name does about the queue, decided under the target's
// lock so a claim, a write-back or another send cannot interleave: blockedOn == "" sends it now;
// otherwise it was queued (pending is the queue's length) or refused (err). allow is the rate
// limit, consulted only for a message that would be queued, so a refusal by the cap costs the
// sender nothing.
//
// A blocker that does not queue (an expired login, the usage-limit menu) wins over a waiting
// queue: such a send goes ahead and /input refuses it as before. Without one, a message waiting
// or in flight makes the send queue behind it.
func enqueueDecision(name string, dst session.Meta, from, intent, message string, auto bool,
	allow func() error) (blockedOn string, pending int, err error) {
	t := pendingTargetOf(name)
	t.mu.Lock()
	defer t.mu.Unlock()
	st := peerQueueBlocker(dst)
	switch {
	case queueableBlocker(st):
		blockedOn = st
	case st != "":
		return "", 0, nil
	case t.inflight != nil:
		blockedOn = t.inflight.BlockedOn
	default:
		if q := agents.PendingPeers(name); len(q) > 0 {
			blockedOn = q[0].BlockedOn
		}
		if peersHeldBack(dst) {
			blockedOn = peerBlockedPaused
		}
	}
	if blockedOn == "" {
		return "", 0, nil
	}
	n := len(agents.PendingPeers(name))
	if t.inflight != nil {
		n++
	}
	if n >= pendingPeerCap {
		return blockedOn, n, pendingQueueFull()
	}
	if err := allow(); err != nil {
		return blockedOn, n, err
	}
	p := agents.PendingPeer{ID: agents.NormalizeMsgID(""), From: from, Intent: intent,
		Message: strings.TrimSpace(message), BlockedOn: blockedOn, QueuedAt: pendingPeerNow(), Auto: auto}
	if err := agents.PutPendingPeer(name, p); err != nil {
		return blockedOn, n, err
	}
	log.Printf("pending peer message: %s: queued %s from %s (%s)", name, p.ID, from, blockedOn)
	kickPendingPeers(name)
	return blockedOn, n + 1, nil
}

func takePending(name, id string) bool {
	t := pendingTargetOf(name)
	t.mu.Lock()
	defer t.mu.Unlock()
	return agents.TakePendingPeer(name, id)
}

// pendingPeerQueue answers a peer send that waits: 202 with the state it waits on.
func writePendingQueued(w http.ResponseWriter, name, blockedOn string, pending int) {
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
		"queued": name, "blocked_on": blockedOn, "pending": pending,
	})
}

var (
	pendingRunMu sync.Mutex
	pendingRun   = map[string]bool{}
	// pendingLoops lets tests wait for every delivery loop to finish.
	pendingLoops sync.WaitGroup
)

// kickPendingPeers starts name's delivery loop unless one runs.
func kickPendingPeers(name string) {
	pendingRunMu.Lock()
	defer pendingRunMu.Unlock()
	if pendingRun[name] {
		return
	}
	pendingRun[name] = true
	pendingLoops.Add(1)
	go runPendingPeers(name)
}

// runPendingPeers delivers name's spool, oldest first, one message per ended turn. It ends when
// the spool is empty; the emptiness is re-read under pendingRunMu, so a message queued while it
// was deciding to end is never left without a loop.
//
// A message goes only when two consecutive looks, one poll apart, both find the target ready.
// One look reads several sources (the status store, the pane, the hook payloads) that are each
// rewritten while the user's answer resumes the turn, and a single read caught between two of
// those writes can say "idle" for a turn that is running; the second look a poll later sees the
// turn's working state or spinner. The price is one poll of latency on a delivery that already
// waited for the user.
func runPendingPeers(name string) {
	defer pendingLoops.Done()
	readyBefore := false
	for {
		list := agents.PendingPeers(name)
		list = dropExpiredPending(name, list)
		if len(list) == 0 {
			pendingRunMu.Lock()
			if len(agents.PendingPeers(name)) == 0 {
				delete(pendingRun, name)
				pendingRunMu.Unlock()
				return
			}
			pendingRunMu.Unlock()
			continue
		}
		meta, ok := session.ReadMeta(name)
		if !ok || meta.Archived {
			dropPendingPeers(name, "the session no longer exists or is archived")
			continue
		}
		if peersHeldBack(meta) {
			readyBefore = false
			pendingPeerWait(pendingPeerIdlePoll)
			continue
		}
		ready, alive := peerDeliveryReady(meta)
		confirmed := ready && readyBefore
		readyBefore = ready
		if confirmed {
			readyBefore = false
			if deliverPendingPeer(name, list[0]) {
				// The delivery started a turn; the next message waits for it to end.
				pendingPeerWait(pendingPeerPoll)
				continue
			}
		}
		if alive {
			pendingPeerWait(pendingPeerPoll)
		} else {
			pendingPeerWait(pendingPeerIdlePoll)
		}
	}
}

func dropExpiredPending(name string, list []agents.PendingPeer) []agents.PendingPeer {
	now := pendingPeerNow()
	out := list[:0:0]
	for _, p := range list {
		if now.Sub(p.QueuedAt) > pendingPeerTTL {
			if takePending(name, p.ID) {
				log.Printf("pending peer message: %s: dropped %s from %s queued %s (expired after %s)",
					name, p.ID, p.From, p.QueuedAt.Format(time.RFC3339), pendingPeerTTL)
			}
			continue
		}
		out = append(out, p)
	}
	return out
}

// deliverPendingPeer sends p through /input and reports whether it reached the session. A
// failure that leaves it undelivered and may clear (blocked again, stopped, rate limited)
// writes it back in place; one that will not clear (the policy now refuses, the target is gone)
// or that may already have reached the session drops it.
func deliverPendingPeer(name string, p agents.PendingPeer) bool {
	// Taken before the message leaves the spool and handed to /input on the context, so the
	// message is either delivered or back in the spool before a move can close input, where
	// the move's snapshot reads it (ADR 0115 decision 11.1). A moved session leaves it there.
	lease, err := lifegate.Enter(context.Background(), name)
	if err != nil {
		return false
	}
	defer lease.Release()
	if p.Left {
		if m, ok := session.ReadMeta(name); ok {
			settleLeft(m, p)
		}
		return false
	}
	t := pendingTargetOf(name)
	t.mu.Lock()
	t.view.Lock()
	took := t.inflight == nil && agents.TakePendingPeer(name, p.ID)
	if took {
		t.inflight = &p
	}
	t.view.Unlock()
	if !took {
		t.mu.Unlock()
		return false // the member dropped it meanwhile
	}
	gen := t.gen
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.view.Lock()
		t.inflight = nil
		t.view.Unlock()
		t.mu.Unlock()
	}()
	out := &deliveryOutcome{}
	body, _ := json.Marshal(map[string]string{"prompt": p.Message, "peer_from": p.From, "peer_intent": p.Intent})
	ctx := context.WithValue(lifegate.WithLease(context.Background(), lease), pendingDeliveryKey{}, pendingDelivery{id: p.ID, queuedAt: p.QueuedAt, out: out})
	if p.Auto {
		ctx = context.WithValue(ctx, autoInputKey{}, true) // survives the spool: the origin is the Agent's
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/sessions/"+name+"/input", bytes.NewReader(body))
	req.SetPathValue("name", name)
	rec := &captureWriter{header: http.Header{}}
	HandleSessionInput(rec, req)
	if rec.status >= 200 && rec.status < 300 {
		// Recorded here, once, rather than by /input: a delivery refused and retried would
		// otherwise add a peer arrow per attempt for a message that never arrived.
		fleetgraph.RecordPeer(p.From, name, p.Intent, p.Message)
		log.Printf("pending peer message: %s: delivered %s from %s", name, p.ID, p.From)
		return true
	}
	var resp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.body.Bytes(), &resp)
	e := resp.Error
	// 502 (delivery unconfirmed, a runtime that failed after taking the turn) and a tmux error
	// (the Enter may be what failed, the text typed) may already have reached the session; a
	// retry could deliver twice, so they drop.
	// A prompt left in the composer is not typed again either: the copy would join it.
	// Unless a pause left it there: its stop ends the pane with the text, and p.Left keeps the copy out
	// until that is known.
	keep := !out.entered && (rec.status == http.StatusConflict && (e.Code != errSubmitLeft.code || out.unsent || out.left) ||
		rec.status == http.StatusServiceUnavailable && e.Code == "projects_busy" ||
		rec.status == http.StatusTooManyRequests && e.Code == "peer_rate_limited" ||
		rec.status == http.StatusInternalServerError && e.Code != "tmux_failed")
	if keep {
		p.Left = out.left
		t.mu.Lock()
		if t.gen != gen {
			t.mu.Unlock()
			log.Printf("pending peer message: %s: dropped %s from %s (the spool was dropped during its delivery)", name, p.ID, p.From)
			return false
		}
		// Back in the spool and out of inflight in one step for the session list, which would
		// otherwise count the message twice in between.
		t.view.Lock()
		if err := agents.PutPendingPeer(name, p); err != nil {
			log.Printf("pending peer message: %s: lost %s from %s: write back: %v", name, p.ID, p.From, err)
		}
		t.inflight = nil
		t.view.Unlock()
		t.mu.Unlock()
		pendingWrittenBack(name)
		return false
	}
	log.Printf("pending peer message: %s: dropped %s from %s (delivery answered %d %s)",
		name, p.ID, p.From, rec.status, strings.TrimSpace(rec.body.String()))
	return false
}

// captureWriter is the ResponseWriter of a delivery's in-process /input call.
type captureWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *captureWriter) Header() http.Header { return c.header }
func (c *captureWriter) WriteHeader(s int) {
	if c.status == 0 {
		c.status = s
	}
}
func (c *captureWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(b)
}

// pendingPeerWire is one queued message as the mirror shows it.
type pendingPeerWire struct {
	ID        string `json:"id"`
	From      string `json:"from"`
	Intent    string `json:"intent,omitempty"`
	BlockedOn string `json:"blockedOn,omitempty"`
	QueuedAt  string `json:"queuedAt"`
	// Excerpt is the message's head, enough for the member to tell which one to drop.
	Excerpt string `json:"excerpt"`
}

const pendingExcerptRunes = 120

func pendingExcerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > pendingExcerptRunes {
		return string(r[:pendingExcerptRunes-1]) + "…"
	}
	return s
}

func pendingPeersWire(name string) []pendingPeerWire {
	var out []pendingPeerWire
	for _, p := range agents.PendingPeers(name) {
		out = append(out, pendingPeerWire{ID: p.ID, From: p.From, Intent: p.Intent, BlockedOn: p.BlockedOn,
			QueuedAt: p.QueuedAt.UTC().Format(time.RFC3339), Excerpt: pendingExcerpt(p.Message)})
	}
	return out
}

// HandleDropPendingPeer (DELETE /sessions/{name}/pending-peer/{id}) lets the member drop one
// queued message before it is delivered.
func HandleDropPendingPeer(w http.ResponseWriter, r *http.Request) {
	name, id := r.PathValue("name"), r.PathValue("id")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	var from string
	for _, p := range agents.PendingPeers(name) {
		if p.ID == id {
			from = p.From
		}
	}
	t := pendingTargetOf(name)
	t.mu.Lock()
	took := from != "" && agents.TakePendingPeer(name, id)
	t.mu.Unlock()
	if !took {
		httpx.WriteErr(w, http.StatusNotFound, "not_pending", "no such pending message (it may have been delivered)")
		return
	}
	log.Printf("pending peer message: %s: dropped %s from %s (by the member)", name, id, from)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"dropped": id})
}

// ResumePendingPeers runs at Agent boot: it drops the spools of sessions that are gone or
// archived and restarts the delivery loop of every other one, so a restart between queueing
// and the answer loses nothing.
func ResumePendingPeers() {
	for _, name := range agents.PendingPeerSessions() {
		m, ok := session.ReadMeta(name)
		switch {
		case !ok:
			dropPendingPeers(name, "the session no longer exists")
			continue
		case m.Archived:
			dropPendingPeers(name, "the session is archived")
			continue
		}
		agents.SweepPendingTemp(name)
		if len(agents.PendingPeers(name)) > 0 {
			kickPendingPeers(name)
		}
	}
}

// pendingInflightTouches reports whether a claimed pending message, already out of the spool and
// on its way through /input, is addressed to or sent by a session in members. During that window
// the spool reads empty, so the stalled-tree watch has to look here too.
func pendingInflightTouches(members map[string]bool) bool {
	pendingTargetsMu.Lock()
	targets := make(map[string]*pendingTarget, len(pendingTargets))
	for n, t := range pendingTargets {
		targets[n] = t
	}
	pendingTargetsMu.Unlock()
	for n, t := range targets {
		t.mu.Lock()
		in := t.inflight
		t.mu.Unlock()
		if in != nil && (members[n] || members[in.From]) {
			return true
		}
	}
	return false
}

// pendingPeersOf is the peer messages still on their way to session name (#5270), nil for none: the
// pending spool, the one claimed from it and in /input, and held peer input. The spool and the
// claim are read under the target's view lock, which every move between them takes: read apart,
// a message written back and released between the two reads would be in neither.
//
// A message being handed to a Managed runtime that queues it behind a turn can be counted twice
// for the moment until /input returns: the runtime's held copy carries an id and a queue time of
// its own. The count is an upper bound; the Control Plane reads only whether it is above zero.
func pendingPeersOf(name string) *session.PendingPeers {
	t := pendingTargetOf(name)
	t.view.Lock()
	n, newest := agents.QueuedPeersTo(name)
	if in := t.inflight; in != nil {
		n++
		if in.QueuedAt.After(newest) {
			newest = in.QueuedAt
		}
	}
	t.view.Unlock()
	if n == 0 {
		return nil
	}
	return &session.PendingPeers{Count: n, NewestAt: newest.UTC().Format(time.RFC3339)}
}
