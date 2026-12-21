package main

import (
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// previewAPI holds the /preview/{port} proxy handlers. Identity resolution comes from the
// embedded memberAuth (registration wraps these in withResolved, the same verdict
// resolvedFor gave); publicBaseURL is the only piece of config copied in, for building
// X-Forwarded-Prefix.
type previewAPI struct {
	memberAuth
	publicBaseURL string
}

func newPreviewAPI(m *manager, publicBaseURL string) previewAPI {
	return previewAPI{memberAuth{m}, publicBaseURL}
}

// previewTenantCookie carries the tenant resolved for a /preview/{port} tab across
// the sub-requests the previewed page issues on its own — relative CSS/JS and its
// own API calls never carry the Console's ?tenant= query, so without this they'd
// resolve with no tenant and 401/409. Path-scoped per port (see
// withPreviewResolved), so it never crosses to another preview tab.
const previewTenantCookie = "af_pv_tenant"

// previewTenantSel resolves the tenant for one /preview/{port} request: an
// explicit X-AF-Tenant header or ?tenant= query (only the Console's own first
// navigation sends one) always wins and is reported back via explicit=true so the
// caller can (re)mint the cookie; otherwise fall back to the cookie minted by that
// first navigation. The browser only attaches the cookie for requests under the
// path it was scoped to, so no port/tenant lookup is needed here to keep tabs
// apart.
func previewTenantSel(r *http.Request) (sel string, explicit bool) {
	if s := tenantSel(r); s != "" {
		return s, true
	}
	if c, err := r.Cookie(previewTenantCookie); err == nil && c.Value != "" {
		return c.Value, false
	}
	return "", false
}

// withPreviewResolved is withResolved's /preview/{port} counterpart: same
// identity/tenant/membership resolution (so a tampered or stale cookie still
// fails safe — selectMembership re-checks membership on every request, same as
// header/query — 401/403/409 unchanged), but the tenant can also come from
// previewTenantSel's cookie fallback. When the request carried an explicit
// selection, the cookie is (re)minted scoped to this exact port's path so the
// app's own follow-up requests (style.css, app.js, api/...) inherit it.
func (a previewAPI) withPreviewResolved(h func(http.ResponseWriter, *http.Request, *resolved)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := a.mgr.resolveIdentity(r)
		if id.key == "" {
			writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"})
			return
		}
		sel, explicit := previewTenantSel(r)
		res, aerr := a.mgr.resolveFull(r.Context(), id.key, id.email, sel)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		if explicit {
			a.setPreviewTenantCookie(w, r, sel)
		}
		h(w, r, res)
	}
}

// setPreviewTenantCookie scopes the cookie's Path to this exact port under the
// deployment's external prefix, e.g. "/agent-fleet/preview/8080/" — so it rides
// along with every sub-request this preview tab issues but never with another
// port's (a second preview tab may be a different tenant). No Max-Age: it lives
// only for the browser session, matching how long the plain query-string
// selection would have worked before this change. Plain (unsigned) value: a
// tampered cookie can only name a tenant the caller isn't a member of, which
// selectMembership already rejects on every request, so it carries no more trust
// than the ?tenant= query it stands in for.
func (a previewAPI) setPreviewTenantCookie(w http.ResponseWriter, r *http.Request, tenant string) {
	http.SetCookie(w, &http.Cookie{
		Name:     previewTenantCookie,
		Value:    tenant,
		Path:     a.externalPrefix() + "/preview/" + r.PathValue("port") + "/",
		HttpOnly: true,
		Secure:   forwardedProto(r) == "https",
		SameSite: http.SameSiteLaxMode,
	})
}

// proxy proxies /preview/{port}/{rest...} to the caller's Workspace Agent
// at /proxy/{port}/..., which in turn reaches a service the user started inside
// the container (Spring Boot, dev server, ...). Auth reuses withResolved — the same
// gateway-resolved identity as every other route — and the CP↔Agent bearer is
// injected here. We attach X-Forwarded-* so apps that honor them (Spring Boot's
// server.forward-headers-strategy) generate correct absolute URLs/redirects under
// the /preview/{port} sub-path. WebSocket and incremental flushing go through
// relayPreview.
func (a previewAPI) proxy(w http.ResponseWriter, r *http.Request, res *resolved) {
	rt := res.rt
	if err := a.mgr.touchWorkspace(r.Context(), res.ws.ID); err != nil {
		writeAPIErr(w, workspaceActivityAPIError(err))
		return
	}
	port := r.PathValue("port")
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		http.Error(w, "bad preview port", http.StatusBadRequest)
		return
	}

	rest := r.PathValue("rest")
	if unsafeRelayPath(rest) {
		http.Error(w, "bad preview path", http.StatusBadRequest)
		return
	}
	// Same relay as the host-mode preview (ADR 0062 decision 10): one implementation, so
	// WebSocket/HMR, streaming and the credential stripping cannot drift apart. What
	// differs is only the shape of the URL the browser used — here the app lives under
	// a sub-path, so it still gets X-Forwarded-Prefix.
	relayPreview(w, r, rt, previewRelayOptions{
		port:           n,
		path:           "/" + rest,
		publicHost:     r.Host,
		proto:          forwardedProto(r),
		prefix:         a.externalPrefix() + "/preview/" + port,
		identityHeader: a.mgr.emailHeader,
		sandbox:        true,
	})
}

