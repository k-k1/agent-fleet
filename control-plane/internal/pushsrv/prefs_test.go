package pushsrv

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// A failed auto-run turn is its own kind: the member can turn it off apart from answer-ready, and
// a saved off list that names it is accepted rather than refused as an unknown kind.
func TestTurnFailedIsAPrefKindOfItsOwn(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	if !slices.Contains(PrefKinds(), "turn-failed") {
		t.Fatalf("PrefKinds %v lacks turn-failed", PrefKinds())
	}
	_ = f.st.PutPushOffKinds(context.Background(), "m1", []string{"answer-ready"})
	f.deliver(note("turn-failed"))
	if f.count() != 1 {
		t.Fatalf("turn-failed was not pushed while only answer-ready is off: %d", f.count())
	}
	_ = f.st.PutPushOffKinds(context.Background(), "m1", []string{"turn-failed"})
	f.deliver(note("turn-failed"))
	if f.count() != 1 {
		t.Fatal("turn-failed was pushed after the member turned it off")
	}
}

// turn-failed belongs to the auto-run row whatever origin the notification carries: an outbox event
// whose Agent-side metadata read failed arrives as own (or with none), and must still follow the
// auto-run switch, in both directions.
func TestTurnFailedFollowsAutorunSwitchWhateverOriginItCarries(t *testing.T) {
	ctx := context.Background()
	for _, carried := range []struct {
		root  string
		child bool
	}{{"own", false}, {"", false}, {"own", true}, {"schedule", false}} {
		f := newFixture(t)
		d := f.subscribe(t, "m1")
		_ = f.st.PutPushOffOrigins(ctx, "m1", []string{"autorun"})
		f.deliver(noteFrom("turn-failed", carried.root, carried.child))
		if f.count() != 0 {
			t.Fatalf("carried %+v: pushed with Auto-run off", carried)
		}
		_ = f.st.PutPushOffOrigins(ctx, "m1", []string{"own", "own-child", "schedule", "autorun-child"})
		f.deliver(noteFrom("turn-failed", carried.root, carried.child))
		if f.count() != 1 {
			t.Fatalf("carried %+v: not pushed with only Auto-run on: %d", carried, f.count())
		}
		if got := d.open(t, f.bodies[0]); !strings.Contains(got, `"origin":"autorun"`) {
			t.Fatalf("carried %+v: payload origin is not autorun: %s", carried, got)
		}
	}
}

// The saved off list goes through the public PUT: turn-failed is accepted, kept next to the other
// off kinds, and then stops that kind only.
func TestTurnFailedOffSavedThroughPutPrefs(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	w := httptest.NewRecorder()
	f.svc.PutPrefs(w, httptest.NewRequest("PUT", "/", strings.NewReader(`{"off":["answer-ready","turn-failed"]}`)), "m1")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `["answer-ready","turn-failed"]`) {
		t.Fatalf("PUT turn-failed: %d %s", w.Code, w.Body)
	}
	f.deliver(note("turn-failed"))
	if f.count() != 0 {
		t.Fatal("turn-failed pushed after the member saved it off")
	}
	f.deliver(note("question"))
	if f.count() != 1 {
		t.Fatalf("another kind was silenced: %d", f.count())
	}
}

func TestOffKindIsNotPushedOthersAre(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	_ = f.st.PutPushOffKinds(context.Background(), "m1", []string{"answer-ready"})
	f.deliver(note("answer-ready"))
	if f.count() != 0 {
		t.Fatal("a kind the member turned off was pushed")
	}
	f.deliver(note("question"))
	if f.count() != 1 {
		t.Fatalf("a kind left on was not pushed: %d", f.count())
	}
}

func TestRemovedMemberGetsNothing(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	f.st.inactive = map[string]bool{"m1": true}
	f.deliver(note("question"))
	if f.count() != 0 {
		t.Fatal("an inactive member was pushed")
	}
}

func TestOnScreenSessionIsNotPushed(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	now := time.Now()
	f.svc.view.set("m1", "desk", "s1", 0, now)
	f.deliver(note("question"))
	if f.count() != 0 {
		t.Fatal("pushed for a session on screen")
	}
	other := note("question")
	other.TargetID = "s2"
	f.deliver(other)
	if f.count() != 1 {
		t.Fatal("a different session was suppressed")
	}
	// Another member's report does not suppress this one.
	f.svc.view.set("m2", "desk", "s3", 0, now)
	third := note("question")
	third.TargetID = "s3"
	f.deliver(third)
	if f.count() != 2 {
		t.Fatal("another member's view suppressed the push")
	}
	// Clearing, and expiry, both end the suppression.
	f.svc.view.set("m1", "desk", "", 0, now)
	f.deliver(note("question"))
	if f.count() != 3 {
		t.Fatal("still suppressed after the device cleared")
	}
	f.svc.view.set("m1", "desk", "s1", 0, now.Add(-2*viewTTL))
	f.deliver(note("question"))
	if f.count() != 4 {
		t.Fatal("a stale report still suppressed the push")
	}
}

