package managed

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

type fakeHandle struct {
	alive, busy, holds bool
	aborted, downed    int
	stopped            *int
}

func (h *fakeHandle) Alive() bool      { return h.alive }
func (h *fakeHandle) Busy() bool       { return h.busy }
func (h *fakeHandle) HoldsEntry() bool { return h.holds }
func (h *fakeHandle) Abort()           { h.aborted++ }

// downHandle is a handle with a child to stop.
type downHandle struct{ fakeHandle }

func (h *downHandle) Down() func() {
	h.downed++
	h.alive = false
	return func() { *h.stopped++ }
}

func newLife[H Handle](t *testing.T) (*Lifecycle[H], *map[string]H) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir()) // the state dir under HOME is resolved once per process
	var mu sync.Mutex
	m := map[string]H{}
	return &Lifecycle[H]{Kind: session.KindCodex, Name: "codex", Mu: &mu, Handles: &m,
		Ledger: agents.NewMsgLedger("managed-test-msgledger")}, &m
}

func TestRegistryAndQuestions(t *testing.T) {
	l, m := newLife[*fakeHandle](t)
	if l.Alive("a") || l.Busy("a") || l.InFlight("a") {
		t.Fatal("an unregistered session answered yes")
	}
	a := l.GetOrAdd("a", func() *fakeHandle { return &fakeHandle{alive: true, busy: true, holds: true} })
	if again := l.GetOrAdd("a", func() *fakeHandle { t.Fatal("mk ran for a registered name"); return nil }); again != a {
		t.Fatal("GetOrAdd replaced the registered handle")
	}
	(*m)["b"] = &fakeHandle{}
	if !l.Alive("a") || !l.Busy("a") || !l.InFlight("a") || l.Alive("b") || l.Busy("b") || l.InFlight("b") {
		t.Fatal("the questions do not follow the handles' answers")
	}
	if live := l.Live(); len(live) != 1 || live[0] != a {
		t.Fatalf("Live = %v, want only the alive handle", live)
	}
	l.Abort()
	if a.aborted != 1 || (*m)["b"].aborted != 0 {
		t.Fatalf("Abort reached a=%d b=%d, want only the live handle", a.aborted, (*m)["b"].aborted)
	}
	if h, ok := l.Take("a"); !ok || h != a {
		t.Fatal("Take did not return the handle")
	}
	if _, ok := l.Get("a"); ok {
		t.Fatal("Take left the handle registered")
	}
	// A test may swap the kind's map: the lifecycle reads the variable, not a copy.
	*m = map[string]*fakeHandle{"c": {alive: true}}
	if !l.Alive("c") {
		t.Fatal("the lifecycle kept reading the old map")
	}
}

func TestShutdownStopsOnlyHandlesWithAChild(t *testing.T) {
	l, m := newLife[Handle](t)
	stopped := 0
	d := &downHandle{fakeHandle{alive: true, stopped: &stopped}}
	(*m)["child"] = d
	(*m)["none"] = &fakeHandle{alive: true}
	l.Shutdown()
	if d.downed != 1 || stopped != 1 || d.alive {
		t.Fatalf("downed %d, stopped %d, alive %v; want the child marked dead and stopped once", d.downed, stopped, d.alive)
	}
}

func TestReconcileResumesWhatTheKindOwns(t *testing.T) {
	l, m := newLife[*fakeHandle](t)
	write := func(name string, mut func(*session.Meta)) {
		mm := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
		if mut != nil {
			mut(&mm)
		}
		session.WriteMeta(mm)
	}
	write("plain", nil)
	write("archived", func(m *session.Meta) { m.Archived = true })
	write("stopped", func(m *session.Meta) { m.StoppedAt = "2026-10-29T00:00:00Z" })
	write("stopped-held", func(m *session.Meta) { m.StoppedAt = "2026-10-29T00:00:00Z" })
	(*m)["stopped-held"] = &fakeHandle{}
	write("other-kind", func(m *session.Meta) { m.Kind = session.KindCursor })
	write("terminal", func(m *session.Meta) { m.Driver = "" })
	write("skipped", nil)
	write("unclaimed", nil)
	write("fails", nil)

	var order []string
	l.Resume = func(m session.Meta) error {
		order = append(order, "resume "+m.Name)
		if m.Name == "fails" {
			return errors.New("boom")
		}
		return nil
	}
	l.SkipReconcile = func(m session.Meta) bool { return m.Name == "skipped" }
	l.Claim = func(name string) (func(), bool) {
		if name == "unclaimed" {
			return nil, false
		}
		order = append(order, "claim "+name)
		return func() { order = append(order, "release "+name) }, true
	}
	var logged []string
	l.LogReconcile = func(m session.Meta, reason string, err error) {
		logged = append(logged, m.Name+" "+reason+" "+err.Error())
	}
	after := 0
	l.AfterReconcile = func(reason string) {
		if reason != "boot" {
			t.Errorf("AfterReconcile reason %q", reason)
		}
		after++
	}
	l.Reconcile("boot")

	var resumed []string
	for i, o := range order {
		if len(o) > 7 && o[:7] == "resume " {
			name := o[7:]
			resumed = append(resumed, name)
			if i == 0 || order[i-1] != "claim "+name || i+1 >= len(order) || order[i+1] != "release "+name {
				t.Errorf("resume of %s not inside its claim: %v", name, order)
			}
		}
	}
	slices.Sort(resumed)
	if want := []string{"fails", "plain", "stopped-held"}; !slices.Equal(resumed, want) {
		t.Errorf("resumed %v, want %v", resumed, want)
	}
	if len(logged) != 1 || logged[0] != "fails boot boom" {
		t.Errorf("logged %v, want the one failure", logged)
	}
	if after != 1 {
		t.Errorf("AfterReconcile ran %d times", after)
	}
}

