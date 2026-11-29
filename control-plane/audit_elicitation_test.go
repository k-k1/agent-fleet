package main

import (
	"context"
	"net/http"
	"net/http/httptest"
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
func TestElicitationAnswerIsAuditedWhenTheBrowserLeavesFirst(t *testing.T) {
	cfg, mux := smokeEnvWith(t, allRouteSwitches(t)...)
	mgr := cfg.mgr
	ctx := context.Background()

	got, release := make(chan struct{}), make(chan struct{})
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/mcp-elicitations/answer" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		close(got)
		<-release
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
	cp := httptest.NewServer(mux)
	t.Cleanup(cp.Close)

	rctx, leave := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := relayProbeRequest(t, rctx, cp.URL, http.MethodPost, "/api/mcp-elicitations/answer", "/api/mcp-elicitations/answer")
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
	<-done
	time.Sleep(200 * time.Millisecond) // let the CP notice the disconnect before the Agent answers
	close(release)

	deadline := time.Now().Add(10 * time.Second)
	for {
		rows, err := mgr.store.ListAuditByTenant(ctx, mv.TenantID, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 0 {
			time.Sleep(200 * time.Millisecond) // a second row would show by now
			rows, _ = mgr.store.ListAuditByTenant(ctx, mv.TenantID, 100)
			if len(rows) != 1 || rows[0].Action != "mcp.elicitation" || rows[0].Target != "mcp-gmail1 send_mail" ||
				rows[0].Detail != "accept session=fix-mail" {
				t.Fatalf("audit rows %+v", rows)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no audit row after the browser left")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