func TestQuestionTextOnlyWhenTenantAllows(t *testing.T) {
	f := newFixture(t)
	d := f.subscribe(t, "m1")
	n := note("question")
	n.Payload = `{"questions":[{"question":"Deploy to prod?"}]}`
	f.deliver(n)
	if got := d.open(t, f.bodies[0]); strings.Contains(got, "Deploy") {
		t.Fatalf("text sent with the setting off: %s", got)
	}
	f.st.includeTxt = true
	f.deliver(n)
	if got := d.open(t, f.bodies[1]); !strings.Contains(got, `"text":"Deploy to prod?"`) {
		t.Fatalf("text missing with the setting on: %s", got)
	}
	// Only a question carries text; an answer's body never does.
	a := note("answer-ready")
	a.Payload = `{"body":"SECRET","questions":[{"question":"x"}]}`
	f.deliver(a)
	if got := d.open(t, f.bodies[2]); strings.Contains(got, "SECRET") || strings.Contains(got, `"text"`) {
		t.Fatalf("answer-ready carried text: %s", got)
	}
}

func TestQuestionTextIsTruncated(t *testing.T) {
	long := strings.Repeat("あ", 500)
	got := questionText(`{"questions":[{"question":"` + long + `"}]}`)
	if r := []rune(got); len(r) != maxPushText || r[len(r)-1] != '…' {
		t.Fatalf("len %d", len(r))
	}
	if questionText(`not json`) != "" || questionText(`{"questions":[]}`) != "" {
		t.Fatal("garbage payload produced text")
	}
}

func TestPrefsAPI(t *testing.T) {
	f := newFixture(t)
	put := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.svc.PutPrefs(w, httptest.NewRequest("PUT", "/", strings.NewReader(body)), "m1")
		return w
	}
	if w := put(`{"off":["answer-ready","answer-ready"]}`); w.Code != 200 || !strings.Contains(w.Body.String(), `["answer-ready"]`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, bad := range []string{`{"off":["nope"]}`, `{}`, `{`} {
		if put(bad).Code != 400 {
			t.Fatalf("accepted %s", bad)
		}
	}
	if off, _ := f.st.GetPushOffKinds(context.Background(), "m1"); len(off) != 1 {
		t.Fatalf("a refused save changed the stored prefs: %v", off)
	}
	w := httptest.NewRecorder()
	f.svc.GetPrefs(w, httptest.NewRequest("GET", "/", nil), "m2")
	if !strings.Contains(w.Body.String(), `"off":[]`) {
		t.Fatalf("default is not an empty list: %s", w.Body)
	}
}

func TestViewingAPI(t *testing.T) {
	f := newFixture(t)
	post := func(body string) int {
		w := httptest.NewRecorder()
		f.svc.Viewing(w, httptest.NewRequest("POST", "/", strings.NewReader(body)), "m1")
		return w.Code
	}
	if post(`{"device":"d1","session":"s1"}`) != http.StatusNoContent || !f.svc.view.on("m1", "s1", time.Now()) {
		t.Fatal("report not recorded")
	}
	// The order survives the HTTP entry: a heartbeat numbered below the clear is dropped.
	if post(`{"device":"d2","session":"s7","seq":1}`) != 204 || post(`{"device":"d2","session":"","seq":3}`) != 204 ||
		post(`{"device":"d2","session":"s7","seq":2}`) != 204 {
		t.Fatal("report refused")
	}
	if f.svc.view.on("m1", "s7", time.Now()) {
		t.Fatal("a late heartbeat revived the view through the handler")
	}
	if post(`{"device":"d2","session":"s7","seq":-1}`) != 400 {
		t.Fatal("accepted a negative seq")
	}
	if post(`{"session":"s1"}`) != 400 {
		t.Fatal("accepted a report with no device")
	}
}

