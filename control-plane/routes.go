package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/assistfacts"
	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/localredirect"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalogsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/memosrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/pushsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/routepolicysrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/teamsauth"
	"github.com/k-k1/agent-fleet/control-plane/internal/teamssignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/watchingress"
	"github.com/k-k1/agent-fleet/control-plane/internal/workitemsrv"
)

// buildMux returns a mux with every CP route registered, spread over per-feature
// register functions (docs/log/23 P2-W1). Keeping it out of main() is what lets a test
// drive the real route table through httptest. Wrapping it in the auth gate (authGate)
// or in logRequests is the caller's job (main / the test).
func buildMux(cfg config) *http.ServeMux {
	mux := http.NewServeMux()
	registerAuthRoutes(mux, cfg)
	registerTenantAdminRoutes(mux, cfg)
	registerPATRoutes(mux, cfg)
	registerMCPRoutes(mux, cfg)
	// The Workspace SSH sign-in (ADR 0152) is its own flow, served only with AF_SSH=1.
	registerSSHSigninRoutes(mux, cfg)
	registerWorkspaceRoutes(mux, cfg)
	// Engine routes build the engine registry; events routes need that SAME registry for the
	// `engines` stream (ADR 0084 decision 1), so this one has to run first and hand it down
	// through cfg rather than each building (and running) its own.
	cfg.engineReg = registerEngineRoutes(mux, cfg)
	registerProvidedRouteRoutes(mux, cfg)
	// The credential policy's administration (ADR 0138 M1, internal/routepolicysrv).
	routepolicysrv.Register(mux, cpRoutePolicy{memberAuth{cfg.mgr}})
	registerEventsRoutes(mux, cfg)
	registerSessionRoutes(mux, cfg)
	registerAgentRelays(mux, cfg)
	handoff := registerSessionShareRoutes(mux, cfg)
	registerChatRoutes(mux, cfg)
	registerTTSRoutes(mux, cfg)
	registerSSMRoutes(mux, cfg)
	registerGCPRoutes(mux, cfg)
	registerMemoRoutes(mux, cfg)
	registerInboxRoutes(mux, cfg)
	registerWorkItemRoutes(mux, cfg)
	registerAssistantFactRoutes(mux, cfg, handoff)
	registerScheduleRoutes(mux, cfg)
	registerWatchIngressRoutes(mux, cfg)
	registerMCPServerRoutes(mux, cfg)
	registerNotificationRoutes(mux, cfg)
	registerPushRoutes(mux, cfg)
	registerLimitBoardRoutes(mux, cfg)
	registerLimitHistoryRoutes(mux, cfg)
	registerUpdateRoutes(mux, cfg)
	registerRepoFSRoutes(mux, cfg)
	registerAgentEnvRoutes(mux, cfg)
	registerConnectionRoutes(mux, cfg)
	registerInternalGitRoutes(mux, cfg)
	registerBrowserRoutes(mux, cfg)
	registerDrawioStencilRoutes(mux, cfg)
	registerBrandAdminRoutes(mux, cfg)
	registerTerminalPreviewRoutes(mux, cfg)
	registerDevIdPRoutes(mux, cfg)
	registerDevIdPAdminRoutes(mux, cfg)
	registerReleaseNoticeRoutes(mux, cfg)
	registerLegacyRedirect(mux)
	registerStatic(mux, cfg)
	return mux
}

func registerNotificationRoutes(mux *http.ServeMux, cfg config) {
	n := newNotificationAPI(cfg.mgr)
	mux.HandleFunc("GET /api/notifications", n.withResolved(n.list))
	mux.HandleFunc("POST /api/notifications/seen", n.withMembership(n.seen))
	mux.HandleFunc("POST /api/notifications/usage-observations", n.withMembership(n.observeUsage))
}

// Web Push subscriptions (#4750). Registered only with AF_WEB_PUSH=true; the service itself is
// built at start-up and answers 503 when its key is missing.
func registerPushRoutes(mux *http.ServeMux, cfg config) {
	if !pushsrv.Enabled() {
		return
	}
	a := memberAuth{cfg.mgr}
	mux.HandleFunc("GET /api/push/config", a.withMembership(func(w http.ResponseWriter, _ *http.Request, _ store.Identity, _ store.MembershipView) {
		cfg.mgr.push.Config(w)
	}))
	mux.HandleFunc("GET /api/push/subscriptions", a.withMembership(func(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
		cfg.mgr.push.List(w, r, mv.MembershipID)
	}))
	mux.HandleFunc("POST /api/push/subscriptions", a.withMembership(func(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
		cfg.mgr.push.Subscribe(w, r, mv.MembershipID)
	}))
	mux.HandleFunc("DELETE /api/push/subscriptions/{id}", a.withMembership(func(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
		cfg.mgr.push.Remove(w, r, mv.MembershipID, r.PathValue("id"))
	}))
	// Per-kind opt-out, stored server-side so the Control Plane can honour it while no Console is open.
	mux.HandleFunc("GET /api/push/prefs", a.withMembership(func(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
		cfg.mgr.push.GetPrefs(w, r, mv.MembershipID)
	}))
	mux.HandleFunc("PUT /api/push/prefs", a.withMembership(func(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
		cfg.mgr.push.PutPrefs(w, r, mv.MembershipID)
	}))
	// A Console reports the session on screen so the phone is not buzzed for it.
	mux.HandleFunc("POST /api/push/viewing", a.withMembership(func(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
		cfg.mgr.push.Viewing(w, r, mv.MembershipID)
	}))
	// Sign-out: reachable without a session, because the Console calls it as the session ends; the
	// subscription's own keys are the proof of owning the browser.
	exemptExact("/api/push/release")
	mux.HandleFunc("POST /api/push/release", func(w http.ResponseWriter, r *http.Request) {
		cfg.mgr.push.Release(w, r)
	})
}

// --- authGate exemption registry (docs/log/23 P2-W1) ---------------------------
// Paths reachable without a session were hardcoded in oauth_google.go and kept in sync
// with the route table by hand. Each register function now declares its own exemptions
// and authGate's isAuthExempt consults this registry. buildMux is called more than once
// from tests, so registration is idempotent (re-adding to a set).

var (
	authExemptMu       sync.Mutex
	authExemptExact    = map[string]bool{}
	authExemptPrefixes = map[string]bool{}
)

func exemptExact(paths ...string) {
	authExemptMu.Lock()
	defer authExemptMu.Unlock()
	for _, p := range paths {
		authExemptExact[p] = true
	}
}

func exemptPrefix(prefixes ...string) {
	authExemptMu.Lock()
	defer authExemptMu.Unlock()
	for _, p := range prefixes {
		authExemptPrefixes[p] = true
	}
}

// isAuthExempt reports whether the request path p is reachable without a session (consumed by
// authGate, oauth_google.go). The set is declared next to each route group below.
//
// p is the ESCAPED path (r.URL.EscapedPath()), the representation ServeMux routes by. It is
// reduced to the path the mux would reach — cleaned, each segment decoded on its own — and a
// segment that decodes to something containing "/" is never exempt: the mux keeps it inside one
// segment, so a prefix test on the decoded path would exempt a request the mux sends elsewhere.
func isAuthExempt(p string) bool {
	p, ok := canonicalRoutePath(p)
	return ok && isCanonicalExempt(p)
}

// isCanonicalExempt is isAuthExempt for a path already reduced by canonicalRoutePath.
func isCanonicalExempt(p string) bool {
	authExemptMu.Lock()
	defer authExemptMu.Unlock()
	if authExemptExact[p] {
		return true
	}
	for pre := range authExemptPrefixes {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// canonicalRoutePath maps an escaped request path to the plain path the exemption registry is
// written in, in the order ServeMux works: the ESCAPED path is cleaned first, then each segment
// is decoded on its own. It returns false for an invalid escape, for an encoded "/" inside a
// segment, and for a dot segment that only appears after decoding ("%2e%2e"): the mux does not
// fold those, so no exempt route can be assumed to be what it reaches.
func canonicalRoutePath(escaped string) (string, bool) {
	if escaped == "" {
		return "/", true
	}
	clean := path.Clean(escaped)
	if strings.HasSuffix(escaped, "/") && clean != "/" {
		clean += "/"
	}
	segs := strings.Split(clean, "/")
	for i, raw := range segs {
		seg, err := url.PathUnescape(raw)
		if err != nil || strings.Contains(seg, "/") || seg == "." || seg == ".." {
			return "", false
		}
		segs[i] = seg
	}
	return strings.Join(segs, "/"), true
}

// --- Per-feature route registration --------------------------------------------

// Health + CP-native OIDC login (AUTH=oauth) + identity. The login page, OAuth
// endpoints, health check and the login page's brand asset are reachable without
// a session; see oauth.go (flow/session) and oauth_oidc.go (the IdP client).
func registerAuthRoutes(mux *http.ServeMux, cfg config) {
	exemptExact("/login", "/healthz", "/readyz")
	// /login/<tenant-slug> is the per-tenant sign-in page (docs/log/61 §61.9.3) and is
	// reachable without a session, like /login itself.
	exemptPrefix("/oauth2/", "/brand/", "/login/")
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	// /readyz — liveness is not readiness. /healthz above says "ok" as long as the
	// process is up; on 2026-09-01 it did exactly that for fifteen minutes while RDS
	// rotated the password out from under the running task and every /api/* returned
	// 500. ALB targets healthy, ECS steady, CloudFormation unchanged, product dead.
	//
	// ⚠️ The ALB health check stays on /healthz on purpose (30-ingress.yaml
	// HealthCheckPath). Pointing it here would let a momentary RDS blip kill the CP
	// task, and the CP runs at desiredCount 1 — a restart loop bought in exchange for
	// a self-heal that store_postgres.go now performs without one.
	//
	// The body says nothing an unauthenticated caller should not see: no DSN, no
	// user, no SQLSTATE. Whoever can act on the detail can read the log.
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := cfg.mgr.store.Ping(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	// Build version + the images this deployment runs (docs/log/35 §35.6.1,
	// version_info.go). Deliberately NOT auth-exempt: /healthz is frozen
	// (restart-cp.sh compares the body to "ok" verbatim) and none of this should
	// leak to unauthenticated callers.
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, versionPayload(r.Context(), cfg.mgr))
	})
	mux.HandleFunc("GET /login", cfg.handleLogin)
	mux.HandleFunc("GET /login/{slug}", cfg.handleLogin) // per-tenant page (docs/log/61 §61.9.3)
	mux.HandleFunc("GET /oauth2/login", cfg.handleOAuthLogin)
	mux.HandleFunc("GET /oauth2/callback", cfg.handleOAuthCallback)
	mux.HandleFunc("GET /oauth2/logout", cfg.handleOAuthLogout)
	// Linking a second sign-in method to the account you are ALREADY signed in as
	// (docs/log/61 §61.16 + decision 37). It sits under the auth-exempt /oauth2/ prefix like
	// the rest of the flow, and therefore checks the session itself.
	mux.HandleFunc("GET /oauth2/link", cfg.handleOAuthLink)
	// The account panel behind it — a normal session-gated API (docs/log/61 §61.16).
	acct := newAccountAPI(cfg)
	mux.HandleFunc("GET /api/me/login-methods", acct.withIdentity(acct.loginMethods))
	// Unlinking one (docs/log/61 §61.16.4). provider/subject are query parameters, not
	// path segments — a tenant provider id carries colons; see detachLoginMethod.
	mux.HandleFunc("DELETE /api/me/login-methods", acct.withIdentity(acct.detachLoginMethod))
	// The member's Console-only UI state (ADR 0114). Membership-scoped and answered from the CP
	// database, so the Console reads it before the workspace runs.
	uiState := newMemberUIStateAPI(cfg.mgr)
	mux.HandleFunc("GET /api/me/ui-state", uiState.withMembership(uiState.get))
	mux.HandleFunc("PATCH /api/me/ui-state", uiState.withMembership(uiState.patch))
	// Identity — who the AuthGateway resolved this request to (and the raw
	// gateway headers, for verifying the oauth2-proxy -> Caddy -> CP chain).
	mux.HandleFunc("GET /api/whoami", newWorkspaceAPI(cfg.mgr, cfg.autostart).whoami)
}