// gatePathForm fronts the /preview/{port}/... route, before any identity resolution or
// workspace side effect.
//
// With a PreviewDomain the path form is not served at all: workspace content on the Console
// origin runs with the member's cookies, which the subdomain form exists to prevent
// (ADR 0062 decision 7), so the request is bounced to the owner-only subdomain entry.
//
// Without one the form stays (docker default), sandboxed by relayPreview, and a WebSocket
// upgrade from a page that is not the Console is refused here: a relayed page must not be
// able to open a credentialed socket to its own workspace.
func (a previewAPI) gatePathForm(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.mgr != nil && a.mgr.previewDomain != "" {
			a.redirectToSubdomain(w, r)
			return
		}
		if isWebSocketUpgrade(r) && refuseForeignWSOrigin(w, r) {
			return
		}
		next(w, r)
	}
}

// redirectToSubdomain sends a path-form request to the subdomain form through the
// owner-only entry (previewOwnOpenPath), which authenticates, grants an unlisted port and
// runs the handshake. The path-form route resolves the caller's own workspace, which is
// exactly what that entry does, so no link that worked before loses its target.
func (a previewAPI) redirectToSubdomain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "this preview is served on its own host; open it from the Console", http.StatusMethodNotAllowed)
		return
	}
	portStr := r.PathValue("port")
	if n, err := strconv.Atoi(portStr); err != nil || n < 1 || n > 65535 {
		http.Error(w, "bad preview port", http.StatusBadRequest)
		return
	}
	if unsafeRelayPath(r.PathValue("rest")) {
		http.Error(w, "bad preview path", http.StatusBadRequest)
		return
	}
	// The remainder is cut off by segment position, not by comparing against the decoded
	// port: the mux also matches an encoded "preview" or port, and an encoded reserved
	// character in a file name must stay encoded.
	segs := strings.SplitN(r.URL.EscapedPath(), "/", 4) // "", "preview", "{port}", rest
	next := "/"
	if len(segs) == 4 {
		next += segs[3]
	}
	// The app's query string is passed on as it came (order, duplicates, ";" and all: an app
	// may sign it); only our own tenant selector is taken out.
	if rq := withoutQueryKey(r.URL.RawQuery, "tenant"); rq != "" {
		next += "?" + rq
	}
	// The same precedence as every other route (header, query, cookie).
	tenant, _ := previewTenantSel(r)
	q := url.Values{}
	q.Set("port", portStr)
	q.Set("next", next)
	if tenant != "" {
		q.Set("tenant", tenant)
	}
	http.Redirect(w, r, a.externalPrefix()+previewOwnOpenPath+"?"+q.Encode(), http.StatusFound)
}

// isWebSocketUpgrade reports whether r asks for a WebSocket handshake.
func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") &&
		strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

// pathFormSandboxCSP is added to every relayed path-form response. Without allow-same-origin
// the document gets an opaque origin, so it cannot read the Console's API with the member's
// cookies, register a service worker, or touch the Console's storage.
const pathFormSandboxCSP = "sandbox allow-scripts allow-forms allow-popups allow-downloads"

// sandboxPathFormResponse confines an app response that is about to be served on the
// Console origin. The CSP is added next to, not over, the app's own: with several policies
// every one is enforced, so the app can only get stricter. Set-Cookie is dropped whole
// (stripAppLoginCookies keeps the app's own cookies for the subdomain form, where they land
// on the app's own origin); Service-Worker-Allowed and Clear-Site-Data would reach the
// Console's origin-wide state.
func sandboxPathFormResponse(h http.Header) {
	h.Add("Content-Security-Policy", pathFormSandboxCSP)
	h.Del("Set-Cookie")
	h.Del("Service-Worker-Allowed")
	h.Del("Clear-Site-Data")
}