func TestReleaseNeedsTheSubscriptionsKeys(t *testing.T) {
	f := newFixture(t)
	_, p256, auth := newDevice(t)
	ep := f.srv.URL + "/r"
	_ = f.st.UpsertPushSubscription(context.Background(), store.PushSubscription{MembershipID: "m1", Endpoint: ep, P256dh: p256, Auth: auth})
	rel := func(a string) int {
		w := httptest.NewRecorder()
		f.svc.Release(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"endpoint":"`+ep+`","keys":{"p256dh":"`+p256+`","auth":"`+a+`"}}`)))
		return w.Code
	}
	if rel("wrong") != 204 {
		t.Fatal("a wrong-key release must still answer 204")
	}
	if subs, _ := f.st.ListPushSubscriptions(context.Background(), "m1"); len(subs) != 1 {
		t.Fatal("released with the wrong keys")
	}
	if rel(auth) != 204 {
		t.Fatal("release failed")
	}
	if subs, _ := f.st.ListPushSubscriptions(context.Background(), "m1"); len(subs) != 0 {
		t.Fatal("still subscribed after release")
	}
	f.deliver(note("question"))
	if f.count() != 0 {
		t.Fatal("pushed after release")
	}
}

func TestOneDeviceClearingKeepsTheOthersSuppression(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	now := time.Now()
	f.svc.view.set("m1", "phone", "s1", 0, now)
	f.svc.view.set("m1", "desk", "s1", 0, now)
	f.svc.view.set("m1", "phone", "", 0, now)
	f.deliver(note("question"))
	if f.count() != 0 {
		t.Fatal("clearing one device lifted the other device's suppression")
	}
}

func TestViewingIsBounded(t *testing.T) {
	var v viewing
	now := time.Now()
	for i := 0; i < 1000; i++ {
		v.set("m1", string(rune('a'+i%26))+string(rune('A'+i/26%26))+string(rune('0'+i/676)), "s", 0, now)
	}
	if n := len(v.byMember["m1"]); n > maxViewDevices {
		t.Fatalf("%d devices on record for one member", n)
	}
	// A member who stopped reporting is reclaimed by someone else's report after the TTL.
	v.set("gone", "d", "s", 0, now)
	v.set("other", "d", "s", 0, now.Add(viewTTL+sweepEvery+time.Second))
	if _, ok := v.byMember["gone"]; ok {
		t.Fatal("an abandoned member's expired entry was never reclaimed")
	}
}

func TestOversizedTextIsDroppedNotTheQuestion(t *testing.T) {
	f := newFixture(t)
	d := f.subscribe(t, "m1")
	f.st.includeTxt = true
	n := note("question")
	n.DisplayName = strings.Repeat("a", 3600)
	n.Payload = `{"questions":[{"question":"` + strings.Repeat("<", 140) + `"}]}`
	f.deliver(n)
	if f.count() != 1 {
		t.Fatal("the push was lost to an over-long text")
	}
	if got := d.open(t, f.bodies[0]); strings.Contains(got, `"text"`) {
		t.Fatal("text kept past the payload limit")
	}
}

// ctxStore makes the named reads honour their context the way a database does: a stalled read
// blocks until its deadline, and every read fails once the context it was given is done.
type ctxStore struct {
	*memStore
	stall string // "context" or "prefs": the read that hangs until its deadline
}

func (c ctxStore) PushDeliveryContext(ctx context.Context, mid string) (store.PushDelivery, error) {
	if c.stall == "context" {
		<-ctx.Done()
		return store.PushDelivery{}, ctx.Err()
	}
	return c.memStore.PushDeliveryContext(ctx, mid)
}
func (c ctxStore) GetPushPrefs(ctx context.Context, mid string) (store.PushPrefs, error) {
	if c.stall == "prefs" {
		<-ctx.Done()
		return store.PushPrefs{}, ctx.Err()
	}
	return c.memStore.GetPushPrefs(ctx, mid)
}
func (c ctxStore) ListPushSubscriptions(ctx context.Context, mid string) ([]store.PushSubscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.memStore.ListPushSubscriptions(ctx, mid)
}

func TestStalledReadStillDeliversTheQuestion(t *testing.T) {
	for _, stall := range []string{"context", "prefs"} {
		t.Run(stall, func(t *testing.T) {
			f := newFixture(t)
			d := f.subscribe(t, "m1")
			f.st.includeTxt = true
			f.svc.store = ctxStore{f.st, stall}
			f.svc.timeout = 300 * time.Millisecond
			n := note("question")
			n.Payload = `{"questions":[{"question":"Deploy to prod?"}]}`
			f.deliver(n)
			if f.count() != 1 {
				t.Fatalf("a stalled %s read cost the member the notification", stall)
			}
			got := d.open(t, f.bodies[0])
			// A settings read that could not be answered must not be read as "text allowed".
			if stall == "context" && strings.Contains(got, `"text"`) {
				t.Fatalf("text sent although the tenant setting could not be read: %s", got)
			}
			if stall == "prefs" && !strings.Contains(got, `"text":"Deploy to prod?"`) {
				t.Fatalf("text lost when only the opt-out read stalled: %s", got)
			}
		})
	}
}

// A send that waited in the queue is checked against the state at the time of the send, not the
// one deliver read: the first device is sent at once and holds the only worker, and the second
// waits while the state changes.
func TestQueuedSendRereadsTheDeliveryContext(t *testing.T) {
	cases := []struct {
		name   string
		change func(*memStore)
		// sent is whether the waiting device gets a push; text, whether it carries the question.
		sent, text bool
	}{
		{"member removed", func(m *memStore) { m.inactive = map[string]bool{"m1": true} }, false, false},
		{"text turned off", func(m *memStore) { m.includeTxt = false }, true, false},
		{"nothing changed", func(*memStore) {}, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixtureN(t, 1, pushQueueLen, nil)
			arrived, release := f.hold()
			defer release()
			f.st.includeTxt = true
			d1 := f.subscribe(t, "m1")
			d2 := f.subscribe(t, "m1")
			n := note("question")
			n.Payload = `{"questions":[{"question":"Deploy to prod?"}]}`
			var wg sync.WaitGroup
			f.svc.deliver(context.Background(), n, &wg)
			waitArrival(t, arrived)
			f.st.mu.Lock()
			c.change(f.st)
			f.st.mu.Unlock()
			release()
			wg.Wait()
			want := 1
			if c.sent {
				want = 2
			}
			if f.count() != want {
				t.Fatalf("%d pushes, want %d", f.count(), want)
			}
			if got := d1.open(t, f.bodies[0]); !strings.Contains(got, `"text":"Deploy to prod?"`) {
				t.Fatalf("the send before the change lost its text: %s", got)
			}
			if !c.sent {
				return
			}
			got := d2.open(t, f.bodies[1])
			if strings.Contains(got, `"text"`) != c.text {
				t.Fatalf("waiting send: %s (text wanted: %v)", got, c.text)
			}
			if !strings.Contains(got, `"kind":"question","session":"s1"`) {
				t.Fatalf("waiting send lost the question: %s", got)
			}
		})
	}
}

// A Service built as a literal, without New, takes a report and a delivery without panicking.
func TestServiceLiteralHasUsableViewing(t *testing.T) {
	p := &Service{store: &memStore{}, timeout: time.Second, jobs: make(chan sendJob, 1)}
	if p.view.on("m1", "s1", time.Now()) {
		t.Fatal("an empty map reports a session on screen")
	}
	w := httptest.NewRecorder()
	p.Viewing(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"device":"d1","session":"s1"}`)), "m1")
	if w.Code != http.StatusNoContent || !p.view.on("m1", "s1", time.Now()) {
		t.Fatalf("report not recorded: %d", w.Code)
	}
	other := note("question")
	other.TargetID = "s2"
	p.deliver(context.Background(), other, nil)
}

