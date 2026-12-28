package mcpsignin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin/agentsignintest"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

// stubRT is a workspace whose Agent is at url.
type stubRT struct {
	runtime.Runtime
	url string
}

func (s stubRT) Endpoint() string { return s.url }
func (s stubRT) Token() string    { return "tok" }

// sessionCookie names the login of a test's browser: its value is the identity's id.
const sessionCookie = "test-session"

// testCP is a Control Plane that takes the login from sessionCookie. The real answers are package
// main's adapter, tested there.
type testCP struct {
	store      *store.SQL
	base, name string
	workspaces map[string]agentsignin.Workspace // by membership id
}

func (c *testCP) Store() store.Store                { return c.store }
func (c *testCP) PublicBaseURL() string             { return c.base }
func (c *testCP) ClientName(context.Context) string { return c.name }
func (c *testCP) AgentClient() *http.Client         { return http.DefaultClient }

func (c *testCP) CallbackCaller(r *http.Request) (store.Identity, bool) {
	ck, err := r.Cookie(sessionCookie)
	if err != nil {
		return store.Identity{}, false
	}
	return store.Identity{ID: ck.Value}, true
}

func (c *testCP) Workspace(_ context.Context, identityID, membershipID string) (agentsignin.Workspace, bool) {
	ws, ok := c.workspaces[membershipID]
	return ws, ok && ws.Ident.ID == identityID
}

type member struct {
	ws      agentsignin.Workspace
	session *http.Cookie
	agent   *agentsignintest.Agent
}

type fixture struct {
	cp         *testCP
	api        API
	st         *store.SQL
	alice, bob *member
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := &testCP{store: st, base: "https://af.example.com", name: "Agent Fleet", workspaces: map[string]agentsignin.Workspace{}}
	mk := func(who string) *member {
		agent := agentsignintest.NewAgent(t)
		ws := agentsignin.Workspace{RT: stubRT{url: agent.Server.URL}, ID: "W-g-" + who, Ident: store.Identity{ID: "id-" + who},
			MV: store.MembershipView{MembershipID: "m-" + who, TenantID: "t-sales"}}
		cp.workspaces[ws.MV.MembershipID] = ws
		return &member{ws: ws, agent: agent, session: &http.Cookie{Name: sessionCookie, Value: ws.Ident.ID}}
	}
	return &fixture{cp: cp, api: New(cp), st: st, alice: mk("alice"), bob: mk("bob")}
}

func (f *fixture) start(t *testing.T, m *member, body string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/mcp-servers/mcp-1/oauth/start", strings.NewReader(body))
	r.SetPathValue("id", "mcp-1")
	w := httptest.NewRecorder()
	f.api.Start(w, r, m.ws)
	state := ""
	if calls := m.agent.CallsTo("/oauth/start"); len(calls) > 0 {
		state = calls[len(calls)-1].Body["state"]
	}
	return w, state
}

func (f *fixture) callback(t *testing.T, session *http.Cookie, query string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, CallbackPath+"?"+query, nil)
	if session != nil {
		r.AddCookie(session)
	}
	w := httptest.NewRecorder()
	f.api.Callback(w, r)
	return w
}