// Tenants — the caller's memberships (Console picker) + admin API + egress
// observation (docs/14 P3-2, docs/log/20). /internal/* is deployment-internal
// (egress proxy ingestion), authenticated by Bearer token — session-exempt.
func registerTenantAdminRoutes(mux *http.ServeMux, cfg config) {
	exemptPrefix("/internal/")
	tn := newTenantAPI(cfg.mgr)
	adm := newAdminAPI(cfg.mgr)
	eg := newEgressAPI(cfg)
	mux.HandleFunc("GET /api/tenants", tn.withIdentity(tn.list))
	mux.HandleFunc("GET /api/admin/tenants", adm.withIdentity(adm.listTenants))
	mux.HandleFunc("GET /api/admin/tenants/{slug}/members", adm.listMembers)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/members/{key}/stats", adm.memberStats)       // per-member mem/CPU/disk
	mux.HandleFunc("GET /api/admin/tenants/{slug}/members/{key}/sessions", adm.memberSessions) // per-member session list (read-only)
	// One member's attributed cloud cost (docs/log/67 §67.15). Same body as /api/cost/me,
	// keyed by membership instead of by the caller — the per-member LIST carries a total
	// and nothing else, so the daily shape and the breakdown are not derivable from it.
	mux.HandleFunc("GET /api/admin/tenants/{slug}/members/{key}/cost", adm.memberCloudCost)
	// One member's hourly occupancy — the heatmap next to the stop / disk-quota buttons
	// (docs/log/83). Same body as /api/usage/me/hourly, keyed by membership.
	mux.HandleFunc("GET /api/admin/tenants/{slug}/members/{key}/usage-hourly", adm.memberUsageHourly)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/members/{key}/usage-history", adm.memberUsageHistory)
	// Tenant definitions' MCP tool-call totals by member, day and definition (ADR 0149 decision 4).
	mux.HandleFunc("GET /api/admin/tenants/{slug}/mcp-calls", adm.adminMCPCalls)
	// One member's monthly running hours for the member-detail view (issue #3609).
	mux.HandleFunc("GET /api/admin/tenants/{slug}/members/{key}/usage-monthly", adm.memberUsageMonthly)
	// The third and last cleanup step (docs/log/61 §61.18): only a row already offboarded
	// (DELETE /api/admin/memberships) and destroyed (DELETE /api/admin/workspaces) is
	// actually removed here.
	mux.HandleFunc("DELETE /api/admin/tenants/{slug}/members/{key}", adm.deleteMembership)
	mux.HandleFunc("POST /api/admin/tenants", adm.withSuperAdmin(adm.createTenant))
	mux.HandleFunc("DELETE /api/admin/tenants/{slug}", adm.withSuperAdmin(adm.deleteTenant)) // empty tenants only (docs/log/61 §61.18)
	mux.HandleFunc("POST /api/admin/memberships", adm.addMembership)
	mux.HandleFunc("DELETE /api/admin/memberships", adm.removeMembership) // offboarding (docs/log/61 §61.10.6)
	mux.HandleFunc("DELETE /api/admin/workspaces", adm.destroyWorkspace)  // irreversible; inactive members only (ADR 0045 decision 13)
	mux.HandleFunc("POST /api/admin/stop-workspace", adm.stopWorkspace)
	mux.HandleFunc("POST /api/admin/clean-home", adm.cleanHome)                    // wipe home (tenant_admin, docs/log/61 §61.10.6)
	mux.HandleFunc("POST /api/admin/rotate-git-token", adm.rotateGitToken)         // new internal git token (tenant_admin, issue #1199)
	mux.HandleFunc("POST /api/admin/rotate-bridge-tokens", adm.rotateBridgeTokens) // new bridge tokens (tenant_admin, issue #3452)
	// The copies of a member's home the runtime keeps outside it (ecs-ec2 backups). Clean
	// home leaves them on purpose; deleting them is this separate, audited step.
	mux.HandleFunc("GET /api/admin/tenants/{slug}/members/{key}/home-backups", adm.homeBackups)
	mux.HandleFunc("DELETE /api/admin/tenants/{slug}/members/{key}/home-backups", adm.deleteHomeBackups)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/limits", adm.withSuperAdmin(adm.setTenantLimits))
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/login", adm.withSuperAdmin(adm.setTenantLogin)) // per-tenant login rules (docs/log/61 §61.9.7)
	// The tenant's own source-network restriction (docs/log/66, ADR 0047). tenant_admin,
	// unlike the login rules above: it reaches nothing outside this tenant. The gate
	// on both is checked mid-handler by tenantAdminFor.
	mux.HandleFunc("GET /api/admin/tenants/{slug}/network", adm.tenantNetwork)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/network", adm.setTenantNetwork)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/mcp-oauth", adm.tenantMCPOAuth)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/mcp-oauth", adm.setTenantMCPOAuth)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/ssh", adm.tenantSSH)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/ssh", adm.setTenantSSH)
	// The tenant-wide switch for AF memory used from outside Agent Fleet through /mcp (#2318).
	// tenant_admin, checked mid-handler by tenantAdminFor like the network rule above.
	mux.HandleFunc("GET /api/admin/tenants/{slug}/external-memory", adm.tenantExternalMemory)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/external-memory", adm.setTenantExternalMemory)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/watch-sources", adm.tenantWatchSources)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/watch-sources", adm.setTenantWatchSources)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/assistant-sources", adm.tenantAssistantSources)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/assistant-sources", adm.setTenantAssistantSources)
	// The tenant-wide switch for memo queues (ADR 0137): off until every CP runs this binary.
	mux.HandleFunc("GET /api/admin/tenants/{slug}/memo-queues", adm.tenantMemoQueues)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/memo-queues", adm.setTenantMemoQueues)
	// The tenant's DEFAULT machine class (docs/log/70). tenant_admin for the same reason
	// as the network rule above — it reaches nothing outside this tenant, and the set
	// it may choose from is bounded by allowed_slot_classes, which only a super_admin
	// can write (on the limits endpoint).
	mux.HandleFunc("GET /api/admin/tenants/{slug}/slot-class", adm.tenantSlotClass)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/slot-class", adm.setTenantSlotClass)
	// Per-member grant of the self-hosted engine roles (#1215). tenant_admin, gated
	// mid-handler: it can only narrow allow_engine_llm / allow_engine_image, which stay
	// super_admin-only on the limits endpoint.
	mux.HandleFunc("GET /api/admin/tenants/{slug}/engine-access", adm.tenantEngineAccess)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/engine-access", adm.setTenantEngineAccess)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/engine-access/members", adm.setMemberEngineAccess)
	// The tenant layer of the branch naming rules (ADR 0103 decision 10). tenant_admin,
	// gated mid-handler: the rules only advise this tenant's members and reach nothing
	// outside it. The Agent's poll is the token-authenticated /internal/branch-rules.
	mux.HandleFunc("GET /api/admin/tenants/{slug}/branch-rules", adm.tenantBranchRules)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/branch-rules", adm.setTenantBranchRules)
	// Defaults for the tenant's members' Console (ADR 0114 decision 8). Members read them through
	// GET /api/me/ui-state; only this face writes them.
	mux.HandleFunc("GET /api/admin/tenants/{slug}/member-defaults", adm.tenantMemberDefaults)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/member-defaults", adm.setTenantMemberDefaults)
	// Whether a push may carry a question's text (#4750; off by default).
	mux.HandleFunc("GET /api/admin/tenants/{slug}/push-settings", adm.tenantPushSettings)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/push-settings", adm.setTenantPushSettings)
	mux.HandleFunc("GET /internal/branch-rules", branchRulesBridgeAPI{cfg.mgr}.list)
	// Tenant-defined sign-in methods (docs/log/61 §61.11). The rows are the tenant's, so
	// these gate on tenant_admin mid-handler; ACTIVATION is checked inside setStatus,
	// which is the one super_admin step (decision 30). The queue is deployment-wide.
	idp := newTenantIdPAPI(cfg.mgr, cfg.providers)
	idp.deployDomains = newDeploymentDomains(cfg)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/idp", idp.list)
	mux.HandleFunc("POST /api/admin/tenants/{slug}/idp", idp.upsert)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/idp/{id}", idp.upsert)
	mux.HandleFunc("DELETE /api/admin/tenants/{slug}/idp/{id}", idp.remove)
	mux.HandleFunc("POST /api/admin/tenants/{slug}/idp/{id}/status", idp.setStatus)
	mux.HandleFunc("GET /api/admin/idp", idp.withSuperAdmin(idp.queue)) // approval queue (super_admin)
	// The tenant's git provider OAuth apps (docs/log/71). tenant_admin end to end — no
	// approval step, because an app for cloning repositories declares nothing about who
	// anybody is (ADR0052 decision 3). The gate is taken mid-handler by tenantAdminFor.
	gho := newTenantGitOAuthAPI(cfg.mgr)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/git-oauth", gho.list)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/git-oauth/{provider}", gho.save)
	mux.HandleFunc("DELETE /api/admin/tenants/{slug}/git-oauth/{provider}", gho.remove)
	// The deployment's own (env-defined) providers, read-only — since P7 these ARE
	// the default tenant's methods, and every tenant's sign-in method panel lists
	// them (docs/log/61 §61.17). Hence withAnyTenantAdmin rather than withSuperAdmin:
	// the reader is a tenant administrator, and the issuer column is dropped for
	// them inside the handler. cfg.providers is set before buildMux, so capturing
	// it here is the whole set.
	lp := newLoginProviderAPI(cfg.mgr, cfg.providers)
	mux.HandleFunc("GET /api/admin/providers", lp.withAnyTenantAdmin(lp.list))
	mux.HandleFunc("PUT /api/admin/user-limits", adm.setUserLimit)
	mux.HandleFunc("PUT /api/admin/membership-role", adm.withSuperAdmin(adm.setMembershipRole)) // grant/revoke tenant_admin (super_admin only)
	mux.HandleFunc("GET /api/admin/host", adm.withSuperAdmin(adm.hostStats))
	mux.HandleFunc("GET /api/admin/ec2-pool", adm.withSuperAdmin(adm.poolStatus)) // EC2 slot pool (ecs-ec2 only)                            // host load / memory (super_admin)
	// The one write on that screen, and the only way the product has to remove a box:
	// a quarantined slot is stopped and kept as evidence, and no sweeper collects it
	// (ADR 0045 decision 20 / 23). The adapter refuses anything that is not quarantined.
	mux.HandleFunc("DELETE /api/admin/ec2-pool/slots/{id}", adm.withSuperAdmin(adm.terminatePoolSlot))
	// Reserve a slot for replacement at its workspace's next Start, or take that back (#1473),
	// and the bulk form for every slot below the launch template's $Latest.
	mux.HandleFunc("PUT /api/admin/ec2-pool/slots/{id}/replace", adm.withSuperAdmin(adm.reservePoolSlot))
	mux.HandleFunc("DELETE /api/admin/ec2-pool/slots/{id}/replace", adm.withSuperAdmin(adm.reservePoolSlot))
	// Stop a wedged slot (agents dark, instance running; #2449). It is not quarantined: the
	// member's next Start wakes the same slot. A healthy slot is refused unless the body
	// overrides it (the Console never sends that).
	mux.HandleFunc("POST /api/admin/ec2-pool/slots/{id}/force-stop", adm.withSuperAdmin(adm.forceStopPoolSlot))
	// Return a rung-L2 slot to the pool (#4019): deletes the af-quarantine record the screen
	// showed, by its exact value. A role-quarantined slot is refused; that one is terminated.
	mux.HandleFunc("POST /api/admin/ec2-pool/slots/{id}/return", adm.withSuperAdmin(adm.returnPoolSlot))
	mux.HandleFunc("POST /api/admin/ec2-pool/reserve-outdated", adm.withSuperAdmin(adm.reserveOutdatedPoolSlots))
	mux.HandleFunc("GET /api/admin/workspace-sizing", adm.withIdentity(adm.workspaceSizingProfile)) // what mem/CPU/disk MEAN on this runtime (ADR 0045 decision 21)
	mux.HandleFunc("GET /api/admin/usage", adm.usage)                                               // showback: occupancy per tenant/member (json|csv)
	// The same occupancy at hour resolution, for the uptime heatmap (docs/log/83). A
	// separate endpoint rather than a `bucket=hour` parameter on the one above: that one
	// answers "how many hours in the window" and streams CSV for chargeback, this one
	// answers "when, and with how many sessions open", and only one of them has a
	// heartbeat series telling the reader which hours were observed at all.
	mux.HandleFunc("GET /api/admin/usage/hourly", adm.adminUsageHourly)
	// Per-member resource usage history (ADR 0139 decision 3): the member's own, a tenant's, and
	// one member's on the member detail.
	mux.HandleFunc("GET /api/admin/usage/history", adm.adminUsageHistory)
	mux.HandleFunc("GET /api/usage/me/history", adm.withMembership(adm.myUsageHistory))
	// The caller's own tenant-definition MCP call totals the CP collected (ADR 0149 decision 5).
	mux.HandleFunc("GET /api/usage/me/mcp-calls", adm.withMembership(adm.myMCPCalls))
	mux.HandleFunc("GET /api/usage/me/monthly", adm.withMembership(adm.myUsageMonthly)) // the caller's OWN monthly hours
	mux.HandleFunc("GET /api/usage/me/hourly", adm.withMembership(adm.myUsageHourly))   // the caller's OWN occupancy
	// Cloud cost — the AWS invoice (docs/log/67 + ADR 0048). Deliberately NOT folded into
	// /api/admin/usage: that one is occupancy in seconds and exists everywhere, this one
	// is money and exists only on AWS. Same reason the Console gives them different names.
	mux.HandleFunc("GET /api/cost/profile", adm.withIdentity(adm.costProfileHandler))                    // is there a bill here at all
	mux.HandleFunc("GET /api/cost/me", adm.withMembership(adm.myCloudCost))                              // the caller's OWN attributed spend
	mux.HandleFunc("GET /api/admin/cloud-cost", adm.cloudCost)                                           // per-member totals (+ shared, super_admin only)
	mux.HandleFunc("GET /api/admin/sessions", adm.allSessions)                                           // deployment-wide session overview (super_admin / tenant_admin)
	mux.HandleFunc("GET /api/admin/audit", adm.audit)                                                    // audit log ledger (super_admin / tenant_admin, docs/log/20 M1)
	mux.HandleFunc("GET /api/admin/egress", adm.withSuperAdmin(eg.Stats))                                // egress observation stats (super_admin, docs/log/20 M2)
	mux.HandleFunc("GET /api/admin/egress/events", adm.withSuperAdmin(eg.Events))                        // raw events with attribution (super_admin, ADR 0122)
	mux.HandleFunc("POST /internal/egress", eg.Ingest)                                                   // egress proxy -> CP ingestion (AF_EGRESS_TOKEN, docs/log/20 M2)
	mux.HandleFunc("GET /internal/egress/policy", eg.Policy)                                             // effective allowlist+mode -> proxy (docs/log/20 M3)
	mux.HandleFunc("GET /api/admin/egress/allowlist", adm.withSuperAdmin(eg.AllowlistList))              // allowlist entries (super_admin, docs/log/20 M3)
	mux.HandleFunc("POST /api/admin/egress/allowlist", adm.withSuperAdmin(eg.AllowlistAdd))              // add allowlist entry (super_admin)
	mux.HandleFunc("POST /api/admin/egress/allowlist/{id}/state", adm.withSuperAdmin(eg.AllowlistState)) // approve/retire (super_admin)
	mux.HandleFunc("GET /api/admin/egress/mode", adm.withSuperAdmin(eg.Mode))                            // read egress mode (super_admin)
	mux.HandleFunc("PUT /api/admin/egress/mode", adm.withSuperAdmin(eg.Mode))                            // set log-only/enforce (super_admin)
	// Member face (docs/log/48 §9): "can a workspace reach this MCP server's host, and if not,
	// let me ask". The write produces a PROPOSED entry only — approval stays super_admin
	// on the routes above, so this cannot widen egress (internal/egresssrv/member.go).
	mux.HandleFunc("GET /api/egress/check", adm.withMembership(eg.CheckHosts)) // per-host verdict + deployment mode
	mux.HandleFunc("POST /api/egress/propose", adm.withMembership(eg.Propose)) // request an allowlist entry (proposed)
}

