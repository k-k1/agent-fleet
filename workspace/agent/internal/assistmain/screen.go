package assistmain

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

// NoticeKind is the notification of a message during the day.
const NoticeKind = "assistant-message"

const (
	// screenFor is how long a report holds. The Console repeats it well within that.
	screenFor  = 90 * time.Second
	maxScreens = 64
)

// screen is what the Consoles of the member show. It is a hint: a caller that lies silences a message
// about a session, whose fact still stands in "To do".
type screen struct {
	now  func() time.Time
	mu   sync.Mutex
	seen map[string]time.Time
}

var screens = &screen{now: time.Now, seen: map[string]time.Time{}}

func (s *screen) put(names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for n, at := range s.seen {
		if now.Sub(at) > screenFor {
			delete(s.seen, n)
		}
	}
	for _, n := range names {
		if len(s.seen) < maxScreens*4 {
			s.seen[n] = now
		}
	}
}

func (s *screen) shows(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.seen[name]
	return ok && s.now().Sub(at) <= screenFor
}

// HandleScreen is POST /assistant/screen {"sessions": […]}: the sessions the member has on screen now.
func HandleScreen(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Sessions []string `json:"sessions"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil || len(in.Sessions) > maxScreens || slices.Contains(in.Sessions, "") {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	screens.put(in.Sessions)
	w.WriteHeader(http.StatusNoContent)
}

func memberZone() *time.Location {
	if name := uiprefs.EffectiveTimeZone(); name != "" {
		if l, err := time.LoadLocation(name); err == nil {
			return l
		}
	}
	return time.Local
}

// feedback is replaced in tests.
var feedback = uiprefs.PRFeedback

// notified: a pull request's checks and conflict are told, to its session or to the member, only while
// the member has the feedback on. A failure whose head was replaced
// before all its checks ended is told by neither, and stands in the conversation alone. A cloud sign-in is
// told with its request.
func notified(f Fact, reason string) bool {
	switch f.Kind + ":" + reason {
	case "session:question", "session:plan", "session:permission", "session:spend_limit", "session:turn_failed", "pull_request:ready":
		return true
	case "pull_request:conflict", "pull_request:checks_failed":
		return feedback()
	}
	return f.Kind == assistfacts.KindSignIn && (f.Provider == "aws" || f.Provider == "gcp")
}

// notify tells the notification center that there is a message. It holds none of its text, which stays
// in the conversation. A phone gets it only before until; zero, a member without quiet hours, names a
// day, since the Control Plane sends none that names nothing.
func notify(id string, until time.Time) error {
	ev := notice.New(NoticeKind, "", "", "")
	ev.ID, ev.TargetType, ev.NoBridge = id, "assistant", true
	if until.IsZero() {
		until = time.Now().Add(24 * time.Hour)
	}
	ev.PushUntil = until.UTC().Format(time.RFC3339)
	return notice.PutOnce(NoticeKind+":"+id, ev)
}
