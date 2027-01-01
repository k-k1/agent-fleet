package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// assistantWakeFixture is a stopped workspace that may be started at 08:00 UTC of 2027-01-02, with an
// Agent that records what it is told.
type assistantWakeFixture struct {
	*wakeRetryFixture
	mu    sync.Mutex
	told  []string
	voice string
	run   int // the status of /assistant/summary-run
}

func newAssistantWakeFixture(t *testing.T) *assistantWakeFixture {
	t.Helper()
	f := &assistantWakeFixture{run: http.StatusOK, voice: `{"off":false,"shown":1,"hour":8,"zone":"UTC","canStart":true}`}
	f.wakeRetryFixture = newWakeRetryFixture(t, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/sessions":
			_, _ = io.WriteString(w, `{"sessions":[]}`)
		case "/assistant/summary-run":
			f.told = append(f.told, string(body))
			w.WriteHeader(f.run)
			_, _ = io.WriteString(w, `{"accepted":true,"hour":8,"zone":"UTC"}`)
		case "/assistant/voice":
			if r.Method == http.MethodPost {
				f.told = append(f.told, "voice "+string(body))
			}
			_, _ = io.WriteString(w, f.voice)
		default:
			http.NotFound(w, r)
		}
	})
	if err := f.st.SetTenantLimits(t.Context(), f.ws.TenantID, `{}`); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *assistantWakeFixture) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.told...)
}

var assistantSlot = time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)

func (f *assistantWakeFixture) book() {
	f.t.Helper()
	ok, err := f.st.SaveAssistantWake(f.t.Context(), store.AssistantWake{MembershipID: f.ws.MembershipID, Wake: true, Hour: 8, Zone: "UTC",
		Version: 1, NextRun: assistantSlot.Format(time.RFC3339), NextDay: "2027-01-02"}, 0)
	if err != nil || !ok {
		f.t.Fatalf("book: %v, %v", ok, err)
	}
}

func (f *assistantWakeFixture) row() store.AssistantWake {
	f.t.Helper()
	w, _, err := f.st.AssistantWakeOf(f.t.Context(), f.ws.MembershipID)
	if err != nil {
		f.t.Fatal(err)
	}
	return w
}

// replica is the due starts as one Control Plane read them at now, to run later.
func (f *assistantWakeFixture) replica(now time.Time) func() {
	mgr := &manager{store: f.st, rtFactory: f.mgr.rtFactory, conns: newConnRegistry(), rts: map[string]cachedRT{}}
	firer := schedsrv.NewWakeFirer(newScheduleCP(mgr), time.Nanosecond, time.Second)
	f.t.Cleanup(firer.WaitReleases)
	due := firer.AssistantWakes(f.t.Context(), now)
	return func() {
		for _, run := range due {
			run(context.Background())
		}
	}
}

// Two replicas that read the same booking start and tell the Agent once, and one that reads again after
// a restart finds the date taken.
func TestAssistantWakeStartsOnceForADate(t *testing.T) {
	f := newAssistantWakeFixture(t)
	f.book()
	now := assistantSlot.Add(time.Minute)
	first, second := f.replica(now), f.replica(now)
	first()
	// The workspace is stopped again: the second must not find it running and stay away for that.
	f.rt.running.Store(false)
	second()
	f.replica(now)()
	if n, told := f.rt.starts.Load(), f.sent(); n != 1 || len(told) != 1 || told[0] != `{"date":"2027-01-02","version":1}` {
		t.Errorf("starts = %d, told = %v", n, told)
	}
	if w := f.row(); w.LastDay != "2027-01-02" || w.NextDay != "2027-01-03" || w.NextRun != "2027-01-03T08:00:00Z" {
		t.Errorf("row = %+v", w)
	}
}

