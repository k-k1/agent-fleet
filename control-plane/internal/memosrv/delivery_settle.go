package memosrv

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/memoafter"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- The settles: each a conditional write on the delivery's state ---------------------------

// memoWriteCtx is the context of a delivery write. A caller's deadline (the settle pass's) is
// kept: a write that waits on another Control Plane's membership lock must not hold the tick,
// and every schedule behind it, past its budget. A caller without one (a send, whose outcome
// has to be recorded even if the tick is cancelled) gets memoDeliveryWriteWait. Either way a
// write that does not finish decides nothing, and the next tick reconciles from the state.
func memoWriteCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(context.WithoutCancel(ctx), memoDeliveryWriteWait)
}

// memoProgressCtx is the context of a write that records progress the next tick builds on: a
// retire the Agent confirmed, a first turn read, a delivery stamped as tried. The work it records
// has been done (or begun), so a settle pass whose budget ran out meanwhile must not lose it, or the
// same work is repeated first on every tick and starves what is behind it. It does not inherit the
// pass's deadline. Writes that decide something keep memoWriteCtx.
func memoProgressCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), memoDeliveryWriteWait)
}

// memoDeliveryMove moves a delivery and, only when that write won, applies then to its
// messages, in one MemoTx. It reports whether the move won.
func memoDeliveryMove(ctx context.Context, st store.MemoStore, d store.MemoDelivery, from, to, session, outcome string,
	then func(tx store.MemoTxOps, at string) error) (bool, error) {
	won := false
	wctx, cancel := memoWriteCtx(ctx)
	defer cancel()
	err := st.MemoTx(wctx, d.MembershipID, func(tx store.MemoTxOps) error {
		at := store.DeliveryTS(time.Now())
		ok, err := tx.MoveDelivery(d.ID, from, to, session, outcome, at)
		if err != nil || !ok {
			return err
		}
		won = true
		if then != nil {
			return then(tx, at)
		}
		return nil
	})
	return won && err == nil, err
}

// closeNotSent closes a delivery that provably sent nothing: its messages return to pending.
func (r *QueueRunner) closeNotSent(ctx context.Context, d store.MemoDelivery, from string) {
	if _, err := memoDeliveryMove(ctx, r.cp.Store(), d, from, store.DeliveryClosed, "", store.DeliveryNotSent,
		func(tx store.MemoTxOps, _ string) error { return tx.ReturnDeliveryMessages(d.ID) }); err != nil {
		log.Printf("memo queue: delivery %s: close as not sent: %v", d.ID, err)
	}
}

// memoHeldCreateRefused is memo.held_reason's reason for a message whose run the Agent refused to
// start because its repository does not match or its recipe was refused twice (closeRefused).
const memoHeldCreateRefused = "create_refused"

// memoRefusalMessageMax bounds the Agent's error message kept with a refusal.
const memoRefusalMessageMax = 300

// memoRecipeRefusalCodes are the Agent's 400 codes (sessionx create, agentroutes) about the run's
// recipe. Any other 400 after the key was taken (bad_dir for a working copy being cloned again,
// driver_unsupported from an Agent not updated yet) is not kept and takes the plain not-sent path.
// The Agent keeps the same codes with a refused key (sessionx keptRefusalCodes): keep them in step.
var memoRecipeRefusalCodes = map[string]bool{
	"bad_model":                      true,
	"model_hidden":                   true,
	agentroutes.CodeBadRoute:         true,
	agentroutes.CodeRouteUnsupported: true,
	"route_model_mismatch":           true,
}

// queueCreateRefusal reads the recipe and origin errors an Agent may keep under a delivery's key.
func queueCreateRefusal(status int, body []byte) *store.DeliveryRefusal {
	if status != http.StatusBadRequest && status != http.StatusConflict {
		return nil
	}
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil {
		return nil
	}
	return queueRefusal(status, e.Error.Code, e.Error.Message)
}

