package main

// mcp_wiring.go carries only the wiring for the MCP family (`internal/mcpsrv`): the 26
// `mcpsrv.CP` implementations and the one error repack that form the mcpsrv -> main seam.
// mcpsrv cannot import main, so this is the only way across. The MCP catalog's seam
// (`internal/mcpcatalogsrv`) and the /mcp authorization server's (`internal/mcpoauth`) are here too.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/routepolicysrv"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/egressallow"
	"github.com/k-k1/agent-fleet/control-plane/internal/egresssrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalogsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpoauth"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/patscope"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- The seam adapter -----------------------------------------------------------------

// cpDeps implements mcpsrv.CP over the CP manager. Every method is a one-liner onto
// something that already existed; nothing here is new behaviour.
type cpDeps struct{ m *manager }

var _ mcpsrv.CP = cpDeps{}

func (d cpDeps) Store() store.Store             { return d.m.store }
func (d cpDeps) CallLog() *mcpsrv.CallLog       { return &d.m.mcpCalls }
func (d cpDeps) Custodian() mcpsrv.KeyCustodian { return d.m.custodian }
func (d cpDeps) Master32() []byte               { return d.m.master32 }
func (d cpDeps) TokenSignMaster() []byte        { return d.m.tokenSigningRoot() }
func (d cpDeps) BridgeKeyFor(ctx context.Context, signKey []byte, token string) ([]byte, bool) {
	return d.m.bridgeKeyFor(ctx, signKey, token)
}
func (d cpDeps) EvictMembershipCache(mid string)  { d.m.evictMembershipCache(mid) }
func (d cpDeps) TenantSel(r *http.Request) string { return tenantSel(r) }
func (d cpDeps) ScopeRank(scope string) int       { return patscope.Rank(scope) }
func (d cpDeps) HashPAT(token string) string      { return hashPAT(token) }
func (d cpDeps) ServerIdentity(ctx context.Context) mcpsrv.ServerIdentity {
	return mcpsrv.ServerIdentity{
		Version:       buildVersion,
		BrandLabel:    d.m.brand.get(ctx).label,
		PublicBaseURL: d.m.publicBaseURL,
	}
}
func (d cpDeps) EgressDefaults() []string { return egresssrv.Builtin(d.m.workspaceFacingURLs()...) }
func (d cpDeps) StopWorkspaceByMembership(ctx context.Context, mid string) error {
	return d.m.stopWorkspaceByMembership(ctx, mid)
}

func (d cpDeps) RuntimeFor(ws store.Workspace, secretKey string, extraEnv ...string) runtime.Runtime {
	return d.m.runtimeFor(ws, runtime.SecretKeys{Key: secretKey}, extraEnv...)
}

func (d cpDeps) WorkspaceStateByMembership(ctx context.Context, mid string) (string, string) {
	return d.m.workspaceStateByMembership(ctx, mid)
}

func (d cpDeps) ResizeHomeByMembership(ctx context.Context, mid string) (runtime.HomeResize, error) {
	return d.m.resizeHomeByMembership(ctx, mid)
}

func (d cpDeps) ResolveWorkspaceSize(ctx context.Context, ws store.Workspace) (int64, int, int) {
	return d.m.resolveWorkspaceSize(ctx, ws)
}

func (d cpDeps) ResolveSlotClass(ctx context.Context, ws store.Workspace) (string, string) {
	return d.m.resolveSlotClass(ctx, ws)
}

func (d cpDeps) CountRunningInTenant(ctx context.Context, tenantID string) (int, error) {
	return d.m.countRunningInTenant(ctx, tenantID)
}

func (d cpDeps) HostStats() (float64, int, uint64, uint64) { return readHostStats() }

func (d cpDeps) TenantLimits(raw string) (maxWorkspaces, maxSessions int) {
	l := parseLimits(raw)
	return l.MaxWorkspaces, l.MaxSessions
}

func (d cpDeps) TenantAdminFor(w http.ResponseWriter, r *http.Request, slug string) (store.Identity, store.Tenant, bool) {
	return memberAuth{d.m}.tenantAdminFor(w, r, slug)
}

