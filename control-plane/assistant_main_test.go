package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/assistfacts"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The Console marks messages as read on its own, so that must not keep a workspace running; what the
// member does through the same relay must.
func TestMarkingTheAssistantAsReadIsNoActivity(t *testing.T) {
	proxy, res, _, cleanup := newFSProxyTest(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer cleanup()
	active := func() bool {
		_, _, seen := proxy.mgr.conns.snapshot(res.ws.ID)
		return seen
	}
	for _, c := range []struct {
		path  string
		moves bool
	}{{"/api/assistant/read", false}, {"/api/assistants", true}} {
		rec := httptest.NewRecorder()
		proxy.rest(rec, httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(`{"id":"m1"}`)), res)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s: %d %s", c.path, rec.Code, rec.Body)
		}
		if moved := active(); moved != c.moves {
			t.Errorf("%s: activity moved = %v, want %v", c.path, moved, c.moves)
		}
	}
}

// Opening the view of a member who has no workspace makes none.
func TestExistingRuntimeCreatesNoWorkspace(t *testing.T) {
	_, res, st, cleanup := newFSProxyTest(t, http.NotFoundHandler())
	defer cleanup()
	ctx := context.Background()
	ident, err := st.UpsertIdentity(ctx, "new@example.com", "new", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.EnsureMembership(ctx, ident.ID, res.ws.TenantID, "member")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := (&manager{store: st}).existing(ctx, ident, store.MembershipView{MembershipID: mem.ID, TenantID: res.ws.TenantID})
	if ws != nil || err != nil {
		t.Errorf("workspace = %v, err = %v", ws, err)
	}
	if _, ok, err := st.GetWorkspaceByMembership(ctx, mem.ID); ok || err != nil {
		t.Errorf("a workspace was made (%v, %v)", ok, err)
	}
}

// deletedMeanwhile answers a workspace the first time it is asked, as a read just before an
// administrator deletes it does.
type deletedMeanwhile struct {
	store.Store
	asked int
}

func (s *deletedMeanwhile) GetWorkspaceByMembership(context.Context, string) (store.Workspace, bool, error) {
	s.asked++
	return store.Workspace{}, s.asked == 1, nil
}

func (s *deletedMeanwhile) CreateWorkspace(context.Context, store.Workspace) error {
	return errors.New("a workspace was made")
}

func TestExistingRuntimeOfAWorkspaceDeletedMeanwhile(t *testing.T) {
	_, res, st, cleanup := newFSProxyTest(t, http.NotFoundHandler())
	defer cleanup()
	s := &deletedMeanwhile{Store: st}
	m := &manager{store: s, rts: map[string]cachedRT{}}
	ws, err := m.existing(context.Background(), res.ident, res.mv)
	if ws != nil || err != nil || s.asked != 2 {
		t.Errorf("workspace = %v, err = %v, asked %d times", ws, err, s.asked)
	}
}

// Marking as read arrives late, and must not bring a deleted workspace back.
func TestMarkingTheAssistantAsReadCreatesNoWorkspace(t *testing.T) {
	proxy, res, st, cleanup := newFSProxyTest(t, http.NotFoundHandler())
	defer cleanup()
	ident, err := st.UpsertIdentity(context.Background(), "late@example.com", "late", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.EnsureMembership(context.Background(), ident.ID, res.ws.TenantID, "member")
	if err != nil {
		t.Fatal(err)
	}
	proxy.mgr.rts = map[string]cachedRT{}
	got, aerr := proxy.mgr.resolveExisting(context.Background(), "late", "late@example.com", "")
	if got != nil || aerr == nil || aerr.code != "workspace_not_found" {
		t.Errorf("resolved %v, %v", got, aerr)
	}
	if _, ok, err := st.GetWorkspaceByMembership(context.Background(), mem.ID); ok || err != nil {
		t.Errorf("a workspace was made (%v, %v)", ok, err)
	}
	if rl := relayIndex["POST /api/assistant/read"]; !rl.passive || rl.wrapped {
		t.Errorf("the relay is not one that only looks: %+v", rl)
	}
}

// While a deployment rolls, two Agent processes share the record.
func TestMarkingTheAssistantAsReadAsksOnlyARunningAgent(t *testing.T) {
	asked := 0
	proxy, res, _, cleanup := newFSProxyTest(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked++; w.WriteHeader(http.StatusNoContent) }))
	defer cleanup()
	mux := http.NewServeMux()
	registerAgentRelays(mux, config{mgr: proxy.mgr})
	proxy.mgr.devUser = "fs"
	stub := res.rt.(stubRuntime)
	for _, c := range []struct {
		state string
		code  int
		asked int
	}{{"starting", http.StatusConflict, 0}, {"stopped", http.StatusConflict, 0}, {"running", http.StatusNoContent, 1}} {
		stub.state, asked = c.state, 0
		proxy.mgr.rts = map[string]cachedRT{res.mv.MembershipID: {rt: stub, ws: res.ws}}
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/assistant/read", strings.NewReader(`{"id":"m1"}`))
		mux.ServeHTTP(rec, r)
		if rec.Code != c.code || asked != c.asked {
			t.Errorf("%s: %d %s, asked %d times", c.state, rec.Code, rec.Body, asked)
		}
	}
}

