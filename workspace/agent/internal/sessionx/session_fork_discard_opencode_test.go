package sessionx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A Managed opencode fork copies the source conversation on the serve before the launch can still
// fail; the handler has to take that copy back and leave the source alone (#6306, #6748).
func TestFailedOpencodeForkStartDiscardsItsCopy(t *testing.T) {
	p := newCreateProbe(t)
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		reply := func(v any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": v})
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"2.0.28","pid":4242}`))
		case "GET /api/session/ses_src":
			reply(map[string]any{"id": "ses_src"})
		case "POST /api/session/ses_src/fork":
			reply(map[string]any{"id": "ses_copy"})
		case "GET /api/session/ses_copy":
			reply(map[string]any{"id": "ses_copy"})
		case "PATCH /api/session/ses_copy":
			// The start fails after the copy exists: it cannot be named for the fork's shell.
			http.Error(w, "boom", http.StatusInternalServerError)
		case "DELETE /api/session/ses_copy":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Setenv("AF_OPENCODE_SERVE_ADDR", srv.URL)
	// Shutdown before Close: a supervisor that still counts the adopted daemon as up would report
	// it lost and reconcile after this test is over.
	t.Cleanup(func() { opencode.Serve().Shutdown(); opencode.StopIdleWatchersForTest(); srv.Close() })

	src := session.Meta{Name: "ocfork-src", Dir: p.repo, Kind: session.KindOpencode, Driver: session.DriverManaged}
	session.WriteMeta(src)
	agents.NewSidStore("opencode-sid").Write(session.UUID(src.Dir, src.Name), "ses_src")

	rec := forkReq(t, src.Name, "")
	if rec.Code == http.StatusCreated {
		t.Fatalf("fork = %d %s, want the start to fail", rec.Code, rec.Body)
	}
	mu.Lock()
	defer mu.Unlock()
	log := strings.Join(calls, "\n")
	if !slices.Contains(calls, "POST /api/session/ses_src/fork") || !slices.Contains(calls, "PATCH /api/session/ses_copy") {
		t.Fatalf("the launch did not get as far as the copy:\n%s\n%s", log, rec.Body)
	}
	if !slices.Contains(calls, "DELETE /api/session/ses_copy") {
		t.Errorf("the copy was not discarded:\n%s", log)
	}
	if slices.Contains(calls, "DELETE /api/session/ses_src") {
		t.Errorf("the source was deleted:\n%s", log)
	}
	if got := session.ListMetas(); slices.ContainsFunc(got, func(m session.Meta) bool { return m.ForkFrom != "" }) {
		t.Errorf("the failed fork published a session: %v", got)
	}
}
