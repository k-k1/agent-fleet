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

func found(rt runtime.Runtime) func(context.Context) (runtime.Runtime, error) {
	return func(context.Context) (runtime.Runtime, error) { return rt, nil }
}

// Without a workspace, or with one that cannot be resolved, the Control Plane's facts are told.
func TestHandleMainWithoutAWorkspace(t *testing.T) {
	for want, err := range map[string]error{WorkspaceStopped: nil, WorkspaceFailed: errors.New("inner detail")} {
		f := setup(t)
		f.schedule(func(s *store.Schedule) { s.ApprovalPending = true })
		rec := httptest.NewRecorder()
		f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv,
			func(context.Context) (runtime.Runtime, error) { return nil, err }, http.DefaultClient)
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, `"workspace":"`+want+`"`) || !strings.Contains(body, `"schedule:s1"`) || strings.Contains(body, "inner") {
			t.Errorf("%s: %d %s", want, rec.Code, body)
		}
	}
}

func TestHandleMain(t *testing.T) {
	const (
		fact     = `{"key":"%s","version":"1","kind":"schedule","reasons":["approval"],"since":"t","observedAt":"t","seen":"now"}`
		messages = `[{"id":"m1","kind":"summary","at":"t","facts":[]}]`
		sources  = `[{"name":"sessions","read":true},{"name":"schedules","read":true},{"name":"queues","read":true},{"name":"work_items","read":true}]`
	)
	own, joined := strings.Replace(fact, "%s", "schedule:s1", 1), strings.Replace(fact, "%s", "joined", 1)
	answer := func(messages, facts, sources string) string {
		return `{"collectedAt":"2026-12-27T00:00:00Z","readTo":"m0","messages":` + messages + `,"facts":` + facts + `,"sources":` + sources + `}`
	}
	good := answer(messages, "["+joined+","+own+"]", sources)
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
		{"without messages", "running", 200, `{"facts":[` + own + `],"sources":` + sources + `}`, WorkspaceFailed, true},
		{"no message", "running", 200, answer("[]", "["+own+"]", sources), WorkspaceFailed, true},
		{"null sources", "running", 200, answer(messages, "["+own+"]", "null"), WorkspaceFailed, true},
		{"sources of another type", "running", 200, answer(messages, "["+own+"]", "{}"), WorkspaceFailed, true},
		{"a fact lost", "running", 200, answer(messages, "["+joined+"]", sources), WorkspaceFailed, true},
		{"a source lost", "running", 200, answer(messages, "["+own+"]", `[{"name":"sessions","read":true},{"name":"copies","read":true},{"name":"x","read":true},{"name":"queues","read":true}]`), WorkspaceFailed, true},
		{"only what was handed", "running", 200, answer(messages, "["+own+"]", `[{"name":"schedules","read":true},{"name":"queues","read":true},{"name":"work_items","read":true}]`), WorkspaceFailed, true},
		{"a fact without its fields", "running", 200, answer(messages, `[{"key":"joined"},`+own+`]`, sources), WorkspaceFailed, true},
		{"a source that does not say", "running", 200, answer(messages, "["+own+"]", strings.Replace(sources, `"sessions","read":true`, `"sessions"`, 1)), WorkspaceFailed, true},
		{"a message without its fields", "running", 200, answer(`[{"id":"m1"}]`, "["+own+"]", sources), WorkspaceFailed, true},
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
			f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv, found(fakeRuntime{state: c.state, endpoint: agent.URL}), agent.Client())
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
	f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv, found(fakeRuntime{state: "stopped"}), http.DefaultClient)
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