// queueRefusal keeps only errors whose messages are safe to show in the queue history.
func queueRefusal(status int, code, message string) *store.DeliveryRefusal {
	if !(status == http.StatusBadRequest && memoRecipeRefusalCodes[code]) &&
		!(status == http.StatusConflict && (code == "origin_changed" || code == "origin_rewritten")) {
		return nil
	}
	return &store.DeliveryRefusal{Status: status, Code: code,
		Message: clipRunes(strings.TrimSpace(message), memoRefusalMessageMax)}
}

// abandonedCreateRefusal reads the refusal in a not_created abandon answer: what the Agent
// answered a create whose answer this Control Plane lost (a restart before it was written down).
// The recipe comes from the answer too, as the create named it: the category's settings may have
// changed since. Nil when the Agent did not keep a refusal.
func abandonedCreateRefusal(body []byte) *store.DeliveryRefusal {
	var e struct {
		Refused *struct {
			Status  int    `json:"status"`
			Code    string `json:"code"`
			Message string `json:"message"`
			Kind    string `json:"kind"`
			Model   string `json:"model"`
			Effort  string `json:"effort"`
			Route   string `json:"route"`
		} `json:"refused"`
	}
	if json.Unmarshal(body, &e) != nil || e.Refused == nil {
		return nil
	}
	ref := queueRefusal(e.Refused.Status, e.Refused.Code, e.Refused.Message)
	if ref != nil {
		ref.Recipe = memoRefusalRecipe(e.Refused.Kind, e.Refused.Model, e.Refused.Effort, e.Refused.Route)
	}
	return ref
}

// memoRefusalRecipe is the effective recipe a delivery's create is sent with, as a refusal keeps it.
func memoRefusalRecipe(kind, model, effort, route string) string {
	return strings.Join([]string{agentkinds.InjectKind(kind), model, effort, route}, "|")
}

// refusedBefore says whether message id was refused already under its current release: the
// message's last delivery before d, among the queue's recent ones, was refused with the same code
// and the same effective recipe, after the message was last approved. A run in between (one that
// started, or failed for another reason), a person's new approval, or a change of the message's or
// the category's recipe starts the count again. recent comes from RecentQueueDeliveries, newest
// first, held refusals left out.
func refusedBefore(recent []store.MemoDelivery, d store.MemoDelivery, id string, ref store.DeliveryRefusal, releasedAt string) bool {
	// A close is stamped to the microsecond (store.DeliveryTS), a release to the nanosecond.
	released, _ := time.Parse(time.RFC3339Nano, releasedAt)
	released = released.Truncate(time.Microsecond)
	for _, p := range recent {
		if p.ID == d.ID || !slices.Contains(p.MessageIDs, id) {
			continue
		}
		prev := store.ParseDeliveryRefusal(p.Refusal)
		if prev == nil || prev.Code != ref.Code || prev.Recipe != ref.Recipe {
			return false
		}
		closed, err := time.Parse(time.RFC3339Nano, p.ClosedAt)
		return err == nil && !closed.Before(released)
	}
	return false
}

// closeRefused closes as not sent a delivery whose create the Agent refused, and keeps the
// refusal with it. A message whose origin fails the check is held immediately. A recipe refused
// for the first time under its current approval
// and recipe goes back to pending under the back-off, as on any not-sent close: an answer from a
// catalogue that was not complete yet (an OpenCode daemon still starting, a Codex list that could
// not be read) passes on the next try. A message refused the same way again is held for the member
// with the Agent's reason: returned to pending, it would be refused on every fire. A delivery that
// held all of its messages leaves the back-off, which would otherwise stop every other message of
// the queue behind them. ref names the recipe the create was sent with.
func (r *QueueRunner) closeRefused(ctx context.Context, d store.MemoDelivery, ref store.DeliveryRefusal) {
	r.closeCreateRefusal(ctx, d, store.DeliverySending, ref)
}

