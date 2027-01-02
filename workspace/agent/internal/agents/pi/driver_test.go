package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func managedPiFixture(t *testing.T) (driver, session.Meta) {
	t.Helper()
	return memberAPIFixture(t, geminiAPI)
}

func memberAPIFixture(t *testing.T, route memberAPIRoute) (driver, session.Meta) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	p, ok := apiModelRouteFor(string(route))
	if !ok {
		t.Fatal("route has no Pi API model")
	}
	_, variable := route.provider()
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("Python 3 is required for the stdio fixture")
	}
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	data.Opencode = map[string]string{variable: string(route) + "-test-fixture"}
	if err := data.Save(); err != nil {
		t.Fatal(err)
	}
	m := session.Meta{Name: "pi-test", Dir: t.TempDir(), Kind: session.KindPi, Driver: session.DriverManaged, Model: p.model}
	bound, refusal := (agentImpl{}).BindRoute(agents.RouteSelection{Route: string(route)})
	if refusal != nil {
		t.Fatal(refusal)
	}
	m.Route = &bound
	bin := filepath.Join(t.TempDir(), "pi-fixture")
	if err := os.WriteFile(bin, []byte(piDriverFixture), 0700); err != nil {
		t.Fatal(err)
	}
	d := driver{bin: bin}
	t.Cleanup(func() { dropHandle(m.Name) })
	return d, m
}

func waitForPiTurn(t *testing.T, h agents.ThreadHandle, want agents.TurnState) {
	t.Helper()
	timeout := time.NewTimer(6 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case event := <-h.Events():
			switch event.TurnState {
			case agents.TurnCompleted, agents.TurnFailed, agents.TurnAborted, agents.TurnCancelled, agents.TurnUnknown:
				if event.TurnState != want {
					t.Fatalf("turn ended as %s, want %s", event.TurnState, want)
				}
				return
			}
		case <-timeout.C:
			t.Fatal("Pi turn did not settle")
		}
	}
}

func TestManagedPiMemberAPITurnAndResume(t *testing.T) {
	for _, route := range []memberAPIRoute{geminiAPI, openAIAPI} {
		t.Run(string(route), func(t *testing.T) { testManagedPiMemberAPITurnAndResume(t, route) })
	}
}

func TestManagedPiReportsContextThroughCompactionAndResume(t *testing.T) {
	d, m := managedPiFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	report := func(tokens, window int) {
		t.Helper()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			if c, ok := (agentImpl{}).TryLiveContext(m.Name); ok && c.Model == m.Model && c.Tokens == tokens && c.Window == window {
				return
			}
			select {
			case <-tick.C:
			case <-ctx.Done():
				t.Fatalf("Pi context = %+v, want %d/%d", (agentImpl{}).ContextFill(m), tokens, window)
			}
		}
	}
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	handlesMu.Lock()
	unknown := make(chan bool, 1)
	go func() {
		c, ok := (agentImpl{}).TryLiveContext(m.Name)
		unknown <- ok && c.Unknown
	}()
	select {
	case ok := <-unknown:
		handlesMu.Unlock()
		if !ok {
			t.Fatal("contended context read did not report unknown")
		}
	case <-ctx.Done():
		handlesMu.Unlock()
		t.Fatal("context read blocked on the handle registry")
	}
	for _, prompt := range []string{"first context", "reject two stats", "ordinary context", "compact without response", "restored context"} {
		if err := h.Send(agents.TurnInput{Prompt: prompt}); err != nil {
			t.Fatal(err)
		}
		waitForPiTurn(t, h, agents.TurnCompleted)
		switch prompt {
		case "reject two stats":
			report(0, 0)
		case "compact without response":
			report(0, 12000)
			if c, ok := (agentImpl{}).TryLiveContext(m.Name); !ok || !c.Unknown {
				t.Fatalf("context after compaction = %+v, %v", c, ok)
			}
		default:
			report(15, 12000)
		}
	}
	dropHandle(m.Name)
	// Contend the registry once so the wait takes its retry path in an ordinary run.
	handlesMu.Lock()
	time.AfterFunc(20*time.Millisecond, handlesMu.Unlock)
	waitForPiContextGone(t, m.Name)
	// A retired handle that stays registered also reports no context, so ask the registry.
	if _, ok := lifecycle.Get(m.Name); ok {
		t.Fatal("dropHandle left the handle registered")
	}
	if _, err := d.Resume(m); err != nil {
		t.Fatal(err)
	}
	report(15, 12000)
}

// waitForPiContextGone waits until a stopped Pi has no live context. TryLiveContext never
// blocks, so contention can make it answer unknown for a moment; a sample with known values
// fails at once.
func waitForPiContextGone(t *testing.T, name string) {
	t.Helper()
	timeout := time.NewTimer(6 * time.Second)
	defer timeout.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		c, ok := (agentImpl{}).TryLiveContext(name)
		if !ok {
			return
		}
		if !c.Unknown {
			t.Fatalf("stopped Pi still has live context: %+v", c)
		}
		select {
		case <-tick.C:
		case <-timeout.C:
			t.Fatalf("stopped Pi context stayed unknown: %+v", c)
		}
	}
}