// Personal Access Tokens (Console-issued) for the MCP endpoint (docs/0006).
func registerPATRoutes(mux *http.ServeMux, cfg config) {
	pat := newPATAPI(cfg.mgr)
	auth, apps := memberAuth{cfg.mgr}, newMCPConnected(cfg.mgr)
	mux.HandleFunc("GET /api/mcp-oauth/grants", auth.withIdentity(apps.List))
	mux.HandleFunc("GET /api/mcp-oauth/grants/{id}/calls", auth.withIdentity(apps.Calls))
	mux.HandleFunc("DELETE /api/mcp-oauth/grants/{id}", auth.withIdentity(apps.Revoke))
	mux.HandleFunc("GET /api/pat", pat.withIdentity(pat.list))
	mux.HandleFunc("POST /api/pat", pat.withIdentity(pat.create))
	mux.HandleFunc("GET /api/pat/{id}/calls", pat.withIdentity(pat.calls))
	mux.HandleFunc("DELETE /api/pat/{id}", pat.withIdentity(pat.revoke))
}

// MCP endpoint (P3-6) — opt-in. Bearer PAT auth (not the gateway header), so
// the ingress must pass /mcp through without oauth2-proxy. The session
// exemption is declared unconditionally (as before): with MCP disabled the
// path just falls through to the static catch-all.
func registerMCPRoutes(mux *http.ServeMux, cfg config) {
	exemptExact("/mcp")
	exemptPrefix("/mcp/")
	oauth := registerMCPOAuthRoutes(mux, cfg)
	// Registered whether or not the OAuth server is served, so the list can be prepared first.
	trusted := memberAuth{cfg.mgr}
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		mux.HandleFunc(m+" /api/admin/mcp-oauth/trusted-hosts", trusted.withSuperAdmin(oauth.TrustedAdmin)) // trusted MCP OAuth client hosts (super_admin, ADR 0118)
	}
	if envx.Or("AF_MCP_ENABLED", "") == "true" {
		oauth.MountMCP(mux, mcpsrv.New(cpDeps{cfg.mgr}))
		log.Printf("MCP endpoint enabled at /mcp and %s", mcpsrv.MemoryPath)
	}
}

// Workspace lifecycle (Runtime port).
func registerWorkspaceRoutes(mux *http.ServeMux, cfg config) {
	ws := newWorkspaceAPI(cfg.mgr, cfg.autostart)
	mux.HandleFunc("GET /api/workspace", ws.withResolved(ws.get))
	mux.HandleFunc("POST /api/workspace/start", ws.withResolved(ws.start))
	// Sign-in start: the same on-demand start, gated by the tenant switch and the member's
	// opt-out, enforced here (workspace_signin_start.go).
	mux.HandleFunc("POST /api/workspace/signin-start", ws.withResolved(ws.signinStart))
	mux.HandleFunc("POST /api/workspace/stop", ws.withResolved(ws.stop))
	mux.HandleFunc("POST /api/workspace/recreate", ws.withResolved(ws.recreate))
	mux.HandleFunc("POST /api/workspace/clean-home", ws.withResolved(ws.cleanHome)) // deeper reset: wipe home except logins/connections
	// Own-workspace resource chip (mem / CPU vs quota) — host-read cgroup, all users.
	mux.HandleFunc("GET /api/workspace/stats", ws.withResolved(ws.stats))
	// What the workspace RUNS ON: the measured machine merged with the box this
	// deployment's configuration says it gets (workspace_machine.go). Read on demand
	// (a settings section, the resource popover), never on the event tick.
	mux.HandleFunc("GET /api/workspace/machine", ws.withResolved(ws.machine))
	// The boxes the sizing resolver decides (stored, next start, running) and the member's
	// Boost (ADR 0139 decision 5). The Console reads this instead of recomputing the box.
	mux.HandleFunc("GET /api/workspace/sizing", ws.withResolved(ws.sizing))
	mux.HandleFunc("POST /api/workspace/boost", ws.withResolved(ws.boost))
	mux.HandleFunc("DELETE /api/workspace/boost", ws.withResolved(ws.cancelBoost))
	// The tenant's boost policy: tenant_admin of that tenant (gated mid-handler).
	mux.HandleFunc("GET /api/admin/tenants/{slug}/boost", ws.tenantBoost)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/boost", ws.setTenantBoost)
	// Attention beacon (docs/log/75 P3): tells the idle clock that a human is touching the
	// Console right now. Presence judged on keystrokes alone reads someone who is only
	// reading as absent.
	mux.HandleFunc("POST /api/workspace/attention", ws.withResolved(ws.attention))
}