func (r *QueueRunner) closeCreateRefusal(ctx context.Context, d store.MemoDelivery, from string, ref store.DeliveryRefusal) {
	held, _ := json.Marshal(memoafter.HeldReason{Reason: memoHeldCreateRefused, At: store.DeliveryTS(time.Now()),
		Code: ref.Code, Message: ref.Message})
	then := func(tx store.MemoTxOps, _ string) error {
		if ref.Status == http.StatusConflict {
			// An origin mismatch or incompatible Agent needs a member's intervention.
			ref.Held = d.MessageIDs
		} else {
			recent, err := tx.RecentQueueDeliveries(d.QueueID, memoRefusalLookback)
			if err != nil {
				return err
			}
			ref.Held = nil
			for _, id := range d.MessageIDs {
				m, ok, err := tx.GetMemo(id)
				if err != nil {
					return err
				}
				if ok && m.State == store.MemoStateClaimed && m.DeliveryID == d.ID && refusedBefore(recent, d, id, ref, m.ReleasedAt) {
					ref.Held = append(ref.Held, id)
				}
			}
		}
		raw, _ := json.Marshal(ref)
		all := len(ref.Held) > 0 && len(ref.Held) == len(d.MessageIDs)
		if err := tx.SetDeliveryRefusal(d.ID, string(raw), all); err != nil {
			return err
		}
		if err := tx.HoldDeliveryMessages(d.ID, ref.Held, string(held)); err != nil {
			return err
		}
		if all {
			return nil
		}
		return tx.ReturnDeliveryMessages(d.ID)
	}
	if _, err := memoDeliveryMove(ctx, r.cp.Store(), d, from, store.DeliveryClosed, "", store.DeliveryNotSent, then); err != nil {
		log.Printf("memo queue: delivery %s: close as refused: %v", d.ID, err)
	}
}

// memoRefusalLookback is how many of the queue's newest deliveries closeRefused looks through for
// the retried refusal. One further back only means one more retry under the back-off.
const memoRefusalLookback = 8

// closeUnknown closes a delivery whose create may or may not have happened and whose session
// cannot be found: its messages become unconfirmed, shown to the person and never fired again
// by themselves. A duplicate would do the work twice.
func (r *QueueRunner) closeUnknown(ctx context.Context, d store.MemoDelivery) {
	won, err := memoDeliveryMove(ctx, r.cp.Store(), d, store.DeliverySending, store.DeliveryClosed, "", store.DeliveryUnknown,
		func(tx store.MemoTxOps, _ string) error { return tx.UnconfirmDeliveryMessages(d.ID) })
	if err != nil {
		log.Printf("memo queue: delivery %s: close as unknown: %v", d.ID, err)
		return
	}
	if won {
		// The messages are shown to the person and never fired again by themselves: tell them
		// once. A close that lost the write to another Control Plane is told by that one.
		r.notifyQueue(ctx, d, "memo-delivery-unconfirmed", "memo-unconfirmed-"+d.ID, map[string]any{"messages": len(d.MessageIDs)})
	}
}

// open records the session a sending delivery created: its messages are delivered.
func (r *QueueRunner) open(ctx context.Context, d store.MemoDelivery, session string) {
	if _, err := memoDeliveryMove(ctx, r.cp.Store(), d, store.DeliverySending, store.DeliveryOpen, session, "",
		func(tx store.MemoTxOps, at string) error { return tx.DeliverDeliveryMessages(d.ID, at) }); err != nil {
		log.Printf("memo queue: delivery %s: open with %s: %v", d.ID, session, err)
	}
}

func (r *QueueRunner) closeOpen(ctx context.Context, d store.MemoDelivery, outcome string) {
	// A close made without a report (an older Agent, or a session gone) is not based on the last
	// kept read: the answer read is not pinned to it. A clean one cannot apply a hand-back either:
	// it says so.
	then := func(tx store.MemoTxOps, _ string) error {
		if err := tx.ForgetDeliveryCloseTurn(d.ID); err != nil {
			return err
		}
		if outcome == store.DeliveryClean && d.DeferAt != "" {
			return tx.SetDeliveryDeferResult(d.ID, store.DeferDroppedUnread, "")
		}
		return nil
	}
	if _, err := memoDeliveryMove(ctx, r.cp.Store(), d, store.DeliveryOpen, store.DeliveryClosed, "", outcome, then); err != nil {
		log.Printf("memo queue: delivery %s: close: %v", d.ID, err)
	}
}