func TestManagedPiStoredContextWaitsForStoppingChild(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if td, _ := (agentImpl{}).Transcript(m); td.Context == nil || !td.Context.Incomplete || len(td.Turns) != 0 {
		t.Fatalf("no initial log yet must be retryable: %+v", td.Context)
	}
	if err := h.Send(agents.TurnInput{Prompt: "first context"}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCompleted)
	finish := h.(*threadHandle).Down()
	td, _ := (agentImpl{}).Transcript(m)
	if td.Context == nil || !td.Context.Incomplete || td.Context.Tokens != 15 || len(td.Turns) != 2 {
		t.Fatalf("a complete prefix is provisional while the stopped child can write: %+v", td.Context)
	}
	if c, ok := (agentImpl{}).TryLiveContext(m.Name); !ok || !c.Unknown {
		t.Fatalf("context while stopping = %+v, %v", c, ok)
	}
	billed, ok := (agentImpl{}).SettleUsage(m)
	if c := transcript.LatestContextSnapshot(billed); !ok || c == nil || !c.Incomplete || len(billed) < 2 || billed[1].OutTok != 3 {
		t.Fatalf("in-progress stop changed accounting or finalized context: %+v, %v", c, ok)
	}
	file, err := os.OpenFile(td.Path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString(`{"type":"message","id":"last","message":{"role":"assistant","content":"final","usage":{"input":8,"output":1}}}` + "\n")
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	finish()
	td, _ = (agentImpl{}).Transcript(m)
	if td.Context == nil || td.Context.Incomplete || td.Context.Tokens != 9 {
		t.Fatalf("stopped context did not use the final record: %+v", td.Context)
	}
	if c := transcript.LatestContextSnapshot(billed); !c.Incomplete || c.Tokens != 15 {
		t.Fatalf("an earlier accounting read became final after exit: %+v", c)
	}
	dropHandle(m.Name)
	exited := make(chan struct{})
	release := agents.TrackManagedChild(m.Name, exited)
	defer release()
	if c, ok := (agentImpl{}).TryLiveContext(m.Name); !ok || !c.Unknown {
		t.Fatalf("context after detaching an unreaped child = %+v, %v", c, ok)
	}
	td, _ = (agentImpl{}).Transcript(m)
	if td.Context == nil || !td.Context.Incomplete {
		t.Fatalf("detached writer did not keep saved context provisional: %+v", td.Context)
	}
	if _, err := d.Resume(m); err == nil || err.Error() != "Pi is still waiting for its previous process to exit" {
		t.Fatalf("Pi resumed with an unreaped previous writer: %v", err)
	}
	close(exited)
	waitForPiContextGone(t, m.Name)
	if _, err := d.Resume(m); err != nil {
		t.Fatalf("Pi could not resume after its previous writer exited: %v", err)
	}
}

func testManagedPiMemberAPITurnAndResume(t *testing.T, route memberAPIRoute) {
	t.Helper()
	d, m := memberAPIFixture(t, route)
	if route == openAIAPI {
		if err := os.MkdirAll(loginRoot(), 0700); err != nil {
			t.Fatal(err)
		}
		const registered = `{"openai":{"type":"oauth","clientId":"fixture-registration","access":"fixture-access","refresh":"fixture-refresh","expires":1,"scopes":["chatgpt.tokens.use.direct"]}}`
		if err := os.WriteFile(filepath.Join(loginRoot(), "auth.json"), []byte(registered), 0600); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(message string) {
		t.Helper()
		h, err := d.Resume(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Send(agents.TurnInput{Prompt: message}); err != nil {
			t.Fatal(err)
		}
		waitForPiTurn(t, h, agents.TurnCompleted)
	}
	turn("first message")
	first, err := openStore(m).load()
	if err != nil {
		t.Fatal(err)
	}
	if first.ModelWindow != 12000 {
		t.Fatalf("saved model window = %d, want 12000", first.ModelWindow)
	}
	dropHandle(m.Name)
	manifest := filepath.Join(openStore(m).dir, "conversation.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	malformed := bytes.Replace(raw, []byte(`"modelWindow":12000`), []byte(`"modelWindow":"invalid"`), 1)
	if bytes.Equal(raw, malformed) {
		t.Fatal("test did not corrupt the model window")
	}
	if err := os.WriteFile(manifest, malformed, 0600); err != nil {
		t.Fatal(err)
	}
	if record, err := openStore(m).load(); err != nil || record.Identity != first.Identity || record.ModelWindow != 0 {
		t.Fatalf("corrupt window made saved identity unavailable: %+v, %v", record, err)
	}
	turn("second message")
	after, err := openStore(m).load()
	if err != nil || first != after {
		t.Fatalf("conversation reference changed after resume: %+v, %v", after, err)
	}
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 4 || history.Turns[1].Text != "fixture reply" ||
		history.Turns[2].Text != "second message" {
		t.Fatalf("unexpected resumed history: %+v", history.Turns)
	}
	usage := (agentImpl{}).UsageTurns(m)
	if len(usage) != 6 || usage[1].Route != m.Route.Route ||
		usage[1].Connection != m.Route.Connection || usage[1].OutTok != 3 {
		t.Fatalf("incorrect usage for the bound API route: %+v", usage)
	}
	dropHandle(m.Name)
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	_, variable := route.provider()
	delete(data.Opencode, variable)
	if err := data.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resume(m); err == nil {
		t.Fatal("Pi resumed the API conversation without its key")
	}
	if _, ref := (agentImpl{}).BindRoute(agents.RouteSelection{Route: string(route)}); ref == nil {
		t.Fatal("Pi bound a fresh session without the selected API key")
	}
	data.Opencode[variable] = "replacement-fixture"
	if err := data.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resume(m); err == nil {
		t.Fatal("a replacement key resumed the old conversation")
	}
	if got := (agentImpl{}).UsageTurns(m); len(got) != 6 || got[1].Connection != m.Route.Connection {
		t.Fatal("a replacement key changed recorded usage")
	}
}

func TestFirstPiPromptRefusalLeavesSessionResumable(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "refuse before writing"}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnFailed)
	dropHandle(m.Name)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.QueuedItems) != 1 || history.QueuedItems[0].State != agents.EntryDeclined {
		t.Fatalf("the refusal did not preserve the prompt: %+v", history.QueuedItems)
	}
	h, err = d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "new message"}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCompleted)
}

func TestPiCancellationBeforeWriteKeepsPendingPrompt(t *testing.T) {
	d, m := managedPiFixture(t)
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	h.mu.Lock()
	h.q.Accept(agents.TurnInput{Prompt: "cancel before dispatch", Origin: agents.Origin{Kind: agents.OriginMember}})
	head, child, settled := h.q.Take(), h.child, h.settled
	h.mu.Unlock()
	if head == nil {
		t.Fatal("fixture did not take the queued input")
	}
	lease, err := lifegate.Enter(t.Context(), m.Name)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if h.run(ctx, child, settled, lease, head) {
		t.Fatal("cancelled pump advanced")
	}
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 0 || len(history.QueuedItems) != 1 || history.QueuedItems[0].State != agents.EntryQueued {
		t.Fatalf("unsent prompt was consumed or labelled uncertain: %+v", history)
	}
	dropHandle(m.Name)
	pending, _ := (agentImpl{}).Transcript(m)
	if !pending.DurableQueue || len(pending.QueuedItems) != 1 {
		t.Fatalf("stopped queue = %+v", pending)
	}
	if _, err := d.RemoveDurableInput(m, pending.QueuedItems[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := lifecycle.Get(m.Name); ok || agents.ManagedChildRunning(m.Name) {
		t.Fatal("removing a stopped session's input started a child")
	}
}

// An input whose save failed lives in the queue only. A stop loses it, so a resend has to hear that
// instead of being answered as accepted; a saved one waits for the next start.
func TestPiStopRecordsAnInputItCouldNotSave(t *testing.T) {
	d, m := managedPiFixture(t)
	t.Cleanup(func() { agents.Withdrawn.Forget(m.Name) })
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	accept := func(id string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.q.Accept(agents.TurnInput{Prompt: id, ClientMessageID: id, Origin: agents.Origin{Kind: agents.OriginMember}})
	}
	accept("saved")
	if !agents.HeldWaiting(m.Name, "saved") {
		t.Fatal("fixture did not save the input")
	}
	// A read-only folder makes the second save fail.
	files, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), "*", "*", "*", "*", m.Name, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("spool files = %q, %v", files, err)
	}
	dir := filepath.Dir(files[0])
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	accept("unsaved")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if agents.HeldWaiting(m.Name, "unsaved") {
		t.Skip("the spool write did not fail (running as root?)")
	}
	dropHandle(m.Name)
	if !agents.Withdrawn.Has(m.Name, "unsaved") {
		t.Fatal("the lost input is not recorded as withdrawn")
	}
	if agents.Withdrawn.Has(m.Name, "saved") || !agents.HeldWaiting(m.Name, "saved") {
		t.Fatal("the saved input must wait for the next start")
	}
}

func TestPiDispatchSerializesTheKeyUpdateWithThePipeWrite(t *testing.T) {
	d, m := managedPiFixture(t)
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	h.mu.Lock()
	h.q.Accept(agents.TurnInput{Prompt: "dispatch fixture", Origin: agents.Origin{Kind: agents.OriginMember}})
	head, child := h.q.Take(), h.child
	h.mu.Unlock()
	if head == nil {
		t.Fatal("fixture did not take the queued input")
	}
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	attempt := promptAttempt{start: agents.UnconfirmedStart{SessionID: child.conversation.ID, CommandID: head.ID()}}
	go func() {
		finished <- h.dispatch(t.Context(), child, head, &attempt, func() (bool, error) {
			close(entered)
			<-release
			return true, nil
		})
	}()
	select {
	case <-entered:
	case err := <-finished:
		t.Fatalf("could not reach the pipe boundary: %v", err)
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("dispatch did not reach the pipe boundary")
	}
	wait, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	changed := false
	err = secrets.UpdateContext(wait, func(data *secrets.Data) error {
		changed = true
		data.Opencode["GEMINI_API_KEY"] = "gemini-replacement-fixture"
		return nil
	})
	cancel()
	close(release)
	writeErr := <-finished
	if changed || err == nil || writeErr != nil || !attempt.attempted {
		t.Fatalf("key update overlapped the pipe write: changed=%v update=%v dispatch=%v", changed, err, writeErr)
	}
}

