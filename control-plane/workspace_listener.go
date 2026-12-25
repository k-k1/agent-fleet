// workspace_listener.go — the CP's second listener, for workspaces only (ADR 0106 decision 8).
//
// The ordinary listener is safe only because the ingress is its sole client
// (docs/build/09-deploy.md §9.3): AUTH=proxy trusts the identity header without stripping
// it, and withClientIP reads X-Forwarded-For by hop count without asking who sent it. A
// workspace connecting to that port directly could therefore name any user and any client
// address. Where workspaces cannot reach the CP through the ingress (Kubernetes), they get
// this listener instead: the routes the Agent calls and nothing else, each authenticated by
// its own per-membership bearer token, with every identity and forwarding header removed
// and the client taken from the connection itself.
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"time"
)

// workspaceRoutes is every pattern the workspace listener serves, spelled exactly as it is
// registered in buildMux. It is a list of patterns and not of path prefixes on purpose:
// /internal/ also carries the egress proxy's routes (/internal/egress*), which a workspace
// must never reach. Every entry authenticates with a bearer token of its own and reads
// neither the session cookie, the identity header nor the client address.
//
// Adding an Agent → CP call means adding its pattern here and its request to
// TestWorkspaceListenerServesKnownAgentCalls: a call left off works everywhere except on a
// deployment that sets AF_CP_INTERNAL_LISTEN. TestWorkspaceListenerCoversAgentInternalPaths
// fails when an /internal/ path the Agent's code names is missing here.
var workspaceRoutes = map[string]bool{
	// Docs pull (AF_DOCS_TOKEN).
	"GET /internal/docs": true,
	// Branch naming rules (AF_BRANCH_RULES_TOKEN).
	"GET /internal/branch-rules": true,
	// Credential policy (AF_ROUTE_POLICY_TOKEN, ADR 0138 D12).
	"GET /internal/route-policy": true,
	// Tenant MCP registry and the OAuth relay for its servers (AF_MCP_TOKEN).
	"GET /internal/mcp-servers":                              true,
	"POST /internal/mcp-servers/{id}/oauth/token":            true,
	"POST /internal/mcp-servers/{id}/oauth/revoke":           true,
	"POST /internal/mcp-servers/{id}/catalog-pin":            true,
	"POST /internal/mcp-servers/{id}/catalog-issuer-changed": true,
	// AWS profiles (AF_AWS_PROFILES_TOKEN).
	"GET /internal/aws-profiles": true,
	// Google Cloud profiles (AF_GCP_PROFILES_TOKEN).
	"GET /internal/gcp-profiles": true,
	// Memo queue (AF_MEMO_TOKEN). Of the /internal/memo-categories face only the list is
	// listed: the Agent's memo relay (list_memos marks which categories are queues) calls it,
	// and no Agent code writes a category.
	// Auto-run queues (AF_MEMO_TOKEN): the two reads the operator's tools call. The token is every
	// session's, so no write, release, fire, resume or end is listed (ADR 0137, addendum 2026-11-21).
	"GET /internal/memo-queues":                         true,
	"GET /internal/memo-queues/{categoryId}/deliveries": true,
	"GET /internal/memo-categories":                     true,
	"GET /internal/memos":                               true,
	"POST /internal/memos":                              true,
	"POST /internal/memos/flush":                        true,
	"PATCH /internal/memos/{id}":                        true,
	"DELETE /internal/memos/{id}":                       true,
	// A queue run's hand-back, relayed by the Agent's POST /memos/defer (ADR 0137, addendum
	// 2026-11-19, part B).
	"POST /internal/memo-deliveries/{id}/defer": true,
	// Schedules (AF_SCHEDULE_TOKEN).
	"GET /internal/schedules":               true,
	"POST /internal/schedules":              true,
	"POST /internal/schedules/limit-resume": true,
	"GET /internal/schedules/limit-resume":  true,
	"PATCH /internal/schedules/{id}":        true,
	"DELETE /internal/schedules/{id}":       true,
	// The Agent's cancel of a usage-limit resume, which leaves a row a person paused (#6936) or made into
	// another schedule (#7030).
	"DELETE /internal/schedules/{id}/unless-paused": true,
	// The same when the session ends, which takes a paused resume too (#6993).
	"DELETE /internal/schedules/{id}/limit-resume": true,
	"POST /internal/schedules/{id}/pause":          true,
	"POST /internal/schedules/{id}/resume":         true,
	"POST /internal/schedules/{id}/run-now":        true,
	"GET /internal/schedules/{id}/runs":            true,
	// The result of a once-schedule the Agent booked (its usage-limit resume, #5693).
	"GET /internal/schedules/{id}/outcome": true,
	// Run outcomes the Agent reports for a fire it did not deliver (held_inputs.go) or
	// delivered silently (chatx/schedule_delivery.go).
	"POST /internal/schedules/{id}/runs/not-executed": true,
	"POST /internal/schedules/{id}/runs/silent":       true,
	// Wake-only bookings for time watches (AF_SCHEDULE_TOKEN, ADR 0133 §7).
	"POST /internal/wakes":        true,
	"DELETE /internal/wakes/{id}": true,
	// Watch ingress registration and hooks (AF_WATCH_TOKEN). /webhooks/* is for providers, not
	// workspaces, and is not listed.
	"PUT /internal/watch-subjects":      true,
	"POST /internal/watch-reads":        true,
	"GET /internal/watch-hooks":         true,
	"POST /internal/watch-hooks":        true,
	"DELETE /internal/watch-hooks/{id}": true,
	// The shared Teams channel subscriptions (ADR 0155), under the same token.
	"PUT /internal/watch-teams":                      true,
	"PUT /internal/watch-teams/{id}/subscription":    true,
	"DELETE /internal/watch-teams/{id}/subscription": true,
	// Git OAuth refresh (AF_GIT_OAUTH_TOKEN).
	"POST /internal/git-oauth/bitbucket/refresh": true,
	"POST /internal/git-oauth/jira/refresh":      true,
	"POST /internal/teams/oauth/token":           true,
	"GET /internal/teams/app":                    true,
	"POST /internal/teams/posts/claim":           true,
	"POST /internal/teams/posts/{id}/report":     true,
	"POST /internal/teams/runs/nothing":          true,
	"POST /internal/teams/runs/end":              true,
	"POST /internal/teams/replies":               true,
	"PUT /internal/teams/replies":                true,
	"POST /internal/teams/replies/claim":         true,
	// Self-hosted engines (AF_ENGINE_ISSUE_TOKEN, then the session token). Registered only
	// when the deployment runs an engine; absent, they 404 here as they do on the main port.
	"POST /internal/engine/token":  true,
	"GET /internal/engine/catalog": true,
	"GET /engine/{key}/props":      true,
	"/engine/{key}/v1/{path...}":   true,
	// Provided model routes (AF_ROUTE_ISSUE_TOKEN, then the route token; ADR 0129). Registered
	// only with AF_PROVIDED_ROUTES=1.
	"POST /internal/route/token": true,
	"POST /internal/route/check": true,
	"/route/v1/{path...}":        true,
	// Internal git: smart HTTP and LFS (the Basic git token).
	"POST /git/{slug}/{repo}/info/lfs/objects/batch":     true,
	"PUT /git/{slug}/{repo}/info/lfs/objects/{oid}":      true,
	"GET /git/{slug}/{repo}/info/lfs/objects/{oid}":      true,
	"POST /git/{slug}/{repo}/info/lfs/locks":             true,
	"GET /git/{slug}/{repo}/info/lfs/locks":              true,
	"POST /git/{slug}/{repo}/info/lfs/locks/verify":      true,
	"POST /git/{slug}/{repo}/info/lfs/locks/{id}/unlock": true,
	"/git/{slug}/{repo...}":                              true,
}