// When the send-time joined read fails, the device is still sent to, without the text, after its
// row alone was read; once the read is skipped for joinOffFor, it is tried again.
func TestFailedJoinedReadSendsWithoutText(t *testing.T) {
	f := newFixtureN(t, 1, pushQueueLen, func(f *fixture) { f.svc.joinOffFor = 200 * time.Millisecond })
	f.st.includeTxt = true
	d := f.subscribe(t, "m1")
	n := note("question")
	n.Payload = `{"questions":[{"question":"Deploy to prod?"}]}`
	f.st.joinErr = io.ErrUnexpectedEOF
	f.deliver(n)
	if f.count() != 1 || f.svc.joinFailed.Load() != 1 {
		t.Fatalf("%d sent, %d failed joins; want 1 and 1", f.count(), f.svc.joinFailed.Load())
	}
	if got := d.open(t, f.bodies[0]); strings.Contains(got, `"text"`) || !strings.Contains(got, `"kind":"question"`) {
		t.Fatalf("fallback send: %s", got)
	}
	f.st.mu.Lock()
	f.st.joinErr = nil
	f.st.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	f.deliver(n)
	if got := d.open(t, f.bodies[1]); !strings.Contains(got, `"text":"Deploy to prod?"`) {
		t.Fatalf("the joined read was not tried again after joinOffFor: %s", got)
	}
}

// stallJoin makes the send-time read with the setting hang until its deadline, as a lock on the
// setting table would, while the read without it still answers at once.
type stallJoin struct{ *memStore }

func (s stallJoin) GetPushSendTarget(ctx context.Context, mid, ep string, withText bool) (store.PushSubscription, store.PushDelivery, bool, error) {
	if !withText {
		return s.memStore.GetPushSendTarget(ctx, mid, ep, false)
	}
	<-ctx.Done()
	return store.PushSubscription{}, store.PushDelivery{}, false, ctx.Err()
}

// A joined read that stalls costs one short wait, not one per queued send: with more sends queued
// than budgets fit in the queue wait, every one is still sent, without the text.
func TestStalledJoinedReadDoesNotStaleTheQueue(t *testing.T) {
	f := newFixtureN(t, 1, pushQueueLen, func(f *fixture) {
		f.svc.slotWait, f.svc.timeout, f.svc.joinBudget = time.Second, 5*time.Second, 100*time.Millisecond
	})
	f.st.includeTxt = true
	var devs []device
	for i := 0; i < 15; i++ {
		devs = append(devs, f.subscribe(t, "m1"))
	}
	f.svc.store = stallJoin{f.st}
	n := note("question")
	n.Payload = `{"questions":[{"question":"Deploy to prod?"}]}`
	f.deliver(n)
	if f.count() != len(devs) || f.svc.droppedStale.Load() != 0 {
		t.Fatalf("%d sent, %d stale; want %d and 0", f.count(), f.svc.droppedStale.Load(), len(devs))
	}
	for i, d := range devs {
		if got := d.open(t, f.bodies[i]); strings.Contains(got, `"text"`) {
			t.Fatalf("send %d kept the text: %s", i, got)
		}
	}
	if got := f.svc.joinFailed.Load(); got != 1 {
		t.Fatalf("joined reads that waited out their budget: %d, want 1", got)
	}
}

// After one failed read with the setting, the reads that leave it out still check the member: a
// member removed while their send waited is not sent to, even inside joinOffFor.
func TestFailedJoinedReadStillChecksTheMember(t *testing.T) {
	f := newFixtureN(t, 1, pushQueueLen, nil)
	arrived, release := f.hold()
	defer release()
	f.subscribe(t, "m1")
	f.subscribe(t, "m2")
	f.st.mu.Lock()
	f.st.joinErr = io.ErrUnexpectedEOF
	f.st.mu.Unlock()
	var wg sync.WaitGroup
	f.svc.deliver(context.Background(), note("question"), &wg) // m1: its read with the setting fails
	waitArrival(t, arrived)
	other := note("question")
	other.MembershipID = "m2"
	f.svc.deliver(context.Background(), other, &wg) // m2: queued while still active
	f.st.mu.Lock()
	f.st.joinErr = nil // the database is back
	f.st.inactive = map[string]bool{"m2": true}
	f.st.mu.Unlock()
	release()
	wg.Wait()
	if f.count() != 1 || f.svc.joinFailed.Load() != 1 {
		t.Fatalf("%d sent, %d failed joins; want 1 (m1 only) and 1", f.count(), f.svc.joinFailed.Load())
	}
}