func TestPiPolicyChangeAfterSavingAnInputPreventsTheWrite(t *testing.T) {
	d, m := managedPiFixture(t)
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	h.mu.Lock()
	h.q.Accept(agents.TurnInput{Prompt: "held until allowed", Origin: agents.Origin{Kind: agents.OriginMember}})
	head, child := h.q.Take(), h.child
	h.mu.Unlock()
	if head == nil {
		t.Fatal("fixture did not take the queued input")
	}

	store := routepolicy.Open(filepath.Join(t.TempDir(), "policy.json"), "")
	routepolicy.WaitListeners()
	old := routepolicy.Active
	t.Cleanup(func() {
		routepolicy.WaitListeners()
		routepolicy.Active = old
	})
	routepolicy.Active = func() *routepolicy.Store {
		items := agents.DurableQueueItems(m.Name)
		if len(items) != 1 || items[0].State != agents.EntryUnconfirmed {
			t.Fatalf("policy was checked before the durable handoff: %+v", items)
		}
		if _, err := store.Accept(routepolicy.Policy{Revision: 1, Restricted: true}); err != nil {
			t.Fatal(err)
		}
		return store
	}
	attempt := promptAttempt{start: agents.UnconfirmedStart{SessionID: child.conversation.ID, CommandID: head.ID()}}
	err = h.dispatch(t.Context(), child, head, &attempt, func() (bool, error) {
		t.Error("Pi pipe was written after the route was forbidden")
		return true, nil
	})
	if !errors.Is(err, routepolicy.ErrCancelled) || attempt.attempted {
		t.Fatalf("dispatch = %v, attempted=%v", err, attempt.attempted)
	}
	h.mu.Lock()
	requeued, cancelled, requeueErr := h.q.RequeueDurableStart(head)
	h.mu.Unlock()
	if items := agents.DurableQueueItems(m.Name); requeueErr != nil || !requeued || cancelled || len(items) != 1 || items[0].State != agents.EntryQueued {
		t.Fatalf("unwritten input was not preserved: %+v", items)
	}
}

// A pause can come at any wait on the way to the pipe. The input it holds goes back to wait, and the
// member's behind it runs.
func TestPiPauseBeforeTheWriteHoldsTheInput(t *testing.T) {
	for _, at := range []string{"take", "save", "write"} {
		d, m := managedPiFixture(t)
		h, err := d.Resume(m)
		if err != nil {
			t.Fatal(err)
		}
		var taken, paused atomic.Bool
		prev := agents.HeldBack
		t.Cleanup(func() { agents.HeldBack = prev })
		agents.HeldBack = func(name string, _ time.Time) bool {
			items := agents.DurableQueueItems(name)
			saved := len(items) > 0 && items[0].State == agents.EntryUnconfirmed
			if at == "take" || at == "save" && taken.Swap(true) || saved {
				paused.Store(true)
			}
			return paused.Load()
		}
		for _, in := range []agents.TurnInput{
			{Prompt: "from a peer", ClientMessageID: "p1", Origin: agents.Origin{Kind: agents.OriginPeer, From: "other"}},
			{Prompt: "the member's", ClientMessageID: "m1", Origin: agents.Origin{Kind: agents.OriginMember}},
		} {
			if err := h.Send(in); err != nil {
				t.Fatal(err)
			}
		}
		var history agents.TranscriptData
		for end := time.Now().Add(10 * time.Second); len(history.Turns) == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			history, _ = (agentImpl{}).Transcript(m)
		}
		if len(history.Turns) == 0 || strings.Contains(history.Turns[0].Text, "from a peer") || !agents.HeldBackWaiting(m.Name) {
			t.Errorf("at the %s: %+v, waits %v", at, history.Turns, agents.HeldBackWaiting(m.Name))
		}
		dropHandle(m.Name)
		agents.HeldBack = prev
	}
}

func TestPiKeepsQueuedInputUntilItsPolicyIsConfirmed(t *testing.T) {
	d, m := managedPiFixture(t)
	pending := agents.NewTurnQueue(m.Name, ledger, agents.LedgerAtTake)
	pending.PersistAllInputs()
	pending.Accept(agents.TurnInput{Prompt: "wait for policy confirmation", Origin: agents.Origin{Kind: agents.OriginMember}})
	store := routepolicy.Open(filepath.Join(t.TempDir(), "policy.json"), "")
	policy := routepolicy.Policy{Revision: 1, Restricted: true, Allowed: []string{routes.RouteGeminiAPI}}
	issued := time.Now().Add(-routepolicy.FreshnessLimit - time.Minute)
	if _, err := store.Seed(policy, issued.Unix()); err != nil {
		t.Fatal(err)
	}
	routepolicy.WaitListeners()
	old := routepolicy.Active
	checked := make(chan struct{})
	var once sync.Once
	routepolicy.Active = func() *routepolicy.Store {
		once.Do(func() { close(checked) })
		return store
	}
	t.Cleanup(func() {
		routepolicy.WaitListeners()
		routepolicy.Active = old
	})

	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-checked:
	case <-time.After(6 * time.Second):
		t.Fatal("Pi did not check policy confirmation for the restored input")
	}
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 0 || len(history.QueuedItems) != 1 || history.QueuedItems[0].State != agents.EntryQueued {
		t.Fatalf("stale policy consumed the unsent input: %+v", history)
	}

	if _, err := store.Accept(policy); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCompleted)
}

func TestPiLostReplyKeepsUnconfirmedPrompt(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	input := agents.TurnInput{Prompt: "lose reply", ClientMessageID: "unknown-1"}
	if err := h.Send(input); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnUnknown)
	dropHandle(m.Name)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.QueuedItems) != 1 || history.QueuedItems[0].State != agents.EntryUnconfirmed {
		t.Fatalf("the ambiguous input did not survive stop: %+v", history)
	}
	h, err = d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "after the lost reply"}); err != nil {
		t.Fatal(err)
	}
	history, _ = (agentImpl{}).Transcript(m)
	if len(history.QueuedItems) != 2 || len(history.Turns) != 0 {
		t.Fatalf("resume automatically replayed an ambiguous input: %+v", history)
	}
	if _, err := d.RemoveDurableInput(m, input.ClientMessageID); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCompleted)
	history, _ = (agentImpl{}).Transcript(m)
	if len(history.Turns) != 2 || history.Turns[0].Text != "after the lost reply" {
		t.Fatalf("the wrong input ran after the uncertain entry was removed: %+v", history)
	}
}

func TestPiNativeHistoryConfirmsALostReply(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "record then lose reply"}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnUnknown)
	dropHandle(m.Name)
	if _, err := d.Resume(m); err != nil {
		t.Fatal(err)
	}
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 2 || history.Turns[0].Text != "record then lose reply" || len(history.QueuedItems) != 0 {
		t.Fatalf("native history did not reconcile receipt: %+v", history)
	}
}

func TestPiExpandedSkillReceiptReconcilesOnlyCommittedInput(t *testing.T) {
	for _, tc := range []struct {
		name, prompt string
		attachments  []string
		received     bool
	}{
		{"expanded", "/skill:fixture lose reply", nil, true},
		// The receipt digests what Pi was sent, which names the files.
		{"expanded with an attachment", "/skill:fixture lose reply", []string{"/a/paste-1.png"}, true},
		{"receipt only", "/skill:fixture receipt only", nil, false},
		{"different expansion", "/skill:fixture different expansion", nil, false},
		{"original after receipt", "/skill:fixture raw echo", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, m := managedPiFixture(t)
			h, err := d.Resume(m)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Send(agents.TurnInput{Prompt: tc.prompt, Attachments: tc.attachments}); err != nil {
				t.Fatal(err)
			}
			waitForPiTurn(t, h, agents.TurnUnknown)
			th := h.(*threadHandle)
			th.mu.Lock()
			th.q.Accept(agents.TurnInput{Prompt: "following durable input"})
			th.mu.Unlock()
			dropHandle(m.Name)
			resumed, err := d.Resume(m)
			if err != nil {
				t.Fatal(err)
			}
			if tc.received {
				waitForPiTurn(t, resumed, agents.TurnCompleted)
			}
			history, _ := (agentImpl{}).Transcript(m)
			if tc.received {
				if len(history.Turns) != 4 || history.Turns[2].Text != "following durable input" || len(history.QueuedItems) != 0 {
					t.Fatalf("durable queue did not proceed after the expanded skill: %+v", history)
				}
			} else {
				states := make(map[string]agents.EntryState)
				for _, item := range history.QueuedItems {
					states[item.Text] = item.State
				}
				if len(states) != 2 || states[tc.prompt] != agents.EntryUnconfirmed || states["following durable input"] != agents.EntryQueued {
					t.Fatalf("uncertain skill did not keep the queue blocked: %+v", history.QueuedItems)
				}
			}
		})
	}
}