// BearerEntryAllowed is the per-use allowlist re-check for PATs and OAuth grants. A store error
// answers true: a hiccup must not revoke working credentials, and the next call asks again.
func (d cpDeps) BearerEntryAllowed(ctx context.Context, identityID string) bool {
	if d.m.bearerEntryAllowed == nil {
		return true
	}
	ident, ok, err := d.m.store.GetIdentityByID(ctx, identityID)
	if err != nil {
		return true
	}
	if !ok {
		return false
	}
	// The snapshot is taken before the judgment: only what existed then is revoked, so a
	// credential minted while the provider was being asked survives (see LiveBearersOfIdentity).
	set, err := d.m.store.LiveBearersOfIdentity(ctx, identityID)
	if err != nil {
		return true
	}
	if d.m.bearerEntryAllowed(ctx, ident) {
		return true
	}
	_ = d.m.store.RevokeBearerSet(ctx, identityID, "no longer allowed to sign in", set)
	return false
}

// ResolveByMembership converts the CP's per-request resolution to the two fields
// mcpsrv reads. A nil *resolved must stay nil on the far side — returning an empty
// Resolved would hand the tools a zero runtime instead of the error.
func (d cpDeps) ResolveByMembership(ctx context.Context, identityID, membershipID string) (*mcpsrv.Resolved, *mcpsrv.APIError) {
	res, aerr := d.m.resolveByMembership(ctx, identityID, membershipID)
	if res == nil {
		return nil, mcpAPIError(aerr)
	}
	return &mcpsrv.Resolved{RT: res.rt, MV: res.mv}, mcpAPIError(aerr)
}

func (d cpDeps) AgentSessions(ctx context.Context, rt runtime.Runtime) ([]mcpsrv.Session, error) {
	list, err := d.m.agentSessions(ctx, rt)
	if err != nil {
		return nil, err
	}
	out := make([]mcpsrv.Session, 0, len(list))
	for _, s := range list {
		out = append(out, mcpsrv.Session{Name: s.Name, Display: s.Display, Kind: s.Kind, Label: s.Label, Alive: s.Alive})
	}
	return out, nil
}

func (d cpDeps) AgentText(ctx context.Context, rt runtime.Runtime, method, path string, body []byte) (string, error) {
	return agentText(ctx, rt, method, path, body)
}

func (d cpDeps) ProvidedRouteErr(ctx context.Context, membershipID, route string) error {
	if aerr := providedRouteCreateRefusal(ctx, membershipID, route); aerr != nil {
		return errors.New(aerr.message)
	}
	return nil
}

func (d cpDeps) RoutePolicyErr(ctx context.Context, mv store.MembershipView, rt runtime.Runtime, kind, route string) error {
	if aerr := routePolicyCreateRefusal(ctx, d.m.store, mv.TenantID, route); aerr != nil {
		return errors.New(aerr.message)
	}
	if aerr := agentPolicyRefusal(ctx, d.m.store, mv.TenantID, kind, rt); aerr != nil {
		return errors.New(aerr.message)
	}
	return nil
}

func (d cpDeps) HiddenKinds(ctx context.Context, tenantID string) (map[string]bool, error) {
	v, err := routepolicysrv.TenantPolicy(ctx, d.m.store, tenantID)
	if routepolicysrv.Unsettled(err) {
		return nil, fmt.Errorf("%w: %w", mcpsrv.ErrPolicyUnsettled, err)
	}
	if err != nil {
		return nil, err
	}
	return v.HiddenKinds(), nil
}

func (d cpDeps) AllowedRoutes(ctx context.Context, tenantID string) (map[string][]string, error) {
	v, err := routepolicysrv.TenantPolicy(ctx, d.m.store, tenantID)
	if err != nil {
		return nil, err
	}
	return v.AllowedRoutes(), nil
}

func (d cpDeps) ScheduleGuardErr(ctx context.Context, membershipID, repoName, sessionName string) error {
	return scheduleGuardErr(ctx, d.m.store, membershipID, repoName, sessionName)
}