// Session ops that the CP handles or wraps before the Workspace Agent sees them. The plain
// relays are sessionRelays (relays_sessions.go).
func registerSessionRoutes(mux *http.ServeMux, cfg config) {
	ws := newWorkspaceAPI(cfg.mgr, cfg.autostart)
	proxy := newAgentProxyAPI(cfg.mgr)
	rest := proxy.withResolved(proxy.rest)
	mux.HandleFunc("GET /api/sessions", ws.withResolved(ws.sessionsList))
	mux.HandleFunc("POST /api/sessions", ws.withResolved(ws.sessionCreate))
	mux.HandleFunc("POST /api/projects/launch", ws.withResolved(ws.sessionCreate))
	mux.HandleFunc("POST /api/projects/resume", ws.withResolved(ws.sessionStart))
	mux.HandleFunc("POST /api/projects/take-up", ws.withResolved(ws.sessionStart))
	mux.HandleFunc("POST /api/sessions/{name}/fork", ws.withResolved(ws.sessionFork))
	// Move to another agent kind (ADR 0115). The move and its retry create a session, so they
	// take fork's route through the quota check; the rest are relayed as they are (sessionRelays).
	mux.HandleFunc("POST /api/sessions/{name}/move", ws.withResolved(ws.sessionFork))
	mux.HandleFunc("POST /api/sessions/{name}/move/retry", ws.withResolved(ws.sessionFork))
	// Answer to a carried-over interaction (docs/log/75) — replies to a question, plan or
	// permission that was still unanswered at stop time; the Agent resumes the session
	// first and delivers the answer as text. The target may be a stopped Workspace, so
	// unlike the other writes this one goes through auto-start (restStart below).
	mux.HandleFunc("POST /api/sessions/{name}/carried-answer", ws.withResolved(ws.sessionCarriedAnswer))
	// af-aws-exec's Console login (ADR 0102). start and the attempt poll go through
	// restLoginFlow: the attempt lives only in the Agent process's memory.
	awsLogin := proxy.withResolved(proxy.restLoginFlow)
	mux.HandleFunc("POST /api/aws-login/{id}/start", awsLogin)
	mux.HandleFunc("GET /api/aws-login/{id}/attempts/{attempt}", awsLogin)
	mux.HandleFunc("POST /api/aws-login/profiles/{name}/start", awsLogin)
	mux.HandleFunc("GET /api/aws-login/profiles/{name}/attempts/{attempt}", awsLogin)
	// af-gcloud-exec's Console login (ADR 0107 decision 3): the same shape, every attempt
	// read through its profile, and the code posted (bounded, audited, never logged) to it.
	gcpLogin := proxy.withResolved(proxy.restLoginFlow)
	mux.HandleFunc("POST /api/gcp-login/{id}/start", gcpLogin)
	mux.HandleFunc("POST /api/gcp-login/profiles/{name}/start", gcpLogin)
	mux.HandleFunc("GET /api/gcp-login/profiles/{name}/attempts/{attempt}", gcpLogin)
	mux.HandleFunc("POST /api/gcp-login/profiles/{name}/attempts/{attempt}/code", proxy.withResolved(proxy.gcpLoginCode))
	mux.HandleFunc("POST /api/sessions/{name}/start", ws.withResolved(ws.sessionStart))
	mux.HandleFunc("POST /api/ssm/instances", ws.withResolved(ws.ssmInstances))
	// Changes which session "Review again" sends to, so it takes the same JSON + same-origin
	// check as the member writes: a text/plain no-cors POST from a same-site preview origin
	// would otherwise carry the member's cookie.
	mux.HandleFunc("POST /api/sessions/{name}/plan-reviewer", jsonSameOriginOnly(rest))
}

func registerSessionShareRoutes(mux *http.ServeMux, cfg config) sessionHandoffAPI {
	a := newSessionShareAPI(cfg.mgr)
	mux.HandleFunc("GET /api/session-shares", a.withMembership(a.listOwned))
	mux.HandleFunc("GET /api/session-share-recipients", a.withMembership(a.searchRecipients))
	mux.HandleFunc("POST /api/session-shares", a.withResolved(a.put))
	mux.HandleFunc("PATCH /api/session-shares/{id}", a.withMembership(a.patch))
	mux.HandleFunc("DELETE /api/session-shares/{id}", a.withMembership(a.delete))
	mux.HandleFunc("GET /api/shared-sessions", a.withMembership(a.listReceived))
	mux.HandleFunc("GET /api/shared-sessions/{id}/messages", a.withMembership(a.messages))
	mux.HandleFunc("GET /api/shared-sessions/{id}/handoff-proposals", a.withMembership(a.handoffProposals))
	// Transcript marks (docs/log/69 / ADR 0050). RO may read, only RW may write — and a
	// write does not go through "propose -> owner approves", because an annotation does
	// not drive the agent.
	mux.HandleFunc("GET /api/shared-sessions/{id}/marks", a.withMembership(a.marks))
	mux.HandleFunc("POST /api/shared-sessions/{id}/marks", a.withMembership(a.marks))
	mux.HandleFunc("DELETE /api/shared-sessions/{id}/marks", a.withMembership(a.marks))
	mux.HandleFunc("POST /api/shared-sessions/{id}/proposals", a.withMembership(a.propose))
	mux.HandleFunc("GET /api/session-share-proposals", a.withMembership(a.listProposals))
	mux.HandleFunc("POST /api/session-share-proposals/{id}/approve", a.withMembership(a.approve))
	mux.HandleFunc("POST /api/session-share-proposals/{id}/reject", a.withMembership(a.reject))

	// Handoff to another member (docs/log/77 / ADR 0057). It derives from the share ACL,
	// so it lives here and shares the inventory-sync throttle with the same instance of
	// the share API.
	h := newSessionHandoffAPI(cfg.mgr, a, cfg.autostart)
	mux.HandleFunc("GET /api/sessions/{name}/handoff-recipients", h.withResolved(h.recipients))
	mux.HandleFunc("GET /api/sessions/{name}/handoff-context", h.withResolved(h.handoffContextGET))
	mux.HandleFunc("POST /api/session-handoff-offers", h.withResolved(h.create))
	mux.HandleFunc("GET /api/session-handoff-offers", h.withMembership(h.listOwned))
	// The recipient's inbox. A literal segment outranks {id}, so this ordering does not
	// collide.
	mux.HandleFunc("GET /api/session-handoff-offers/received", h.withMembership(h.listReceived))
	mux.HandleFunc("DELETE /api/session-handoff-offers/{id}", h.withMembership(h.withdraw))
	mux.HandleFunc("POST /api/session-handoff-offers/{id}/take", h.withMembership(h.take))
	mux.HandleFunc("POST /api/session-handoff-offers/{id}/release", h.withMembership(h.release))
	mux.HandleFunc("POST /api/session-handoff-offers/{id}/give-back", h.withMembership(h.giveBack))
	mux.HandleFunc("POST /api/session-handoff-offers/{id}/accept", h.withMembership(h.accept))
	mux.HandleFunc("POST /api/session-handoff-offers/{id}/decline", h.withMembership(h.decline))
	return h
}

// Assistant chat (docs/log/19) — headless-CLI LLM chat/translation, proxied to the
// Agent verbatim (kind-agnostic). Routes that wait on a model for longer than the ingress idle
// timeout go through the flushing stream proxy: the Agent holds them open with a heartbeat
// (httpx.HeldOpen), and the buffered REST relay would sit on those bytes until the ALB cut in.
// The plain relays are chatRelays (relays_chat.go).
func registerChatRoutes(mux *http.ServeMux, cfg config) {
	proxy := newAgentProxyAPI(cfg.mgr)
	held := proxy.withResolved(proxy.stream)
	mux.HandleFunc("POST /api/chat/conversations/{id}/stream", proxy.withResolved(proxy.stream)) // SSE (Phase B)
	mux.HandleFunc("POST /api/chat/conversations/{id}/compact", held)                            // summary carry-forward (docs/log/33 stage 2)
	mux.HandleFunc("POST /api/chat/conversations/{id}/plan/refresh", held)                       // explicit work-plan refresh (same)
	// One-shot advisory turn (docs/log/21 memo tidy-up) — stateless, tools off.
	mux.HandleFunc("POST /api/chat/ask", held)
}

// SSM login config (docs/log/p3-ssm-session.md) — per-member profiles (common
// auth bundle) + host bookmarks (per-instance). No AWS secrets; the aws CLI in the
// workspace authenticates via SSO.
func registerSSMRoutes(mux *http.ServeMux, cfg config) {
	ssm := newSSMConfigAPI(cfg.mgr)
	mux.HandleFunc("GET /api/ssm/profiles", ssm.withMembership(ssm.listProfiles))
	mux.HandleFunc("POST /api/ssm/profiles", ssm.withMembership(ssm.createProfile))
	mux.HandleFunc("PUT /api/ssm/profiles/{id}", ssm.withMembership(ssm.updateProfile))
	mux.HandleFunc("DELETE /api/ssm/profiles/{id}", ssm.withMembership(ssm.deleteProfile))
	mux.HandleFunc("GET /api/ssm/sign-ins", ssm.withMembership(ssm.listSignIns))
	mux.HandleFunc("PUT /api/ssm/sign-ins/{id}", ssm.withMembership(ssm.updateSignIn))
	mux.HandleFunc("GET /api/ssm/hosts", ssm.withMembership(ssm.listHosts))
	mux.HandleFunc("POST /api/ssm/hosts", ssm.withMembership(ssm.createHost))
	mux.HandleFunc("PUT /api/ssm/hosts/{id}", ssm.withMembership(ssm.updateHost))
	mux.HandleFunc("DELETE /api/ssm/hosts/{id}", ssm.withMembership(ssm.deleteHost))
	// The Agent's pull of the same profiles into ~/.aws/config (aws_profiles_bridge.go).
	// Session-exempt via the /internal/ prefix; authenticated by AF_AWS_PROFILES_TOKEN.
	exemptPrefix("/internal/")
	awsp := newAWSProfilesBridgeAPI(cfg.mgr)
	mux.HandleFunc("GET /internal/aws-profiles", awsp.list)
}

// Google Cloud profiles (ADR 0107 decision 1) — per-member Settings rows, no secrets, and
// the Agent's pull of them (gcp_profiles_bridge.go), authenticated by AF_GCP_PROFILES_TOKEN.
func registerGCPRoutes(mux *http.ServeMux, cfg config) {
	gcp := newGCPConfigAPI(cfg.mgr)
	mux.HandleFunc("GET /api/gcp/profiles", gcp.withMembership(gcp.listProfiles))
	mux.HandleFunc("POST /api/gcp/profiles", gcp.withMembership(gcp.createProfile))
	mux.HandleFunc("PUT /api/gcp/profiles/{id}", gcp.withMembership(gcp.updateProfile))
	mux.HandleFunc("DELETE /api/gcp/profiles/{id}", gcp.withMembership(gcp.deleteProfile))
	exemptPrefix("/internal/")
	bridge := newGCPProfilesBridgeAPI(cfg.mgr)
	mux.HandleFunc("GET /internal/gcp-profiles", bridge.list)
}