func TestPiLoadedSkillsFollowTheChildLifetime(t *testing.T) {
	d, m := managedPiFixture(t)
	snapshot := filepath.Join(m.CWD(), "fixture-skills")
	if err := os.WriteFile(snapshot, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resume(m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshot, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, ok := loadedSkills(m.Name); !ok || len(got) != 1 || got[0].Name != "first" {
		t.Fatalf("live skill list = %v, %v", got, ok)
	}
	dropHandle(m.Name)
	if _, ok := loadedSkills(m.Name); ok {
		t.Fatal("stopped Pi still reported a live skill list")
	}
	if _, err := d.Resume(m); err != nil {
		t.Fatal(err)
	}
	if got, ok := loadedSkills(m.Name); !ok || len(got) != 1 || got[0].Name != "second" {
		t.Fatalf("restarted skill list = %v, %v", got, ok)
	}
}

func TestPiRejectsRotatedKeyAndKeepsPendingInput(t *testing.T) {
	for _, trigger := range []string{"send", "dequeue"} {
		t.Run(trigger, func(t *testing.T) {
			d, m := managedPiFixture(t)
			handle, err := d.Resume(m)
			if err != nil {
				t.Fatal(err)
			}
			h := handle.(*threadHandle)
			// Hold one accepted input at the queue boundary while the key changes.
			h.mu.Lock()
			old := h.child
			h.q.Accept(agents.TurnInput{Prompt: "queued before rotation", Origin: agents.Origin{Kind: agents.OriginMember}})
			h.mu.Unlock()
			setKey := func(key string) {
				t.Helper()
				data, err := secrets.Load()
				if err != nil {
					t.Fatal(err)
				}
				data.Opencode["GEMINI_API_KEY"] = key
				if err := data.Save(); err != nil {
					t.Fatal(err)
				}
			}
			setKey("gemini-replacement-fixture")
			if trigger == "send" {
				if err := h.Send(agents.TurnInput{Prompt: "new after rotation"}); err == nil {
					t.Fatal("live handle accepted input on a replaced key")
				}
			} else {
				h.mu.Lock()
				h.startPumpLocked()
				h.mu.Unlock()
			}
			select {
			case <-old.done:
			case <-time.After(6 * time.Second):
				t.Fatal("Pi kept the old child after key rotation")
			}
			history, _ := (agentImpl{}).Transcript(m)
			if len(history.Turns) != 0 || len(history.QueuedItems) != 1 {
				t.Fatalf("unexpected history or pending input: %+v", history)
			}
			dropHandle(m.Name)
			setKey("gemini-api-test-fixture")
			handle, err = d.Resume(m)
			if err != nil {
				t.Fatal(err)
			}
			waitForPiTurn(t, handle, agents.TurnCompleted)
			history, _ = (agentImpl{}).Transcript(m)
			if len(history.Turns) != 2 || history.Turns[0].Text != "queued before rotation" || len(history.QueuedItems) != 0 {
				t.Fatalf("resume lost or modified the queued input: %+v", history)
			}
		})
	}
}

func TestPiRoutesRequireTheirCredentialsByDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := agentImpl{}
	wantRoutes := []string{routes.RouteChatGPTSubscription, routes.RouteGeminiAPI, routes.RouteOpenAIAPI}
	if offered := a.Routes(); !slices.Equal(offered, wantRoutes) {
		t.Fatalf("Pi routes = %v, want %v", offered, wantRoutes)
	}
	models := a.ListModels(agents.ModelQuery{}).Models
	if len(models) != 2 || models[0].ID != geminiModel || models[1].ID != modelfallback.PiOpenAIAPI {
		t.Fatalf("signed-out Pi model list = %v", models)
	}
	for _, tc := range []struct{ route, model, setup string }{
		{routes.RouteGeminiAPI, geminiModel, "Add the selected provider's API key"},
		{routes.RouteOpenAIAPI, modelfallback.PiOpenAIAPI, "Add the selected provider's API key"},
		{routes.RouteChatGPTSubscription, modelfallback.PiOpenAIAPI, "Sign in to Pi ChatGPT"},
	} {
		t.Run(tc.route, func(t *testing.T) {
			selection := agents.RouteSelection{Route: tc.route}
			if ref := a.CheckRoute(t.Context(), selection, tc.model); ref == nil ||
				ref.Code != routes.CodeRouteUnavailable || !strings.Contains(ref.Message, tc.setup) {
				t.Fatalf("launch guard = %+v", ref)
			}
			if _, ref := a.BindRoute(selection); ref == nil || ref.Code != routes.CodeRouteUnavailable {
				t.Fatalf("binding guard = %+v", ref)
			}
		})
	}
}

func TestPiUsableRoutesKeepAPIKeysIndependentOfChatGPT(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	data.Opencode = map[string]string{"GEMINI_API_KEY": "gemini-route-test-fixture"}
	if err := data.Save(); err != nil {
		t.Fatal(err)
	}
	a := agentImpl{}
	assertOnlyGemini := func(t *testing.T) {
		t.Helper()
		if got := a.usableCredentialRoutes(); !slices.Equal(got, []string{routes.RouteGeminiAPI}) {
			t.Fatalf("usable Pi routes = %v, want Gemini API", got)
		}
	}
	t.Run("ChatGPT registration read stalls", func(t *testing.T) {
		finish := beginChatGPTChange(loginRoot())
		t.Cleanup(func() { finish(chatGPTRegistration{}, os.ErrNotExist) })
		assertOnlyGemini(t)
	})
	t.Run("tenant forbids ChatGPT", func(t *testing.T) {
		store := routepolicy.Open(filepath.Join(t.TempDir(), "policy.json"), "")
		if _, err := store.Accept(routepolicy.Policy{Revision: 1, Restricted: true, Allowed: []string{routes.RouteGeminiAPI}}); err != nil {
			t.Fatal(err)
		}
		routepolicy.WaitListeners()
		old := routepolicy.Active
		routepolicy.Active = func() *routepolicy.Store { return store }
		t.Cleanup(func() { routepolicy.Active = old })
		previousRoot := t.TempDir()
		beginChatGPTChange(previousRoot)(chatGPTRegistration{}, os.ErrNotExist)
		t.Cleanup(func() { beginChatGPTChange(loginRoot())(chatGPTRegistration{}, os.ErrNotExist) })

		assertOnlyGemini(t)
		chatGPTCurrent.RLock()
		defer chatGPTCurrent.RUnlock()
		if chatGPTCurrent.root != previousRoot {
			t.Fatal("a catalog probe read the forbidden ChatGPT registration")
		}
	})
}

func TestPiResumesPendingQueueAfterChildExit(t *testing.T) {
	d, m := managedPiFixture(t)
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	h.mu.Lock()
	old := h.child
	h.q.Accept(agents.TurnInput{Prompt: "pending on restart", Origin: agents.Origin{Kind: agents.OriginMember}})
	h.mu.Unlock()
	if err := old.stop(); err != nil {
		t.Fatal(err)
	}
	resumed, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if resumed != handle {
		t.Fatal("the test did not reuse the handle with the pending input")
	}
	waitForPiTurn(t, resumed, agents.TurnCompleted)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 2 || history.Turns[0].Text != "pending on restart" || len(history.QueuedItems) != 0 {
		t.Fatalf("resume did not drain the existing queue: %+v", history)
	}
}

func TestManagedPiChatGPTKeepsItsRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "ambient-api-fixture")
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("Python 3 is required for the stdio fixture")
	}
	root := loginRoot()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	stageRegistration := func(id string) string {
		t.Helper()
		stage := t.TempDir()
		body, err := json.Marshal(map[string]any{"openai": map[string]any{
			"type": "oauth", "clientId": id, "access": "fixture-access",
			"refresh": "fixture-refresh", "expires": 1, "scopes": []string{"chatgpt.tokens.use.direct"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stage, "auth.json"), body, 0600); err != nil {
			t.Fatal(err)
		}
		return stage
	}
	register := func(id string) {
		t.Helper()
		if err := publishPiLogin(t.Context(), stageRegistration(id), os.Rename); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(t.TempDir(), "pi-fixture")
	if err := os.WriteFile(bin, []byte(piDriverFixture), 0700); err != nil {
		t.Fatal(err)
	}
	d := driver{bin: bin}
	a := agentImpl{}
	sel := agents.RouteSelection{Route: routes.RouteChatGPTSubscription}
	register("first-registration")
	first, ref := a.BindRoute(sel)
	if ref != nil || first.Connection == "" {
		t.Fatalf("first binding: %+v %v", first, ref)
	}
	meta := session.Meta{Name: "pi-chatgpt-runtime", Dir: t.TempDir(), Kind: session.KindPi,
		Driver: session.DriverManaged, Model: modelfallback.PiOpenAIAPI, Route: &first}
	t.Cleanup(func() { dropHandle(meta.Name) })
	for _, prompt := range []string{"first request", "resumed request"} {
		h, err := d.Resume(meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Send(agents.TurnInput{Prompt: prompt}); err != nil {
			t.Fatal(err)
		}
		waitForPiTurn(t, h, agents.TurnCompleted)
		dropHandle(meta.Name)
	}
	usage := a.UsageTurns(meta)
	if len(usage) != 6 || usage[1].Route != first.Route || usage[1].Connection != first.Connection ||
		usage[1].Billing != usagex.BillingUnknown || usage[1].CostUSD != 0 {
		t.Fatalf("usage did not retain the bound ChatGPT route: %+v", usage)
	}

	h, err := d.Resume(meta)
	if err != nil {
		t.Fatal(err)
	}
	active, err := activePiRegistrationDir(root)
	if err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(active, "auth.json")
	credential, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	// The native refresh rewrites auth.json inside its own lock. The Agent
	// can observe that file between truncate and write, including at boot.
	if err := os.WriteFile(authPath, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if cold, err := readChatGPTRegistration(root); err != nil || cold.bound != first {
		t.Fatalf("reload during native refresh: %+v, %v", cold.bound, err)
	}
	if ref := a.RouteHeld(meta); ref != nil {
		t.Fatalf("the route monitor treated a refresh as revocation: %v", ref)
	}
	if err := h.Send(agents.TurnInput{Prompt: "while tokens refresh"}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCompleted)
	if err := os.WriteFile(authPath, credential, 0600); err != nil {
		t.Fatal(err)
	}
	stage := stageRegistration("second-registration")
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	published := make(chan error, 1)
	go func() {
		published <- publishPiLogin(t.Context(), stage, func(from, to string) error {
			close(entered)
			<-release
			return os.Rename(from, to)
		})
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("replacement did not reach the filesystem")
	}
	checked := make(chan error, 1)
	go func() {
		if ref := a.RouteHeld(meta); ref != nil {
			checked <- ref
			return
		}
		if err := h.Send(agents.TurnInput{ClientMessageID: "during-replacement", Prompt: "kept while the login changes"}); err != nil {
			checked <- err
			return
		}
		_, err := h.RemoveQueued("during-replacement")
		checked <- err
	}()
	select {
	case err := <-checked:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a blocked rename delayed the route monitor or queue cancellation")
	}
	unblock()
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "must stay out of the old conversation"}); err == nil {
		t.Fatal("a live session accepted a prompt on a different registration")
	}
	if _, err := d.Resume(meta); err == nil {
		t.Fatal("the replacement login resumed the old session")
	}
	second, ref := a.BindRoute(sel)
	if ref != nil || second.Connection == "" || second.Connection == first.Connection {
		t.Fatalf("replacement binding: %+v %v", second, ref)
	}
	if err := clearPiLogin(nil); err != nil {
		t.Fatal(err)
	}
	if _, ref := a.BindRoute(sel); ref == nil {
		t.Fatal("the subscription route resolved without a registration")
	}
	usage = a.UsageTurns(meta)
	if len(usage) != 9 || usage[1].Connection != first.Connection {
		t.Fatalf("registration change affected earlier usage: %+v", usage)
	}
}

func TestManagedPiRequiresApprovalExtension(t *testing.T) {
	d, meta := managedPiFixture(t)
	if err := os.WriteFile(filepath.Join(meta.CWD(), "fixture-no-approval-ready"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resume(meta); err == nil || !strings.Contains(err.Error(), approvalReadyCommand) {
		t.Fatalf("resume without the approval extension: %v", err)
	}
	if _, ok := d.LiveHandle(meta); ok || agents.ManagedChildRunning(meta.Name) {
		t.Fatal("Pi exposed a live child without the approval extension")
	}
}

func TestManagedPiFleetMCPIsOptIn(t *testing.T) {
	if mcpPreviewEnabled() {
		t.Fatal("Pi enabled Fleet MCP without an opt-in")
	}
	t.Setenv(mcpPreviewEnv, "1")
	if !mcpPreviewEnabled() {
		t.Fatal("Pi ignored the Fleet MCP opt-in")
	}
}

func TestManagedPiShowsAndAnswersToolApproval(t *testing.T) {
	d, meta := managedPiFixture(t)
	if !d.Capabilities().Permissions {
		t.Fatal("Managed Pi does not advertise approvals by default")
	}
	h, err := d.Resume(meta)
	if err != nil {
		t.Fatal(err)
	}
	a := agentImpl{}
	for _, decision := range []agents.Decision{agents.DecisionDeny, agents.DecisionAllow, agents.DecisionCancel} {
		if err := h.Send(agents.TurnInput{Prompt: "fixture approval " + string(decision)}); err != nil {
			t.Fatal(err)
		}
		inter := waitForPiApproval(t, h)
		snap, err := h.Snapshot()
		transcript, _ := a.Transcript(meta)
		if err != nil || snap.Interaction != inter || snap.TurnState != agents.TurnWaitingInteraction ||
			transcript.PendingApprovalID != inter.ID || transcript.PendingApproval != inter.Approval || a.LiveState(meta) != "permission" {
			t.Fatalf("inconsistent approval projection: %+v, %v", snap, err)
		}
		path := filepath.Join(meta.CWD(), inter.ID+".txt")
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("the tool ran before Console approval")
		}
		if err := h.Respond(agents.InteractionReply{ID: "old-id", Decision: agents.DecisionAllow}); !errors.Is(err, agents.ErrInteractionNotPending) {
			t.Fatalf("stale approval response: %v", err)
		}
		if decision == agents.DecisionCancel {
			if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
				t.Fatal(err)
			}
			waitForPiTurn(t, h, agents.TurnCancelled)
		} else {
			if err := h.Respond(agents.InteractionReply{ID: inter.ID, Decision: decision, Scope: agents.ScopeOnce}); err != nil {
				t.Fatal(err)
			}
			waitForPiTurn(t, h, agents.TurnCompleted)
		}
		if after, _ := h.Snapshot(); after.Interaction != nil {
			t.Fatalf("settled turn still has an approval: %+v", after.Interaction)
		}
		_, err = os.Stat(path)
		if (decision == agents.DecisionAllow && err != nil) || (decision != agents.DecisionAllow && !errors.Is(err, os.ErrNotExist)) {
			t.Fatalf("fixture write after %s: %v", decision, err)
		}
	}
}

func TestPiShowsAnAcknowledgedRunningPromptOnce(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	const prompt = "fixture approval while running"
	if err := h.Send(agents.TurnInput{Prompt: prompt, ClientMessageID: "running-1"}); err != nil {
		t.Fatal(err)
	}
	inter := waitForPiApproval(t, h)
	if receipts := agents.DurableQueueItems(m.Name); len(receipts) != 1 || receipts[0].State != agents.EntryUnconfirmed {
		t.Fatalf("the running turn has no receipt to hide: %+v", receipts)
	}
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) == 0 || history.Turns[0].Text != prompt || len(history.QueuedItems) != 0 || len(history.Queued) != 0 {
		t.Fatalf("the running prompt is not shown exactly once: %+v", history)
	}
	if err := h.Send(agents.TurnInput{Prompt: "next in line", ClientMessageID: "queued-1"}); err != nil {
		t.Fatal(err)
	}
	history, _ = (agentImpl{}).Transcript(m)
	if len(history.QueuedItems) != 1 || history.QueuedItems[0].ID != "queued-1" || history.QueuedItems[0].State != agents.EntryQueued {
		t.Fatalf("the input behind the running turn is not queued once: %+v", history.QueuedItems)
	}
	if err := h.Respond(agents.InteractionReply{ID: inter.ID, Decision: agents.DecisionAllow}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCompleted)
	waitForPiTurn(t, h, agents.TurnCompleted)
}

func TestPiShowsAnAcknowledgedPromptWithoutProofAsUnconfirmed(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "acknowledge then exit", ClientMessageID: "unproven-1"}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnUnknown)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.QueuedItems) != 1 || history.QueuedItems[0].ID != "unproven-1" || history.QueuedItems[0].State != agents.EntryUnconfirmed {
		t.Fatalf("the unproven input lost its delivery warning: %+v", history.QueuedItems)
	}
}