// stallMember makes every send-time read that joins the status of a member in stalled hang until
// its deadline, as an ACCESS EXCLUSIVE lock on the membership table would (a row lock does not
// block these reads); the device row alone still answers at once. The store test
// TestPushRowReadIgnoresMembershipLockPostgres shows the real SQL behaves this way.
type stallMember struct {
	*memStore
	stalled map[string]bool
}

func (s stallMember) GetPushSendTarget(ctx context.Context, mid, ep string, withText bool) (store.PushSubscription, store.PushDelivery, bool, error) {
	if !s.stalled[mid] {
		return s.memStore.GetPushSendTarget(ctx, mid, ep, withText)
	}
	<-ctx.Done()
	return store.PushSubscription{}, store.PushDelivery{}, false, ctx.Err()
}

// When only the member's status cannot be read, a device the member still holds is sent to on its
// row alone, without the text, and one released meanwhile is not. The next member's send reads
// that member's status itself: one confirmed inactive is not sent to.
func TestStalledMemberReadSendsOnTheRow(t *testing.T) {
	f := newFixtureN(t, 1, pushQueueLen, func(f *fixture) {
		f.svc.joinBudget, f.svc.statusBudget = 100*time.Millisecond, 100*time.Millisecond
	})
	arrived, release := f.hold()
	defer release()
	f.st.includeTxt = true
	d := f.subscribe(t, "m1")
	f.subscribe(t, "m1")
	f.subscribe(t, "m2")
	released := f.st.subs[1]
	f.svc.store = stallMember{f.st, map[string]bool{"m1": true}}
	n := note("question")
	n.Payload = `{"questions":[{"question":"Deploy to prod?"}]}`
	var wg sync.WaitGroup
	f.svc.deliver(context.Background(), n, &wg) // m1's two devices; their status reads stall
	waitArrival(t, arrived)
	other := n
	other.MembershipID = "m2"
	f.svc.deliver(context.Background(), other, &wg) // m2: queued while still active
	if err := f.st.ReleasePushEndpoint(context.Background(), released.Endpoint, released.P256dh, released.Auth); err != nil {
		t.Fatal(err)
	}
	f.st.mu.Lock()
	f.st.inactive = map[string]bool{"m2": true}
	f.st.mu.Unlock()
	release()
	wg.Wait()
	if f.count() != 1 {
		t.Fatalf("%d sent; want 1 (m1's held device only)", f.count())
	}
	if got := d.open(t, f.bodies[0]); strings.Contains(got, `"text"`) || !strings.Contains(got, `"kind":"question"`) {
		t.Fatalf("send on the row alone: %s", got)
	}
	if got := f.svc.statusFailed.Load(); got != 2 {
		t.Fatalf("failed status reads: %d, want 2 (m1's devices only)", got)
	}
}

// stallAll makes every send-time read hang until its deadline, as a stall on the device table
// would.
type stallAll struct{ *memStore }

func (stallAll) GetPushSendTarget(ctx context.Context, _, _ string, _ bool) (store.PushSubscription, store.PushDelivery, bool, error) {
	<-ctx.Done()
	return store.PushSubscription{}, store.PushDelivery{}, false, ctx.Err()
}
func (stallAll) GetPushSubscription(ctx context.Context, _, _ string) (store.PushSubscription, bool, error) {
	<-ctx.Done()
	return store.PushSubscription{}, false, ctx.Err()
}

// The send-time reads share one budget of timeout, as main's single re-read had: the short reads
// with the setting and the status come out of it, not on top of it, so a stall on every table
// holds the worker no longer before its send than it did on main.
func TestSendTimeReadsShareTheReadBudget(t *testing.T) {
	p := &Service{store: stallAll{&memStore{}}, timeout: time.Second,
		joinBudget: 400 * time.Millisecond, statusBudget: 400 * time.Millisecond}
	start := time.Now()
	_, _, _, err := p.sendTarget(sendJob{membershipID: "m1", sub: store.PushSubscription{Endpoint: "https://x.invalid/p"}})
	if took := time.Since(start); err == nil || took > 1400*time.Millisecond {
		t.Fatalf("reads took %s (err %v); want a failure within the 1s budget", took, err)
	}
}

func noteFrom(kind, root string, child bool) store.Notification {
	n := note(kind)
	n.OriginRoot, n.OriginChild = root, child
	return n
}

func TestOffOriginIsNotPushedOthersAre(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	ctx := context.Background()
	// Auto-run children off, the run's own notifications on: the use case of the switch.
	_ = f.st.PutPushOffOrigins(ctx, "m1", []string{"autorun-child", "schedule"})
	cases := []struct {
		root  string
		child bool
		want  int
	}{
		{"autorun", true, 0}, {"autorun", false, 1}, {"schedule", false, 0}, {"schedule", true, 1},
		{"own", false, 1}, {"own", true, 1},
		{"", false, 1},       // an old Agent's entry reads as own
		{"unknown", true, 1}, // a root nothing knows reads as own
	}
	for _, c := range cases {
		before := f.count()
		f.deliver(noteFrom("question", c.root, c.child))
		if got := f.count() - before; got != c.want {
			t.Errorf("origin (%q,%v): sent %d, want %d", c.root, c.child, got, c.want)
		}
	}
}

