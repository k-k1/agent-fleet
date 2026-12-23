package sessionx

// A create's initial prompt on a kind with no conversation log to diff settles delivered when the
// kind's own source shows it, and unknown (never failed) when nothing does (#6620).

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestOpencodeInitialPromptSettlesFromItsStore(t *testing.T) {
	for _, tc := range []struct {
		name   string
		accept bool
		want   string
	}{
		{name: "accepted", accept: true, want: session.InitialPromptDelivered},
		{name: "nothing in the store", want: session.InitialPromptUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, m, _, db := ocSession(t, "oc_initial_state_"+tc.name[:3])
			prev, prevWindow := initialNudgePause, initialSourceWindow
			t.Cleanup(func() { initialNudgePause, initialSourceWindow = prev, prevWindow })
			initialSourceWindow = 3 * time.Second
			if !tc.accept {
				initialSourceWindow = 100 * time.Millisecond
			}
			initialNudgePause = func() {
				if tc.accept {
					ocAccept(t, db, m.CWD(), "reply OK")
				}
			}
			if got := typeInitialPrompt(m.Name, "reply OK"); got != tc.want {
				t.Fatalf("typeInitialPrompt = %q, want %q", got, tc.want)
			}
		})
	}
}

// The source is read after the keys are in, and neither the session's lifecycle gate nor the
// input order is held for it: a move, a stop or the next delivery must not wait out the window of a
// prompt the source never shows.
func TestInitialPromptSourceReadHoldsNothing(t *testing.T) {
	_, m, _, _ := ocSession(t, "oc_initial_lease")
	prev, prevWindow := initialNudgePause, initialSourceWindow
	t.Cleanup(func() { initialNudgePause, initialSourceWindow = prev, prevWindow })
	initialSourceWindow = 3 * time.Second
	initialNudgePause = func() {}
	UpdateSessionMeta(m.Name, func(m *session.Meta) bool { m.InitialPromptState = session.InitialPromptPending; return true })

	begin := time.Now()
	returned := make(chan struct{})
	// Registered before the goroutine starts, so a failed assertion cannot leave it running while
	// HOME and the globals above are put back.
	t.Cleanup(func() { <-returned; WaitInitialDeliveries() })
	raised := raiseInitialPrompt(m.Name)
	go func() { deliverInitialPrompt(m.Name, "reply OK", raised); close(returned) }()
	select {
	case <-returned:
	case <-time.After(initialSourceWindow):
		t.Fatal("deliverInitialPrompt waited for the source, so the next delivery would too")
	}
	if st, _ := session.ReadMeta(m.Name); st.InitialPromptState != session.InitialPromptPending {
		t.Fatalf("state = %q, want pending while the source is read", st.InitialPromptState)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	x, err := lifegate.Lock(ctx, m.Name)
	if err != nil {
		t.Fatalf("the exclusive gate was not free while the source was read: %v", err)
	}
	x.Unlock()
	if time.Since(begin) >= initialSourceWindow {
		t.Fatal("control: the read had already ended")
	}
	WaitInitialDeliveries()
	if st, _ := session.ReadMeta(m.Name); st.InitialPromptState != session.InitialPromptUnknown {
		t.Fatalf("state = %q, want unknown once the read ended", st.InitialPromptState)
	}
}

// With the input order free while the first prompt is looked for, another delivery to the session
// can end first. Its outcome (a failure, a slash command's unknown) must not settle the first
// prompt's pending state or write its reason; the first one still settles from its own evidence.
func TestInitialPromptStateBelongsToTheRaisingDelivery(t *testing.T) {
	_, m, _, db := ocSession(t, "oc_initial_owner")
	prev, prevWindow := initialNudgePause, initialSourceWindow
	t.Cleanup(func() { initialNudgePause, initialSourceWindow = prev, prevWindow })
	initialSourceWindow = 5 * time.Second
	initialNudgePause = func() {}
	UpdateSessionMeta(m.Name, func(m *session.Meta) bool { m.InitialPromptState = session.InitialPromptPending; return true })

	returned := make(chan struct{})
	t.Cleanup(func() { <-returned; WaitInitialDeliveries() })
	raised := raiseInitialPrompt(m.Name)
	go func() { deliverInitialPrompt(m.Name, "reply OK", raised); close(returned) }()
	<-returned

	// A delivery that raised nothing ends first, and badly.
	noteInitialPromptReason(m.Name, 0, session.InitialPromptReasonNoPane, "")
	settleInitialPrompt(m.Name, 0, session.InitialPromptFailed)
	if st, _ := session.ReadMeta(m.Name); st.InitialPromptState != session.InitialPromptPending || st.InitialPromptReason != "" {
		t.Fatalf("a later delivery touched the first one's state: %q %q", st.InitialPromptState, st.InitialPromptReason)
	}

	ocAccept(t, db, m.CWD(), "reply OK") // the first prompt's row turns up late
	WaitInitialDeliveries()
	if st, _ := session.ReadMeta(m.Name); st.InitialPromptState != session.InitialPromptDelivered {
		t.Fatalf("state = %q, want delivered from the first prompt's own evidence", st.InitialPromptState)
	}
}

// A newer raise (a move's resend after an earlier delivery ended) takes the state over: the older
// delivery's late verdict is not the newer prompt's.
func TestInitialPromptOlderRaiseCannotSettle(t *testing.T) {
	isolateAgentState(t)
	const name = "raise_older"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude, InitialPromptState: session.InitialPromptPending})
	older := raiseInitialPrompt(name)
	newer := raiseInitialPrompt(name)
	noteInitialPromptReason(name, older, session.InitialPromptReasonNoPane, "")
	settleInitialPrompt(name, older, session.InitialPromptFailed)
	if st, _ := session.ReadMeta(name); st.InitialPromptState != session.InitialPromptPending || st.InitialPromptReason != "" {
		t.Fatalf("the older delivery touched the state: %q %q", st.InitialPromptState, st.InitialPromptReason)
	}
	noteInitialPromptReason(name, newer, session.InitialPromptReasonNoPane, "")
	settleInitialPrompt(name, newer, session.InitialPromptFailed)
	if st, _ := session.ReadMeta(name); st.InitialPromptState != session.InitialPromptFailed || st.InitialPromptReason != session.InitialPromptReasonNoPane {
		t.Fatalf("state/reason = %q/%q, want failed with the reason", st.InitialPromptState, st.InitialPromptReason)
	}
}