// A reconcile that read the list before a stopped-only archive shelved the session must not
// resume it: the meta is judged again inside the session's lifecycle gate (#5354).
func TestReconcileSkipsASessionShelvedWhileItWaitedForTheGate(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	l, _ := newLife[*fakeHandle](t)
	session.WriteMeta(session.Meta{Name: "shelf1", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged})
	var resumed []string
	var mu sync.Mutex
	l.Resume = func(m session.Meta) error {
		mu.Lock()
		resumed = append(resumed, m.Name)
		mu.Unlock()
		return nil
	}

	// The first judgement is made on the list read before the mark; the signal says it passed.
	passed := make(chan struct{}, 2)
	l.SkipReconcile = func(session.Meta) bool { passed <- struct{}{}; return false }

	x, err := lifegate.Lock(context.Background(), "shelf1") // the archive's decision
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { l.Reconcile("daemon death"); close(done) }()
	<-passed // judged on the stale meta; now it waits behind the hold
	m, _ := session.ReadMeta("shelf1")
	m.Archived = true
	session.WriteMeta(m)
	x.Unlock()
	<-done
	if len(resumed) != 0 {
		t.Fatalf("resumed %v after the session was shelved", resumed)
	}
}

// The reconcile holds the gate shared through Resume, so an exclusive taker (a stopped-only
// archive) cannot decide "not running" while the runtime is coming up.
func TestReconcileHoldsTheGateThroughResume(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	l, _ := newLife[*fakeHandle](t)
	session.WriteMeta(session.Meta{Name: "boot1", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged})
	entered, finish := make(chan struct{}), make(chan struct{})
	l.Resume = func(session.Meta) error {
		close(entered)
		<-finish
		return nil
	}
	done := make(chan struct{})
	go func() { l.Reconcile("agent boot"); close(done) }()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if x, err := lifegate.Lock(ctx, "boot1"); err == nil {
		x.Unlock()
		t.Fatal("the gate was free while Resume ran")
	}
	close(finish)
	<-done
	x, err := lifegate.Lock(context.Background(), "boot1")
	if err != nil {
		t.Fatalf("the gate was not released after Resume: %v", err)
	}
	x.Unlock()
}

// Resume runs while the session's folder is reserved, and the reservation is given back whatever
// comes of it; a session whose folder is being deleted is left stopped, unclaimed, with its
// lifecycle gate free, and does not keep the others from being resumed.
func TestReconcileReservesTheFolderAroundResume(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	l, _ := newLife[*fakeHandle](t)
	for _, name := range []string{"deleting", "fails", "plain", "unclaimed"} {
		session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged})
	}
	events := map[string][]string{}
	log := func(name, e string) { events[name] = append(events[name], e) }
	prev := ReserveLaunch
	t.Cleanup(func() { ReserveLaunch = prev })
	ReserveLaunch = func(m session.Meta) (func(), error) {
		if m.Name == "deleting" {
			log(m.Name, "refused")
			return nil, errors.New("being deleted")
		}
		log(m.Name, "reserve")
		return func() { log(m.Name, "release") }, nil
	}
	l.Claim = func(name string) (func(), bool) {
		log(name, "claim")
		return func() {}, name != "unclaimed"
	}
	l.Resume = func(m session.Meta) error {
		log(m.Name, "resume")
		if m.Name == "fails" {
			return errors.New("boom")
		}
		return nil
	}
	l.Reconcile("daemon death")
	for name, want := range map[string][]string{
		"deleting":  {"refused"},
		"fails":     {"reserve", "claim", "resume", "release"},
		"plain":     {"reserve", "claim", "resume", "release"},
		"unclaimed": {"reserve", "claim", "release"},
	} {
		if !slices.Equal(events[name], want) {
			t.Errorf("%s: %v, want %v", name, events[name], want)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		x, err := lifegate.Lock(ctx, name)
		cancel()
		if err != nil {
			t.Fatalf("%s: the lifecycle gate was not released: %v", name, err)
		}
		x.Unlock()
	}
}

// Reconcile records the process it started, after Resume returned, and only for a thread that was
// not up: one that already runs keeps the root it entered (Meta.LaunchRoot).
func TestReconcileRecordsTheProcessItStarted(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	l, _ := newLife[*fakeHandle](t)
	for _, name := range []string{"down", "dead", "up", "fails"} {
		session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged})
	}
	l.GetOrAdd("up", func() *fakeHandle { return &fakeHandle{alive: true} })
	l.GetOrAdd("dead", func() *fakeHandle { return &fakeHandle{} }) // registered until Drop, though its thread died
	var events []string
	prev := RecordProcessStarted
	t.Cleanup(func() { RecordProcessStarted = prev })
	RecordProcessStarted = func(m session.Meta) { events = append(events, "record "+m.Name) }
	l.Resume = func(m session.Meta) error {
		events = append(events, "resume "+m.Name)
		if m.Name == "fails" {
			return errors.New("boom")
		}
		return nil
	}
	l.Reconcile("daemon death")
	slices.Sort(events)
	want := []string{"record dead", "record down", "resume dead", "resume down", "resume fails", "resume up"}
	if !slices.Equal(events, want) {
		t.Errorf("events = %v, want %v", events, want)
	}
}