// mcpAPIError converts the CP's apiError (unexported fields) to the seam's copy.
func mcpAPIError(e *apiError) *mcpsrv.APIError {
	if e == nil {
		return nil
	}
	return &mcpsrv.APIError{Status: e.status, Code: e.code, Message: e.message}
}

// cpMCPCatalog is internal/mcpcatalogsrv's view of the CP: the store and the member and
// tenant-admin gates.
type cpMCPCatalog struct{ memberAuth }

var _ mcpcatalogsrv.CP = cpMCPCatalog{}

func (c cpMCPCatalog) Store() store.Store { return c.mgr.store }

func (c cpMCPCatalog) MemberFor(w http.ResponseWriter, r *http.Request) (store.Identity, store.MembershipView, bool) {
	var (
		ident store.Identity
		mv    store.MembershipView
		ok    bool
	)
	c.withMembership(func(_ http.ResponseWriter, _ *http.Request, i store.Identity, m store.MembershipView) {
		ident, mv, ok = i, m, true
	})(w, r)
	return ident, mv, ok
}

func (c cpMCPCatalog) TenantAdminFor(w http.ResponseWriter, r *http.Request, slug string) (store.Identity, store.Tenant, bool) {
	return c.tenantAdminFor(w, r, slug)
}

// catalogAddAnswerMax is the most of the Agent's catalog add answer the CP reads: the Agent
// keeps its answer within the same bound (mcpx.CatalogAddMaxAnswer; TestCatalogAnswerBoundMatchesTheCP
// in workspace/agent holds the two equal).
const catalogAddAnswerMax = 512 << 10

// catalogAddAgentBudget bounds the Agent's catalog add: its connection test, the OAuth metadata
// lookup and the store. Within agentHTTPClient's own timeout.
const catalogAddAgentBudget = 90 * time.Second

// AddToWorkspace is the MCP catalog add's call to the Agent (POST /mcp-servers/catalog), signed as
// the member's own request: the route refuses anything else, so a session holding the Agent token
// cannot add a catalog definition with a reference it wrote. Only the workspace of the membership
// the add began with, while it runs: the connection test runs there, and is not worth starting a
// workspace for.
//
// The resolution is pinned rather than taken from the request again: the Registry and mcporigin
// reads before this call take seconds, and a caller without a tenant selection whose only
// membership changed meanwhile would otherwise be judged under one tenant's policy and added to
// another tenant's workspace.
func (c cpMCPCatalog) AddToWorkspace(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView,
	judge func(context.Context) ([]byte, bool), answered func(context.Context, mcpcatalogsrv.AgentAnswer)) bool {
	res, aerr := c.mgr.buildResolved(r.Context(), ident, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return false
	}
	// Filed under the membership: removing it ends the add. The second context outlives a client
	// that goes away, so a definition the Agent stores is still audited.
	ctx, kept, untrack := c.mgr.memberConns.trackBoth(r.Context(), true, mv.MembershipID)
	defer untrack()
	return c.agentCatalogCall(w, ctx, kept, res, false, judge, answered)
}

// ProbeInWorkspace is the tenant distribution's connection test (POST /mcp-servers/catalog/probe)
// in the administrator's own workspace, signed as the administrator's request, as AddToWorkspace
// is for the member's add: the route refuses anything else, so a session holding the Agent token
// cannot answer for the issuer a tenant definition records.
func (c cpMCPCatalog) ProbeInWorkspace(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView,
	judge func(context.Context) ([]byte, bool), answered func(context.Context, mcpcatalogsrv.AgentAnswer)) bool {
	res, aerr := c.mgr.buildResolved(r.Context(), ident, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return false
	}
	ctx, kept, untrack := c.mgr.memberConns.trackBoth(r.Context(), true, mv.MembershipID)
	defer untrack()
	return c.agentCatalogCall(w, ctx, kept, res, true, judge, answered)
}