// sendUnrecorded leaves Pi between its acknowledgement and the history write.
func sendUnrecorded(t *testing.T) (*threadHandle, driver, session.Meta) {
	t.Helper()
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "acknowledge before recording", ClientMessageID: "early-1"}); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(6 * time.Second)
	for {
		select {
		case event := <-h.Events():
			if event.TurnState == agents.TurnRunning {
				return h.(*threadHandle), d, m
			}
		case <-timeout:
			t.Fatal("Pi did not acknowledge the prompt")
		}
	}
}

func TestPiShowsAnAcknowledgedPromptBeforePiRecordsIt(t *testing.T) {
	h, _, m := sendUnrecorded(t)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 0 || len(history.QueuedItems) != 1 || history.QueuedItems[0].Text != "acknowledge before recording" ||
		history.QueuedItems[0].State != agents.EntryCommitted || history.QueuedItems[0].Reason != "acknowledged" {
		t.Fatalf("the unwritten prompt is not shown once without a warning: %+v", history)
	}
	if err := os.WriteFile(filepath.Join(m.CWD(), "fixture-record"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(m.CWD(), "fixture-recorded")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fixture did not record the prompt")
		}
		time.Sleep(10 * time.Millisecond)
	}
	history, _ = (agentImpl{}).Transcript(m)
	if len(history.Turns) != 1 || len(history.QueuedItems) != 0 {
		t.Fatalf("the recorded prompt is not shown once: %+v", history)
	}
	// A blank first line stops the history reader but not the receipt proof, which is what
	// an oversized record or a failed read does too: the text must then stay listed.
	path := history.Path
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append([]byte("\n"), raw...), 0o600); err != nil {
		t.Fatal(err)
	}
	history, _ = (agentImpl{}).Transcript(m)
	if len(history.Turns) != 0 || len(history.QueuedItems) != 1 || history.QueuedItems[0].State != agents.EntryCommitted {
		t.Fatalf("a prompt the shown history lacks disappeared: %+v", history)
	}
	if err := os.WriteFile(filepath.Join(m.CWD(), "fixture-settle"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCompleted)
}