func TestKindAndOriginSwitchesCombineWithAnd(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	ctx := context.Background()
	_ = f.st.PutPushOffKinds(ctx, "m1", []string{"answer-ready"})
	_ = f.st.PutPushOffOrigins(ctx, "m1", []string{"schedule"})
	f.deliver(noteFrom("answer-ready", "own", false))  // kind off
	f.deliver(noteFrom("question", "schedule", false)) // origin off
	if f.count() != 0 {
		t.Fatalf("a notification with one switch off was pushed: %d", f.count())
	}
	f.deliver(noteFrom("question", "own", false))
	if f.count() != 1 {
		t.Fatalf("both switches on, not pushed: %d", f.count())
	}
}

func TestPrefsAPIOrigins(t *testing.T) {
	f := newFixture(t)
	put := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.svc.PutPrefs(w, httptest.NewRequest("PUT", "/", strings.NewReader(body)), "m1")
		return w
	}
	if w := put(`{"off":[],"offOrigins":["schedule-child","autorun","autorun"]}`); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"offOrigins":["autorun","schedule-child"]`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if put(`{"off":[],"offOrigins":["nope"]}`).Code != 400 {
		t.Fatal("accepted an unknown origin")
	}
	// A save without offOrigins (a client that only knows kinds) keeps the saved origins.
	if w := put(`{"off":["question"]}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"offOrigins":["autorun","schedule-child"]`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if o, _ := f.st.GetPushOffOrigins(context.Background(), "m1"); len(o) != 2 {
		t.Fatalf("a refused or kinds-only save changed the origins: %v", o)
	}
	if w := put(`{"off":[],"offOrigins":[]}`); !strings.Contains(w.Body.String(), `"offOrigins":[]`) {
		t.Fatalf("an empty list did not clear: %s", w.Body)
	}
	w := httptest.NewRecorder()
	f.svc.GetPrefs(w, httptest.NewRequest("GET", "/", nil), "m2")
	if !strings.Contains(w.Body.String(), `"offOrigins":[]`) {
		t.Fatalf("default is not an empty list: %s", w.Body)
	}
}

func TestFailedPrefsReadStillPushes(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	f.st.prefsErr = errors.New("db down")
	f.deliver(noteFrom("question", "autorun", true))
	if f.count() != 1 {
		t.Fatalf("an unreadable preference read silenced the push: %d", f.count())
	}
}

func TestFailedPrefsSaveAnswers500AndChangesNothing(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	_, _ = f.st.PutPushPrefs(ctx, "m1", store.PushPrefsUpdate{OffKinds: &[]string{"question"}, OffOrigins: &[]string{"schedule"}})
	f.st.prefsErr = errors.New("db down")
	w := httptest.NewRecorder()
	f.svc.PutPrefs(w, httptest.NewRequest("PUT", "/", strings.NewReader(`{"off":["answer-ready"],"offOrigins":["autorun"]}`)), "m1")
	if w.Code != 500 {
		t.Fatalf("code %d", w.Code)
	}
	f.st.prefsErr = nil
	got, _ := f.st.GetPushPrefs(ctx, "m1")
	if len(got.OffKinds) != 1 || got.OffKinds[0] != "question" || len(got.OffOrigins) != 1 || got.OffOrigins[0] != "schedule" {
		t.Fatalf("a failed save changed the stored prefs: %+v", got)
	}
}

func TestReleaseTokenBindsToTheLatestRegistration(t *testing.T) {
	f := newFixture(t)
	_, p256, auth := newDevice(t)
	ep := f.srv.URL + "/tok"
	body := `{"endpoint":"` + ep + `","keys":{"p256dh":"` + p256 + `","auth":"` + auth + `"}}`
	sub := func(member string) string {
		w := httptest.NewRecorder()
		f.svc.Subscribe(w, httptest.NewRequest("POST", "/", strings.NewReader(body)), member)
		var out struct{ ReleaseToken string }
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ReleaseToken == "" {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return out.ReleaseToken
	}
	rel := func(token string) {
		w := httptest.NewRecorder()
		in := `{"endpoint":"` + ep + `","keys":{"p256dh":"` + p256 + `","auth":"` + auth + `"` + `}`
		if token != "" {
			in += `,"releaseToken":"` + token + `"`
		}
		f.svc.Release(w, httptest.NewRequest("POST", "/", strings.NewReader(in+`}`)))
		if w.Code != 204 {
			t.Fatalf("release answered %d", w.Code)
		}
	}
	held := func() int { s, _ := f.st.ListPushSubscriptions(context.Background(), "m2"); return len(s) }
	tokA := sub("m1")
	if again := sub("m1"); again != tokA {
		t.Fatal("a same-member re-registration rotated the token (a lost 201 would strand the release)")
	}
	tokB := sub("m2") // the browser switched member
	if tokA == tokB {
		t.Fatal("a new registration kept the old token")
	}
	rel(tokA) // member 1's late release
	if held() != 1 {
		t.Fatal("a late release for the previous registration deleted the next member's subscription")
	}
	rel(tokB)
	if held() != 0 {
		t.Fatal("the current token did not release")
	}
	if again := sub("m2"); again == tokB {
		t.Fatal("the row was deleted, so a new registration must get a new token")
	}
	rel("") // an older Console sends no token: keys alone, as before
	if held() != 0 {
		t.Fatal("a release without a token must keep working")
	}
}

// The defaults of #7683: a project's coordinator sends everything, the sessions below it only what
// needs an answer until the member turns their finished turns on, and the Assistant is on.
func TestProjectAndAssistantDefaults(t *testing.T) {
	f := newFixture(t)
	d := f.subscribe(t, "m1")
	sent := func(n store.Notification) int {
		before := f.count()
		f.deliver(n)
		return f.count() - before
	}
	for _, c := range []struct {
		kind  string
		child bool
		want  int
	}{
		{"answer-ready", false, 1}, {"question", false, 1},
		{"question", true, 1}, {"plan-approval", true, 1}, {"permission-request", true, 1},
		{"answer-ready", true, 0},
	} {
		if got := sent(noteFrom(c.kind, "project", c.child)); got != c.want {
			t.Errorf("project %s child=%v: sent %d, want %d", c.kind, c.child, got, c.want)
		}
	}
	// Once a project switch was flipped, the own switches no longer reach a project's sessions.
	f.st.offGroups = map[string][]string{"m1": {"project-child-set", "project-set"}}
	_ = f.st.PutPushOffOrigins(context.Background(), "m1", []string{"own", "own-child"})
	if sent(noteFrom("question", "project", false)) != 1 || sent(noteFrom("question", "project", true)) != 1 {
		t.Error("an own switch silenced a project")
	}
	f.st.offGroups["m1"] = []string{"project-child", "project-child-set", "project-set"}
	if sent(noteFrom("question", "project", true)) != 0 || sent(noteFrom("question", "project", false)) != 1 {
		t.Error("project-child off does not cover exactly the sessions below")
	}
	n := noteFrom("answer-ready", "project", true)
	n.OriginProject = "Fleet"
	f.st.offOrigins, f.st.offGroups = nil, nil
	f.st.onOrigins = map[string][]string{"m1": {"project-child-turns"}}
	if sent(n) != 1 {
		t.Fatal("the opt-in does not let the finished turn through")
	}
	if got := d.open(t, f.bodies[len(f.bodies)-1]); !strings.Contains(got, `"origin":"project-child"`) || !strings.Contains(got, `"project":"Fleet"`) {
		t.Errorf("payload: %s", got)
	}
}

func assistantNote(at time.Time) store.Notification {
	return store.Notification{MembershipID: "m1", Kind: "assistant-message", TargetType: "assistant",
		Payload: `{"text":"secret words"}`, CreatedAt: at.UTC().Format(time.RFC3339),
		PushUntil: at.Add(time.Hour).UTC().Format(time.RFC3339)}
}

// The Assistant's message is pushed under its own switch, with no text of it, and not when it was
// drained long after the hours it was allowed in.
func TestAssistantMessagePush(t *testing.T) {
	f := newFixture(t)
	d := f.subscribe(t, "m1")
	f.st.includeTxt = true
	n := assistantNote(time.Now())
	if !pushable(n, time.Now()) || pushable(assistantNote(time.Now().Add(-2*time.Hour)), time.Now()) {
		t.Fatal("pushable")
	}
	f.deliver(n)
	if f.count() != 1 {
		t.Fatalf("sent %d", f.count())
	}
	if got := d.open(t, f.bodies[0]); !strings.Contains(got, `"origin":"assistant"`) || strings.Contains(got, "secret") {
		t.Errorf("payload: %s", got)
	}
	f.st.offGroups = map[string][]string{"m1": {"assistant"}}
	f.deliver(n)
	if f.count() != 1 {
		t.Fatal("pushed with the assistant switch off")
	}
}

func TestPrefsAPIOptIns(t *testing.T) {
	f := newFixture(t)
	put := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.svc.PutPrefs(w, httptest.NewRequest("PUT", "/", strings.NewReader(body)), "m1")
		return w
	}
	if w := put(`{"setGroups":{"assistant":false,"project":true},"onOrigins":["project-child-turns"]}`); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"offGroups":["assistant","project-set"],"onOrigins":["project-child-turns"]`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// A Console from before the groups saves its whole origin list, without them: they stay.
	if w := put(`{"off":[],"offOrigins":["schedule"]}`); !strings.Contains(w.Body.String(), `"offGroups":["assistant","project-set"]`) ||
		!strings.Contains(w.Body.String(), `"onOrigins":["project-child-turns"]`) {
		t.Fatalf("cleared: %s", w.Body)
	}
	// A save of one list leaves the others, kinds included.
	put(`{"off":["question"]}`)
	if w := put(`{"onOrigins":[]}`); !strings.Contains(w.Body.String(), `"off":["question"]`) {
		t.Fatalf("an opt-in save changed the kinds: %s", w.Body)
	}
	if put(`{}`).Code != 400 || put(`{"offOrigins":["project"]}`).Code != 400 || put(`{"setGroups":{"own":false}}`).Code != 400 {
		t.Fatal("accepted a body that saves nothing or a switch in the wrong list")
	}
	if put(`{"off":[],"onOrigins":["own"]}`).Code != 400 {
		t.Fatal("accepted an unknown opt-in")
	}
	if put(`{"off":["assistant-message"]}`).Code != 400 {
		t.Fatal("the Assistant has no kind switch")
	}
}