// AdminMembership is ident's own membership in the tenant, active or not, when it has a
// workspace: the workspace checks that follow refuse one that cannot run the test. Without a
// workspace row it answers none, because buildResolved would create one and the distribution
// would answer "not running" for a workspace the administrator never opened.
func (c cpMCPCatalog) AdminMembership(ctx context.Context, ident store.Identity, tenantID string) (store.MembershipView, bool, error) {
	ms, err := c.mgr.store.ListMemberships(ctx, ident.ID)
	if err != nil {
		return store.MembershipView{}, false, err
	}
	for _, m := range ms {
		if m.TenantID != tenantID {
			continue
		}
		_, ok, err := c.mgr.store.GetWorkspaceByMembership(ctx, m.MembershipID)
		if err != nil || !ok {
			return store.MembershipView{}, false, err
		}
		return m, true, nil
	}
	return store.MembershipView{}, false, nil
}

func (c cpMCPCatalog) IsTenantAdmin(ctx context.Context, ident store.Identity, tenantID string) bool {
	return c.mgr.tenantAdminFor(ctx, ident, tenantID)
}

// DistributeConfirmKey derives the confirmation key from the token-signing master, so every
// replica signs and checks alike and the master itself never signs a confirmation.
func (c cpMCPCatalog) DistributeConfirmKey() []byte {
	mac := hmac.New(sha256.New, c.mgr.tokenSignMaster())
	mac.Write([]byte("agent-fleet mcp-catalog distribute confirmation v1"))
	return mac.Sum(nil)
}

func (c cpMCPCatalog) CreateCatalogDefinition(ctx context.Context, t store.Tenant, createdBy string, d mcpcatalogsrv.TenantCatalogDef) (store.MCPServerRow, *mcpcatalogsrv.APIError) {
	row, aerr := mcpsrv.NewServerAPI(cpDeps{c.mgr}).CreateCatalogDefinition(ctx, t, createdBy, mcpsrv.CatalogDefinition{
		Name: d.Name, Label: d.Label, Assistant: d.Assistant, Session: d.Session, Kinds: d.Kinds, Ref: d.Ref})
	return row, catalogDefErr(aerr)
}

func (c cpMCPCatalog) AdoptCatalogDefinition(ctx context.Context, t store.Tenant, id string, revision int64, ref store.MCPServerCatalog) (store.MCPServerRow, *mcpcatalogsrv.APIError) {
	row, aerr := mcpsrv.NewServerAPI(cpDeps{c.mgr}).AdoptCatalogDefinition(ctx, t, id, revision, ref)
	return row, catalogDefErr(aerr)
}

func catalogDefErr(e *mcpsrv.APIError) *mcpcatalogsrv.APIError {
	if e == nil {
		return nil
	}
	return &mcpcatalogsrv.APIError{Status: e.Status, Code: e.Code, Message: e.Message}
}

// agentCatalogCall is AddToWorkspace (probe false) or ProbeInWorkspace (probe true) for the
// resolved workspace res. ctx ends with the request, kept only with the membership's removal (or
// the call's return).
func (c cpMCPCatalog) agentCatalogCall(w http.ResponseWriter, ctx, kept context.Context, res *resolved, probe bool,
	judge func(context.Context) ([]byte, bool), answered func(context.Context, mcpcatalogsrv.AgentAnswer)) bool {
	// Read after the filing above, so a removal committed before it is seen here and one
	// committed after it cancels kept. The tenant's sign-in method and network rules are applied
	// again too, as the request's own resolution applies them: an admin may have changed them
	// while the add read the Registry.
	mv, aerr := c.stillMember(ctx, res.ident, res.mv)
	if aerr == nil {
		aerr = c.mgr.checkTenantProvider(ctx, mv)
	}
	if aerr == nil {
		aerr = c.mgr.checkTenantIP(ctx, res.ident, mv)
	}
	if aerr != nil {
		writeAPIErr(w, aerr)
		return false
	}
	if res.ws.MembershipID == "" || res.ws.MembershipID != res.mv.MembershipID {
		writeAPIErr(w, &apiError{http.StatusForbidden, "forbidden", "only the workspace's own member can add a server to it"})
		return false
	}
	if res.rt.State(ctx) != "running" {
		writeAPIErr(w, &apiError{http.StatusConflict, "workspace_not_running",
			"start the workspace to add the server: its connection test runs there"})
		return false
	}
	body, ok := judge(ctx)
	if !ok {
		return false
	}
	agentPath := "/mcp-servers/catalog"
	if probe {
		agentPath = "/mcp-servers/catalog/probe"
	}
	mark, aerr := c.mgr.memberOriginSign(res, http.MethodPost, agentPath, "", body, time.Now())
	if aerr != nil {
		writeAPIErr(w, aerr)
		return false
	}
	actx, cancel := context.WithTimeout(kept, catalogAddAgentBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodPost, res.rt.Endpoint()+agentPath, bytes.NewReader(body))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	if mark != "" {
		req.Header.Set(memberOriginHeader, mark)
	}
	if tok := res.rt.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	hr, err := agentHTTPClient.Do(req)
	if err != nil {
		// The error names the workspace's internal address: it goes to the log, not the member.
		log.Printf("mcp catalog: add in workspace %s: %v", res.ws.ID, err)
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_unreachable", "the workspace could not be reached"})
		return false
	}
	defer hr.Body.Close()
	b, err := io.ReadAll(io.LimitReader(hr.Body, catalogAddAnswerMax+1))
	complete := err == nil && len(b) <= catalogAddAnswerMax
	if len(b) > catalogAddAnswerMax {
		b = b[:catalogAddAnswerMax]
	}
	answered(kept, mcpcatalogsrv.AgentAnswer{Status: hr.StatusCode, Body: b, Complete: complete})
	return true
}