func TestPiWarnsWhenTheChildExitsBeforeTheTurnSettles(t *testing.T) {
	h, d, m := sendUnrecorded(t)
	// Holding the lock keeps run() from settling the turn of the exited child.
	h.mu.Lock()
	err := h.child.stop()
	items := h.queueItemsLocked("")
	h.mu.Unlock()
	if err != nil || len(items) != 1 || items[0].State != agents.EntryUnconfirmed {
		t.Fatalf("an exited child hid the delivery warning: %+v, %v", items, err)
	}
	waitForPiTurn(t, h, agents.TurnUnknown)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.QueuedItems) != 1 || history.QueuedItems[0].State != agents.EntryUnconfirmed {
		t.Fatalf("the settled input lost its warning: %+v", history.QueuedItems)
	}
	if _, err := d.RemoveDurableInput(m, "early-1"); err != nil {
		t.Fatal(err)
	}
}

func waitForPiApproval(t *testing.T, h agents.ThreadHandle) *agents.Interaction {
	t.Helper()
	timeout := time.NewTimer(6 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case event := <-h.Events():
			if event.Interaction != nil {
				return event.Interaction
			}
		case <-timeout.C:
			t.Fatal("no approval event")
		}
	}
}

func TestManagedPiRejectsEveryApprovalReplyAfterAPIKeyReplacement(t *testing.T) {
	for _, decision := range []agents.Decision{agents.DecisionAllow, agents.DecisionDeny, agents.DecisionCancel} {
		t.Run(string(decision), func(t *testing.T) {
			d, meta := managedPiFixture(t)
			h, err := d.Resume(meta)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Send(agents.TurnInput{Prompt: "fixture approval on the first credential"}); err != nil {
				t.Fatal(err)
			}
			inter := waitForPiApproval(t, h)
			if err := secrets.UpdateContext(t.Context(), func(data *secrets.Data) error {
				data.Opencode["GEMINI_API_KEY"] = "fixture-replacement"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := h.Respond(agents.InteractionReply{ID: inter.ID, Decision: decision}); err == nil {
				t.Fatal("turn continued after the credential changed")
			}
			waitForPiTurn(t, h, agents.TurnCancelled)
			if _, err := os.Stat(filepath.Join(meta.CWD(), inter.ID+".txt")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("the tool ran after the credential changed")
			}
		})
	}
}

const piDriverFixture = `#!/usr/bin/python3
import hashlib
import json
import os
import sys
import time
from pathlib import Path

args = sys.argv
approval = any(arg == "-e" and Path(args[i + 1]).stem == "af-approval" for i, arg in enumerate(args))
assert approval and "--no-tools" not in args
assert not (Path(os.environ["PI_CODING_AGENT_DIR"]) / "mcp.json").exists()
provider, model = args[args.index("--model") + 1].split("/", 1)
selected = {"google": "GEMINI_API_KEY", "openai": "OPENAI_API_KEY"}[provider]
auth = Path(os.environ["PI_CODING_AGENT_DIR"]) / "auth.json"
if auth.is_symlink():
    assert provider == "openai"
    assert not {"OPENAI_API_KEY", "GEMINI_API_KEY"} & os.environ.keys()
    assert auth.readlink().parent.name.startswith("registration-")
    assert json.loads(auth.read_text())["openai"]["type"] == "oauth"
else:
    assert os.environ[selected] == {"google": "gemini-api-test-fixture", "openai": "openai-api-test-fixture"}[provider]
    assert not ({"OPENAI_API_KEY", "GEMINI_API_KEY"} - {selected}) & os.environ.keys()
    assert not auth.exists()
session_path = Path(args[args.index("--session") + 1]) if "--session" in args else Path(args[args.index("--session-dir") + 1]) / "fixture.jsonl"
if "--session" in args:
    assert session_path.is_file()
    previous = session_path.read_text().splitlines()
    session_id = json.loads(previous[0])["id"]
else:
    assert not session_path.exists()
    session_id = "fixture-conversation"

def emit(value):
    print(json.dumps(value), flush=True)

pending = None
context_tokens = 15 if "--session" in args else 0
reject_stats = int("--session" in args)
for line in sys.stdin:
    req = json.loads(line)
    typ = req["type"]
    reply = {"type": "response", "command": typ, "id": req["id"], "success": True}
    if typ == "get_state":
        reply["data"] = {"sessionId": session_id, "sessionFile": str(session_path), "model": {"provider": provider, "id": model, "contextWindow": 12000}}
        emit(reply)
    elif typ == "get_session_stats":
        if reject_stats:
            reject_stats -= 1
            reply["success"] = False
            reply["error"] = "fixture stats temporarily unavailable"
            emit(reply)
            continue
        pct = context_tokens / 12000 * 100 if context_tokens is not None else None
        reply["data"] = {"contextUsage": {"tokens": context_tokens, "contextWindow": 12000, "percent": pct}}
        emit(reply)
    elif typ == "get_commands":
        commands = []
        for i, arg in enumerate(args):
            if arg != "-e":
                continue
            extension = Path(args[i + 1])
            assert extension.is_file()
            if extension.stem == "af-approval" and Path("fixture-no-approval-ready").exists():
                continue
            commands.append({"name": extension.stem + "-ready", "source": "extension"})
        fixture_skills = Path("fixture-skills")
        if fixture_skills.is_file():
            commands.extend({"name": "skill:" + name, "source": "skill", "description": "Fixture skill"}
                            for name in fixture_skills.read_text().splitlines())
        reply["data"] = {"commands": commands}
        emit(reply)
    elif typ == "extension_ui_response":
        assert pending is not None and pending == req["id"]
        if req["confirmed"]:
            Path(pending + ".txt").write_text("tool ran\n")
        pending = None
        emit({"type": "agent_settled", "aborted": False})
    elif typ == "abort":
        pending = None
        emit({"type": "agent_settled", "aborted": True})
        emit(reply)
    elif typ == "prompt":
        if req["message"].startswith("lose reply"):
            sys.exit(0)
        if req["message"] == "acknowledge then exit":
            reply["data"] = {"disposition": "started"}
            emit(reply)
            sys.exit(0)
        if req["message"] == "acknowledge before recording":
            reply["data"] = {"disposition": "started"}
            emit(reply)
            while not Path("fixture-record").exists():
                time.sleep(0.01)
            with session_path.open("a") as out:
                print(json.dumps({"type": "session", "id": session_id}), file=out)
                print(json.dumps({"type": "message", "id": "user-0", "message": {"role": "user", "content": req["message"]}}), file=out)
            Path("fixture-recorded").touch()
            while not Path("fixture-settle").exists():
                time.sleep(0.01)
            emit({"type": "agent_settled", "aborted": False})
            continue
        if req["message"] == "refuse before writing":
            reply["success"] = False
            reply["error"] = "fixture preflight refused"
            emit(reply)
            continue
        count = len(session_path.read_text().splitlines()) if session_path.exists() else 0
        with session_path.open("a") as out:
            if count == 0:
                print(json.dumps({"type": "session", "id": session_id}), file=out)
            prompt = req["message"]
            if prompt.startswith("/skill:fixture "):
                expanded = "<skill>fixture skill body</skill>\n\n" + prompt.split(" ", 1)[1]
                data = {"original": hashlib.sha256(prompt.encode()).hexdigest(),
                        "expanded": hashlib.sha256(expanded.encode()).hexdigest()}
                print(json.dumps({"type": "custom", "id": f"receipt-{count}", "customType": "af-skill-input", "data": data}), file=out)
                if prompt.endswith("receipt only"):
                    sys.exit(0)
                if prompt.endswith("different expansion"):
                    expanded += " changed"
                if not prompt.endswith("raw echo"):
                    prompt = expanded
            print(json.dumps({"type": "message", "id": f"user-{count}", "message": {"role": "user", "content": prompt}}), file=out)
            print(json.dumps({"type": "message", "id": f"assistant-{count}", "message": {"role": "assistant", "content": [{"type": "text", "text": "fixture reply"}], "provider": provider, "model": model, "usage": {"input": 12, "output": 3, "cost": {"total": 0.01}}}}), file=out)
        if req["message"] == "record then lose reply" or req["message"].startswith("/skill:fixture "):
            sys.exit(0)
        reply["data"] = {"disposition": "started"}
        emit(reply)
        context_tokens = 15
        if req["message"] == "reject two stats":
            reject_stats = 2
        if req["message"] == "compact without response":
            context_tokens = None
            emit({"type": "compaction_start"})
        if req["message"].startswith("fixture approval "):
            pending = f"approval-{count}"
            message = json.dumps({"tool": "write", "input": {"path": pending + ".txt"}})
            emit({"type": "extension_ui_request", "method": "confirm", "id": pending, "title": "AF tool approval", "message": message})
        else:
            emit({"type": "agent_settled", "aborted": False})
`

// "Send now" from the pre-send queue asks for a steer. Pi has none, so the input has to wait in
// the runtime queue: an error would put it back and it would only be refused again.
func TestManagedPiSteerWaitsBehindTheRunningTurn(t *testing.T) {
	d, meta := managedPiFixture(t)
	h, err := d.Resume(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "fixture approval first"}); err != nil {
		t.Fatal(err)
	}
	inter := waitForPiApproval(t, h)
	if err := h.Steer(agents.TurnInput{Prompt: "then this", ClientMessageID: "msg_console_next"}); err != nil {
		t.Fatal(err)
	}
	history, _ := (agentImpl{}).Transcript(meta)
	if len(history.QueuedItems) != 1 || history.QueuedItems[0].ID != "msg_console_next" {
		t.Fatalf("queued = %+v", history.QueuedItems)
	}
	if err := h.Respond(agents.InteractionReply{ID: inter.ID, Decision: agents.DecisionAllow, Scope: agents.ScopeOnce}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCompleted)
	waitForPiTurn(t, h, agents.TurnCompleted)
	history, _ = (agentImpl{}).Transcript(meta)
	if len(history.QueuedItems) != 0 || !slices.ContainsFunc(history.Turns, func(turn transcript.Turn) bool { return turn.Text == "then this" }) {
		t.Fatalf("the steered input did not run: %+v", history)
	}
}

// Asking about a draft reads the secrets store, which the dispatch holds through the pipe write: it
// must be asked before.
func TestPiAsksAboutADraftBeforeItHoldsTheSecrets(t *testing.T) {
	d, m := managedPiFixture(t)
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	agents.DraftHolds = func(string, string) bool {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := secrets.LoadContext(ctx)
		return err == nil
	}
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	h.mu.Lock()
	h.q.Accept(agents.TurnInput{Prompt: "drafted", Origin: agents.Origin{Kind: agents.OriginMember},
		Draft: &agents.DraftRef{Message: "m1", Key: "k1"}})
	head, child := h.q.Take(), h.child
	h.mu.Unlock()
	if head == nil {
		t.Fatal("fixture did not take the queued input")
	}
	attempt := promptAttempt{start: agents.UnconfirmedStart{SessionID: child.conversation.ID, CommandID: head.ID()}}
	err = h.dispatch(t.Context(), child, head, &attempt, func() (bool, error) { return true, nil })
	if err != nil || !attempt.attempted {
		t.Fatalf("dispatch = %v, attempted=%v", err, attempt.attempted)
	}
}

// The draft is asked about before the secrets lock: a change after that answer is judged again
// before the write.
func TestPiJudgesADraftAgainAtTheWrite(t *testing.T) {
	for _, what := range []string{"lapsed", "still holds", "under way", "under way and stopped"} {
		t.Run(what, func(t *testing.T) {
			d, m := managedPiFixture(t)
			var lapsed atomic.Bool
			var asked, reported atomic.Int32
			var done func()
			wasHolds, wasNot := agents.DraftHolds, agents.OnInputNotTaken
			t.Cleanup(func() { agents.DraftHolds, agents.OnInputNotTaken = wasHolds, wasNot })
			agents.OnInputNotTaken = func(_, _ string, never bool) {
				if never {
					reported.Add(1)
				}
			}
			agents.DraftHolds = func(string, string) bool {
				holds := !lapsed.Load()
				if asked.Add(1) == 2 { // the ask of dispatch, ahead of its locks
					switch what {
					case "lapsed":
						lapsed.Store(true)
						sendgen.Basis()()
					case "still holds":
						sendgen.Basis()()
					default:
						done = sendgen.Basis()
					}
				}
				return holds
			}
			handle, err := d.Resume(m)
			if err != nil {
				t.Fatal(err)
			}
			h := handle.(*threadHandle)
			t.Cleanup(func() { dropHandle(m.Name) })
			if err := h.Send(agents.TurnInput{Prompt: "drafted", ClientMessageID: "d1", Origin: agents.Origin{Kind: agents.OriginMember},
				Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}); err != nil {
				t.Fatal(err)
			}
			idle := func() (bool, int) {
				h.mu.Lock()
				defer h.mu.Unlock()
				return !h.pumping, h.q.Len()
			}
			until := func(what string, cond func() bool) {
				t.Helper()
				for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal(what)
					}
				}
			}
			turns := func() int {
				history, _ := (agentImpl{}).Transcript(m)
				n := 0
				for _, turn := range history.Turns {
					if turn.Text == "drafted" {
						n++
					}
				}
				return n
			}
			if strings.HasPrefix(what, "under way") {
				until("the input did not go back", func() bool { i, n := idle(); return i && n == 1 && asked.Load() >= 2 })
				if turns() != 0 {
					t.Fatal("sent while a change was under way")
				}
				if what == "under way and stopped" {
					if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
						t.Fatal(err)
					}
				}
				done()
			}
			until("the queue did not drain", func() bool { i, n := idle(); return i && n == 0 && asked.Load() >= 2 })
			want := 0
			if what == "still holds" || what == "under way" {
				want = 1
				until("not sent", func() bool { return turns() == 1 })
			}
			if n := turns(); n != want || (reported.Load() > 0) != (want == 0) {
				t.Fatalf("%d turns, reported %d times", n, reported.Load())
			}
		})
	}
}