// Until a project switch is flipped, the saved own switches hold for a project: off stays off.
func TestProjectSwitchesFollowOwnUntilFlipped(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	ctx := context.Background()
	sent := func(kind string, child bool) int {
		before := f.count()
		f.deliver(noteFrom(kind, "project", child))
		return f.count() - before
	}
	_ = f.st.PutPushOffOrigins(ctx, "m1", []string{"own"})
	if sent("question", false) != 0 || sent("question", true) != 1 {
		t.Error("the coordinator alone should follow own")
	}
	_ = f.st.PutPushOffOrigins(ctx, "m1", []string{"own-child"})
	if sent("question", false) != 1 || sent("question", true) != 0 || sent("answer-ready", false) != 1 {
		t.Error("the sessions below alone should follow own-child")
	}
	_ = f.st.PutPushOffOrigins(ctx, "m1", nil)
	if sent("question", true) != 1 || sent("answer-ready", true) != 0 {
		t.Error("own-child on should leave the finished-turn default")
	}

	put := func(body string) string {
		w := httptest.NewRecorder()
		f.svc.PutPrefs(w, httptest.NewRequest("PUT", "/", strings.NewReader(body)), "m1")
		return w.Body.String()
	}
	// The answer shows what holds: the groups follow the own switches as they are saved.
	if got := put(`{"offOrigins":["own"]}`); !strings.Contains(got, `"offOrigins":["own"],"offGroups":["project"]`) {
		t.Fatalf("answer: %s", got)
	}
	if got := put(`{"offOrigins":[]}`); !strings.Contains(got, `"offGroups":[]`) {
		t.Fatalf("own back on did not bring the project with it: %s", got)
	}
	// A flip detaches them: the coordinator on again while own stays off.
	put(`{"offOrigins":["own","own-child"]}`)
	put(`{"setGroups":{"project":true}}`)
	if sent("question", false) != 1 || sent("question", true) != 0 {
		t.Error("the flipped switch should hold on its own, the other still follow")
	}
	// The untouched switch of the row keeps following, whatever screen flipped its neighbour.
	put(`{"offOrigins":["own"]}`)
	if sent("question", false) != 1 || sent("question", true) != 1 {
		t.Error("the switch below did not follow own-child back on")
	}
}