// catalogRefsBudget bounds the Agent's list read for the catalog status, catalogRefsAnswerMax its
// size: the whole list, every definition with its masked fields, read to find the references.
const (
	catalogRefsBudget    = 15 * time.Second
	catalogRefsAnswerMax = 4 << 20
)

// CatalogRefs reads the member's own definitions made from the catalog from their Agent's
// list, so that the status answers for no version the member holds no definition of. The
// resolution is the request's own, as the list relay's is.
func (c cpMCPCatalog) CatalogRefs(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView) ([]mcpcatalogsrv.CatalogRef, bool) {
	res, aerr := c.mgr.buildResolved(r.Context(), ident, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return nil, false
	}
	return c.agentCatalogRefs(w, r.Context(), res)
}

// agentCatalogList is the part of the Agent's GET /mcp-servers answer the status reads.
type agentCatalogList struct {
	Servers []struct {
		ID         string `json:"id"`
		Origin     string `json:"origin"`
		CatalogRef *struct {
			Registry    string `json:"registry"`
			Name        string `json:"name"`
			Version     string `json:"version"`
			RemoteIndex int    `json:"remoteIndex"`
			URL         string `json:"url"`
			Issuer      string `json:"issuer"`
			NoOAuth     bool   `json:"noOAuth"`
			Lost        bool   `json:"lost"`
		} `json:"catalogRef"`
	} `json:"servers"`
}

// agentCatalogRefs is CatalogRefs for the resolved workspace res: the member's own user
// definitions with a catalog reference the Agent still holds whole (a lost one is neither
// signed in to nor checked).
func (c cpMCPCatalog) agentCatalogRefs(w http.ResponseWriter, ctx context.Context, res *resolved) ([]mcpcatalogsrv.CatalogRef, bool) {
	if res.ws.MembershipID == "" || res.ws.MembershipID != res.mv.MembershipID {
		writeAPIErr(w, &apiError{http.StatusForbidden, "forbidden", "only the workspace's own member can read its definitions"})
		return nil, false
	}
	if res.rt.State(ctx) != "running" {
		writeAPIErr(w, &apiError{http.StatusConflict, "workspace_not_running",
			"start the workspace to see its definitions' catalog status: they are kept there"})
		return nil, false
	}
	actx, cancel := context.WithTimeout(ctx, catalogRefsBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodGet, res.rt.Endpoint()+"/mcp-servers", nil)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return nil, false
	}
	if tok := res.rt.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	hr, err := agentHTTPClient.Do(req)
	if err != nil {
		// The error names the workspace's internal address: it goes to the log, not the member.
		log.Printf("mcp catalog: list in workspace %s: %v", res.ws.ID, err)
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_unreachable", "the workspace could not be reached"})
		return nil, false
	}
	defer hr.Body.Close()
	b, err := io.ReadAll(io.LimitReader(hr.Body, catalogRefsAnswerMax+1))
	var list agentCatalogList
	if err != nil || hr.StatusCode != http.StatusOK || len(b) > catalogRefsAnswerMax || json.Unmarshal(b, &list) != nil {
		log.Printf("mcp catalog: list in workspace %s: status %d, %d bytes", res.ws.ID, hr.StatusCode, len(b))
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_unreachable", "the workspace's answer could not be read"})
		return nil, false
	}
	out := []mcpcatalogsrv.CatalogRef{}
	for _, s := range list.Servers {
		ref := s.CatalogRef
		if s.Origin != "user" || ref == nil || ref.Lost || ref.Name == "" || ref.Version == "" {
			continue
		}
		out = append(out, mcpcatalogsrv.CatalogRef{ID: s.ID, Registry: ref.Registry, Name: ref.Name, Version: ref.Version,
			RemoteIndex: ref.RemoteIndex, URL: ref.URL, Issuer: ref.Issuer, NoOAuth: ref.NoOAuth})
	}
	return out, true
}