// Work item inbox (docs/log/80) — external tickets in the left rail. The list and the refresh
// button need the Runtime handle (the Agent does the fetching, holding the tokens), so
// they are withResolved; the saved queries and the ledger are pure CP rows and stay on
// withMembership so they work while the Workspace is stopped.
//
// ⚠️ There is deliberately NO agent-proxy entry here: the CP calls the Agent's
// /work-items/fetch itself (like drainAgentOutbox), so the Console never reaches it and
// the allowlist stays out of the picture.
func registerWorkItemRoutes(mux *http.ServeMux, cfg config) {
	wi := newWorkItemsAPI(cfg.mgr)
	mux.HandleFunc("GET /api/work-items", wi.onWorkspace(wi.List))
	mux.HandleFunc("POST /api/work-items/refresh", wi.onWorkspace(wi.Refresh))
	// Write-back (docs/log/80 §80.10): only once a human has approved the draft. The CP
	// relays it to the Agent.
	mux.HandleFunc("POST /api/work-items/comment", wi.onWorkspace(wi.Comment))
	mux.HandleFunc("POST /api/work-items/detail", wi.onWorkspace(wi.Detail))
	// The second write-back (ADR 0061, 2026-10-25 note on #2632): a confirmed merge of a GitHub
	// pull request. Console only; there is deliberately no MCP tool for it.
	mux.HandleFunc("POST /api/work-items/merge", wi.onWorkspace(wi.Merge))
	mux.HandleFunc("GET /api/work-items/jira-projects", wi.onWorkspace(wi.JiraProjects))
	mux.HandleFunc("POST /api/work-items/search", wi.onWorkspace(wi.Search))
	mux.HandleFunc("GET /api/work-item-queries", wi.withMembership(wi.ListQueries))
	mux.HandleFunc("POST /api/work-item-queries", wi.withMembership(wi.CreateQuery))
	mux.HandleFunc("PATCH /api/work-item-queries/{id}", wi.withMembership(wi.UpdateQuery))
	mux.HandleFunc("DELETE /api/work-item-queries/{id}", wi.withMembership(wi.DeleteQuery))
	mux.HandleFunc("POST /api/work-item-sessions", wi.withMembership(wi.CreateSession))
	mux.HandleFunc("DELETE /api/work-item-sessions/{id}", wi.withMembership(wi.DeleteSession))
}

// The renewed Assistant (ADR 0159). The Control Plane's facts come from its database alone; the main
// conversation adds what a running Agent answers. None of the routes starts a workspace: the start a member
// allowed for the daily summary is the scheduler's.
func registerAssistantFactRoutes(mux *http.ServeMux, cfg config, handoff sessionHandoffAPI) {
	c := assistfacts.New(assistfacts.Reads{Store: cfg.mgr.store, Notable: schedsrv.NotifyStatus, Hidden: schedsrv.IsWake})
	mux.HandleFunc("GET /api/assistant/facts", memberAuth{cfg.mgr}.withMembership(c.Handle))
	// assistantBridge answers the member whose Agent asks, by its bridge token.
	assistantBridge := func(w http.ResponseWriter, r *http.Request) (store.MembershipView, bool) {
		tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mid, ok := cfg.mgr.verifyBridge(r.Context(), assistfacts.SignKey(cfg.mgr.tokenSigningRoot()), tok, assistfacts.VerifyToken)
		var mv store.MembershipView
		if ok {
			var err error
			if mv, ok, err = cfg.mgr.store.GetMembershipByID(r.Context(), mid); err != nil {
				writeAPIErr(w, internalErr(err))
				return mv, false
			}
		}
		if !ok {
			writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "invalid assistant token"})
		}
		return mv, ok
	}
	mux.HandleFunc("GET /internal/assistant-facts", func(w http.ResponseWriter, r *http.Request) {
		if mv, ok := assistantBridge(w, r); ok {
			c.Handle(w, r, store.Identity{}, mv)
		}
	})
	mux.HandleFunc("POST /api/assistant/main", memberAuth{cfg.mgr}.withMembership(func(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView) {
		ctx, untrack := cfg.mgr.memberConns.track(r.Context(), mv.MembershipID)
		defer untrack()
		var ws *resolved
		find := func(ctx context.Context) (runtime.Runtime, error) {
			var err error
			if ws, err = cfg.mgr.existing(ctx, ident, mv); err != nil || ws == nil {
				return nil, err
			}
			return ws.rt, nil
		}
		sign := func(body []byte) (string, string) {
			return memberOriginHeader, cfg.mgr.signAssistantMain(r, ws, body)
		}
		audience := func(ctx context.Context, at assistfacts.Place) ([]string, error) {
			res, aerr := cfg.mgr.resolveByMembership(ctx, ident.ID, mv.MembershipID)
			if aerr != nil {
				return nil, fmt.Errorf("%s: %s", aerr.code, aerr.message)
			}
			return handoff.launchAudience(r.WithContext(ctx), res, at)
		}
		c.HandleMain(w, r.WithContext(ctx), mv, find, audience, sign, agentHTTPClient)
	}))
	switches := schedsrv.AssistantSwitches{Store: cfg.mgr.store, Available: func() bool { return schedsrv.Running }, Client: agentHTTPClient, Now: time.Now}
	// withAgent hands a member's write the workspace it goes to, marked as theirs like a relayed one.
	withAgent := func(h func(http.ResponseWriter, *http.Request, store.MembershipView, schedsrv.AssistantAgent)) http.HandlerFunc {
		return memberAuth{cfg.mgr}.withMembership(func(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView) {
			if aerr := memberOriginRequestCheck(r); aerr != nil {
				writeAPIErr(w, aerr)
				return
			}
			res, err := cfg.mgr.existing(r.Context(), ident, mv)
			if err != nil {
				writeAPIErr(w, internalErr(err))
				return
			}
			var agent schedsrv.AssistantAgent
			if res != nil {
				agent.RT = res.rt
				agent.Sign = func(body []byte) (string, string) {
					return memberOriginHeader, cfg.mgr.signAssistantVoice(res, body)
				}
			}
			h(w, r, mv, agent)
		})
	}
	mux.HandleFunc("GET /api/assistant/wake", memberAuth{cfg.mgr}.withMembership(func(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
		switches.Get(w, r, mv)
	}))
	mux.HandleFunc("POST /api/assistant/wake", withAgent(switches.Set))
	mux.HandleFunc("POST /api/assistant/voice", withAgent(switches.Voice))
	mux.HandleFunc("GET /internal/assistant-switches", func(w http.ResponseWriter, r *http.Request) {
		if mv, ok := assistantBridge(w, r); ok {
			switches.Internal(w, r, mv.MembershipID)
		}
	})
	// The time zone is a display preference the Agent holds, and the summary's start is booked in it.
	proxy := newAgentProxyAPI(cfg.mgr)
	prefs := proxy.withResolved(proxy.rest)
	markZone := withAgent(func(w http.ResponseWriter, r *http.Request, mv store.MembershipView, agent schedsrv.AssistantAgent) {
		if err := switches.MarkZone(r.Context(), mv.MembershipID); err != nil {
			writeAPIErr(w, internalErr(err))
		}
	})
	followZone := withAgent(func(_ http.ResponseWriter, r *http.Request, mv store.MembershipView, agent schedsrv.AssistantAgent) {
		// The member's tab may be gone by now.
		switches.FollowZone(context.WithoutCancel(r.Context()), mv.MembershipID, agent)
	})
	prefsThenZone := func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, memberOriginMaxBody))
		if err != nil {
			writeAPIErr(w, &apiError{http.StatusRequestEntityTooLarge, "bad_request", "the request is too large"})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		// timeZone and browserTimeZone.
		zone := bytes.Contains(body, []byte("imeZone"))
		if zone {
			marked := &statusWriter{ResponseWriter: w}
			markZone(marked, r)
			if marked.status != 0 {
				return // refused: a change that is not marked is not sent
			}
		}
		prefs(w, r)
		if zone {
			followZone(discardResponse{}, r)
		}
	}
	mux.HandleFunc("PUT /api/env/ui-prefs", prefsThenZone)
	mux.HandleFunc("POST /api/env/ui-prefs/edit", prefsThenZone)
	mux.HandleFunc("POST /api/assistant/answer", handoff.withExisting(handoff.assistantAnswer))
	mux.HandleFunc("POST /api/assistant/start", handoff.withExisting(handoff.assistantStart))
}

// signAssistantMain marks the Control Plane's facts and a press on "New summary" as the member's. "" is
// no mark: another page than the Console sent the request, or signing is off. The view is answered all
// the same.
func (m *manager) signAssistantMain(r *http.Request, res *resolved, body []byte) string {
	aerr := memberOriginRequestCheck(r)
	if aerr == nil && res.ws.MembershipID != res.mv.MembershipID {
		aerr = &apiError{http.StatusForbidden, "forbidden", "not the member's own workspace"}
	}
	mark := ""
	if aerr == nil {
		mark, aerr = m.memberOriginSign(res, http.MethodPost, "/assistant/main", "", body, time.Now())
	}
	if aerr != nil {
		log.Printf("assistant: the request goes unmarked: %s", aerr.message)
	}
	return mark
}

// signAssistantVoice marks a change of the Assistant's voice as the member's. The caller has checked
// the request itself. "" is no mark, which the Agent refuses.
func (m *manager) signAssistantVoice(res *resolved, body []byte) string {
	if res.ws.MembershipID != res.mv.MembershipID {
		return ""
	}
	mark, aerr := m.memberOriginSign(res, http.MethodPost, "/assistant/voice", "", body, time.Now())
	if aerr != nil {
		log.Printf("assistant: the change goes unmarked: %s", aerr.message)
	}
	return mark
}

// discardResponse takes what a follow-up step would answer: the member's request was answered already.
type discardResponse struct{}

func (discardResponse) Header() http.Header         { return http.Header{} }
func (discardResponse) Write(b []byte) (int, error) { return len(b), nil }
func (discardResponse) WriteHeader(int)             {}

func registerMemoRoutes(mux *http.ServeMux, cfg config) {
	memosrv.RegisterRoutes(mux, newMemoCP(cfg.mgr))
}

