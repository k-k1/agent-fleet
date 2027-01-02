package opencode

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