// stillMember checks that mv is still one of ident's memberships, in the same tenant, and returns
// it as it stands now.
func (c cpMCPCatalog) stillMember(ctx context.Context, ident store.Identity, mv store.MembershipView) (store.MembershipView, *apiError) {
	ms, err := c.mgr.store.ListMemberships(ctx, ident.ID)
	if err != nil {
		return store.MembershipView{}, internalErr(err)
	}
	for _, m := range ms {
		if m.MembershipID == mv.MembershipID && m.TenantID == mv.TenantID {
			return m, nil
		}
	}
	return store.MembershipView{}, &apiError{http.StatusForbidden, "membership_removed", "membership was removed"}
}

// catalogEgressHost is host as an allowlist entry for exactly that host. The catalog's hosts are
// the ones the server dials, never a request for a whole domain or a TCP passthrough, so the
// .suffix, *.wildcard and tcp: forms the egress note accepts are refused here.
func catalogEgressHost(host string) (string, bool) {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || strings.HasPrefix(h, ".") || strings.HasPrefix(h, "*") || egressallow.IsTCPEntry(h) {
		return "", false
	}
	entry, aerr := egresssrv.NormalizeEntry(h)
	if aerr != nil {
		return "", false
	}
	return entry, true
}

// ProposeEgress is egresssrv.ProposeEntry for one host the catalog add's server dials. A host that is
// not an allowlist entry, or a full queue of requests, is reported, not an error: the add itself
// stands, and the member can still ask for it from the egress note.
func (c cpMCPCatalog) ProposeEgress(ctx context.Context, ident store.Identity, mv store.MembershipView, host, reason string) (mcpcatalogsrv.EgressProposal, error) {
	entry, ok := catalogEgressHost(host)
	if !ok {
		return mcpcatalogsrv.EgressProposal{Host: host, State: "invalid"}, nil
	}
	p, aerr := egresssrv.ProposeEntry(ctx, c.mgr.store, ident, mv, entry, reason)
	switch {
	case aerr == nil:
		return mcpcatalogsrv.EgressProposal{Host: entry, State: p.State, ID: p.ID}, nil
	case aerr.Code == egresssrv.CodeTooMany:
		return mcpcatalogsrv.EgressProposal{Host: entry, State: "capped"}, nil
	default:
		return mcpcatalogsrv.EgressProposal{}, errors.New(aerr.Code + ": " + aerr.Message)
	}
}

// --- The authorization server of /mcp ---------------------------------------------------

// mcpOAuthAdapter answers mcpoauth.CP from the manager. It reads the manager's values at each call,
// because a test may change them after the adapter was made. brand is the resolver it was made with
// (for the routes, the one in config); the resolver looks its settings up at each get.
type mcpOAuthAdapter struct {
	m     *manager
	brand *brandResolver
}

func registerMCPOAuthRoutes(mux *http.ServeMux, cfg config) *mcpoauth.API {
	a := mcpoauth.New(mcpOAuthAdapter{cfg.mgr, cfg.brand}, &cfg.mgr.mcpOAuth, mcpoauth.SwitchesFromEnv())
	a.Mount(mux)
	return a
}