// Scheduled execution (docs/log/38 + ADR0021) — operator-authored cron/interval/once tasks.
// Definitions live in the CP DB; the scheduler goroutine (internal/schedsrv/scheduler.go) drives them.
// Two faces share the same membership-scoped API handlers:
//   - /internal/* (operator token, session-exempt): the operator MCP writes here via its
//     AF_SCHEDULE_TOKEN Bearer (internal/schedsrv/bridge.go). Full CRUD incl. create/update, whose
//     NL->spec translation is the operator LLM's job.
//   - /api/schedules* (gateway member auth, P5 Console GUI): read + manage only (list /
//     runs / pause / resume / run-now / delete). Create/edit stay operator-only because a
//     schedule is authored from natural language the operator translates to a cron spec.
//
// The member handlers take (w, r, mv); scheduleMember adapts withMembership's (id, mv) form.
func registerScheduleRoutes(mux *http.ServeMux, cfg config) {
	s := schedsrv.NewAPI(newScheduleCP(cfg.mgr))
	auth := memberAuth{cfg.mgr}
	tp := newTeamsPermissionAPI(cfg.mgr)
	mux.HandleFunc("GET /internal/schedules", s.WithToken(s.List))
	mux.HandleFunc("POST /internal/schedules", s.WithToken(s.Create))
	// The one token write that is not held: the CP builds the whole row (internal/schedsrv/schedule.go).
	mux.HandleFunc("POST /internal/schedules/limit-resume", s.WithToken(s.CreateLimitResume))
	// The booking of a request whose answer the Agent lost (#6941).
	mux.HandleFunc("GET /internal/schedules/limit-resume", s.WithToken(s.LimitResumeByOp))
	mux.HandleFunc("PATCH /internal/schedules/{id}", s.WithToken(s.Update))
	mux.HandleFunc("DELETE /internal/schedules/{id}", s.WithToken(s.Delete))
	mux.HandleFunc("DELETE /internal/schedules/{id}/unless-paused", s.WithToken(s.DeleteUnlessPaused))
	mux.HandleFunc("DELETE /internal/schedules/{id}/limit-resume", s.WithToken(s.DeleteLimitResume))
	mux.HandleFunc("POST /internal/schedules/{id}/pause", s.WithToken(s.Pause))
	mux.HandleFunc("POST /internal/schedules/{id}/resume", s.WithToken(s.Resume))
	mux.HandleFunc("POST /internal/schedules/{id}/run-now", s.WithToken(s.RunNow))
	mux.HandleFunc("GET /internal/schedules/{id}/runs", s.WithToken(s.Runs))
	// Whether a booking has run and how it ended, read by the Agent's usage-limit resume (#5693).
	mux.HandleFunc("GET /internal/schedules/{id}/outcome", s.WithToken(s.Outcome))
	// The Agent's report that a fired run's prompt was dropped before it ran (#1257).
	mux.HandleFunc("POST /internal/schedules/{id}/runs/not-executed", s.WithToken(s.RunNotExecuted))
	// The Agent's report that a run answered with the silent sentinel (#1560).
	mux.HandleFunc("POST /internal/schedules/{id}/runs/silent", s.WithToken(s.RunSilent))
	// The hidden wake-only target of ADR 0133 §7: booked and cancelled by the Agent's watch engine,
	// never listed or reachable through the schedule routes above (internal/schedsrv).
	mux.HandleFunc("POST /internal/wakes", s.WithToken(s.CreateWake))
	mux.HandleFunc("DELETE /internal/wakes/{id}", s.WithToken(s.DeleteWake))

	// Console member routes (P5): the logged-in member manages their own schedules. No
	// create here — authoring a schedule from natural language is the operator's NL->spec
	// translation. update IS exposed (P5.2 detail/edit modal): the Console form edits the
	// STRUCTURED fields directly (spec_kind/spec/tz/label/prompt/wake/agent/model), which
	// needs no NL translation — the same structured patch the operator's update tool sends.
	mux.HandleFunc("GET /api/schedules", scheduleMember(auth, s.List))
	mux.HandleFunc("GET /api/schedules/{id}/runs", scheduleMember(auth, s.Runs))
	mux.HandleFunc("PATCH /api/schedules/{id}", scheduleMember(auth, s.Update))
	mux.HandleFunc("POST /api/schedules/{id}/approve", scheduleMember(auth, s.Approve))
	mux.HandleFunc("POST /api/schedules/{id}/pause", scheduleMember(auth, s.Pause))
	mux.HandleFunc("POST /api/schedules/{id}/resume", scheduleMember(auth, s.Resume))
	mux.HandleFunc("POST /api/schedules/{id}/run-now", scheduleMember(auth, s.RunNow))
	mux.HandleFunc("DELETE /api/schedules/{id}", scheduleMember(auth, s.Delete))
	// The permission to post to Teams without a card (ADR 0154 decision 8): member only, on purpose.
	mux.HandleFunc("GET /api/schedules/{id}/teams-permission", scheduleMember(auth, tp.teamsPermission))
	mux.HandleFunc("DELETE /api/schedules/{id}/teams-permission", scheduleMember(auth, tp.stopTeamsPermission))
}

// scheduleMember wraps a membership-scoped schedule handler in the gateway member auth so
// the Console can reach it, dropping the Identity that withMembership also resolves (the
// schedule handlers key everything off mv.MembershipID).
func scheduleMember(auth memberAuth, h func(http.ResponseWriter, *http.Request, store.MembershipView)) http.HandlerFunc {
	return auth.withMembership(func(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
		h(w, r, mv)
	})
}

// Tenant-distributed MCP servers (docs/log/48 P4 + ADR0031) — the definitions a
// tenant_admin distributes to every member of a tenant. Two faces over one table
// (mcp_server.go):
//
//   - /api/admin/mcp-servers*  Console admin modal, gated per-tenant mid-handler
//     (tenantAdminFor: super_admin any tenant, tenant_admin their own). Audited.
//   - GET /internal/mcp-servers  the Workspace agent's poll, authenticated by the
//     per-membership AF_MCP_TOKEN (mcp_server_bridge.go) and session-exempt via the
//     /internal/ prefix already declared by registerTenantAdminRoutes.
//
// The member-facing registry (/api/mcp-servers) is NOT here — it is proxied to the
// Agent by registerConnectionRoutes, because the effective registry is composed inside
// the workspace where the user's own encrypted store lives.
func registerMCPServerRoutes(mux *http.ServeMux, cfg config) {
	exemptPrefix("/internal/")
	m := mcpsrv.NewServerAPI(cpDeps{cfg.mgr})
	mux.HandleFunc("GET /api/admin/mcp-servers", m.AdminList)
	mux.HandleFunc("POST /api/admin/mcp-servers", m.AdminUpsert)
	mux.HandleFunc("POST /api/admin/mcp-servers/google-workspace", m.AdminCreateWorkspacePreset)
	mux.HandleFunc("PUT /api/admin/mcp-servers/{id}", m.AdminUpsert)
	mux.HandleFunc("DELETE /api/admin/mcp-servers/{id}", m.AdminDelete)
	mux.HandleFunc("GET /internal/mcp-servers", m.WithMCPToken(m.Distribute))
	// A tenant's confidential OAuth client: the Agent's token and revocation requests, with the
	// secret added here (ADR 0119 decision 9).
	mux.HandleFunc("POST /internal/mcp-servers/{id}/oauth/token", m.WithMCPToken(m.OAuthToken))
	mux.HandleFunc("POST /internal/mcp-servers/{id}/oauth/revoke", m.WithMCPToken(m.OAuthRevoke))
	// The live pin of a catalog-pinned definition, asked before each operation that sends a
	// secret to its issuer: the code exchange, the refresh, and the revocation on a member's
	// Disconnect. Presenting a held access token to the MCP server is not one of them (ADR 0150
	// decision 5, #6081 part 4d).
	mux.HandleFunc("POST /internal/mcp-servers/{id}/catalog-pin", m.WithMCPToken(m.CatalogPin))
	// A sign-in to a catalog-pinned definition refused because it found another issuer: the
	// definition's pending issuer, for the tenant's administrator to confirm (#6081 part 5c).
	mux.HandleFunc("POST /internal/mcp-servers/{id}/catalog-issuer-changed", m.WithMCPToken(m.CatalogIssuerChanged))
	// The MCP catalog (ADR 0150): the member's search and the tenant's catalog policy. The
	// member routes answer mcp_catalog_off when AF_MCP_CATALOG turns it off.
	mcpcatalogsrv.Register(mux, cpMCPCatalog{memberAuth{cfg.mgr}}, cfg.mcpCatalog, cfg.mcpCatalogChecker)
	mcpcatalogsrv.RegisterFeatured(mux, cpMCPCatalog{memberAuth{cfg.mgr}}, cfg.mcpCatalogFeatured, cfg.mcpCatalog != nil)
	// Role-scoped docs pull (docs/build/04 §4.9). Same shape as the MCP poll — a
	// per-membership token, session-exempt via /internal/ — and the only way an ECS
	// workspace gets its docs at all, since there is no host path to bind-mount there.
	mux.HandleFunc("GET /internal/docs", newDocsAPI(cfg.mgr).download)
}

// Repository ops + source-control view + file browser: the relays that need a wrapper. The plain
// ones are repoRelays (relays_repos.go).
func registerRepoFSRoutes(mux *http.ServeMux, cfg config) {
	proxy := newAgentProxyAPI(cfg.mgr)
	mux.HandleFunc("PUT /api/fs/file", proxy.withResolved(proxy.fsFilePut))
	// The editor's AI edit suggestion (docs/log/44 Phase 4) — read-only generation, not
	// audited. The Agent holds it open with a heartbeat (httpx.HeldOpen), which only the
	// flushing stream proxy passes through before the ingress idle timeout.
	mux.HandleFunc("POST /api/fs/suggest-edit", proxy.withResolved(proxy.stream))
}

// CP-owned per-workspace settings (editable while stopped; applied at start). The per-CLI
// settings, usage, toolchains and UI prefs the Agent answers are settingsRelays
// (relays_settings.go), the agent memory routes memoryRelays (relays_memory.go).
func registerAgentEnvRoutes(mux *http.ServeMux, cfg config) {
	// CP-owned per-workspace settings (editable while stopped; applied at start).
	wss := newWSSettingsAPI(cfg.mgr)
	mux.HandleFunc("GET /api/env/ws-settings", wss.withResolved(wss.get))
	mux.HandleFunc("PUT /api/env/ws-settings", wss.withResolved(wss.put))
	// Reissue the preview URL (docs/log/81 §4.1). POST rather than GET/PUT because it
	// throws state away.
	mux.HandleFunc("POST /api/env/ws-settings/preview/reissue", wss.withResolved(wss.reissuePreview))
	mux.HandleFunc("POST /api/env/ws-settings/dev-idp/rotate", wss.withResolved(wss.rotateDevIdPSecret))
	// Test personas of the development OIDC IdP (ADR 0116, #2223).
	mux.HandleFunc("GET /api/env/ws-settings/dev-idp/personas", wss.withResolved(wss.listPersonas))
	mux.HandleFunc("POST /api/env/ws-settings/dev-idp/personas", wss.withResolved(wss.createPersona))
	mux.HandleFunc("DELETE /api/env/ws-settings/dev-idp/personas/{id}", wss.withResolved(wss.deletePersona))
	// Previews shared inside the same tenant (docs/log/81 §14.6). withMembership, not
	// withResolved: this reads another Workspace's publication settings, so the caller's
	// own container is not needed and the answer is available while it is stopped.
	mux.HandleFunc("GET /api/preview/shared", wss.withMembership(wss.sharedPreviews))
}