// The tick runs them.
func TestAssistantWakeRunsOnTheTick(t *testing.T) {
	f := newAssistantWakeFixture(t)
	f.book()
	firer := schedsrv.NewWakeFirer(newScheduleCP(f.mgr), time.Nanosecond, time.Second)
	t.Cleanup(firer.WaitReleases)
	schedsrv.New(f.st, firer, time.Minute).WithAssistantWake(firer.AssistantWakes).TickAt(t.Context(), assistantSlot)
	deadline := time.Now().Add(10 * time.Second)
	for len(f.sent()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(f.sent()) != 1 {
		t.Errorf("told = %v", f.sent())
	}
}

// What changed between reading the booking and starting stops the start.
func TestAssistantWakeChecksTheBookingBeforeTheStart(t *testing.T) {
	for name, change := range map[string]func(*store.AssistantWake){
		"paused":    func(w *store.AssistantWake) { w.Paused = true },
		"withdrawn": func(w *store.AssistantWake) { w.Wake = false },
		"moved":     func(w *store.AssistantWake) { w.Hour, w.NextRun = 9, "2027-01-02T09:00:00Z" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newAssistantWakeFixture(t)
			f.book()
			run := f.replica(assistantSlot)
			w := f.row()
			change(&w)
			w.Version = 2
			if ok, err := f.st.SaveAssistantWake(t.Context(), w, 1); err != nil || !ok {
				t.Fatal(ok, err)
			}
			run()
			if f.rt.starts.Load() != 0 || len(f.sent()) != 0 {
				t.Errorf("starts = %d, told = %v", f.rt.starts.Load(), f.sent())
			}
		})
	}
}

// A change that lands after the date was taken is still seen under the start.
func TestAssistantWakeChecksTheVersionUnderTheStart(t *testing.T) {
	f := newAssistantWakeFixture(t)
	f.book()
	firer := schedsrv.NewWakeFirer(newScheduleCP(f.mgr), time.Nanosecond, time.Second)
	t.Cleanup(firer.WaitReleases)
	due := firer.AssistantWakes(t.Context(), assistantSlot)
	st := &pauseAfterTake{Store: f.st, t: t}
	f.mgr.store = st
	for _, run := range due {
		run(t.Context())
	}
	if f.rt.starts.Load() != 0 || !st.paused {
		t.Errorf("starts = %d, paused %v", f.rt.starts.Load(), st.paused)
	}
}

type pauseAfterTake struct {
	store.Store
	t      *testing.T
	paused bool
}

func (s *pauseAfterTake) TakeAssistantWake(ctx context.Context, w store.AssistantWake, nextRun, nextDay string) (bool, error) {
	ok, err := s.Store.TakeAssistantWake(ctx, w, nextRun, nextDay)
	x := w
	x.Paused, x.Version = true, w.Version+1
	x.NextRun, x.NextDay = nextRun, nextDay
	s.paused, err = s.Store.SaveAssistantWake(ctx, x, w.Version)
	if err != nil {
		s.t.Fatal(err)
	}
	return ok, err
}

func TestAssistantWakeMissedOrRunning(t *testing.T) {
	t.Run("missed", func(t *testing.T) {
		f := newAssistantWakeFixture(t)
		f.book()
		f.replica(assistantSlot.Add(time.Hour))()
		if w := f.row(); f.rt.starts.Load() != 0 || len(f.sent()) != 0 || w.LastDay != "2027-01-02" || w.NextDay != "2027-01-03" {
			t.Errorf("starts = %d, row = %+v", f.rt.starts.Load(), w)
		}
	})
	t.Run("running", func(t *testing.T) {
		f := newAssistantWakeFixture(t)
		f.book()
		f.rt.running.Store(true)
		f.replica(assistantSlot)()
		if f.rt.starts.Load() != 0 || len(f.sent()) != 0 {
			t.Errorf("starts = %d, told = %v", f.rt.starts.Load(), f.sent())
		}
	})
}

// An Agent from before this is not started for it again.
func TestAssistantWakeOlderAgent(t *testing.T) {
	f := newAssistantWakeFixture(t)
	f.run = http.StatusNotFound
	f.book()
	f.replica(assistantSlot)()
	if w := f.row(); w.Wake || w.Version != 2 {
		t.Errorf("row = %+v", w)
	}
}