// Who will see a session started in a working copy: those its repository or worktree is shared with,
// and not those one of its sessions is shared with.
func TestLaunchAudience(t *testing.T) {
	at := assistfacts.Place{From: "session-1", WorkingCopyID: "wc-1"}
	for _, c := range []struct {
		name, scope, key string
		at               assistfacts.Place
		want             []string
		fails            bool
	}{
		{name: "no share", at: at, want: []string{}},
		{"the session", "session", "session-1", at, []string{}, false},
		{"the worktree", "worktree", "wc-1", at, []string{"recipient@example.com"}, false},
		{"the repository", "repo", "wc-1", at, []string{"recipient@example.com"}, false},
		{"another repository", "repo", "wc-2", at, []string{}, false},
		{"another copy by now", "repo", "wc-1", assistfacts.Place{From: "session-1", WorkingCopyID: "wc-0"}, nil, true},
		{"no such session", "repo", "wc-1", assistfacts.Place{From: "session-9", WorkingCopyID: "wc-1"}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newHandoffAPIFixture(t, oneSession)
			f.shareWith(t, c.scope, c.key)
			got, err := f.api.launchAudience(httptest.NewRequest(http.MethodPost, "/", nil), f.res, c.at)
			if (err != nil) != c.fails || !reflect.DeepEqual(got, c.want) {
				t.Errorf("%#v %v, want %#v", got, err, c.want)
			}
		})
	}
}

// Such a copy can belong to a repository that is shared: /repos did not describe it, or not its parent.
func TestLaunchAudienceOfACopyThatIsNotFullyKnown(t *testing.T) {
	for _, wc := range []string{"wc-new", "wc-tree"} {
		f := newHandoffAPIFixture(t, []map[string]any{{"name": "session-1", "kind": "claude", "dir": "/home/dev/repos/x", "repo": "x", "workingCopyId": wc}})
		f.shareWith(t, "repo", "wc-1")
		got, err := f.api.launchAudience(httptest.NewRequest(http.MethodPost, "/", nil), f.res, assistfacts.Place{From: "session-1", WorkingCopyID: wc})
		if err == nil {
			t.Errorf("%s: audience = %v, want an error", wc, got)
		}
	}
}

func (f handoffAPIFixture) shareWith(t *testing.T, scope, key string) {
	t.Helper()
	if scope == "" {
		return
	}
	if err := f.st.PutSessionShare(context.Background(), store.SessionShare{ID: "share-1", TenantID: f.tenant.ID, OwnerMembershipID: f.owner.ID,
		RecipientMembershipID: f.recipient.ID, ScopeType: scope, ScopeKey: key, Permission: "ro", CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}); err != nil {
		t.Fatal(err)
	}
}