// Connections ops the CP owns or wraps: the OAuth grants whose callbacks the CP serves, and
// the relays that need a wrapper. The plain relays are connectionRelays (relays_connections.go).
func registerConnectionRoutes(mux *http.ServeMux, cfg config) {
	proxy := newAgentProxyAPI(cfg.mgr)
	rest := proxy.withResolved(proxy.rest)
	// restLogin gates the start/poll/complete legs of an agent-CLI login flow on
	// the workspace being fully rolled out (see restLoginFlow) — their state lives
	// only in the Agent process's memory, so a wake-triggered task swap mid-flow
	// silently drops it otherwise.
	restLogin := proxy.withResolved(proxy.restLoginFlow)
	// OAuth sign-in for MCP servers that require it (ADR 0119 P2, internal/mcpsignin). start
	// and disconnect are CP handlers (state, session binding, audit); status and the member's
	// client id are plain proxies. The Agent's /oauth/callback is never proxied from the Console.
	withRes, signIn := proxy.withResolved, newMCPSignIn(cfg)
	mux.HandleFunc("POST /api/mcp-servers/{id}/oauth/start", withRes(onSignInWorkspace(signIn.Start)))
	mux.HandleFunc("DELETE /api/mcp-servers/{id}/oauth", withRes(onSignInWorkspace(signIn.Disconnect)))
	// The callback sits under the auth-exempt /oauth2/ prefix and gates on the session itself.
	// The CIMD document is exempted by its exact path: nothing else under /oauth/ is public.
	mux.HandleFunc("GET "+mcpsignin.CallbackPath, signIn.Callback)
	exemptExact(mcpsignin.CIMDPath)
	mux.HandleFunc("GET "+mcpsignin.CIMDPath, signIn.CIMD)
	// A Bitbucket connect or disconnect changes what the member may post, so the cached
	// posting capability is withdrawn on both sides of the Agent's answer (#2709).
	bbReset := proxy.withResolved(func(w http.ResponseWriter, r *http.Request, res *resolved) {
		if r.PathValue("host") != "bitbucket.org" {
			rest(w, r)
			return
		}
		workitemsrv.ResetCommentCapability(r.Context(), cfg.mgr.store, res.mv.MembershipID)
		rest(w, r)
		workitemsrv.ResetCommentCapability(r.Context(), cfg.mgr.store, res.mv.MembershipID)
	})
	// A member may mark an MCP server as a watch source only while the tenant allows it (ADR 0133
	// §8); the Agent enforces the switch too.
	mux.HandleFunc("POST /api/mcp-servers", proxy.withResolved(cfg.gateMCPWatch(rest)))
	mux.HandleFunc("PUT /api/mcp-servers/{id}", proxy.withResolved(cfg.gateMCPWatch(rest)))
	mux.HandleFunc("PUT /api/connections/git/{host}", bbReset)
	mux.HandleFunc("DELETE /api/connections/git/{host}", bbReset)
	// Git provider OAuth — CP-native for BOTH providers since docs/log/71: the OAuth app is
	// the tenant's, and the tenant's row lives in the CP's database. GitHub's device
	// flow used to be proxied to the Agent (restLogin), which is why the paths keep
	// their shape — the Console calls exactly the same two endpoints.
	conn := cfg.connections()
	mux.HandleFunc("POST /api/connections/git/github/oauth/start", conn.GitHubStart)
	mux.HandleFunc("POST /api/connections/git/github/oauth/poll", conn.GitHubPoll)
	mux.HandleFunc("GET /api/connections/git/bitbucket/oauth/start", conn.BitbucketStart)
	mux.HandleFunc("GET /api/oauth/bitbucket/callback", conn.BitbucketCallback)
	mux.HandleFunc("GET /api/oauth/jira/callback", conn.JiraCallback)
	mux.HandleFunc("POST /api/connections/teams/oauth/start", withRes(onSignInWorkspace(cfg.teams().Start)))
	mux.HandleFunc("DELETE /api/connections/teams", proxy.withResolved(cfg.teamsDisconnect(rest)))
	mux.HandleFunc("POST /api/connections/teams/confirm", proxy.withResolved(cfg.teamsConfirm(rest)))
	// Beside its GET and DELETE in registerScheduleRoutes; this one asks the Agent for the destination.
	mux.HandleFunc("PUT /api/schedules/{id}/teams-permission", withRes(cfg.giveTeamsPermission(newTeamsPermissionAPI(cfg.mgr))))
	mux.HandleFunc("GET "+teamssignin.CallbackPath, cfg.teams().Callback)
	// Which OAuth buttons this member's tenant can offer (docs/log/71 §71.4). CP-native and
	// separate from GET /api/connections on purpose: that one is proxied to the Agent
	// and answers 502 while the workspace is stopped, which is exactly when this tab is
	// being looked at.
	gitOAuth := newTenantGitOAuthAPI(cfg.mgr)
	mux.HandleFunc("GET /api/git-oauth", gitOAuth.withMembership(gitOAuth.availability))
	// The Agent's refresh bridge (docs/log/71 §71.8): the tenant's client secret stays in the
	// CP, so the workspace posts its refresh token here instead of holding the secret.
	// Session-exempt via the /internal/ prefix; authenticated by AF_GIT_OAUTH_TOKEN.
	exemptPrefix("/internal/")
	gob := newGitOAuthBridgeAPI(cfg.mgr)
	mux.HandleFunc("POST /internal/git-oauth/bitbucket/refresh", gob.withGitOAuthToken(gob.refreshBitbucket))
	mux.HandleFunc("POST /internal/git-oauth/jira/refresh", gob.withGitOAuthToken(gob.refreshJira))
	mux.HandleFunc("POST /internal/teams/oauth/token", gob.withGitOAuthToken(cfg.teams().Token))
	mux.HandleFunc("GET /internal/teams/app", gob.withGitOAuthToken(cfg.teams().AppState))
	// Posts of a schedule the member permitted beforehand (teams_permission.go).
	mux.HandleFunc("POST /internal/teams/posts/claim", gob.withGitOAuthToken(gob.teamsClaim))
	mux.HandleFunc("POST /internal/teams/posts/{id}/report", gob.withGitOAuthToken(gob.teamsReport))
	mux.HandleFunc("POST /internal/teams/runs/nothing", gob.withGitOAuthToken(gob.teamsNothing))
	mux.HandleFunc("POST /internal/teams/runs/end", gob.withGitOAuthToken(gob.teamsRunEnd))
	// Replies to mentions the member allowed for a watch (teams_reply.go).
	mux.HandleFunc("POST /internal/teams/replies", gob.withGitOAuthToken(gob.teamsRepliesAllow))
	mux.HandleFunc("PUT /internal/teams/replies", gob.withGitOAuthToken(gob.teamsRepliesKeep))
	mux.HandleFunc("POST /internal/teams/replies/claim", gob.withGitOAuthToken(gob.teamsReplyClaim))
	mux.HandleFunc("POST /api/connections/claude/start", restLogin)
	mux.HandleFunc("POST /api/connections/claude/complete", restLogin)
	// agy (Antigravity CLI, docs/log/32) — claude-style flow: start returns the
	// authorize URL (+ flow_id; body carries method: oauth|gcp-project — M1
	// implements oauth only), complete submits the pasted code. usage feeds the
	// AgyCard's Starter-Quota gauge (TUI /usage scrape, agent-side).
	mux.HandleFunc("POST /api/connections/agy/start", restLogin)
	mux.HandleFunc("POST /api/connections/agy/complete", restLogin)
	// cursor (Cursor CLI, docs/log/40) — dedicated login flow: start returns the
	// authorize URL (+ flow_id), poll checks browser approval (no pasted code —
	// cursor self-polls). Proxied to the Agent (cursor owns ~/.config/cursor/auth.json).
	mux.HandleFunc("POST /api/connections/cursor/start", restLogin)
	mux.HandleFunc("POST /api/connections/cursor/poll", restLogin)
	mux.HandleFunc("POST /api/connections/grok/start", restLogin)
	mux.HandleFunc("POST /api/connections/grok/poll", restLogin)
	mux.HandleFunc("POST /api/connections/pi/start", restLogin)
	piRedirect := proxy.withResolved(func(w http.ResponseWriter, r *http.Request, res *resolved) {
		const maxPiLoginBody = 12 << 10
		if r.ContentLength > maxPiLoginBody {
			writeAPIErr(w, &apiError{http.StatusRequestEntityTooLarge, "too_large", "Pi login body exceeds the size limit"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxPiLoginBody)
		proxy.restLoginFlow(w, r, res)
	})
	mux.HandleFunc("POST /api/connections/pi/complete", piRedirect)
	mux.HandleFunc("POST /api/connections/pi/cancel", piRedirect)
	// kiro (Kiro CLI, docs/log/43) — dedicated device-flow login: start returns the
	// verification URL (+ user_code + flow_id), poll checks AWS-side approval (kiro
	// self-polls, no pasted code). Proxied to the Agent (kiro owns its credential
	// store under ~/.local/share/kiro-cli).
	mux.HandleFunc("POST /api/connections/kiro/start", restLogin)
	mux.HandleFunc("POST /api/connections/kiro/poll", restLogin)
	// muse (Muse Code, ADR 0095) — device-code login: start returns the verification URL
	// (+ user_code + flow_id), poll checks the Meta-side approval (muse self-polls, no pasted
	// code). api-key is the pay-as-you-go fallback. Proxied to the Agent, which owns the
	// credential under ~/.config/muse. start and poll take restLogin because the login child
	// lives in the Agent's memory; api-key and the disconnect carry no such state.
	mux.HandleFunc("POST /api/connections/muse/start", restLogin)
	mux.HandleFunc("POST /api/connections/muse/poll", restLogin)
	mux.HandleFunc("POST /api/connections/opencode/oauth/start", restLogin)
	mux.HandleFunc("POST /api/connections/opencode/oauth/poll", restLogin)
	mux.HandleFunc("POST /api/connections/codex/device/start", restLogin)
	mux.HandleFunc("POST /api/connections/codex/device/poll", restLogin)
	// OAuth (docs/log/80 §80.17): the CP builds the authorize URL on start, then receives
	// the callback and passes the token to the Agent (same shape as Bitbucket,
	// internal/connectsrv). Only the site choice is a Console -> Agent proxy.
	mux.HandleFunc("POST /api/connections/jira/oauth/start", conn.JiraStart)
}

// Internal git provider (docs/reference/internal-git-provider, ADR 0010).
// Repo management is CP-native (the CP owns the bare repos), so these are NOT
// proxied to the Agent like other providers. /git/* self-authenticates via a
// Basic git token — session-exempt.
func registerInternalGitRoutes(mux *http.ServeMux, cfg config) {
	exemptPrefix("/git/")
	g := newGitServerAPI(cfg.mgr, cfg.publicBaseURL)
	mux.HandleFunc("GET /api/internal-git/repos", g.withMembership(g.reposList))
	mux.HandleFunc("POST /api/internal-git/repos", g.withMembership(g.repoCreate))
	mux.HandleFunc("DELETE /api/internal-git/repos/{name}", g.withMembership(g.repoDelete))
	mux.HandleFunc("POST /api/internal-git/repos/{name}/rename", g.withMembership(g.repoRename))
	mux.HandleFunc("GET /api/internal-git/repos/{name}/branches", g.withMembership(g.branches))
	// Read-only browsing (clone-free): tree / blob / commits, served from the bare.
	mux.HandleFunc("GET /api/internal-git/repos/{name}/tree", g.withMembership(g.tree))
	mux.HandleFunc("GET /api/internal-git/repos/{name}/blob", g.withMembership(g.blob))
	mux.HandleFunc("GET /api/internal-git/repos/{name}/commits", g.withMembership(g.commits))
	// Every /git/ route goes through requireBase: without PUBLIC_BASE_URL the provider
	// is off, and a token seeded while it was on must not keep working.
	// Git LFS face (docs/reference/internal-git-provider, P3). More specific than the
	// smart-HTTP catch-all below, so these win for LFS paths; git-http-backend never
	// sees them. Same Basic git-token auth (session-exempt under /git/).
	mux.HandleFunc("POST /git/{slug}/{repo}/info/lfs/objects/batch", g.requireBase(g.lfsBatch))
	mux.HandleFunc("PUT /git/{slug}/{repo}/info/lfs/objects/{oid}", g.requireBase(g.lfsUpload))
	mux.HandleFunc("GET /git/{slug}/{repo}/info/lfs/objects/{oid}", g.requireBase(g.lfsDownload))
	// LFS file locking API (create / list / verify / unlock).
	mux.HandleFunc("POST /git/{slug}/{repo}/info/lfs/locks", g.requireBase(g.lfsLockCreate))
	mux.HandleFunc("GET /git/{slug}/{repo}/info/lfs/locks", g.requireBase(g.lfsLocksList))
	mux.HandleFunc("POST /git/{slug}/{repo}/info/lfs/locks/verify", g.requireBase(g.lfsLocksVerify))
	mux.HandleFunc("POST /git/{slug}/{repo}/info/lfs/locks/{id}/unlock", g.requireBase(g.lfsUnlock))
	// Smart-HTTP git face (clone/fetch/push). Self-authenticating via a Basic git
	// token (session-exempt, like /mcp); handles every method.
	mux.HandleFunc("/git/{slug}/{repo...}", g.requireBase(g.gitHTTP))
}

// Browser Page lifecycle + restricted rendering/input WebSocket (docs/log/31).
// The browser implementation remains separate from terminal relay semantics:
// binary JPEG frames are replaceable under backpressure, PTY bytes are not.
func registerBrowserRoutes(mux *http.ServeMux, cfg config) {
	browser := newBrowserAPI(cfg.mgr)
	rest := browser.withResolved(browser.rest)
	mux.HandleFunc("POST /api/browser/pages", rest)
	mux.HandleFunc("GET /api/browser/pages/{id}", rest)
	mux.HandleFunc("DELETE /api/browser/pages/{id}", rest)
	mux.HandleFunc("GET /api/browser/attach-targets", rest)
	mux.HandleFunc("POST /api/browser/attachments", rest)
	mux.HandleFunc("GET /api/browser/attachments", rest)
	mux.HandleFunc("GET /api/browser/attachments/{id}", rest)
	mux.HandleFunc("DELETE /api/browser/attachments/{id}", rest)
	mux.HandleFunc("POST /api/browser/attachments/{id}/control-mode", rest)
	mux.HandleFunc("GET /api/browser/attachments/{id}/targets", rest)
	mux.HandleFunc("POST /api/browser/attachments/{id}/retarget", rest)
	mux.HandleFunc("POST /api/browser/attachments/{id}/handoff", rest)
	mux.HandleFunc("POST /api/browser/attachments/{id}/handoff-result", rest)
	mux.HandleFunc("GET /ws/browser", browser.withResolved(browser.socket))
	mux.HandleFunc("GET /ws/browser-attachments", browser.withResolved(browser.attachmentSocket))
}

// Terminal PTY (proxied WebSocket) + preview proxy to a service the user started
// inside their container (Spring Boot, dev server, ...) via the Agent's
// /proxy/{port}. The redirect adds the trailing slash so the app resolves
// relative assets under the path.
func registerTerminalPreviewRoutes(mux *http.ServeMux, cfg config) {
	proxy := newAgentProxyAPI(cfg.mgr)
	pv := newPreviewAPI(cfg.mgr, cfg.publicBaseURL)
	mux.HandleFunc("GET /ws/terminal", proxy.withResolved(proxy.terminal))
	mux.HandleFunc("/preview/{port}", pv.redirect)
	mux.HandleFunc("/preview/{port}/{rest...}", pv.gatePathForm(pv.withPreviewResolved(pv.proxy)))
	// Console-origin half of the preview-subdomain handshake (docs/log/81 §6). It lives
	// HERE, on the authenticated origin, precisely so an unauthenticated visitor meets
	// the normal login before any token exists.
	mux.HandleFunc("GET "+previewHandshakePath, newPreviewHostAPI(cfg).handshake)
	// A pasteable link that stays valid across restarts (docs/log/81 §14.6). This one too
	// must sit on the Console origin, inside authGate, so a logged-out visitor meets the
	// login first.
	mux.HandleFunc("GET "+previewOpenPath, newPreviewHostAPI(cfg).openStable)
	// The owner opening an unlisted port on their own subdomain (preview_grant.go).
	mux.HandleFunc("GET "+previewOwnOpenPath, newPreviewHostAPI(cfg).openOwn)
}

// Legacy path compatibility: the deployment used to be served under
// /agent-fleet (oauth2-proxy + Caddy stripped it). Now it's at the root, so
// old bookmarks — and any stale post-login next=/agent-fleet/… — would 404.
// Redirect /agent-fleet[/…] -> /… (auth-exempt, so it fires before login and
// the dead prefix never reaches next=).
// stripLegacyPrefix removes the first path segment when it decodes to
// "agent-fleet" and keeps the rest escaped as received. The mux matches on the
// decoded segment, so a percent-encoded spelling of the prefix reaches the
// handler too; trimming a literal prefix would leave it in place and redirect
// to the same URL forever.
func stripLegacyPrefix(escaped string) string {
	rest := strings.TrimPrefix(escaped, "/")
	seg, tail, _ := strings.Cut(rest, "/")
	if d, err := url.PathUnescape(seg); err == nil && d == "agent-fleet" {
		return "/" + tail
	}
	return escaped
}

func registerLegacyRedirect(mux *http.ServeMux) {
	exemptExact("/agent-fleet")
	exemptPrefix("/agent-fleet/")
	legacyRedirect := func(w http.ResponseWriter, r *http.Request) {
		dest := stripLegacyPrefix(r.URL.EscapedPath())
		if r.URL.RawQuery != "" {
			dest += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, localredirect.Safe(dest), http.StatusFound)
	}
	mux.HandleFunc("/agent-fleet", legacyRedirect)
	mux.HandleFunc("/agent-fleet/", legacyRedirect)
}

// Static Console (catch-all). Vite emits content-hashed files under assets/ —
// a rebuild changes the name, never the bytes — so those are safe to cache
// long-term (the mobile win: no multi-MB bundle re-download per open). The
// unhashed entry points (index.html, version.json, sw.js) stay no-store so a
// reload / the deploy check always sees the latest build.
func registerStatic(mux *http.ServeMux, cfg config) {
	// Console action route (docs/log/53 §53.7). The Console is a static SPA, so no
	// file exists at this path — under the catch-all FileServer alone the very
	// link attach_chromium tells the agent to hand the user 404s. Serve the same
	// shell: index.html re-points its dynamic <base> at the Workspace root and
	// App.tsx turns the id into a pane. It stays session-gated like "/", so a
	// logged-out deep link round-trips through /login?next=… and lands here.
	shell := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// index.html pulls its <base href> bootstrap in as "?af-bootstrap": a query-only URL
		// keeps the document's own path, which a path-relative one would lose behind a
		// path-stripping proxy before the bootstrap has set <base> (public/base-bootstrap.js).
		if r.URL.Query().Has("af-bootstrap") {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			http.ServeFile(w, r, filepath.Join(cfg.consoleDir, "base-bootstrap.js"))
			return
		}
		serveConsoleIndex(w, r, cfg)
	}
	mux.HandleFunc("GET /open/browser-attachment/{id}", shell)
	mux.HandleFunc("GET /open/browser-attachment/{id}/{$}", shell)

	// Per-deployment branding (brand.go). Always registered, because branding is switched
	// on from the Admin modal at run time — a route table that depended on the value at
	// boot would mean "your colour appears after the next restart". Each handler falls
	// straight through to the shipped bytes while nothing is branded. The icons stay
	// auth-exempt under /brand/ (the login page needs them before there is a session).
	//
	// The manifest joins them. An installed PWA is a WebAPK that froze the manifest's
	// colour, icons and name at install time; the only thing that refreshes them is
	// Chrome re-fetching this path in the background, and a 401 there leaves the home
	// screen on the previous deployment's colour forever. It is the same brand triple the
	// login page already shows an anonymous caller — no tenant, session or workspace data
	// is in it — so exempting costs nothing that /brand/ has not already given away.
	exemptExact("/manifest.webmanifest")
	// The built draw.io viewer documents load into an origin-less sandboxed frame, so they
	// cannot count on the session cookie; they hold public viewer code and no data.
	exemptExact("/drawio-frame-light.html", "/drawio-frame-dark.html")
	mux.HandleFunc("GET /{$}", shell)
	mux.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		serveConsoleManifest(w, r, cfg)
	})
	icons := newBrandIcons(cfg.brand, cfg.consoleDir)
	for _, name := range brandTintedIcons {
		mux.HandleFunc("GET /brand/"+name, icons.serve)
	}

	fs := http.FileServer(http.Dir(cfg.consoleDir))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		fs.ServeHTTP(w, r)
	}))
}

