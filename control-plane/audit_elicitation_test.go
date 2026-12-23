package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// TestElicitationAnswerIsAuditedFromTheAgentsAnswer drives the answer route through the proxy: the
// row names the server, the tool, the choice and the session the Agent reports, and nothing of the
// call's arguments. The probe sends a browser's Accept-Encoding and its fake Agent gzips a 200 as
// the real one does, so the row is read from what the Agent really sends.
func TestElicitationAnswerIsAuditedFromTheAgentsAnswer(t *testing.T) {
	const route = "POST /api/mcp-elicitations/answer"
	only := func(r string) bool { return r == route }
	for _, tc := range []struct {
		name, answer, target, detail string
	}{
		{"accept", `{"id":"e1","serverId":"mcp-gmail1","tool":"send_mail","session":"fix-mail","action":"accept"}`,
			"mcp-gmail1 send_mail", "accept session=fix-mail"},
		{"decline unattributed", `{"id":"e1","serverId":"mcp-gmail1","tool":"gmail/send","action":"decline"}`,
			"mcp-gmail1 gmail/send", "decline"},
		{"teams post", `{"id":"e1","serverId":"teams","tool":"reply_to_thread","action":"accept","post":{"team":"fbe2bf47-16c8-47cf-b4a5-4b9b187c508b","channel":"19:4a95@thread.tacv2","root":"1616 x","files":2}}`,
			"teams reply_to_thread", "accept team=fbe2bf47-16c8-47cf-b4a5-4b9b187c508b channel=19:4a95@thread.tacv2 files=2"},
		{"teams chat", `{"id":"e1","serverId":"teams","tool":"send_to_chat","action":"decline","post":{"team":"chat","channel":"19:a_b@unq.gbl.spaces"}}`,
			"teams send_to_chat", "decline team=chat channel=19:a_b@unq.gbl.spaces"},
		// Out of shape is left out, never recorded as given.
		{"out of shape", `{"serverId":"https://u:pw@h/mcp","tool":"a b\nc","session":"../x","action":"allow"}`, "", "unknown"},
		{"not json", `ok`, "", "unknown"},
		// A half-read answer is not evidence of the choice: "accept" was read before the type error.
		{"half read", `{"serverId":"mcp-gmail1","tool":"send_mail","action":"accept","session":7}`, "", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probes := probeRelaysWith(t, only, map[string]string{"POST /mcp-elicitations/answer": tc.answer})
			if len(probes) != 1 {
				t.Fatalf("probed %d routes", len(probes))
			}
			p := probes[0]
			if !p.relayed() || p.status != 200 {
				t.Fatalf("relayed %v, status %d", p.relayed(), p.status)
			}
			if len(p.rows) != 1 || p.rows[0].Action != "mcp.elicitation" {
				t.Fatalf("audit rows %+v", p.rows)
			}
			if r := p.rows[0]; r.Target != tc.target || r.Detail != tc.detail || r.ActorKind != "user" || r.ActorID == "" {
				t.Fatalf("row target %q detail %q actor %s/%s, want %q %q", r.Target, r.Detail, r.ActorKind, r.ActorID, tc.target, tc.detail)
			}
		})
	}
}

func TestElicitationListIsNotAudited(t *testing.T) {
	probes := probeRelaysWith(t, func(r string) bool { return r == "GET /api/mcp-elicitations" }, nil)
	if len(probes) != 1 || !probes[0].relayed() || len(probes[0].audits) != 0 {
		t.Fatalf("%+v", probes)
	}
}

// A refused answer is not audited, whatever its error envelope says.
func TestElicitationAnswerFailureIsNotAudited(t *testing.T) {
	for status, answer := range map[int]string{
		404: "status=404\n" + `{"error":{"code":"mcp_elicitation_gone","message":"gone"}}`,
		400: "status=400\n" + `{"error":{"code":"mcp_elicitation_answer","message":"no"}}`,
		// The file write's "may have landed" code is the fs PUT route's alone.
		500: "status=500\n" + `{"error":{"code":"` + errCodeFSWriteStateUnknown + `","message":"?"}}`,
	} {
		probes := probeRelaysWith(t, func(r string) bool { return r == "POST /api/mcp-elicitations/answer" },
			map[string]string{"POST /mcp-elicitations/answer": answer})
		if len(probes) != 1 || !probes[0].relayed() || len(probes[0].audits) != 0 || probes[0].status != status {
			t.Fatalf("%q: %+v", answer, probes)
		}
	}
}

const elicitAnswerPath = "/api/mcp-elicitations/answer"

// elicitAnswerBody is a valid answer, as the real Agent reads it.
const elicitAnswerBody = `{"id":"e1","action":"accept"}`

