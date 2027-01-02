package opencode

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/sendmarktest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// markServe is a serve whose turns end at once. It keeps the prompts and the requests in order.
type markServe struct {
	mu      sync.Mutex
	prompts []string
	reqs    []string
	// onModel, when set, runs once while the model is being set.
	onModel func()
}

func newMarkServe(t *testing.T) (*markServe, *threadHandle) {
	t.Helper()
	was := v2PollEvery
	v2PollEvery = time.Millisecond
	s := &markServe{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.reqs = append(s.reqs, r.Method+" "+r.URL.Path)
		var hook func()
		switch {
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			var body struct{ Text string }
			_ = json.Unmarshal(b, &body)
			s.prompts = append(s.prompts, body.Text)
		case strings.HasSuffix(r.URL.Path, "/model"):
			hook, s.onModel = s.onModel, nil
		}
		s.mu.Unlock()
		if hook != nil {
			hook()
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			_, _ = w.Write([]byte(`{"data":{"id":"msg_5"}}`))
		case strings.HasSuffix(r.URL.Path, "/message"):
			_, _ = w.Write([]byte(`{"data":[{"id":"msg_9","type":"idle","outcome":"succeeded"}]}`))
		default:
			_, _ = w.Write([]byte(`{"data":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { v2PollEvery = was })
	h := newTestHandle(t, srv)
	h.settings = agents.ThreadSettings{Model: "prov/mod"}
	return s, h
}

func (s *markServe) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prompts...)
}

var markRuns int

func TestSendMark(t *testing.T) {
	sendmarktest.Run(t, func(t *testing.T) sendmarktest.Runtime {
		s, h := newMarkServe(t)
		markRuns++
		h.name = "oc-mark-" + string(rune('a'+markRuns%26))
		registerTestHandle(t, h)
		var mu sync.Mutex
		var atWrite func()
		h.beforeSend = func() {
			mu.Lock()
			fn := atWrite
			atWrite = nil
			mu.Unlock()
			if fn != nil {
				fn()
			}
		}
		return sendmarktest.Runtime{
			Handle:  h,
			Name:    h.name,
			AtWrite: func(fn func()) { mu.Lock(); atWrite = fn; mu.Unlock() },
			Sent:    s.sent,
			Idle: func() bool {
				h.mu.Lock()
				defer h.mu.Unlock()
				return !h.pumping && !h.running
			},
			Queued: func() (int, int) {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.tq().Len(), len(h.tq().Discards())
			},
			Detach: func() { DropHandle(h.name) },
			Abort:  h.Abort,
			Discard: func() {
				if _, err := h.Interrupt(agents.InterruptOpts{DiscardQueue: true}); err != nil {
					t.Error(err)
				}
			},
			State: func() agents.TurnState {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.state
			},
		}
	})
}

// A draft that lapses while serve takes the settings is judged by the commit: nothing goes back
// and forth, and the prompt is never sent.
func TestADraftThatLapsesWhileTheSettingsAreSetIsNotSent(t *testing.T) {
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	var mu sync.Mutex
	lapsed := false
	agents.DraftHolds = func(string, string) bool { mu.Lock(); defer mu.Unlock(); return !lapsed }
	s, h := newMarkServe(t)
	s.onModel = func() {
		mu.Lock()
		lapsed = true
		mu.Unlock()
		sendgen.Basis()()
	}
	if err := h.Send(agents.TurnInput{Prompt: "drafted", ClientMessageID: "d1", Origin: agents.Origin{Kind: agents.OriginMember},
		Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}); err != nil {
		t.Fatal(err)
	}
	waitPumpIdle(t, h)
	if got := s.sent(); len(got) != 0 || h.tq().Len() != 0 {
		t.Fatalf("sent %q, %d queued", got, h.tq().Len())
	}
}

func markedInput() agents.TurnInput {
	return agents.TurnInput{Prompt: "drafted", ClientMessageID: "d1", Origin: agents.Origin{Kind: agents.OriginMember},
		Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}
}

// Stopping an input while its settings go out asks serve to stop nothing.
func TestStoppingDuringTheSettingsAbortsNothing(t *testing.T) {
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	agents.DraftHolds = func(string, string) bool { return true }
	s, h := newMarkServe(t)
	s.onModel = func() {
		if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
			t.Error(err)
		}
	}
	if err := h.Send(markedInput()); err != nil {
		t.Fatal(err)
	}
	waitPumpIdle(t, h)
	if got := s.sent(); len(got) != 0 {
		t.Fatalf("sent %q", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reqs {
		if strings.HasSuffix(r, "/interrupt") || strings.HasSuffix(r, "/abort") {
			t.Fatalf("serve was asked to stop: %q", s.reqs)
		}
	}
}

// The subscription to serve's events is made before the last look, so waiting for it is not a
// window.
func TestADraftThatLapsesWhileTheEventsAreWatchedIsNotSent(t *testing.T) {
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	var lapsed atomic.Bool
	agents.DraftHolds = func(string, string) bool { return !lapsed.Load() }
	s, h := newMarkServe(t)
	var once sync.Once
	held := make(chan struct{})
	s.onModel = func() { once.Do(func() { v2Watches.mu.Lock(); close(held) }) }
	if err := h.Send(markedInput()); err != nil {
		t.Fatal(err)
	}
	<-held
	time.Sleep(100 * time.Millisecond) // into the watch's lock
	lapsed.Store(true)
	sendgen.Basis()()
	v2Watches.mu.Unlock()
	waitPumpIdle(t, h)
	if got := s.sent(); len(got) != 0 {
		t.Fatalf("sent %q", got)
	}
}

// After the last look, the POST waits for no lock of this process: the password is decided.
func TestThePromptDoesNotLookThePasswordUpAgain(t *testing.T) {
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	agents.DraftHolds = func(string, string) bool { return true }
	s, h := newMarkServe(t)
	held := make(chan struct{})
	h.beforeSend = func() { routeServes.mu.Lock(); close(held) }
	if err := h.Send(markedInput()); err != nil {
		t.Fatal(err)
	}
	<-held
	arrived := false
	for end := time.Now().Add(5 * time.Second); !arrived && time.Now().Before(end); time.Sleep(time.Millisecond) {
		arrived = len(s.sent()) == 1
	}
	routeServes.mu.Unlock()
	waitPumpIdle(t, h)
	if !arrived {
		t.Fatal("the POST waited for the daemon table's lock")
	}
}

// With serve quiet the input is taken back without asking serve to stop anything, and nothing is
// asked of serve between the quiet check and the settings.
func TestNothingIsAskedOfServeBetweenTheQuietCheckAndTheSettings(t *testing.T) {
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	agents.DraftHolds = func(string, string) bool { return true }
	s, h := newMarkServe(t)
	if err := h.Send(markedInput()); err != nil {
		t.Fatal(err)
	}
	waitPumpIdle(t, h)
	s.mu.Lock()
	defer s.mu.Unlock()
	polls := 0
	for _, r := range s.reqs {
		if strings.HasSuffix(r, "/model") {
			break
		}
		if strings.HasSuffix(r, "/active") {
			polls++
		}
	}
	if polls != 1 {
		t.Fatalf("%d status calls before the settings: %q", polls, s.reqs)
	}
}

// The password decided ahead goes to the host:port it was looked up for, and no redirect carries
// it to another.
func TestADecidedPasswordDoesNotFollowARedirect(t *testing.T) {
	const addr = "http://127.0.0.1:1"
	routeServes.mu.Lock()
	was := routeServes.byName["redirect-test"]
	routeServes.byName["redirect-test"] = &routeServe{addr: addr, password: "pw-of-the-first"}
	routeServes.mu.Unlock()
	t.Cleanup(func() {
		routeServes.mu.Lock()
		defer routeServes.mu.Unlock()
		if was == nil {
			delete(routeServes.byName, "redirect-test")
		} else {
			routeServes.byName["redirect-test"] = was
		}
	})
	seen := map[string]string{}
	client := &http.Client{Transport: authTransport{base: roundTrip(func(r *http.Request) (*http.Response, error) {
		seen[r.URL.Host] = r.Header.Get("Authorization")
		res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}
		if r.URL.Host == "127.0.0.1:1" {
			res.StatusCode = http.StatusTemporaryRedirect
			res.Header.Set("Location", "http://127.0.0.1:2/next")
		}
		return res, nil
	})}}
	req, err := http.NewRequest(http.MethodPost, addr+"/prompt", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(decideAuth(req))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if seen["127.0.0.1:1"] == "" || seen["127.0.0.1:2"] != "" {
		t.Fatalf("Authorization by host = %q", seen)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