// workspaceOnly serves a request through the same mux as the main listener, but only when
// the pattern that mux would pick is in workspaceRoutes; anything else is a 404, as if the
// route did not exist. Dispatching through the one mux, rather than registering the
// handlers a second time, keeps a single engine registry and a single set of handlers, so
// the two listeners cannot drift apart in what a route does — only in whether it is there.
func workspaceOnly(full *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Handler reports the pattern ServeHTTP would dispatch to, after the same path
		// cleaning; a redirect, a 405 and a miss all come back as a pattern not listed.
		if _, pattern := full.Handler(r); !workspaceRoutes[pattern] {
			http.NotFound(w, r)
			return
		}
		full.ServeHTTP(w, r)
	})
}

// workspaceUntrustedHeaders are the request headers a workspace could use to claim to be
// somebody or somewhere else. None of the workspace routes read them; removing them here
// keeps it that way for a handler written later.
var workspaceUntrustedHeaders = []string{
	"X-Forwarded-Email", "X-Forwarded-User", "X-Forwarded-Preferred-Username",
	"X-Auth-Request-Email", "X-Auth-Request-User", "X-Auth-Request-Access-Token",
	"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-IP", "Forwarded",
}

// workspaceEdge is the workspace listener's counterpart of withClientIP and the auth
// gate's header scrub: it drops the identity header (AUTH_EMAIL_HEADER, whatever it is
// named) and every forwarding header, and records the connection's own address as the
// client regardless of AF_TRUSTED_PROXY_HOPS — no proxy sits in front of this port.
func workspaceEdge(next http.Handler, identityHeader string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range workspaceUntrustedHeaders {
			r.Header.Del(h)
		}
		if identityHeader != "" {
			r.Header.Del(identityHeader)
		}
		ctx := context.WithValue(r.Context(), clientIPKey{}, resolveClientIP(r, 0))
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, workspaceListenerKey{}, true)))
	})
}