// jsonSameOriginOnly refuses, before next reads anything, a body that is not JSON or a request a
// page other than the Console made (memberOriginRequestCheck), for relayed writes that are not
// member-origin signed but must not be forgeable from a same-site preview origin.
func jsonSameOriginOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if aerr := memberOriginRequestCheck(r); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		next(w, r)
	}
}

// watchAppSecretEnv is the deployment's GitHub App webhook secret, the App's own setting. Unset
// leaves /webhooks/github off (ADR 0133 step 4).
const watchAppSecretEnv = "AF_GITHUB_WEBHOOK_SECRET"

// watchDeps adapts the manager to watchingress.Deps.
type watchDeps struct{ m *manager }

func (d watchDeps) Store() watchingress.Store { return d.m.store }
func (d watchDeps) VerifyBridge(ctx context.Context, signKey []byte, token string, verify func([]byte, string) (string, bool)) (string, bool) {
	return d.m.verifyBridge(ctx, signKey, token, verify)
}
func (d watchDeps) SigningRoot() []byte   { return d.m.tokenSigningRoot() }
func (d watchDeps) PublicBaseURL() string { return d.m.publicBaseURL }
func (d watchDeps) TeamsClientID(ctx context.Context, tenantID string) (string, error) {
	row, found, err := d.m.store.GetTenantGitOAuth(ctx, tenantID, gitOAuthTeams)
	if err != nil || !found || !teamsauth.ValidDirectoryID(row.DirectoryID) {
		return "", err
	}
	return row.ClientID, nil
}
func (d watchDeps) AgentClient() *http.Client { return agentHTTPClient }
func (d watchDeps) RecordPRRead(ctx context.Context, membershipID, key string, r watchingress.PRRead, readAt time.Time) (int64, error) {
	return workitemsrv.RecordWatchPRRead(ctx, d.m.store, membershipID, key, r, readAt)
}
func (d watchDeps) AgentEndpoint(ws store.Workspace) (string, string) {
	rt := d.m.runtimeFor(ws, noSecretKeys)
	if rt == nil {
		return "", ""
	}
	return rt.Endpoint(), rt.Token()
}

// registerWatchIngressRoutes serves the watch engine's webhook ingress and its Agent-facing
// bridge. /webhooks/ is public: every delivery proves itself with a signature (ADR 0133 §4).
func registerWatchIngressRoutes(mux *http.ServeMux, cfg config) {
	exemptPrefix("/internal/", "/webhooks/")
	watchingress.New(watchDeps{cfg.mgr}, strings.TrimSpace(os.Getenv(watchAppSecretEnv))).Register(mux)
}