// A press goes on to the Agent only from a running workspace, under what any create is checked for,
// and with the audience the member saw.
func TestAssistantStart(t *testing.T) {
	body := func(kind, route, audience string) string {
		return `{"prompt":"p","offer":{"launch":{"from":"session-1","workingCopyId":"wc-1","kind":"` + kind + `","route":"` + route + `","picked":true}},"audience":` + audience + `}`
	}
	const sub = "anthropic-subscription"
	for _, c := range []struct {
		name, state, scope, body string
		limit                    int
		status                   int
		code                     string
	}{
		{name: "passed on", body: body("claude", sub, `[]`), status: http.StatusNotFound, code: "not_found"}, // the fixture's Agent has no such route
		{name: "shared as shown", scope: "repo", body: body("claude", sub, `["recipient@example.com"]`), status: http.StatusNotFound, code: "not_found"},
		{name: "shared since", scope: "repo", body: body("claude", sub, `[]`), status: http.StatusConflict, code: "assistant_start_stale"},
		{name: "no longer shared", body: body("claude", sub, `["recipient@example.com"]`), status: http.StatusConflict, code: "assistant_start_stale"},
		{name: "audience not shown", body: body("claude", sub, `null`), status: http.StatusBadRequest, code: "bad_request"},
		{name: "stopped", state: "stopped", body: body("claude", sub, `[]`), status: http.StatusConflict, code: "workspace_starting"},
		{name: "unknown kind", body: body("nope", sub, `[]`), status: http.StatusBadRequest, code: "bad_kind"},
		{name: "a route of another kind", body: body("claude", "chatgpt-subscription", `[]`), status: http.StatusBadRequest},
		{name: "at the limit", limit: 1, body: body("claude", sub, `[]`), status: http.StatusTooManyRequests, code: "quota_sessions"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newHandoffAPIFixture(t, oneSession)
			f.shareWith(t, c.scope, "wc-1")
			if c.limit > 0 {
				agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(`{"sessions":[{"name":"a","kind":"claude","alive":true}]}`))
				}))
				defer agent.Close()
				f.res.rt = stubRuntime{endpoint: agent.URL, token: "tok"}
				if err := f.st.PutUserLimit(context.Background(), f.owner.ID, store.UserQuota{MaxSessions: c.limit}); err != nil {
					t.Fatal(err)
				}
			}
			if c.state != "" {
				rt := f.res.rt.(stubRuntime)
				rt.state = c.state
				f.res.rt = rt
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/assistant/start", strings.NewReader(c.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(memberOriginConsoleHeader, "1")
			f.api.assistantStart(rec, req, f.res)
			if rec.Code != c.status || !strings.Contains(rec.Body.String(), `"`+c.code) {
				t.Errorf("%d %s, want %d %s", rec.Code, rec.Body, c.status, c.code)
			}
			if passed := f.agentHits.get("/assistant/start") == 1; passed != (c.code == "not_found") {
				t.Errorf("passed on = %v", passed)
			}
		})
	}
}

func TestTheAuditNamesTheStartedSession(t *testing.T) {
	for body, want := range map[string]string{`{"session":"s1ab"}`: "s1ab", `{"session":"a b"}`: "", `[`: ""} {
		if got, detail := assistantStarted([]byte(body)); got != want || detail != "assistant" {
			t.Errorf("%s: %q %q", body, got, detail)
		}
	}
}

// A press on an option goes on to a running workspace alone: it starts none.
func TestAssistantAnswer(t *testing.T) {
	for state, passed := range map[string]int{"running": 1, "stopped": 0, "starting": 0} {
		f := newHandoffAPIFixture(t, oneSession)
		rt := f.res.rt.(stubRuntime)
		rt.state = state
		f.res.rt = rt
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/assistant/answer", strings.NewReader(`{"ask":{"session":"session-1"},"choice":0}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(memberOriginConsoleHeader, "1")
		f.api.assistantAnswer(rec, req, f.res)
		if f.agentHits.get("/assistant/answer") != passed || (passed == 0) != strings.Contains(rec.Body.String(), "assistant_answer_stopped") {
			t.Errorf("%s: %d %s", state, rec.Code, rec.Body)
		}
	}
}

func TestTheAuditNamesTheAnsweredSession(t *testing.T) {
	for body, want := range map[string]string{
		`{"session":"s1ab","state":"sent"}`: "s1ab|assistant", `{"session":"s1ab","state":"unknown"}`: "s1ab|assistant (outcome unknown)",
		`{"session":"a b","state":"sent"}`: "|assistant", `[`: "|assistant"} {
		if target, detail := assistantAnswered([]byte(body)); target+"|"+detail != want {
			t.Errorf("%s: %q %q", body, target, detail)
		}
	}
}

// The Agent asks for its own member's facts by a token of its own.
func TestTheAgentReadsItsMembersFacts(t *testing.T) {
	proxy, res, _, cleanup := newFSProxyTest(t, http.NotFoundHandler())
	defer cleanup()
	mux := http.NewServeMux()
	registerAssistantFactRoutes(mux, config{mgr: proxy.mgr}, sessionHandoffAPI{})
	key := assistfacts.SignKey(proxy.mgr.tokenSigningRoot())
	for name, c := range map[string]struct {
		token string
		code  int
	}{
		"its own":               {assistfacts.MintToken(key, res.mv.MembershipID), http.StatusOK},
		"none":                  {"", http.StatusUnauthorized},
		"another bridge's":      {mintBranchRulesToken(branchRulesSignKey(proxy.mgr.tokenSigningRoot()), res.mv.MembershipID), http.StatusUnauthorized},
		"signed by another key": {assistfacts.MintToken([]byte("x"), res.mv.MembershipID), http.StatusUnauthorized},
		"no such membership":    {assistfacts.MintToken(key, "gone"), http.StatusUnauthorized},
	} {
		r := httptest.NewRequest(http.MethodGet, "/internal/assistant-facts", nil)
		r.Header.Set("Authorization", "Bearer "+c.token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != c.code || (c.code == http.StatusOK) != strings.Contains(w.Body.String(), `"sources":[`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}