// A carried answer (no raise) that is still being looked for must not take the observation a later
// when_ready needs: that one still settles delivered from its own evidence.
func TestInitialPromptRaiselessDeliveryDoesNotBlockALaterOne(t *testing.T) {
	_, m, _, db := ocSession(t, "oc_initial_carried")
	prev, prevWindow := initialNudgePause, initialSourceWindow
	t.Cleanup(func() { initialNudgePause, initialSourceWindow = prev, prevWindow })
	initialSourceWindow = 2 * time.Second
	initialNudgePause = func() {}
	t.Cleanup(WaitInitialDeliveries)

	deliverInitialPrompt(m.Name, "a carried answer", 0) // never appears in the store

	initialNudgePause = func() { ocAccept(t, db, m.CWD(), "reply OK") }
	if rec := postInput(t, m.Name, `{"prompt":"reply OK","when_ready":true}`); rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rec.Code)
	}
	WaitInitialDeliveries()
	if st, _ := session.ReadMeta(m.Name); st.InitialPromptState != session.InitialPromptDelivered {
		t.Fatalf("state = %q, want delivered", st.InitialPromptState)
	}
}

// Only the kinds whose first-prompt read was checked take part. agy's and cursor's read the prompt's
// own text: a user step after agy's mark can belong to a resumed conversation, and cursor's mark is
// past the next turn's user row, so InputSeen stays out for both (#6639).
func TestInitialPromptReadIsLimitedToCheckedKinds(t *testing.T) {
	for _, kind := range []string{session.KindAgy, session.KindCursor} {
		if initialPromptTraits(kind).InputSeen != nil {
			t.Errorf("%s: the initial prompt reads InputSeen", kind)
		}
	}
	for kind, want := range map[string]bool{
		session.KindCopilot: true, session.KindOpencode: true, session.KindCodex: true,
		session.KindAgy: true, session.KindCursor: true, session.KindKiro: false,
	} {
		m := session.Meta{Name: "k-" + kind, Kind: kind}
		pre := turnMarkBaseline{mark: "m", ok: true}
		got := initialPromptReader(m, pre, time.Now(), "", "reply OK") != nil
		if got != want {
			t.Errorf("%s: has a read = %v, want %v", kind, got, want)
		}
	}
	if initialPromptReader(session.Meta{Name: "k-slash", Kind: session.KindOpencode}, turnMarkBaseline{}, time.Now(), "", "/new") != nil {
		t.Error("a slash command has a read")
	}
}