func TestAssistantSwitches(t *testing.T) {
	f := newAssistantWakeFixture(t)
	available := true
	s := schedsrv.AssistantSwitches{Store: f.st, Available: func() bool { return available }, Client: agentHTTPClient,
		Now: func() time.Time { return time.Date(2027, 1, 2, 6, 0, 0, 0, time.UTC) }}
	mv := store.MembershipView{MembershipID: f.ws.MembershipID}
	agent := schedsrv.AssistantAgent{RT: f.rt, Sign: func([]byte) (string, string) { return "X-Test-Mark", "m" }}
	call := func(h func(http.ResponseWriter, *http.Request, store.MembershipView, schedsrv.AssistantAgent), body string) (int, string) {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), mv, agent)
		return w.Code, w.Body.String()
	}
	internal := func() string {
		w := httptest.NewRecorder()
		s.Internal(w, httptest.NewRequest(http.MethodGet, "/", nil), mv.MembershipID)
		return strings.TrimSpace(w.Body.String())
	}
	refused := func(body, code string) {
		t.Helper()
		if status, got := call(s.Set, body); status != http.StatusConflict || !strings.Contains(got, code) {
			t.Errorf("%s = %d %s, want %s", body, status, got, code)
		}
	}

	refused(`{"wake":true}`, "assistant_wake_workspace") // stopped, and nothing known of it
	refused(`{"paused":true}`, "assistant_wake_not_held")
	f.rt.running.Store(true)
	available = false
	refused(`{"wake":true}`, "assistant_wake_unavailable")
	available = true
	f.voice = `{"off":false,"shown":1,"hour":8}`
	refused(`{"wake":true}`, "assistant_wake_unsupported")
	f.voice = `{"off":false,"shown":0,"hour":8,"zone":"UTC","canStart":true}`
	refused(`{"wake":true}`, "assistant_wake_not_told")
	if got := internal(); got != `{"held":false,"version":0,"wake":false,"paused":false}` {
		t.Errorf("internal = %s", got)
	}

	f.voice = `{"off":false,"shown":1,"hour":8,"zone":"UTC","canStart":true}`
	if status, got := call(s.Set, `{"wake":true}`); status != http.StatusOK {
		t.Fatalf("allow = %d %s", status, got)
	}
	if w := f.row(); !w.Wake || w.NextRun != "2027-01-02T08:00:00Z" {
		t.Errorf("row = %+v", w)
	}

	// Paused and resumed while stopped, without the Agent.
	f.rt.running.Store(false)
	call(s.Set, `{"paused":true}`)
	if got := internal(); got != `{"held":true,"version":2,"wake":true,"paused":true}` {
		t.Errorf("internal = %s", got)
	}
	call(s.Set, `{"paused":false}`)
	call(s.Set, `{"wake":false}`)
	call(s.Set, `{"wake":true}`) // once known, allowed while stopped too
	if w := f.row(); !w.Wake || w.Paused || w.Version != 5 || len(f.sent()) != 0 {
		t.Errorf("row = %+v, told = %v", w, f.sent())
	}

	// The running workspace's own settings are recorded on the way, and only what was named.
	if status, _ := call(s.Voice, `{"hour":10}`); status != http.StatusConflict {
		t.Errorf("stopped voice = %d", status)
	}
	f.rt.running.Store(true)
	f.voice = `{"off":true,"hour":10,"zone":"UTC"}`
	call(s.Voice, `{"hour":10}`)
	if w := f.row(); w.Hour != 10 || w.Paused || w.NextRun != "2027-01-02T10:00:00Z" {
		t.Errorf("row = %+v", w)
	}
	call(s.Voice, `{"off":true}`)
	if w := f.row(); !w.Paused {
		t.Errorf("row = %+v", w)
	}
	// A pause in the running workspace reaches the Agent at once.
	call(s.Set, `{"paused":false}`)
	if told := f.sent(); told[len(told)-1] != `voice {"off":false}` {
		t.Errorf("told = %v", told)
	}
}
