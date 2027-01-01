package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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
	reply string
	onRun func()
	// voiceStatus of /assistant/voice, 0 for 200.
	voiceStatus int
}

func newAssistantWakeFixture(t *testing.T) *assistantWakeFixture {
	t.Helper()
	f := &assistantWakeFixture{run: http.StatusOK, reply: `{"accepted":true,"zone":"UTC"}`, voice: `{"off":false,"shown":1,"hour":8,"zone":"UTC","canStart":true}`}
	f.wakeRetryFixture = newWakeRetryFixture(t, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/sessions":
			_, _ = io.WriteString(w, `{"sessions":[]}`)
		case "/assistant/summary-run":
			f.told = append(f.told, string(body))
			if f.onRun != nil {
				f.onRun()
			}
			w.WriteHeader(f.run)
			_, _ = io.WriteString(w, f.reply)
		case "/assistant/voice":
			if r.Method == http.MethodPost {
				f.told = append(f.told, "voice "+string(body))
			}
			if f.voiceStatus != 0 {
				w.WriteHeader(f.voiceStatus)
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
	// The clock goes on from now.
	made := time.Now()
	firer.Clock = func() time.Time { return now.Add(time.Since(made)) }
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
	firer.Clock = func() time.Time { return assistantSlot }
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

// The start is decided immediately before the runtime starts: what lands while it is being prepared, and
// an hour that passes meanwhile, both stop it.
func TestAssistantWakeIsDecidedAtTheStart(t *testing.T) {
	for name, change := range map[string]func(*store.AssistantWake){
		"paused":    func(w *store.AssistantWake) { w.Paused = true },
		"withdrawn": func(w *store.AssistantWake) { w.Wake = false },
	} {
		t.Run(name, func(t *testing.T) {
			f := newAssistantWakeFixture(t)
			f.book()
			calls := 0
			// The state is read inside the start, after its lease was taken.
			f.rt.onState = func() {
				if calls++; calls != 2 {
					return
				}
				w := f.row()
				change(&w)
				w.Version = 2
				if ok, err := f.st.SaveAssistantWake(t.Context(), w, 1); err != nil || !ok {
					t.Error(ok, err)
				}
			}
			f.replica(assistantSlot)()
			if f.rt.starts.Load() != 0 || len(f.sent()) != 0 {
				t.Errorf("starts = %d, told = %v", f.rt.starts.Load(), f.sent())
			}
		})
	}
	t.Run("too late", func(t *testing.T) {
		f := newAssistantWakeFixture(t)
		f.book()
		f.rt.onState = func() { time.Sleep(100 * time.Millisecond) }
		f.replica(assistantSlot.Add(time.Hour - 50*time.Millisecond))()
		if f.rt.starts.Load() != 0 {
			t.Errorf("starts = %d", f.rt.starts.Load())
		}
	})
	t.Run("recorded", func(t *testing.T) {
		f := newAssistantWakeFixture(t)
		f.book()
		f.replica(assistantSlot)()
		if w := f.row(); f.rt.starts.Load() != 1 || w.LastDay != "2027-01-02" {
			t.Errorf("starts = %d, row = %+v", f.rt.starts.Load(), w)
		}
	})
}

// An answer that arrives after the member changed something says nothing about what stands now.
func TestAssistantWakeIgnoresALateAnswer(t *testing.T) {
	for name, status := range map[string]int{"reply": http.StatusOK, "older agent": http.StatusNotFound} {
		t.Run(name, func(t *testing.T) {
			f := newAssistantWakeFixture(t)
			f.run = status
			f.reply = `{"accepted":true,"zone":"Asia/Tokyo"}`
			f.onRun = func() {
				w := f.row()
				w.Hour, w.Version = 9, 2
				if ok, err := f.st.SaveAssistantWake(t.Context(), w, 1); err != nil || !ok {
					t.Error(ok, err)
				}
			}
			f.book()
			f.replica(assistantSlot)()
			if w := f.row(); !w.Wake || w.Zone != "UTC" || w.Hour != 9 || w.Version != 2 {
				t.Errorf("row = %+v", w)
			}
		})
	}
}

// A change of the member's time zone in the Console books the start anew, from the preferences the edit
// answers.
func TestAssistantWakeFollowsTheTimeZone(t *testing.T) {
	status := atomic.Int32{}
	status.Store(http.StatusOK)
	proxy, res, _, cleanup := newFSProxyTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/env/ui-prefs/edit" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, `{"theme":"dark","timeZone":"auto","browserTimeZone":"Asia/Tokyo"}`)
	}))
	defer cleanup()
	proxy.mgr.devUser = "fs"
	proxy.mgr.rtFactory, proxy.mgr.rts = wakeRetryFactory{res.ws.ID: res.rt}, map[string]cachedRT{}
	mux := http.NewServeMux()
	registerAssistantFactRoutes(mux, config{mgr: proxy.mgr}, sessionHandoffAPI{})
	st := proxy.mgr.store
	mid := res.mv.MembershipID
	ok, err := st.SaveAssistantWake(t.Context(), store.AssistantWake{MembershipID: mid, Wake: true, Hour: 8, Zone: "UTC", Version: 1}, 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	for _, c := range []struct {
		name, body, want string
		status           int
	}{
		{"another preference", `{"changes":[{"path":["theme"],"value":"dark"}]}`, "UTC", http.StatusOK},
		{"a refused edit", `{"changes":[{"path":["timeZone"],"value":"auto"}]}`, "UTC", http.StatusConflict},
		{"the zone", `{"changes":[{"path":["timeZone"],"value":"auto"}]}`, "Asia/Tokyo", http.StatusOK},
	} {
		status.Store(int32(c.status))
		r := httptest.NewRequest(http.MethodPost, "/api/env/ui-prefs/edit", strings.NewReader(c.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(memberOriginConsoleHeader, "1")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		row, _, err := st.AssistantWakeOf(t.Context(), mid)
		if err != nil || w.Code != c.status || row.Zone != c.want || !strings.Contains(w.Body.String(), "browserTimeZone") {
			t.Errorf("%s: %d %s, zone %q, %v", c.name, w.Code, w.Body, row.Zone, err)
		}
	}
}

// failingWake refuses every change of the switches.
type failingWake struct{ store.Store }

func (failingWake) SaveAssistantWake(context.Context, store.AssistantWake, int64) (bool, error) {
	return false, errors.New("the database is down")
}

// A change the Control Plane cannot record does not reach the Agent, and one the Agent does not take
// stands here: neither leaves a start that the member stopped.
func TestAssistantSwitchesFailingHalfWay(t *testing.T) {
	for name, broken := range map[string]string{"record": "record", "agent": "agent"} {
		t.Run(name, func(t *testing.T) {
			f := newAssistantWakeFixture(t)
			f.book()
			f.rt.running.Store(true)
			s := schedsrv.AssistantSwitches{Store: f.st, Available: func() bool { return true }, Client: agentHTTPClient, Now: time.Now}
			if broken == "record" {
				s.Store = failingWake{f.st}
			} else {
				f.voiceStatus = http.StatusInternalServerError
			}
			w := httptest.NewRecorder()
			s.Voice(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"off":true}`)),
				store.MembershipView{MembershipID: f.ws.MembershipID},
				schedsrv.AssistantAgent{RT: f.rt, Sign: func([]byte) (string, string) { return "X-Test-Mark", "m" }})
			if w.Code != http.StatusInternalServerError {
				t.Errorf("status = %d", w.Code)
			}
			if broken == "record" {
				if told := f.sent(); len(told) != 0 {
					t.Errorf("told = %v", told)
				}
				return
			}
			f.rt.running.Store(false)
			f.replica(assistantSlot)()
			if f.rt.starts.Load() != 0 {
				t.Errorf("started a paused workspace: %+v", f.row())
			}
		})
	}
}

func TestAssistantWakeMissedOrRunning(t *testing.T) {
	t.Run("missed", func(t *testing.T) {
		f := newAssistantWakeFixture(t)
		f.book()
		f.replica(assistantSlot.Add(time.Hour))()
		if w := f.row(); f.rt.starts.Load() != 0 || len(f.sent()) != 0 || w.LastDay != "" || w.NextDay != "2027-01-03" {
			t.Errorf("starts = %d, row = %+v", f.rt.starts.Load(), w)
		}
	})
	// A running workspace is not started, and is told: one that an earlier summary started writes what it
	// is booked for alone.
	t.Run("running", func(t *testing.T) {
		f := newAssistantWakeFixture(t)
		f.book()
		f.rt.running.Store(true)
		f.replica(assistantSlot)()
		f.replica(assistantSlot)()
		if told := f.sent(); f.rt.starts.Load() != 0 || len(told) != 1 || f.row().LastDay != "2027-01-02" {
			t.Errorf("starts = %d, told = %v", f.rt.starts.Load(), told)
		}
	})
}

// The clock is read where the start is committed: what the tick did before does not count.
func TestAssistantWakeIsJudgedByTheClockAtTheCommit(t *testing.T) {
	f := newAssistantWakeFixture(t)
	f.book()
	firer := schedsrv.NewWakeFirer(newScheduleCP(f.mgr), time.Nanosecond, time.Second)
	t.Cleanup(firer.WaitReleases)
	// The tick's time is within the hour, and the hour has passed once its work reaches the start.
	firer.Clock = func() time.Time { return assistantSlot.Add(time.Hour) }
	for _, run := range firer.AssistantWakes(t.Context(), assistantSlot.Add(59*time.Minute+59*time.Second)) {
		run(t.Context())
	}
	if f.rt.starts.Load() != 0 || f.row().LastDay != "" {
		t.Errorf("starts = %d, row = %+v", f.rt.starts.Load(), f.row())
	}
}

// The zone is written by a write that carries it, under a new version: a booking read before is void and
// takes no date. A write that arrives out of order leaves the older zone, which the Agent is told with the
// switches, and the next write puts right.
func TestAssistantWakeZoneIsWrittenByWhatCarriesIt(t *testing.T) {
	f := newAssistantWakeFixture(t)
	f.book()
	s := schedsrv.AssistantSwitches{Store: f.st, Client: agentHTTPClient, Now: func() time.Time { return assistantSlot.Add(-time.Hour) }}
	mid := f.ws.MembershipID
	run := f.replica(assistantSlot)
	s.SetZone(t.Context(), mid, "Europe/London") // the same instant, and another zone
	run()
	if w := f.row(); f.rt.starts.Load() != 0 || w.LastDay != "" || w.Version != 2 || w.Zone != "Europe/London" {
		t.Fatalf("starts = %d, row = %+v", f.rt.starts.Load(), w)
	}
	s.SetZone(t.Context(), mid, "Asia/Tokyo")
	s.SetZone(t.Context(), mid, "Nowhere/City")
	s.SetZone(t.Context(), mid, "")
	w := httptest.NewRecorder()
	s.Internal(w, httptest.NewRequest(http.MethodGet, "/", nil), mid)
	if row := f.row(); row.Zone != "Asia/Tokyo" || row.Version != 3 || !strings.Contains(w.Body.String(), `"version":3,`) || !strings.Contains(w.Body.String(), `"zone":"Asia/Tokyo"`) {
		t.Errorf("row = %+v, switches %s", row, w.Body)
	}
}

func TestZoneOfPrefs(t *testing.T) {
	for prefs, want := range map[string]string{
		`{"timeZone":"Asia/Tokyo","browserTimeZone":"UTC"}`: "Asia/Tokyo",
		`{"timeZone":"auto","browserTimeZone":"UTC"}`:       "UTC",
		`{"timeZone":"Nowhere","browserTimeZone":"UTC"}`:    "UTC",
		`{"theme":"dark"}`: "",
		`[`:                "",
	} {
		if got := schedsrv.ZoneOfPrefs([]byte(prefs)); got != want {
			t.Errorf("%s = %q, want %q", prefs, got, want)
		}
	}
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
	if got := internal(); got != `{"held":false,"version":0,"wake":false,"paused":false,"hour":0,"zone":""}` {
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
	if got := internal(); got != `{"held":true,"version":2,"wake":true,"paused":true,"hour":8,"zone":"UTC"}` {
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
	call(s.Voice, `{"hour":10}`)
	if w := f.row(); w.Hour != 10 || w.Paused || w.NextRun != "2027-01-02T10:00:00Z" {
		t.Errorf("row = %+v", w)
	}
	f.voice = `{"zone":"Asia/Tokyo"}`
	call(s.Voice, `{"off":true}`)
	if w := f.row(); !w.Paused || w.Zone != "Asia/Tokyo" {
		t.Errorf("row = %+v", w)
	}
	if told := f.sent(); len(told) != 2 || told[1] != `voice {"off":true}` {
		t.Errorf("told = %v", told)
	}
	if status, _ := call(s.Voice, `{"hour":99}`); status != http.StatusBadRequest {
		t.Errorf("hour 99 = %d", status)
	}
}
