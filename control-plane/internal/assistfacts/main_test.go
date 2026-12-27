package assistfacts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// fakeRuntime answers what HandleMain may ask. Anything else, Start above all, is a nil call.
type fakeRuntime struct {
	runtime.Runtime
	state, endpoint string
}

func (f fakeRuntime) State(context.Context) string { return f.state }
func (f fakeRuntime) Endpoint() string             { return f.endpoint }
func (f fakeRuntime) Token() string                { return "tok" }

func TestHandleMain(t *testing.T) {
	const good = `{"collectedAt":"2026-12-27T00:00:00Z","messages":[{"id":"m1"}],"readTo":"m0","facts":[{"key":"joined"}],"sources":[]}`
	for _, c := range []struct {
		name, state string
		status      int
		answer      string
		workspace   string
		asked       bool
	}{
		{"running", "running", 200, good, WorkspaceRead, true},
		{"stopped", "stopped", 200, good, WorkspaceStopped, false},
		{"starting", "starting", 200, good, WorkspaceStopped, false},
		{"older agent", "running", 404, "404 page not found", WorkspaceFailed, true},
		{"failed read", "running", 500, good, WorkspaceFailed, true},
		{"not JSON", "running", 200, "<html>", WorkspaceFailed, true},
		{"without its parts", "running", 200, `{"facts":[],"sources":[]}`, WorkspaceFailed, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t)
			f.schedule(func(s *store.Schedule) { s.ApprovalPending = true })
			var got string
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization") + " " + string(b)
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.answer)
			}))
			defer agent.Close()
			rec := httptest.NewRecorder()
			f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv, fakeRuntime{state: c.state, endpoint: agent.URL}, agent.Client())
			var out struct {
				Workspace, ReadTo string
				Messages, Facts   []map[string]any
				Sources           []Source
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || out.Workspace != c.workspace {
				t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
			}
			if (got != "") != c.asked {
				t.Errorf("asked %q", got)
			}
			if c.asked && (!strings.HasPrefix(got, "POST /assistant/main Bearer tok {") || !strings.Contains(got, `"schedule:s1"`) || !strings.Contains(got, `"sources":[`)) {
				t.Errorf("handed down %s", got)
			}
			if c.workspace == WorkspaceRead {
				if len(out.Messages) != 1 || out.ReadTo != "m0" || out.Facts[0]["key"] != "joined" {
					t.Errorf("the Agent's answer was not passed on: %s", rec.Body)
				}
				return
			}
			if len(out.Messages) != 0 || len(out.Facts) != 1 || out.Facts[0]["key"] != "schedule:s1" || len(out.Sources) != 3 {
				t.Errorf("answer = %s", rec.Body)
			}
		})
	}
}

// The Agent's half is still told when the Control Plane's cannot be read, and the gap is named.
func TestHandleMainWithoutItsOwnFacts(t *testing.T) {
	f := setup(t)
	f.c = f.collector(&brokenStore{Store: f.st, ledger: errors.New("down")})
	rec := httptest.NewRecorder()
	f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv, fakeRuntime{state: "stopped"}, http.DefaultClient)
	var out Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || len(out.Sources) != 3 {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
	}
	for _, s := range out.Sources {
		if s.Read {
			t.Errorf("%s reads as read", s.Name)
		}
	}
}