// sensitiveBrowserCookie reports whether a cookie carries a login the previewed
// app must not see: the CP's own cookies, plus the session cookies a FRONT auth
// gateway sets on the same host (gatewayCookies and the operator's additions) —
// replaying one lets the app act as the signed-in user against the gateway-protected
// origin. It decides for the preview hosts only: the path form forwards no cookie.
// af_pv_tenant is AF's own preview-tenant resolution (this file's cookie), not a
// login, but it must not leak to the app either — the app must stay ignorant of
// AF's tenant-selection mechanism, same as it never sees ?tenant= itself.
func sensitiveBrowserCookie(name string) bool {
	// af_pv is the preview host's own gate cookie (preview_host_serve.go). It rides on
	// the SAME origin as the app, so unlike the others it is not kept off the app by
	// the browser — this list is the only thing that stops the app from reading its
	// own admission ticket and replaying it.
	if name == sessionCookie || name == stateCookie || name == previewTenantCookie || name == previewAuthCookie {
		return true
	}
	for _, e := range gatewayCookies {
		if matchCookieName(e, name) {
			return true
		}
	}
	for _, e := range extraGatewayCookies {
		if matchCookieName(e, name) {
			return true
		}
	}
	return false
}

// gatewayCookies are the default names of the login cookies common gateways set; a trailing
// "*" makes an entry a prefix (these cookies are split into numbered chunks when large).
// Only names an app would not choose for itself belong here.
var gatewayCookies = []string{
	"_oauth2_proxy*", "__Secure-_oauth2_proxy*", "__Host-_oauth2_proxy*",
	"AWSELBAuthSessionCookie*",
	"CF_Authorization", "CF_AppSession",
	"GCP_IAAP_AUTH_TOKEN_*", "__Host-GCP_IAP_AUTH_TOKEN_*",
	"mod_auth_openidc_session*",
	"authelia_session",
}

// extraGatewayCookies is AF_PREVIEW_GATEWAY_COOKIES: comma-separated names the operator adds,
// for a gateway whose cookie has a name of its own. The list above cannot be complete, and on a
// preview host every cookie not named is taken for the app's.
var extraGatewayCookies = parseCookieNames(os.Getenv("AF_PREVIEW_GATEWAY_COOKIES"))

// parseCookieNames parses an AF_PREVIEW_GATEWAY_COOKIES value. A bare "*" would drop every
// app's cookies, so it is ignored.
func parseCookieNames(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" && n != "*" {
			out = append(out, n)
		}
	}
	return out
}

// matchCookieName reports whether name is entry, or starts with it when entry ends in "*".
// Cookie names are case-sensitive.
func matchCookieName(entry, name string) bool {
	if p, ok := strings.CutSuffix(entry, "*"); ok {
		return strings.HasPrefix(name, p)
	}
	return entry == name
}

// setCookieName extracts the cookie name from a Set-Cookie header line.
func setCookieName(setCookie string) string {
	name, _, _ := strings.Cut(setCookie, "=")
	return strings.TrimSpace(name)
}

// redirect bounces /preview/{port} to /preview/{port}/ so the
// previewed app resolves its relative assets under the sub-path. The target is
// rebuilt with the external prefix because a path-stripping proxy (Caddy) has
// already removed it from r.URL.Path — redirecting to that bare path would drop
// /agent-fleet and escape the mount. No resolution preamble, so it registers unwrapped.
func (a previewAPI) redirect(w http.ResponseWriter, r *http.Request) {
	target := a.externalPrefix() + "/preview/" + r.PathValue("port") + "/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

// externalPrefix is the URL path the deployment is mounted under as seen by the
// browser (e.g. "/agent-fleet"), derived from PUBLIC_BASE_URL. Empty when CP is
// served at the root (local dev).
func (a previewAPI) externalPrefix() string {
	if a.publicBaseURL == "" {
		return ""
	}
	if u, err := url.Parse(a.publicBaseURL); err == nil {
		return strings.TrimRight(u.Path, "/")
	}
	return ""
}

// forwardedProto reports the original scheme, trusting an upstream
// X-Forwarded-Proto (Caddy/oauth2-proxy set it) before falling back to the CP's
// own connection.
func forwardedProto(r *http.Request) string {
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		return p
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// withoutQueryKey removes every "key" or "key=value" item from a raw query string without
// re-encoding the rest. Items that are not that key, empty ones included, are kept as they
// are, so a query without the key comes back byte for byte.
func withoutQueryKey(raw, key string) string {
	if raw == "" {
		return ""
	}
	var kept []string
	for _, item := range strings.Split(raw, "&") {
		name, _, _ := strings.Cut(item, "=")
		if n, err := url.QueryUnescape(name); err == nil && n == key {
			continue
		}
		kept = append(kept, item)
	}
	return strings.Join(kept, "&")
}