type workspaceListenerKey struct{}

// viaWorkspaceListener reports whether the request arrived on the workspace listener. Only
// workspaceEdge sets it, so no header a caller sends can.
func viaWorkspaceListener(ctx context.Context) bool {
	v, _ := ctx.Value(workspaceListenerKey{}).(bool)
	return v
}

// workspaceListenerHandler checks for public dev traffic before workspaceEdge
// strips the evidence. Every allowed route carries its own bearer token.
func workspaceListenerHandler(full *http.ServeMux, mgr *manager) http.Handler {
	handler := logRequests(gzipMiddleware(etagJSON(mgr.invalidatesSessionsOnWrite(workspaceOnly(full)))))
	return mgr.refusePublicDevAuth(workspaceEdge(handler, mgr.emailHeader))
}

// serveWorkspaceListener serves the workspace listener on ln, bound by recordThenServe. One that
// cannot bind or stops serving is fatal, like the main one: workspaces configured to call it would
// otherwise fail one feature at a time with nothing in the log saying why.
func serveWorkspaceListener(ln net.Listener, full *http.ServeMux, mgr *manager) {
	addr := ln.Addr().String()
	srv := &http.Server{Addr: addr, Handler: workspaceListenerHandler(full, mgr), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("workspace listener on %s (%d routes, ADR 0106 decision 8)", addr, len(workspaceRoutes))
	go func() {
		if err := srv.Serve(ln); err != nil {
			log.Fatalf("workspace listener (AF_CP_INTERNAL_LISTEN=%s): %v", addr, err)
		}
	}()
}

// workspaceListenerOnEveryInterface reports a docker deployment whose workspace listener binds
// every interface. On Kubernetes that is the pod's own address and the Service decides who
// reaches it; on a docker host it is the LAN and the tailnet too, and nothing but the bearer
// tokens stands in front of the routes. The supported docker setup binds the docker0 gateway
// address (09 §9.3).
func workspaceListenerOnEveryInterface(profile, addr string) bool {
	switch profile {
	case "", "local", "docker":
	default:
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "" || (ip != nil && ip.IsUnspecified())
}