// elicitRelay is the answer route behind a fake Agent that holds its reply until released.
type elicitRelay struct {
	mgr         *manager
	mv          store.MembershipView
	cp          *httptest.Server
	hits        atomic.Int64
	got         chan struct{} // closed once the Agent has read a valid answer in full
	agentCtxEnd chan struct{} // closed when the Agent's request context ends
	seen        chan struct{} // closed when the CP's request context for the answer ended
	handlerDone chan struct{} // closed when the CP's handler for the answer returned
	release     func()
	leave       context.CancelFunc
	rctx        context.Context
}

func newElicitRelay(t *testing.T) *elicitRelay {
	t.Helper()
	cfg, mux := smokeEnvWith(t, allRouteSwitches(t)...)
	e := &elicitRelay{mgr: cfg.mgr, got: make(chan struct{}), agentCtxEnd: make(chan struct{}),
		seen: make(chan struct{}), handlerDone: make(chan struct{})}
	ctx := context.Background()
	release := make(chan struct{})
	var once sync.Once
	e.release = func() { once.Do(func() { close(release) }) }
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/mcp-elicitations/answer" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		e.hits.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != elicitAnswerBody {
			http.Error(w, "unreadable answer", http.StatusBadRequest)
			return
		}
		close(e.got)
		select {
		case <-release:
		case <-r.Context().Done():
			close(e.agentCtxEnd)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"e1","serverId":"mcp-gmail1","tool":"send_mail","session":"fix-mail","action":"accept"}`))
	}))
	t.Cleanup(agent.Close)

	id := e.mgr.resolveIdentity(httptest.NewRequest(http.MethodGet, "/", nil))
	_, mv, aerr := e.mgr.resolveMembership(ctx, id.key, id.email, "")
	if aerr != nil {
		t.Fatalf("resolve membership: %v", aerr)
	}
	e.mv = mv
	ws := store.Workspace{ID: "ws-elicit", TenantID: mv.TenantID, MembershipID: mv.MembershipID,
		ContainerName: "relay", Network: "n", DataDir: "d", AgentPort: "1", AgentToken: "t",
		State: "running", CreatedAt: store.NowTS()}
	if err := e.mgr.store.CreateWorkspace(ctx, ws); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	var built atomic.Int64
	e.mgr.rtFactory = countingRuntimeFactory{endpoint: agent.URL, built: &built}

	// The CP's mux behind a wrapper that watches the request's original context.
	e.cp = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != elicitAnswerPath {
			mux.ServeHTTP(w, r)
			return
		}
		finished := make(chan struct{})
		go func() {
			select {
			case <-r.Context().Done():
				close(e.seen)
			case <-finished:
			}
		}()
		mux.ServeHTTP(w, r)
		close(finished)
		close(e.handlerDone)
	}))
	e.rctx, e.leave = context.WithCancel(ctx)
	// Last in, first out: the client leaves and the Agent is freed before the servers close,
	// so a failure before the release cannot leave Close waiting on a handler.
	t.Cleanup(e.cp.Close)
	t.Cleanup(func() { e.leave(); e.release() })
	return e
}

// send posts the answer from a goroutine; the returned channel yields the CP's status (0: none).
func (e *elicitRelay) send(t *testing.T) <-chan int {
	t.Helper()
	status := make(chan int, 1)
	go func() {
		req := relayProbeRequest(t, e.rctx, e.cp.URL, http.MethodPost, elicitAnswerPath, elicitAnswerPath)
		req.Body = io.NopCloser(strings.NewReader(elicitAnswerBody))
		req.ContentLength = int64(len(elicitAnswerBody))
		req.GetBody = nil
		code := 0
		if resp, err := e.cp.Client().Do(req); err == nil {
			code = resp.StatusCode
			resp.Body.Close()
		}
		status <- code
	}()
	return status
}

func waitElicit(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out: %s", what)
	}
}

func (e *elicitRelay) rows(t *testing.T) []store.AuditLog {
	t.Helper()
	rows, err := e.mgr.store.ListAuditByTenant(context.Background(), e.mv.TenantID, 100)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// A browser that leaves after the Agent got the answer must not take the row with it: the Agent
// has already handed the answer to the held call, so the call goes ahead whatever the tab does.
// The Agent answers only after the CP has seen the disconnect on the request's own context, so the
// order the bug needs does not depend on timing.
func TestElicitationAnswerIsAuditedWhenTheBrowserLeavesFirst(t *testing.T) {
	e := newElicitRelay(t)
	e.send(t)
	waitElicit(t, "the Agent never got the answer", e.got)
	e.leave()
	waitElicit(t, "the CP never saw the browser leave", e.seen)
	e.release()
	waitElicit(t, "the relay handler never returned", e.handlerDone)

	rows := e.rows(t)
	if len(rows) != 1 || rows[0].Action != "mcp.elicitation" || rows[0].Target != "mcp-gmail1 send_mail" ||
		rows[0].Detail != "accept session=fix-mail" {
		t.Fatalf("audit rows %+v", rows)
	}
}

// Removing the member ends a relay that outlives its browser, through the real route: the held
// request to the Agent is cancelled and nothing is audited.
func TestElicitationAnswerIsCancelledByMemberRemoval(t *testing.T) {
	e := newElicitRelay(t)
	e.send(t)
	waitElicit(t, "the Agent never got the answer", e.got)
	e.leave()
	waitElicit(t, "the CP never saw the browser leave", e.seen)
	if err := e.mgr.store.SetMembershipStatus(context.Background(), e.mv.MembershipID, "removed"); err != nil {
		t.Fatal(err)
	}
	e.mgr.memberConns.cancel(e.mv.MembershipID)
	waitElicit(t, "the request to the Agent was not cancelled", e.agentCtxEnd)
	waitElicit(t, "the relay handler never returned", e.handlerDone)
	if rows := e.rows(t); len(rows) != 0 {
		t.Fatalf("audit rows %+v", rows)
	}
}

// A removal that is already committed when the request arrives never reaches the Agent.
func TestElicitationAnswerIsRefusedAfterMemberRemoval(t *testing.T) {
	e := newElicitRelay(t)
	if err := e.mgr.store.SetMembershipStatus(context.Background(), e.mv.MembershipID, "removed"); err != nil {
		t.Fatal(err)
	}
	if code := <-e.send(t); code == http.StatusOK || e.hits.Load() != 0 || len(e.rows(t)) != 0 {
		t.Fatalf("status %d, agent hits %d, rows %+v", code, e.hits.Load(), e.rows(t))
	}
}

// One lock covers both contexts of a detached track, so a removal never ends only one of them,
// and a disconnect ends only the first.
func TestMemberConnTrackBothIsOneFiling(t *testing.T) {
	var reg memberConnRegistry
	browser, leave := context.WithCancel(context.Background())
	ctx, kept, untrack := reg.trackBoth(browser, true, "m1")
	defer untrack()
	leave()
	if ctx.Err() == nil || kept.Err() != nil {
		t.Fatalf("after a disconnect: ctx %v, kept %v", ctx.Err(), kept.Err())
	}
	if n := reg.cancel("m1"); n != 1 || kept.Err() == nil {
		t.Fatalf("a removal ended %d filings, kept %v", n, kept.Err())
	}
}

// removeOnBuild runs hook when the runtime is built: for a request through withResolved that is
// after resolveFull's membership check and before the request is filed under the membership.
type removeOnBuild struct {
	inner runtime.RuntimeFactory
	hook  func()
}

func (f removeOnBuild) New(ws runtime.Workspace, k runtime.SecretKeys, env []string) runtime.Runtime {
	f.hook()
	return f.inner.New(ws, k, env)
}

// A removal that lands after resolveFull's check but before the request is filed ends nothing in
// the registry; only the re-read after filing refuses it. It must be a 403 and never reach the
// Agent.
func TestElicitationAnswerIsRefusedWhenRemovedBeforeItIsFiled(t *testing.T) {
	e := newElicitRelay(t)
	e.mgr.rtFactory = removeOnBuild{inner: e.mgr.rtFactory, hook: func() {
		if err := e.mgr.store.SetMembershipStatus(context.Background(), e.mv.MembershipID, "removed"); err != nil {
			t.Error(err)
		}
		e.mgr.memberConns.cancel(e.mv.MembershipID)
	}}
	status := make(chan int, 1)
	var body string
	go func() {
		req := relayProbeRequest(t, e.rctx, e.cp.URL, http.MethodPost, elicitAnswerPath, elicitAnswerPath)
		req.Body = io.NopCloser(strings.NewReader(elicitAnswerBody))
		req.ContentLength = int64(len(elicitAnswerBody))
		req.GetBody = nil
		resp, err := e.cp.Client().Do(req)
		if err != nil {
			status <- 0
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		body = string(b)
		status <- resp.StatusCode
	}()
	code := <-status
	if code != http.StatusForbidden || !strings.Contains(body, "membership_removed") ||
		e.hits.Load() != 0 || len(e.rows(t)) != 0 {
		t.Fatalf("status %d body %q, agent hits %d, rows %+v", code, body, e.hits.Load(), e.rows(t))
	}
}