func TestAwaitInitialPromptInSource(t *testing.T) {
	prevWindow, prevPoll := initialSourceWindow, deliveryPoll
	t.Cleanup(func() { initialSourceWindow, deliveryPoll = prevWindow, prevPoll })
	initialSourceWindow, deliveryPoll = 400*time.Millisecond, 10*time.Millisecond
	typed := time.Now()
	m := session.Meta{Name: "src-x"}
	// The source shows the line once d has passed since the keys went in.
	appears := func(d time.Duration) bool { return time.Since(typed) >= d }
	for _, tc := range []struct {
		name   string
		traits agents.LiveStateTraits
		pre    turnMarkBaseline
		prompt string
		want   bool
	}{
		{name: "initial prompt seen late", prompt: "reply OK", want: true, traits: agents.LiveStateTraits{
			InitialPromptSeen: func(_ session.Meta, since time.Time, mark, p string) (bool, bool) {
				return appears(150*time.Millisecond) && since.Equal(typed) && mark == "s1" && p == "reply OK", true
			}}},
		{name: "initial prompt never seen", prompt: "reply OK", traits: agents.LiveStateTraits{
			InitialPromptSeen: func(session.Meta, time.Time, string, string) (bool, bool) { return false, true }}},
		{name: "unknown source", prompt: "reply OK", traits: agents.LiveStateTraits{
			InitialPromptSeen: func(session.Meta, time.Time, string, string) (bool, bool) { return false, false }}},
		{name: "input line after the mark", prompt: "reply OK", want: true, pre: turnMarkBaseline{mark: "m1", ok: true},
			traits: agents.LiveStateTraits{InputSeen: func(_ session.Meta, mark string) (bool, bool) {
				return appears(100*time.Millisecond) && mark == "m1", true
			}}},
		{name: "input line but no mark was taken", prompt: "reply OK",
			traits: agents.LiveStateTraits{InputSeen: func(session.Meta, string) (bool, bool) { return true, true }}},
		{name: "kind without a read", prompt: "reply OK"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typed = time.Now()
			if got := awaitInitialPromptInSource(tc.traits, m, tc.pre, typed, "s1", tc.prompt); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// A slash command starts no turn: whatever the source holds is somebody else's.
func TestInitialPromptSlashCommandIsNotLookedFor(t *testing.T) {
	_, m, _, db := ocSession(t, "oc_initial_slash")
	ocAccept(t, db, m.CWD(), "/new")
	if initialPromptReader(m, turnMarkBaseline{}, time.Now().Add(-time.Minute), "", "/new") != nil {
		t.Fatal("a slash command has a read")
	}
	// Control: the store does hold the row, so only the slash check keeps it from being found.
	if !awaitInitialPromptInSource(liveStateTraits(m.Kind), m, turnMarkBaseline{}, time.Now().Add(-time.Minute), "", "/new") {
		t.Fatal("control: the store row was not found")
	}
}

// Every kind this fix names has a source read that reaches typeInitialPrompt.
func TestInitialPromptKindsHaveASourceRead(t *testing.T) {
	for _, kind := range []string{session.KindCodex, session.KindOpencode, session.KindCopilot, session.KindAgy, session.KindCursor} {
		tr := liveStateTraits(kind)
		if tr.InitialPromptSeen == nil && tr.PromptSeen == nil && tr.InputSeen == nil {
			t.Errorf("%s: no way to see the initial prompt in the kind's source", kind)
		}
	}
}

// typeInitialPrompt is a delivery run to its verdict in place, holding whatever raise the session
// has now.
func typeInitialPrompt(name, prompt string) string {
	sessionLockMu.Lock()
	raised := initialRaises[name]
	sessionLockMu.Unlock()
	return typeInitialPromptInPlace(name, prompt, raised)
}

// The move's handler looks at the state before it raises it. A when_ready that raised, or
// delivered, in between keeps its state and its raise.
func TestMoveDeliveryRaisesOnlyFromASettledState(t *testing.T) {
	isolateAgentState(t)
	const name = "move_raise"
	for _, tc := range []struct {
		state  string
		raises bool
	}{
		{state: session.InitialPromptFailed, raises: true},
		{state: session.InitialPromptUnknown, raises: true},
		{state: session.InitialPromptPending},
		{state: session.InitialPromptDelivered},
	} {
		session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude, InitialPromptState: tc.state})
		inFlight := raiseInitialPrompt(name)
		prev, raised := raiseMoveDelivery(name)
		m, _ := session.ReadMeta(name)
		if prev != tc.state || (raised != 0) != tc.raises {
			t.Errorf("%s: prev=%q raised=%d, want prev=%q raises=%v", tc.state, prev, raised, tc.state, tc.raises)
		}
		if !tc.raises {
			settleInitialPrompt(name, inFlight, session.InitialPromptUnknown)
			after, _ := session.ReadMeta(name)
			want := tc.state
			if tc.state == session.InitialPromptPending {
				want = session.InitialPromptUnknown // the delivery in flight still settles it
			}
			if m.InitialPromptState != tc.state || after.InitialPromptState != want {
				t.Errorf("%s: state %q then %q, want %q then %q", tc.state, m.InitialPromptState, after.InitialPromptState, tc.state, want)
			}
		} else if m.InitialPromptState != session.InitialPromptPending {
			t.Errorf("%s: state = %q, want pending", tc.state, m.InitialPromptState)
		}
	}
	if _, raised := raiseMoveDelivery("move_raise_gone"); raised != 0 {
		t.Error("a session with no meta was raised")
	}
}
