package mcpoauth

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpoauth/mcpoauthtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/oauthwire"
	"github.com/k-k1/agent-fleet/control-plane/internal/patscope"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

const (
	testBase     = mcpoauthtest.Base
	testResource = mcpoauthtest.Resource
	testIssuer   = mcpoauthtest.Issuer
	loopbackCB   = mcpoauthtest.LoopbackCB
)

// oauthServed is the switch set of a deployment that serves the OAuth server with no
// operator trusted-host list.
var oauthServed = Switches{MCPEnabled: true, OAuthOn: true}

// testCP is a Control Plane with one login, user, and no tenant rules. The real answers are
// package main's adapter, tested there.
type testCP struct {
	store store.Store
	base  string
	user  string
	calls mcpsrv.CallLog
	state State
}

func (c *testCP) Store() store.Store                        { return c.store }
func (c *testCP) PublicBaseURL() string                     { return c.base }
func (c *testCP) Brand(context.Context) (hex, label string) { return "", "Agent Fleet" }
func (c *testCP) ExemptFromAuth(...string)                  {}
func (c *testCP) RequestSource(*http.Request) string        { return "test" }
func (c *testCP) CallLog() *mcpsrv.CallLog                  { return &c.calls }
func (c *testCP) MembershipUsable(context.Context, store.Identity, store.MembershipView) bool {
	return true
}

func (c *testCP) Member(r *http.Request) (store.Identity, []store.MembershipView, *APIError) {
	ident, err := c.store.UpsertIdentity(r.Context(), "", c.user, "")
	if err != nil {
		return store.Identity{}, nil, internalErr(err)
	}
	ms, err := c.store.ListMemberships(r.Context(), ident.ID)
	if err != nil {
		return store.Identity{}, nil, internalErr(err)
	}
	return ident, ms, nil
}

func (c *testCP) mcp() mcpsrv.CP { return testMCP{c: c} }

// testMCP is as much of the /mcp handler's Control Plane as authentication and tools/list use. A
// tool that asks for more fails on the nil interface.
type testMCP struct {
	mcpsrv.CP
	c *testCP
}

func (d testMCP) Store() store.Store                                 { return d.c.store }
func (d testMCP) CallLog() *mcpsrv.CallLog                           { return &d.c.calls }
func (d testMCP) HashPAT(tok string) string                          { return oauthwire.Hash(tok) }
func (d testMCP) ScopeRank(s string) int                             { return patscope.Rank(s) }
func (d testMCP) BearerEntryAllowed(context.Context, string) bool    { return true }
func (d testMCP) PATMaxDaysFor(context.Context, string) (int, error) { return 0, nil }
func (d testMCP) HiddenKinds(context.Context, string) (map[string]bool, error) {
	return nil, nil
}
func (d testMCP) AllowedRoutes(context.Context, string) (map[string][]string, error) {
	return nil, nil
}

// mcpOAuthEnv is the server over testCP, with a clock and a web of CIMD documents of its own.
type mcpOAuthEnv struct {
	*mcpoauthtest.Env
	cp    *testCP
	api   *API
	mu    sync.Mutex
	clock time.Time
	// fetches counts CIMD document fetches; docs answers them by URL.
	fetches atomic.Int32
	docs    map[string]string
}

func newMCPOAuthEnv(t *testing.T) *mcpOAuthEnv {
	t.Helper()
	base := mcpoauthtest.New(t)
	e := &mcpOAuthEnv{Env: base, cp: &testCP{store: base.Store, base: testBase, user: mcpoauthtest.MemberKey},
		clock: time.Now(), docs: map[string]string{}}
	e.api = New(e.cp, &e.cp.state, oauthServed)
	e.api.now = e.now
	e.api.fetch = func(_ context.Context, u string) ([]byte, time.Duration, error) {
		e.fetches.Add(1)
		doc, ok := e.docs[u]
		if !ok {
			return nil, 0, errors.New("404")
		}
		return []byte(doc), time.Hour, nil
	}
	e.api.Mount(e.Mux)
	e.api.MountMCP(e.Mux, mcpsrv.New(e.cp.mcp()))
	return e
}

func (e *mcpOAuthEnv) now() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clock
}

func (e *mcpOAuthEnv) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clock = e.clock.Add(d)
}

// differentVerifier returns a verifier of the same length that differs from v in its first
// character. A fixed replacement is not enough: one verifier in 64 already starts with it.
func differentVerifier(v string) string {
	if v[0] == 'x' {
		return "y" + v[1:]
	}
	return "x" + v[1:]
}
