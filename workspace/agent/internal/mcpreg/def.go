// Package mcpreg is the MCP server registry (docs/log/48 + ADR0031): the definitions a
// user or tenant registers, composed into one effective list and handed to the
// assistant chat (per-invocation config) and to the interactive sessions (each CLI's
// native config file).
//
// This file holds the shared type and its validation. The type itself lives in
// internal/secrets because that IS the store for user-scope definitions (same as
// every other credential); mcpreg aliases it so callers read as registry code.
package mcpreg

import (
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// ServerDef is one registered MCP server. Alias, not a new type: handlers decode
// straight into it and the user-scope store persists it verbatim.
type ServerDef = secrets.MCPServer

// Targets selects the consumers a definition is handed to.
type Targets = secrets.MCPTargets

// Origins. A definition's origin decides who may edit it: user rows are fully
// editable, tenant rows are read-only locally (only opt-out), builtin rows are code.
const (
	OriginUser    = "user"
	OriginTenant  = "tenant"
	OriginBuiltin = "builtin"
)

// Transports. v1 is stdio + Streamable HTTP only. The legacy HTTP+SSE transport is
// deprecated in the MCP spec and needs a separate two-channel client to even probe,
// so it is left out rather than half-supported (docs/log/48 §14).
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
)

// MaskedValue is what a secret value is replaced with on the wire. A PUT that sends
// it back unchanged keeps the stored value (see MergeSecrets).
const MaskedValue = "***"

