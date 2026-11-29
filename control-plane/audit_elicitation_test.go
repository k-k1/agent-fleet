package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// A browser that leaves after the Agent got the answer must not take the row with it: the Agent
// has already handed the answer to the held call, so the call goes ahead whatever the tab does.
// The Agent answers only after the CP has seen the disconnect on the request's own context, so the
// order the bug needs does not depend on timing.
func TestElicitationAnswerIsAuditedWhenTheBrowserLeavesFirst(t *testing.T) {
	cfg, mux := smokeEnvWith(t, allRouteSwitches(t)...)
	mgr := cfg.mgr
	ctx := context.Background()
	const answerPath = "/api/mcp-elicitations/answer"

	got, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/mcp-elicitations/answer" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = io.Copy(io.Discard, r.Body) // the whole answer is read: the held call has it
		close(got)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"e1","serverId":"mcp-gmail1","tool":"send_mail","session":"fix-mail","action":"accept"}`))
	}))
	t.Cleanup(agent.Close)

	id := mgr.resolveIdentity(httptest.NewRequest(http.MethodGet, "/", nil))
	_, mv, aerr := mgr.resolveMembership(ctx, id.key, id.email, "")
	if aerr != nil {
		t.Fatalf("resolve membership: %v", aerr)
	}
	ws := store.Workspace{ID: "ws-elicit", TenantID: mv.TenantID, MembershipID: mv.MembershipID,
		ContainerName: "relay", Network: "n", DataDir: "d", AgentPort: "1", AgentToken: "t",
		State: "running", CreatedAt: store.NowTS()}
	if err := mgr.store.CreateWorkspace(ctx, ws); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	var built atomic.Int64
	mgr.rtFactory = countingRuntimeFactory{endpoint: agent.URL, built: &built}

	// The CP's mux behind a wrapper that watches the request's original context and frees the
	// Agent only once it is done, then reports when the handler has returned.
	seen, handlerDone := make(chan struct{}), make(chan struct{})
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != answerPath {
			mux.ServeHTTP(w, r)
			return
		}
		finished := make(chan struct{})
		go func() {
			select {
			case <-r.Context().Done():
				close(seen)
				letGo()
			case <-finished:
			}
		}()
		mux.ServeHTTP(w, r)
		close(finished)
		close(handlerDone)
	}))
	rctx, leave := context.WithCancel(ctx)
	// Cleanups run last-in first-out: the client leaves and the Agent is freed before the
	// servers close, so a failure before the release cannot leave Close waiting on a handler.
	t.Cleanup(cp.Close)
	t.Cleanup(func() { leave(); letGo() })

	go func() {
		req := relayProbeRequest(t, rctx, cp.URL, http.MethodPost, answerPath, answerPath)
		if resp, err := cp.Client().Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("the Agent never got the answer")
	}
	leave()
	select {
	case <-seen:
	case <-time.After(10 * time.Second):
		t.Fatal("the CP never saw the browser leave")
	}
	select {
	case <-handlerDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the relay handler never returned")
	}

	rows, err := mgr.store.ListAuditByTenant(ctx, mv.TenantID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Action != "mcp.elicitation" || rows[0].Target != "mcp-gmail1 send_mail" ||
		rows[0].Detail != "accept session=fix-mail" {
		t.Fatalf("audit rows %+v", rows)
	}
}

// Removing the member still ends a relay that outlives its browser: the signed answer must not
// reach the Agent after the membership is gone.
func TestElicitationAnswerIsCancelledByMemberRemoval(t *testing.T) {
	var reg memberConnRegistry
	browser, leave := context.WithCancel(context.Background())
	tracked, untrack := reg.track(browser, "m1")
	defer untrack()
	kept, untrackKept := reg.track(context.WithoutCancel(browser), "m1")
	defer untrackKept()
	r := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(context.WithValue(tracked, removalOnlyKey{}, kept))

	leave()
	if err := removalOnlyContext(r).Err(); err != nil {
		t.Fatalf("a browser leaving cancelled the detached context: %v", err)
	}
	reg.cancel("m1")
	if removalOnlyContext(r).Err() == nil {
		t.Fatal("a member removal did not cancel the detached context")
	}
}