// A stalled preference read still sends what needs an answer, and nothing an opt-in guards.
func TestFailedPrefsReadKeepsTheOptIn(t *testing.T) {
	f := newFixture(t)
	f.subscribe(t, "m1")
	f.st.prefsErr = errors.New("db down")
	f.deliver(noteFrom("answer-ready", "project", true))
	if f.count() != 0 {
		t.Fatal("a finished turn below a coordinator was pushed without the opt-in being known")
	}
	f.deliver(noteFrom("question", "project", true))
	if f.count() != 1 {
		t.Fatal("the question was not pushed")
	}
}

// A deadline the Agent named holds over the drain, the queue and the push service's own wait.
func TestPushDeadline(t *testing.T) {
	now := time.Now()
	with := func(until string) store.Notification {
		n := assistantNote(now.Add(-time.Hour))
		n.PushUntil = until
		return n
	}
	at := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	if !pushable(with(at(time.Minute)), now) || pushable(with(at(-time.Second)), now) || pushable(with("invalid"), now) {
		t.Error("the named deadline is not what decides")
	}
	if pushable(with(""), now) {
		t.Error("an Assistant's message without a deadline was pushable")
	}
	until := now.Add(2 * time.Minute)
	if got := ttlUntil(until, now); got != 2*time.Minute {
		t.Errorf("ttl %s", got)
	}
	if ttlUntil(time.Time{}, now) != pushTTL || ttlUntil(now.Add(500*time.Millisecond), now) != 0 {
		t.Error("ttl bounds")
	}
	// Passed while waiting for a worker.
	f := newFixture(t)
	f.subscribe(t, "m1")
	sub := f.st.subs[0]
	f.svc.run(sendJob{membershipID: "m1", sub: sub, body: []byte("{}"), plain: []byte("{}"), queued: time.Now(), until: time.Now().Add(-time.Second)})
	if f.count() != 0 {
		t.Fatal("sent past the deadline")
	}
}

// Two screens flip different switches: neither undoes the other with what it last showed.
func TestGroupSavesAreSwitchBySwitch(t *testing.T) {
	f := newFixture(t)
	put := func(body string) string {
		w := httptest.NewRecorder()
		f.svc.PutPrefs(w, httptest.NewRequest("PUT", "/", strings.NewReader(body)), "m1")
		return w.Body.String()
	}
	put(`{"setGroups":{"assistant":false}}`)
	put(`{"offOrigins":["own-child"]}`)
	if got := put(`{"setGroups":{"project":false}}`); !strings.Contains(got, `"offGroups":["assistant","project","project-child","project-set"]`) {
		t.Fatalf("%s", got)
	}
}