// A mark that fails leaves the saved input queued at once, not as one that might have been received:
// a crash there would hold the queue behind it.
func TestPiLeavesAnUnwrittenInputQueuedInItsFile(t *testing.T) {
	for _, at := range []string{"before the file is changed", "at the write", "paused at the write"} {
		t.Run(at, func(t *testing.T) {
			d, m := managedPiFixture(t)
			var held atomic.Int32
			wasHeld, wasHolds := agents.HeldBack, agents.DraftHolds
			t.Cleanup(func() { agents.HeldBack, agents.DraftHolds = wasHeld, wasHolds })
			handle, err := d.Resume(m)
			if err != nil {
				t.Fatal(err)
			}
			h := handle.(*threadHandle)
			t.Cleanup(func() { dropHandle(m.Name) })
			h.mu.Lock()
			h.q.Accept(agents.TurnInput{Prompt: "held", ClientMessageID: "u1", Origin: agents.Origin{Kind: agents.OriginOperator},
				Draft: &agents.DraftRef{Message: "m1", Key: "k1"}})
			agents.DraftHolds = func(string, string) bool { return true }
			agents.HeldBack = func(string, time.Time) bool { return false }
			head, child := h.q.Take(), h.child
			h.mu.Unlock()
			if head == nil {
				t.Fatal("fixture did not take the queued input")
			}
			if at == "before the file is changed" {
				agents.DraftHolds = func(string, string) bool { sendgen.Basis()(); return true }
			}
			// Asked as the file is changed and again right before the write.
			agents.HeldBack = func(string, time.Time) bool {
				if held.Add(1) == 2 {
					agents.ChangeHold()()
					return at == "paused at the write"
				}
				return false
			}
			attempt := promptAttempt{start: agents.UnconfirmedStart{SessionID: child.conversation.ID, CommandID: head.ID()}}
			err = h.dispatch(t.Context(), child, head, &attempt, func() (bool, error) {
				t.Error("written")
				return true, nil
			})
			want := errUnsettled
			if at == "paused at the write" {
				want = errHeldBack
			}
			if !errors.Is(err, want) {
				t.Fatalf("dispatch = %v", err)
			}
			items := agents.DurableQueueItems(m.Name)
			if len(items) != 1 || items[0].State != agents.EntryQueued {
				t.Fatalf("saved = %+v", items)
			}
			if at == "before the file is changed" && held.Load() != 0 {
				t.Errorf("the file was changed: %d asks", held.Load())
			}
		})
	}
}