func newMCPConnected(m *manager) mcpoauth.Connected {
	return mcpoauth.NewConnected(mcpOAuthAdapter{m, m.brand}, &m.mcpOAuth)
}

func (d mcpOAuthAdapter) Store() store.Store       { return d.m.store }
func (d mcpOAuthAdapter) PublicBaseURL() string    { return d.m.publicBaseURL }
func (d mcpOAuthAdapter) CallLog() *mcpsrv.CallLog { return &d.m.mcpCalls }

func (d mcpOAuthAdapter) Brand(ctx context.Context) (hex, label string) {
	b := d.brand.get(ctx)
	return b.hex, b.label
}

func (d mcpOAuthAdapter) ExemptFromAuth(paths ...string) { exemptExact(paths...) }

func (d mcpOAuthAdapter) Member(r *http.Request) (store.Identity, []store.MembershipView, *mcpoauth.APIError) {
	id := d.m.resolveIdentity(r)
	if id.key == "" {
		return store.Identity{}, nil, &mcpoauth.APIError{Status: http.StatusUnauthorized, Code: "unauthenticated", Message: "no gateway identity"}
	}
	ident, err := d.m.upsertIdentity(r.Context(), id.email, id.key, d.m.roleHintFor(id.email))
	if err != nil {
		return store.Identity{}, nil, mcpOAuthErr(identityErr(err))
	}
	ms, aerr := d.m.membershipsFor(r.Context(), ident)
	return ident, ms, mcpOAuthErr(aerr)
}

func mcpOAuthErr(e *apiError) *mcpoauth.APIError {
	if e == nil {
		return nil
	}
	return &mcpoauth.APIError{Status: e.status, Code: e.code, Message: e.message}
}

func (d mcpOAuthAdapter) MembershipUsable(ctx context.Context, ident store.Identity, mv store.MembershipView) bool {
	return d.m.checkTenantProvider(ctx, mv) == nil && d.m.checkTenantIP(ctx, ident, mv) == nil
}

func (d mcpOAuthAdapter) RequestSource(r *http.Request) string { return registerSource(r) }

// --- Sign-in to registered MCP servers ----------------------------------------------------

// mcpSignInAdapter answers mcpsignin.CP. It needs config beside the manager: the session of a
// callback's browser is checked there.
type mcpSignInAdapter struct{ c config }

func newMCPSignIn(c config) mcpsignin.API { return mcpsignin.New(mcpSignInAdapter{c}) }

func (d mcpSignInAdapter) Store() store.Store        { return d.c.mgr.store }
func (d mcpSignInAdapter) PublicBaseURL() string     { return d.c.mgr.publicBaseURL }
func (d mcpSignInAdapter) AgentClient() *http.Client { return agentHTTPClient }

func (d mcpSignInAdapter) ClientName(ctx context.Context) string {
	return d.c.brand.get(ctx).name("Agent Fleet")
}

func (d mcpSignInAdapter) CallbackCaller(r *http.Request) (store.Identity, bool) {
	return d.c.callbackCaller(r)
}

func (d mcpSignInAdapter) Workspace(ctx context.Context, identityID, membershipID string) (agentsignin.Workspace, bool) {
	res, aerr := d.c.mgr.resolveByMembership(ctx, identityID, membershipID)
	if aerr != nil {
		return agentsignin.Workspace{}, false
	}
	return signInWorkspace(res), true
}

func signInWorkspace(res *resolved) agentsignin.Workspace {
	return agentsignin.Workspace{RT: res.rt, ID: res.ws.ID, Ident: res.ident, MV: res.mv}
}

// onSignInWorkspace is a sign-in handler for memberAuth.withResolved.
func onSignInWorkspace(h func(http.ResponseWriter, *http.Request, agentsignin.Workspace)) func(http.ResponseWriter, *http.Request, *resolved) {
	return func(w http.ResponseWriter, r *http.Request, res *resolved) { h(w, r, signInWorkspace(res)) }
}
