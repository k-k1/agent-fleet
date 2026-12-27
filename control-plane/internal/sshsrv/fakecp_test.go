package sshsrv

import (
	"context"
	"crypto/ed25519"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv/sshtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

const testBase = "https://af.example.com"

type (
	sshKey       = sshtest.Key
	fakeSSHAgent = sshtest.Agent
)

var (
	newSSHKey       = sshtest.NewKey
	newFakeSSHAgent = sshtest.NewAgent
	sshLoginQuery   = sshtest.LoginQuery
	freshRelayNonce = sshtest.FreshNonce
	echoes          = sshtest.Echoes
	ends            = sshtest.Ends
	readStreamEnd   = sshtest.ReadEnd
	waitSSH         = sshtest.Wait
)

// testMgr is one replica: the service under test and the Control Plane it asks.
type testMgr struct {
	*Service
	*fakeCP
}

func newTestMgr(st store.Store, tenantID string) *testMgr {
	cp := &fakeCP{store: st, publicBaseURL: testBase, defaultTenantID: tenantID, conns: &fakePresence{},
		signKey: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))}
	return &testMgr{Service: New(cp, &State{}), fakeCP: cp}
}

// fakeCP answers CP the way package main does for a deployment with one signed-in member,
// "dev-user". The real answers are tested through the routes in package main (ssh_*_test.go).
type fakeCP struct {
	store           store.Store
	publicBaseURL   string
	defaultTenantID string
	rt              runtime.Runtime
	conns           *fakePresence
	signKey         ed25519.PrivateKey
	signingOff      bool
	brandReads      atomic.Int32
}

var _ CP = (*fakeCP)(nil)

type (
	clientIPKey struct{}
	loginRefKey struct{}
	loginRef    struct{ provider, subject string }
)

func withLoginRef(ctx context.Context, ref loginRef) context.Context {
	return context.WithValue(ctx, loginRefKey{}, ref)
}

func (c *fakeCP) Store() store.Store    { return c.store }
func (c *fakeCP) PublicBaseURL() string { return c.publicBaseURL }

func (c *fakeCP) Brand(context.Context) (string, string) {
	c.brandReads.Add(1)
	return "", ""
}

func (c *fakeCP) WithMembership(h func(http.ResponseWriter, *http.Request, store.Identity, store.MembershipView)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ident, err := c.UpsertIdentity(r.Context(), c.ResolveIdentity(r))
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		ms, aerr := c.Memberships(r.Context(), ident)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		for _, mv := range ms {
			if mv.TenantID == c.defaultTenantID {
				h(w, r, ident, mv)
				return
			}
		}
		writeAPIErr(w, &APIError{http.StatusForbidden, "not_a_member", "not a member of the tenant"})
	}
}

func (c *fakeCP) ExemptFromAuth(...string) {}

func (c *fakeCP) ResolveIdentity(*http.Request) Identity { return Identity{Key: "dev-user"} }

func (c *fakeCP) LoginSubject(ctx context.Context) (string, string, bool) {
	ref, _ := ctx.Value(loginRefKey{}).(loginRef)
	return ref.provider, ref.subject, ref.subject != ""
}

func (c *fakeCP) LoginProvider(ctx context.Context) string {
	ref, _ := ctx.Value(loginRefKey{}).(loginRef)
	return ref.provider
}

func (c *fakeCP) UpsertIdentity(ctx context.Context, id Identity) (store.Identity, error) {
	return c.store.UpsertIdentity(ctx, id.Email, id.Key, "")
}

func (c *fakeCP) IdentityError(err error) *APIError { return internalErr(err) }

func (c *fakeCP) Memberships(ctx context.Context, ident store.Identity) ([]store.MembershipView, *APIError) {
	ms, err := c.store.ListMemberships(ctx, ident.ID)
	if err != nil {
		return nil, internalErr(err)
	}
	if len(ms) == 0 {
		return nil, &APIError{http.StatusForbidden, "not_provisioned", "no tenant membership; ask an administrator"}
	}
	return ms, nil
}

func (c *fakeCP) ClientIP(ctx context.Context) ClientIP {
	ip, _ := ctx.Value(clientIPKey{}).(ClientIP)
	return ip
}

func (c *fakeCP) RequestSource(r *http.Request) string {
	ip := c.ClientIP(r.Context())
	if !ip.OK {
		return "unknown"
	}
	if ip.IP.Is4() {
		return ip.IP.String()
	}
	p, _ := ip.IP.Prefix(64) // one network is one source, as in the real one
	return p.String()
}

func (c *fakeCP) WarnForwardedWithoutHops(*http.Request) {}

func (c *fakeCP) Runtime(store.Workspace) runtime.Runtime { return c.rt }

func (c *fakeCP) StreamKey() (ed25519.PrivateKey, string, bool) {
	return c.signKey, "v1", !c.signingOff
}

func (c *fakeCP) AgentClient() *http.Client { return &http.Client{Timeout: 5 * time.Second} }

func (c *fakeCP) DialAgent(ctx context.Context, network, addr string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}

func (c *fakeCP) WriteAgentHandshakeError(w http.ResponseWriter, resp *http.Response, fallback string) {
	if resp == nil {
		http.Error(w, fallback, http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (c *fakeCP) TrackMember(ctx context.Context, _ string) (context.Context, func()) {
	return context.WithCancel(ctx)
}

// TrackConnectionUntil counts the connection first and then writes the shared row, on registration
// and on release, which is the order the real one has: a write that is stuck leaves it counted.
func (c *fakeCP) TrackConnectionUntil(ctx context.Context, workspaceID string, notAfter time.Time) (func(), error) {
	remove := c.conns.add(workspaceID, notAfter)
	write := func(ctx context.Context) error {
		ts := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00") }
		now := time.Now()
		_, err := c.store.RecordWorkspaceActivity(ctx, workspaceID, ts(now), ts(notAfter), ts(now))
		return err
	}
	if err := write(ctx); err != nil {
		remove()
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			remove()
			fctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = write(fctx)
		})
	}, nil
}

func (c *fakeCP) ActivityError(error) *APIError {
	return &APIError{http.StatusServiceUnavailable, "activity_unavailable", "workspace activity could not be recorded"}
}

// fakePresence is the connections that hold a Workspace, each until its bound.
type fakePresence struct {
	mu   sync.Mutex
	seq  int
	held map[string]map[int]time.Time
}

func (p *fakePresence) add(ws string, notAfter time.Time) (remove func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held == nil {
		p.held = map[string]map[int]time.Time{}
	}
	if p.held[ws] == nil {
		p.held[ws] = map[int]time.Time{}
	}
	p.seq++
	id := p.seq
	p.held[ws][id] = notAfter
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.held[ws], id)
	}
}

// count is how many connections are registered, watched whether one of them holds ws at that time.
func (p *fakePresence) count(ws string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.held[ws])
}

func (p *fakePresence) watched(ws string, at time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, end := range p.held[ws] {
		if at.Before(end) {
			return true
		}
	}
	return false
}

type stubRuntime struct {
	endpoint string
	token    string
	state    string // "" = running
}

func (s stubRuntime) Start(context.Context) error { return nil }
func (s stubRuntime) Stop(context.Context) error  { return nil }
func (s stubRuntime) State(context.Context) string {
	if s.state != "" {
		return s.state
	}
	return "running"
}
func (s stubRuntime) Endpoint() string { return s.endpoint }
func (s stubRuntime) Token() string    { return s.token }
func (s stubRuntime) Name() string     { return "stub" }
