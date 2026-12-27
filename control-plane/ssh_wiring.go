package main

// ssh_wiring.go — the seam onto Workspace SSH (internal/sshsrv): the implementation of its CP. No
// product logic belongs here.

import (
	"context"
	"crypto/ed25519"
	"net"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// sshCPAdapter answers sshsrv.CP from the manager. It reads the manager's values at each call,
// because a test may change them after the adapter was made. brand is the resolver it was made with
// (for the routes, the one in config); the resolver looks its settings up at each get.
type sshCPAdapter struct {
	m     *manager
	brand *brandResolver
}

// ssh is Workspace SSH on this manager. It is made at each call and shares m.sshState, so the zero
// manager of a test has a working one.
func (m *manager) ssh() *sshsrv.Service {
	return sshsrv.New(sshCPAdapter{m, m.brand}, &m.sshState)
}

func registerSSHSigninRoutes(mux *http.ServeMux, cfg config) {
	sshsrv.Register(mux, sshsrv.New(sshCPAdapter{cfg.mgr, cfg.brand}, &cfg.mgr.sshState))
}

func sshErr(e *apiError) *sshsrv.APIError {
	if e == nil {
		return nil
	}
	return &sshsrv.APIError{Status: e.status, Code: e.code, Message: e.message}
}

func (c sshCPAdapter) Store() store.Store    { return c.m.store }
func (c sshCPAdapter) PublicBaseURL() string { return c.m.publicBaseURL }

func (c sshCPAdapter) Brand(ctx context.Context) (hex, label string) {
	b := c.brand.get(ctx)
	return b.hex, b.label
}

func (c sshCPAdapter) WithMembership(h func(http.ResponseWriter, *http.Request, store.Identity, store.MembershipView)) http.HandlerFunc {
	return memberAuth{c.m}.withMembership(h)
}

func (c sshCPAdapter) ExemptFromAuth(paths ...string) { exemptExact(paths...) }

func (c sshCPAdapter) ResolveIdentity(r *http.Request) sshsrv.Identity {
	id := c.m.resolveIdentity(r)
	return sshsrv.Identity{Key: id.key, Email: id.email}
}

func (c sshCPAdapter) LoginSubject(ctx context.Context) (provider, subject string, ok bool) {
	ref, ok := loginRefFrom(ctx)
	return ref.provider, ref.subject, ok
}

func (c sshCPAdapter) LoginProvider(ctx context.Context) string { return sessionProviderFrom(ctx) }

func (c sshCPAdapter) UpsertIdentity(ctx context.Context, id sshsrv.Identity) (store.Identity, error) {
	return c.m.upsertIdentity(ctx, id.Email, id.Key, c.m.roleHintFor(id.Email))
}

func (c sshCPAdapter) IdentityError(err error) *sshsrv.APIError { return sshErr(identityErr(err)) }

func (c sshCPAdapter) Memberships(ctx context.Context, ident store.Identity) ([]store.MembershipView, *sshsrv.APIError) {
	ms, aerr := c.m.membershipsFor(ctx, ident)
	return ms, sshErr(aerr)
}

func (c sshCPAdapter) ClientIP(ctx context.Context) sshsrv.ClientIP {
	ip := clientIPFrom(ctx)
	return sshsrv.ClientIP{IP: ip.IP, OK: ip.OK}
}

func (c sshCPAdapter) RequestSource(r *http.Request) string { return registerSource(r) }

func (c sshCPAdapter) WarnForwardedWithoutHops(r *http.Request) { warnSSHForwardedWithoutHops(r) }

func (c sshCPAdapter) Runtime(ws store.Workspace) runtime.Runtime {
	return c.m.runtimeFor(ws, noSecretKeys)
}

func (c sshCPAdapter) StreamKey() (ed25519.PrivateKey, string, bool) {
	v := memberOriginKeyVersion()
	if v <= 0 {
		return nil, "", false
	}
	return memberOriginKey(c.m.tokenSignMaster(), v), memberOriginKID(v), true
}

func (c sshCPAdapter) AgentClient() *http.Client { return agentStatsClient }

func (c sshCPAdapter) DialAgent(ctx context.Context, network, addr string) (net.Conn, error) {
	return dialAgent(ctx, network, addr)
}

func (c sshCPAdapter) WriteAgentHandshakeError(w http.ResponseWriter, resp *http.Response, fallback string) {
	writeAgentHandshakeError(w, resp, fallback)
}

func (c sshCPAdapter) TrackMember(ctx context.Context, membershipID string) (context.Context, func()) {
	return c.m.memberConns.track(ctx, membershipID)
}

func (c sshCPAdapter) TrackConnectionUntil(ctx context.Context, workspaceID string, notAfter time.Time) (func(), error) {
	return c.m.trackWorkspaceConnectionUntil(ctx, workspaceID, notAfter)
}

func (c sshCPAdapter) ActivityError(err error) *sshsrv.APIError {
	return sshErr(workspaceActivityAPIError(err))
}