// A shutdown's Abort ends the wait, and the saved input is left for the next start.
func TestPiAbortEndsTheWaitForAChange(t *testing.T) {
	d, m := managedPiFixture(t)
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	agents.DraftHolds = func(string, string) bool { return true }
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	t.Cleanup(func() { dropHandle(m.Name) })
	done := sendgen.Basis()
	if err := h.Send(agents.TurnInput{Prompt: "drafted", ClientMessageID: "d1", Origin: agents.Origin{Kind: agents.OriginMember},
		Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		h.mu.Lock()
		back := !h.pumping && h.q.Len() == 1
		h.mu.Unlock()
		if back {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the input did not go back")
		}
	}
	h.Abort()
	done()
	time.Sleep(200 * time.Millisecond)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 0 || len(agents.DurableQueueItems(m.Name)) != 1 {
		t.Fatalf("turns %+v, saved %+v", history.Turns, agents.DurableQueueItems(m.Name))
	}
}

// While an input waits for a change, later input is queued behind it and the pump leaves the
// waiting one alone; a stop of that one lets the later input go out at once, once.
func TestPiLeavesAWaitingInputAlone(t *testing.T) {
	d, m := managedPiFixture(t)
	var asked atomic.Int32
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	agents.DraftHolds = func(string, string) bool { asked.Add(1); return true }
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	t.Cleanup(func() { dropHandle(m.Name) })
	defer sendgen.Basis()()
	if err := h.Send(agents.TurnInput{Prompt: "drafted", ClientMessageID: "d1", Origin: agents.Origin{Kind: agents.OriginMember},
		Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}); err != nil {
		t.Fatal(err)
	}
	until := func(what string, cond func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	until("the input did not go back", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return !h.pumping && h.q.Len() == 1
	})
	judged := asked.Load()
	queued, err := h.SendQueued(agents.TurnInput{Prompt: "after it", ClientMessageID: "a1", Origin: agents.Origin{Kind: agents.OriginMember}})
	if err != nil || !queued {
		t.Fatalf("queued %v, %v", queued, err)
	}
	h.mu.Lock()
	pumping := h.pumping
	h.mu.Unlock()
	if pumping || asked.Load() != judged {
		t.Fatalf("pumping %v, judged %d more times", pumping, asked.Load()-judged)
	}
	if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
		t.Fatal(err)
	}
	sent := func() (drafted, after int) {
		history, _ := (agentImpl{}).Transcript(m)
		for _, turn := range history.Turns {
			switch turn.Text {
			case "drafted":
				drafted++
			case "after it":
				after++
			}
		}
		return drafted, after
	}
	until("the later input did not go out", func() bool { _, n := sent(); return n > 0 })
	if drafted, after := sent(); drafted != 0 || after != 1 {
		t.Fatalf("drafted %d, after %d", drafted, after)
	}
}

// A pause's drop can take the waiting input's file before the member removes it: Remove then
// answers ErrNotQueued, and what is behind still goes on.
func TestPiRemovingADroppedWaitingInputLetsTheRestGo(t *testing.T) {
	d, m := managedPiFixture(t)
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	t.Cleanup(func() { dropHandle(m.Name) })
	defer agents.ChangeHold()()
	if err := h.Send(agents.TurnInput{Prompt: "scheduled", ClientMessageID: "s1", Origin: agents.Origin{Kind: agents.OriginSchedule}}); err != nil {
		t.Fatal(err)
	}
	until := func(what string, cond func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	until("the input did not go back", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return !h.pumping && h.q.Len() == 1
	})
	agents.DropHeld(m.Name, agents.DropPaused)
	if err := h.Send(agents.TurnInput{Prompt: "after it", ClientMessageID: "a1", Origin: agents.Origin{Kind: agents.OriginMember}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.RemoveQueued("s1"); !errors.Is(err, agents.ErrNotQueued) {
		t.Fatalf("remove = %v", err)
	}
	until("the later input did not go out", func() bool {
		history, _ := (agentImpl{}).Transcript(m)
		return slices.ContainsFunc(history.Turns, func(turn transcript.Turn) bool { return turn.Text == "after it" })
	})
}

// An input that waited and is removed leaves nothing to show as queued.
func TestPiRemovingTheOnlyWaitingInputLandsTheHandle(t *testing.T) {
	d, m := managedPiFixture(t)
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	agents.DraftHolds = func(string, string) bool { return true }
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	t.Cleanup(func() { dropHandle(m.Name) })
	defer sendgen.Basis()()
	if err := h.Send(agents.TurnInput{Prompt: "drafted", ClientMessageID: "d1", Origin: agents.Origin{Kind: agents.OriginMember},
		Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		h.mu.Lock()
		back := !h.pumping && h.q.Len() == 1
		h.mu.Unlock()
		if back {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the input did not go back")
		}
	}
	if _, err := h.RemoveQueued("d1"); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state == agents.TurnQueued {
		t.Fatal("still reads as queued")
	}
}