// nameRe is the intersection of what the target CLIs accept as a server key. codex
// writes it as a TOML bare key, which is the narrowest, so: letters, digits, dash,
// underscore, starting with an alphanumeric.
var nameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$`)

// reservedNames are the server names Agent Fleet itself occupies in the CLIs'
// configs. Letting a user register one of these would silently shadow the af tools.
var reservedNames = map[string]bool{"af": true, "agent-fleet": true}

// knownKinds are the kinds a definition may name: exactly the kinds that receive af's MCP
// servers (ServedKinds), so the two cannot disagree. mcpreg cannot read the kind registry's
// Caps.MCPClient itself (it sits below the kind packages: agents → transcript → mcpreg), so
// sessionx's TestMCPClientKindsMatchRegistry holds this list to the registry instead. The
// CP's admin validation derives its copy from the kind catalog snapshot
// (control-plane/internal/agentkinds).
var knownKinds = func() map[string]bool {
	m := make(map[string]bool, len(ServedKinds))
	for _, k := range ServedKinds {
		m[k] = true
	}
	return m
}()

// ValidationError marks a refusal caused by the definition itself — the caller sent
// something unusable, so it maps to a 400. Typed rather than string-sniffed so a
// store/IO failure can never be misreported as the user's fault (and vice versa).
//
// Code is the stable machine code the handler puts on the wire; the Console resolves
// it through its "err.<code>" catalog and only falls back to Msg (a language-neutral
// developer string) when a code is unmapped. One code per REASON — reusing a single
// "invalid" for every rule is what docs/log/23 P0-3 set out to remove. When adding or
// renaming a code, always add the matching "err.<code>" to
// console/src/lib/i18n/locales/{ja,en}/errors.ts in the same change.
type ValidationError struct {
	Code string
	Msg  string
}

func (e *ValidationError) Error() string { return e.Msg }

// Validation codes. Prefixed so they never collide with another subsystem's codes.
const (
	CodeNameInvalid     = "mcp_name_invalid"
	CodeNameReserved    = "mcp_name_reserved"
	CodeTransport       = "mcp_transport_unsupported"
	CodeCommandRequired = "mcp_command_required"
	CodeStdioNoURL      = "mcp_stdio_no_url"
	CodeTenantStdio     = "mcp_tenant_stdio"
	CodeURLRequired     = "mcp_url_required"
	CodeURLInvalid      = "mcp_url_invalid"
	CodeURLScheme       = "mcp_url_scheme"
	CodeURLHost         = "mcp_url_host"
	CodeURLCredentials  = "mcp_url_credentials"
	CodeURLOwnMCP       = "mcp_url_own_endpoint"
	CodeURLOwnMemory    = "mcp_url_own_memory_endpoint"
	CodeHTTPNoCommand   = "mcp_http_no_command"
	CodeEnvName         = "mcp_env_name_invalid"
	CodeHeaderName      = "mcp_header_name_invalid"
	CodeHeaderValue     = "mcp_header_value_invalid"
	CodeKindUnknown     = "mcp_kind_unknown"
	CodeTimeoutRange    = "mcp_timeout_range"
	CodeAuthUnknown     = "mcp_auth_unknown"
	CodeOAuthTransport  = "mcp_oauth_remote_only"
	CodeOAuthHeader     = "mcp_oauth_authorization_header"
	CodeOAuthUserSecret = "mcp_oauth_user_secret"
	CodeOAuthClient     = "mcp_oauth_client_invalid"
	CodeOAuthClientUser = "mcp_oauth_client_tenant_only"
	CodeOAuthScopes     = "mcp_oauth_scopes_invalid"
	CodeOAuthScopesUser = "mcp_oauth_scopes_tenant_only"
	CodeElicitUnknown   = "mcp_elicitation_unknown"
	CodeElicitOAuth     = "mcp_elicitation_oauth_only"
	CodeCallLimit       = "mcp_call_limit_invalid"
	CodeCallLimitUser   = "mcp_call_limit_tenant_only"
)

// maxDailyCallLimit bounds a daily call limit to a number a day of calls can reach.
const maxDailyCallLimit = 1_000_000_000

// AuthOAuth marks a definition whose server is signed in to with OAuth.
const AuthOAuth = "oauth"

func invalid(code, format string, a ...any) error {
	return &ValidationError{Code: code, Msg: fmt.Sprintf(format, a...)}
}

// ErrTenantStdio is the refusal behind ADR0031 decision 2: a tenant-distributed stdio
// server would let an admin run an arbitrary command in every member's container.
var ErrTenantStdio error = &ValidationError{
	Code: CodeTenantStdio,
	Msg:  "tenant-distributed MCP servers cannot use stdio (remote only)",
}

// validTenantClient: the issuer is a URL the Agent would fetch metadata from (https, or http on
// loopback) with no query or fragment, and the client id is RFC 6749 VSCHAR. Both come from the
// CP and end up in an authorization URL and a token request.
func validTenantClient(c secrets.MCPTenantClient) bool {
	u, err := url.Parse(c.Issuer)
	if !metadataURLUsable(u, err) || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if strings.TrimSpace(c.ClientID) == "" || len(c.ClientID) > 255 {
		return false
	}
	for _, r := range c.ClientID {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}

// validDefScopes: each entry a single RFC 6749 scope token without a comma, and the joined
// list within what StartOAuth accepts once selectScope has appended offline_access. An empty
// list means no scopes of the definition's own.
//
// A comma is legal in a scope token but splitScopes reads it as a separator (GitHub answers
// "a,b"), so "read,archive" would be granted as one scope and stepped up as two.
func validDefScopes(scopes []string) bool {
	hasOffline := false
	for _, s := range scopes {
		if s == "" || len(strings.Fields(s)) != 1 || strings.TrimSpace(s) != s || strings.Contains(s, ",") {
			return false
		}
		hasOffline = hasOffline || s == "offline_access"
	}
	joined := strings.Join(scopes, " ")
	if !hasOffline && len(joined)+len(" offline_access") > maxScopeLen {
		return false
	}
	return validScope(joined)
}

// Validate checks a definition for internal consistency. It does NOT check
// cross-definition constraints (name collisions) — that is the store's job, since
// it needs the whole effective list.
func Validate(d ServerDef) error {
	if !nameRe.MatchString(d.Name) {
		return invalid(CodeNameInvalid, "name must be 1-48 chars of [a-zA-Z0-9_-] starting alphanumeric: %q", d.Name)
	}
	// The generated shape is reserved as well: af's own server rotates through it
	// (af_server_name.go), and a user row wearing that shape would either shadow af or
	// be swept as one of af's leftovers.
	if reservedNames[strings.ToLower(d.Name)] || afNameRE.MatchString(strings.ToLower(d.Name)) {
		return invalid(CodeNameReserved, "%q is a name reserved by Agent Fleet", d.Name)
	}
	switch d.Auth {
	case "":
	case AuthOAuth:
		if d.Transport != TransportHTTP {
			return invalid(CodeOAuthTransport, "OAuth sign-in is for remote servers only")
		}
		if len(d.Headers) > 0 {
			return invalid(CodeOAuthHeader, "an OAuth server takes no static headers")
		}
		// Each member signs in for themselves, so there is no header value left for them to supply.
		if d.UserSecret {
			return invalid(CodeOAuthUserSecret, "an OAuth server asks members for no header values")
		}
		if d.OAuthClient != nil {
			if d.Origin != OriginTenant {
				return invalid(CodeOAuthClientUser, "only a tenant-distributed definition carries a pre-registered client")
			}
			if !validTenantClient(*d.OAuthClient) {
				return invalid(CodeOAuthClient, "a pre-registered client needs a client id and an https issuer")
			}
		}
	default:
		return invalid(CodeAuthUnknown, "unknown authentication: %q", d.Auth)
	}
	if d.Auth != AuthOAuth && d.OAuthClient != nil {
		return invalid(CodeOAuthClient, "a pre-registered client belongs to an OAuth server")
	}
	if len(d.Scopes) > 0 {
		if d.Auth != AuthOAuth || !validDefScopes(d.Scopes) {
			return invalid(CodeOAuthScopes, "scopes belong to an OAuth server and must be scope tokens without commas, %d bytes at most together with offline_access", maxScopeLen)
		}
		if d.Origin != OriginTenant {
			return invalid(CodeOAuthScopesUser, "only a tenant-distributed definition carries its own scopes")
		}
	}
	if d.DailyCallLimit != 0 {
		if d.DailyCallLimit < 0 || d.DailyCallLimit > maxDailyCallLimit || d.Auth != AuthOAuth {
			return invalid(CodeCallLimit, "a daily call limit belongs to an OAuth server and is a whole number from 1 to %d", maxDailyCallLimit)
		}
		if d.Origin != OriginTenant {
			return invalid(CodeCallLimitUser, "only a tenant-distributed definition carries a daily call limit")
		}
	}
	switch d.Elicitation {
	case "":
	case ElicitationRelay:
		// The relay fronts OAuth definitions only; any other one reaches its server directly.
		if d.Auth != AuthOAuth {
			return invalid(CodeElicitOAuth, "the relay answers elicitation only for an OAuth server")
		}
	default:
		return invalid(CodeElicitUnknown, "unknown elicitation handling: %q", d.Elicitation)
	}
	switch d.Transport {
	case TransportStdio:
		if strings.TrimSpace(d.Command) == "" {
			return invalid(CodeCommandRequired, "a stdio server needs a command")
		}
		if d.URL != "" || len(d.Headers) > 0 {
			return invalid(CodeStdioNoURL, "a stdio server cannot carry a URL or headers")
		}
		if d.Origin == OriginTenant {
			return ErrTenantStdio
		}
	case TransportHTTP:
		if err := validateURL(d.URL); err != nil {
			return err
		}
		if d.Command != "" || len(d.Args) > 0 || len(d.Env) > 0 {
			return invalid(CodeHTTPNoCommand, "a remote server cannot carry a command, args or env")
		}
	default:
		return invalid(CodeTransport, "unsupported transport: %q (stdio / http)", d.Transport)
	}
	for k := range d.Env {
		if !envNameRe.MatchString(k) {
			return invalid(CodeEnvName, "invalid environment variable name: %q", k)
		}
	}
	for k := range d.Headers {
		if strings.TrimSpace(k) == "" || strings.ContainsAny(k, "\r\n:") {
			return invalid(CodeHeaderName, "invalid header name: %q", k)
		}
	}
	for _, v := range d.Headers {
		if strings.ContainsAny(v, "\r\n") {
			return invalid(CodeHeaderValue, "a header value cannot contain a newline")
		}
	}
	for _, k := range d.Kinds {
		if !knownKinds[k] {
			return invalid(CodeKindUnknown, "unknown agent kind: %q", k)
		}
	}
	if d.TimeoutMS != 0 && (d.TimeoutMS < 1000 || d.TimeoutMS > 120000) {
		return invalid(CodeTimeoutRange, "timeout must be between 1000 and 120000 ms: %d", d.TimeoutMS)
	}
	return nil
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validateURL keeps a remote definition to an absolute http(s) URL. A URL with
// credentials in it is refused — it would land in every materialized config file in
// plain sight, where the masking contract can't reach it.
func validateURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return invalid(CodeURLRequired, "a remote server needs a URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return invalid(CodeURLInvalid, "cannot parse URL: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return invalid(CodeURLScheme, "URL must be http / https: %q", raw)
	}
	if u.Host == "" {
		return invalid(CodeURLHost, "URL has no host: %q", raw)
	}
	if u.User != nil {
		return invalid(CodeURLCredentials, "do not embed credentials in the URL (use a header)")
	}
	return nil
}

// AppliesTo reports whether d should be handed to a session of the given agent kind.
// An empty Kinds list means every kind.
func AppliesTo(d ServerDef, kind string) bool {
	return d.Enabled && d.Targets.Session && KindAllowed(d, kind)
}

// KindAllowed reports whether d is scoped to the given agent kind. An empty Kinds
// list means every kind. It gates BOTH consumers: an assistant runs on one backend
// CLI, so a definition scoped away from that CLI is no more usable in the chat than
// it is in an interactive session of the same kind.
func KindAllowed(d ServerDef, kind string) bool {
	if len(d.Kinds) == 0 {
		return true
	}
	for _, k := range d.Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// HasSecrets reports whether a definition carries any secret VALUE. Callers use it to
// refuse a fallback path that would put the definition somewhere weaker than a 0600
// file (docs/log/48 §5.1) — a definition with no secrets has nothing to protect.
func HasSecrets(d ServerDef) bool {
	for _, v := range d.Env {
		if v != "" {
			return true
		}
	}
	for _, v := range d.Headers {
		if v != "" {
			return true
		}
	}
	return false
}

// bearerRe matches a header value that is an HTTP Bearer credential: the scheme (any
// case) and a non-empty secret. The scheme survives masking so the Console can tell a
// Bearer token from any other Authorization value and open the right editor.
var bearerRe = regexp.MustCompile(`(?i)^(bearer)[ \t]+(\S.*)$`)

// maskedBearerRe matches what maskValue produces for a Bearer credential, in any scheme
// case. Only a header VALUE is ever compared against it, never an env value.
var maskedBearerRe = regexp.MustCompile(`(?i)^bearer[ \t]+\*\*\*$`)

// maskValue is the wire form of one stored header value: `Bearer ***` for a Bearer
// credential (the scheme is kept as stored), MaskedValue for everything else.
func maskValue(v string) string {
	if m := bearerRe.FindStringSubmatch(v); m != nil {
		return m[1] + " " + MaskedValue
	}
	return MaskedValue
}

// isMaskedHeader reports whether an incoming header value is a stand-in for the stored
// one rather than a new secret.
func isMaskedHeader(v string) bool {
	return v == MaskedValue || maskedBearerRe.MatchString(v)
}

// Masked returns a copy safe to send to the Console: every secret VALUE becomes
// MaskedValue while the keys stay visible (the user needs to see which headers and
// env vars a server carries). A header holding a Bearer credential keeps its scheme
// (`Bearer ***`); every other value, including a non-Bearer Authorization, is `***`.
func Masked(d ServerDef) ServerDef {
	out := d
	out.Env = maskMap(d.Env, func(string) string { return MaskedValue })
	out.Headers = maskMap(d.Headers, maskValue)
	return out
}

// maskMap replaces every value with mask(value) — EXCEPT an empty one, which stays
// empty. An absent value is not a secret being withheld, it is a value nobody has
// entered yet (a tenant user_secret definition arrives exactly like this), and masking it
// would tell the Console a credential is stored when none is, leaving the member no way
// to see that they are the ones who have to supply it.
func maskMap(m map[string]string, mask func(string) string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v == "" {
			out[k] = ""
			continue
		}
		out[k] = mask(v)
	}
	return out
}

// MergeSecrets resolves an incoming (masked) definition against the stored one: any
// value still equal to MaskedValue (a header may also send `Bearer ***`) keeps the
// stored value, everything else is taken as a new secret. A key absent from the
// incoming map is a deletion.
func MergeSecrets(incoming, stored ServerDef) ServerDef {
	out := incoming
	out.Env = mergeMap(incoming.Env, stored.Env, func(v string) bool { return v == MaskedValue })
	out.Headers = mergeMap(incoming.Headers, stored.Headers, isMaskedHeader)
	return out
}

func mergeMap(incoming, stored map[string]string, masked func(string) bool) map[string]string {
	if len(incoming) == 0 {
		return nil
	}
	out := make(map[string]string, len(incoming))
	for k, v := range incoming {
		if masked(v) {
			if old, ok := stored[k]; ok {
				out[k] = old
				continue
			}
			// Masked with nothing behind it: drop rather than store a literal "***" (or "Bearer ***"),
			// which would otherwise be sent to the server as a real credential.
			continue
		}
		out[k] = v
	}
	return out
}

// Ready reports whether a definition has everything it needs to actually start.
// A tenant definition marked user_secret arrives with header NAMES but no values;
// until the member fills them in, materializing it would only produce a server that
// fails to authenticate — so it is held back instead (docs/log/48 §5.2).
func Ready(d ServerDef) bool {
	if !d.Enabled {
		return false
	}
	switch d.Transport {
	case TransportStdio:
		return strings.TrimSpace(d.Command) != ""
	case TransportHTTP:
		if strings.TrimSpace(d.URL) == "" {
			return false
		}
		for _, v := range d.Headers {
			if strings.TrimSpace(v) == "" || isMaskedHeader(v) {
				return false
			}
		}
		return true
	}
	return false
}

// ownMCPPath is where every deployment serves its external MCP endpoint, and
// ownMemoryPath its memory-only endpoint.
const (
	ownMCPPath    = "/mcp"
	ownMemoryPath = "/mcp/memory"
)

// RefuseOwnMCP refuses a URL that is this deployment's own /mcp endpoint (the public
// or the internal CP base). That endpoint carries the member's full authority, so
// registering it would lift the session surface's own-children-only, no-delete limits.
// It is a guardrail against the self-loop, not a security boundary: it runs only when a
// definition is created or edited, never when stored ones are loaded, and an unset base
// refuses nothing. A different host, or another deployment, passes.
//
// The memory-only endpoint is refused as well: sessions already reach the same memory
// through the local af server, so registering it only adds a second copy of those tools.
func RefuseOwnMCP(raw string, bases ...string) error {
	for _, b := range bases {
		if SameMCPEndpoint(raw, b) {
			return invalid(CodeURLOwnMCP, "this is this deployment's own /mcp endpoint: connecting it would give sessions the member's full /mcp authority")
		}
		if sameEndpointPath(raw, b, ownMemoryPath) {
			return invalid(CodeURLOwnMemory, "this is this deployment's own /mcp/memory endpoint: sessions already have Agent Fleet memory through their local af tools")
		}
	}
	return nil
}

// SameMCPEndpoint reports whether raw reaches base's /mcp endpoint. The scheme is
// ignored, an absent port equals 80 and 443, hosts compare without a trailing dot and as
// parsed IPs, and both paths are cleaned because the server's mux redirects /mcp/../mcp
// and //mcp to /mcp. An empty or unparsable base never matches.
func SameMCPEndpoint(raw, base string) bool { return sameEndpointPath(raw, base, ownMCPPath) }

// sameEndpointPath is SameMCPEndpoint for any path below base.
func sameEndpointPath(raw, base, endpoint string) bool {
	if strings.TrimSpace(base) == "" {
		return false
	}
	a, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	b, err := url.Parse(strings.TrimSpace(base))
	if err != nil || b.Hostname() == "" || a.Hostname() == "" {
		return false
	}
	return endpointHost(a) == endpointHost(b) && endpointPort(a) == endpointPort(b) &&
		cleanEndpointPath(a.Path) == cleanEndpointPath(b.Path)+endpoint
}

func cleanEndpointPath(p string) string {
	if c := path.Clean("/" + p); c != "/" {
		return c
	}
	return ""
}

func endpointHost(u *url.URL) string {
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.Unmap().String()
	}
	return h
}

func endpointPort(u *url.URL) string {
	switch p := u.Port(); p {
	case "", "80", "443":
		return ""
	default:
		return p
	}
}
