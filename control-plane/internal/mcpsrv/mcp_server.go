package mcpsrv

// Tenant-distributed MCP servers (docs/log/48 P4 + ADR0031) — the CP half.
//
// Two faces over the same rows:
//
//   - /api/admin/mcp-servers*   tenant_admin (or super_admin) CRUD from the Console
//     admin modal. Audited. Refuses stdio.
//   - GET /internal/mcp-servers per-membership AF_MCP_TOKEN (mcp_server_bridge.go).
//     The Workspace agent polls it and caches the set as mcp-tenant.json, which the
//     registry composes into `builtin ∪ tenant ∪ user`.
//
// Why the definition lives here and not in each workspace: the CP is the only thing
// alive while a member's container is stopped, so it is the only place a set can be held
// that reaches every member (the same reason schedules live here).
//
// Validation is DUPLICATED from workspace/agent/internal/mcpreg/def.go. The two are
// separate Go modules, so the rules cannot be shared as code. The error CODES are kept
// identical on purpose — the Console resolves both through the same "err.<code>" catalog
// — and the agent re-validates everything it receives (mcpreg.acceptTenant), so a rule
// that drifts here is caught there rather than materialized into a member's CLI config.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Validation codes, identical to mcpreg's (docs/log/48 §11.3: one reason = one code).
// Adding or renaming one means updating "err.<code>" in
// console/src/lib/i18n/locales/{ja,en}/errors.ts in the same change.
const (
	codeMCPNameInvalid    = "mcp_name_invalid"
	codeMCPNameReserved   = "mcp_name_reserved"
	codeMCPNameTaken      = "mcp_name_taken"
	codeMCPCatalogPinned  = "mcp_catalog_pinned"
	codeMCPTransport      = "mcp_transport_unsupported"
	codeMCPTenantStdio    = "mcp_tenant_stdio"
	codeMCPURLRequired    = "mcp_url_required"
	codeMCPURLInvalid     = "mcp_url_invalid"
	codeMCPURLScheme      = "mcp_url_scheme"
	codeMCPURLHost        = "mcp_url_host"
	codeMCPURLCredentials = "mcp_url_credentials"
	codeMCPURLOwnMCP      = "mcp_url_own_endpoint"
	codeMCPURLOwnMemory   = "mcp_url_own_memory_endpoint"
	codeMCPHeaderName     = "mcp_header_name_invalid"
	codeMCPHeaderValue    = "mcp_header_value_invalid"
	codeMCPKindUnknown    = "mcp_kind_unknown"
	codeMCPTimeoutRange   = "mcp_timeout_range"
	codeMCPNotFound       = "mcp_not_found"
	codeMCPAuthUnknown    = "mcp_auth_unknown"
	codeMCPOAuthHeader    = "mcp_oauth_authorization_header"
	codeMCPOAuthSecret    = "mcp_oauth_user_secret"
	codeMCPOAuthClient    = "mcp_oauth_client_invalid"
	codeMCPOAuthReenter   = "mcp_oauth_secret_reenter"
	codeMCPHeaderReenter  = "mcp_header_secret_reenter"
	codeMCPOAuthScopes    = "mcp_oauth_scopes_invalid"
	codeMCPElicitUnknown  = "mcp_elicitation_unknown"
	codeMCPElicitOAuth    = "mcp_elicitation_oauth_only"
	codeMCPGroupLabel     = "mcp_group_label_invalid"
	codeMCPCallLimit      = "mcp_call_limit_invalid"
	codeMCPChanged        = "mcp_changed_meanwhile"
	codeMCPServerLimit    = "mcp_server_limit"
)

// mcpAuthOAuth marks a definition each member signs in to with OAuth (ADR 0119 decision 9). It
// distributes no credential, so it has no headers and no user_secret.
const mcpAuthOAuth = "oauth"

// mcpElicitationRelay matches the Agent's mcpreg.ElicitationRelay (ADR 0146 decision 6).
const mcpElicitationRelay = "relay"

// MaskedValue is what a stored header value is replaced with on the wire. Sending it
// back unchanged keeps the stored value, so the admin UI can edit a definition without
// ever handling the real credential (the connections convention, docs/log/48 §5.1).
const MaskedValue = "***"

// bearerRe / maskedBearerRe: a stored `Bearer <secret>` header value comes back as
// `Bearer ***` (scheme kept as stored, any case) so the Console can open an Authorization
// header in its Bearer editor; every other value, a non-Bearer Authorization included, is
// MaskedValue. Same rule as the Agent's mcpreg.Masked.
var (
	bearerRe       = regexp.MustCompile(`(?i)^(bearer)[ \t]+(\S.*)$`)
	maskedBearerRe = regexp.MustCompile(`(?i)^bearer[ \t]+\*\*\*$`)
)

// isMaskedHeader reports whether an incoming header value stands in for the stored one.
func isMaskedHeader(v string) bool {
	return v == MaskedValue || maskedBearerRe.MatchString(v)
}

// mcpNameRe is the intersection of what the target CLIs accept as a server key — codex
// writes it as a TOML bare key, the narrowest. Identical to mcpreg.nameRe.
var mcpNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$`)

// mcpReservedNames are the names Agent Fleet itself occupies in the CLIs' configs;
// distributing one would silently shadow the af tools in every member's container.
var mcpReservedNames = map[string]bool{"af": true, "agent-fleet": true}

// mcpKnownKinds are the agent kinds that run an MCP client, derived from the Agent's kind
// catalog snapshot (internal/agentkinds) rather than kept as a copy: the hand-kept copy is
// what left muse and lcpp refused here while the Agent accepted them (#1075).
var mcpKnownKinds = agentkinds.MCPClientKinds()

// mcpManagedDefaultKinds are the kinds create_session starts on the managed driver when the
// caller names none, derived from the same snapshot. lcpp and muse (managed-only) are in it:
// the Agent defaults them to managed anyway, so naming it changes nothing there. An older Agent that does not
// register them folds the kind to claude: an empty driver would have launched a claude TUI,
// managed is refused (driver_unsupported) — a refusal is the right answer to a kind it cannot run.
var mcpManagedDefaultKinds = agentkinds.ManagedDefaultKinds()

// mcpServerStore is the narrow store view this feature needs: the definitions plus the
// audit ledger (every admin mutation is recorded, docs/log/48 §9).
type mcpServerStore interface {
	store.MCPServerStore
	store.AuditStore
}

// ServerAPI serves both faces. It holds the CP seam (for master32 / custodian /
// tenant-admin gating) and a narrow store view.
type ServerAPI struct {
	cp    CP
	store mcpServerStore
}

// NewServerAPI builds both faces over the CP seam. The CP's own wiring is
// control-plane/mcp_wiring.go.
func NewServerAPI(cp CP) ServerAPI { return ServerAPI{cp, cp.Store()} }

// --- wire shapes -----------------------------------------------------------------

// mcpServerBody is the admin request/response shape. Field names follow the agent's
// ServerDef where they overlap (headers / targets / kinds / timeoutMs) so the Console
// can reuse its McpServer type, and snake_case for the CP-only fields (tenant_slug /
// user_secret) to match the rest of the admin API.
type mcpServerBody struct {
	ID         string            `json:"id,omitempty"`
	TenantSlug string            `json:"tenant_slug,omitempty"`
	Name       string            `json:"name"`
	Label      string            `json:"label,omitempty"`
	Transport  string            `json:"transport,omitempty"` // accepted for symmetry; must be http
	URL        string            `json:"url,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Targets    mcpTargets        `json:"targets"`
	Kinds      []string          `json:"kinds,omitempty"`
	TimeoutMS  int               `json:"timeoutMs,omitempty"`
	Enabled    bool              `json:"enabled"`
	UserSecret bool              `json:"user_secret,omitempty"`
	Auth       string            `json:"auth,omitempty"`
	// OAuthClient is the client the tenant registered at the server's authorization server. Its
	// secret is write-only: it comes back as MaskedValue, which sent back keeps it.
	OAuthClient *mcpOAuthClientBody `json:"oauth_client,omitempty"`
	// Scopes replaces what an OAuth server's sign-in would otherwise request (ADR 0146 decision 2).
	Scopes      []string `json:"scopes,omitempty"`
	Elicitation string   `json:"elicitation,omitempty"`
	// GroupLabel names the shared sign-in this OAuth server is in, e.g. "Google Workspace". Display
	// only: the Agent groups by client, never by this text.
	// A body that omits it keeps the stored label; "" clears it.
	GroupLabel *string `json:"group_label,omitempty"`
	// DailyCallLimit caps each member's tool calls a day on an OAuth server, through the relay
	// (ADR 0149 decision 5); 0 = no limit. A body that omits it keeps the stored limit.
	DailyCallLimit *int64 `json:"daily_call_limit,omitempty"`
	// Revision is the stored row's revision (read-only): raised by every change, distributed with
	// the definition, and compared with what each member's Agent adopted.
	Revision int64 `json:"revision,omitempty"`
	// CatalogRef and CatalogIssuerPending are read-only, listed to the tenant's administrators:
	// the catalog entry the definition is pinned to (ADR 0150), and the issuer a member's refused
	// sign-in reported, a hint for the administrator's confirmation. A save ignores both: a pin
	// moves only by a distribution, an adoption or a confirmation.
	CatalogRef           *distCatalogRef `json:"catalog_ref,omitempty"`
	CatalogIssuerPending string          `json:"catalog_issuer_pending,omitempty"`
	CreatedBy            string          `json:"created_by,omitempty"`
	CreatedAt            string          `json:"created_at,omitempty"`
	UpdatedAt            string          `json:"updated_at,omitempty"`
}

type mcpOAuthClientBody struct {
	Issuer       string `json:"issuer"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
}

type mcpTargets struct {
	Assistant bool `json:"assistant"`
	Session   bool `json:"session"`
}

// distDef is the definition as the Workspace agent consumes it — deliberately the
// agent's mcpreg.ServerDef JSON shape (camelCase, origin/enabled included) so the agent
// decodes it straight into its own type with no translation layer.
type distDef struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Label      string            `json:"label,omitempty"`
	Origin     string            `json:"origin"`
	Transport  string            `json:"transport"`
	URL        string            `json:"url,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Enabled    bool              `json:"enabled"`
	Targets    mcpTargets        `json:"targets"`
	Kinds      []string          `json:"kinds,omitempty"`
	TimeoutMS  int               `json:"timeoutMs,omitempty"`
	UserSecret bool              `json:"userSecret,omitempty"`
	Auth       string            `json:"auth,omitempty"`
	// OAuthClient carries no secret: with one, the Agent sends its token requests here.
	OAuthClient *distOAuthClient `json:"oauthClient,omitempty"`
	// Scopes is the agent's ServerDef.Scopes. The Agent drops a definition whose scopes it refuses,
	// and a dropped OAuth definition ends its sign-in on the next fetch, so only a list that passed
	// validDefScopes is ever stored to be sent here.
	Scopes      []string `json:"scopes,omitempty"`
	Elicitation string   `json:"elicitation,omitempty"`
	// GroupLabel is the agent's ServerDef.GroupLabel; an Agent that predates it ignores the field.
	GroupLabel string `json:"groupLabel,omitempty"`
	// DailyCallLimit and Revision are the agent's ServerDef fields of the same names. An Agent
	// that predates them ignores both: it does not limit, and reports no adopted revision.
	DailyCallLimit int64 `json:"dailyCallLimit,omitempty"`
	Revision       int64 `json:"revision,omitempty"`
	// CatalogRef is the agent's ServerDef.CatalogRef (ADR 0150 decision 6): with it the Agent signs
	// in only at the issuer it records, and stops for the administrator's confirmation of another.
	// An Agent that predates it ignores the field.
	CatalogRef *distCatalogRef `json:"catalogRef,omitempty"`
}

// distCatalogRef is the agent's secrets.MCPCatalogRef, as far as a tenant definition carries it.
type distCatalogRef struct {
	Registry    string `json:"registry"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	RemoteIndex int    `json:"remoteIndex"`
	URL         string `json:"url"`
	Issuer      string `json:"issuer,omitempty"`
	NoOAuth     bool   `json:"noOAuth,omitempty"`
	VerdictAt   string `json:"verdictAt,omitempty"`
	// PinGen is the pin's generation, which the Agent records in a grant made under it and
	// compares with the live one (CatalogPin) before it exchanges a code or renews that grant.
	PinGen int64 `json:"pinGen,omitempty"`
}

// distCatalogRefOf is row's reference, nil for a row without one.
func distCatalogRefOf(row store.MCPServerRow) *distCatalogRef {
	c := row.Catalog
	if c.Registry == "" {
		return nil
	}
	return &distCatalogRef{Registry: c.Registry, Name: c.Name, Version: c.Version, RemoteIndex: c.RemoteIndex,
		URL: c.URL, Issuer: c.Issuer, NoOAuth: c.NoOAuth, VerdictAt: c.VerdictAt, PinGen: c.PinGen}
}

// distOAuthClient is the agent's secrets.MCPTenantClient.
type distOAuthClient struct {
	Issuer       string `json:"issuer"`
	ClientID     string `json:"clientId"`
	Confidential bool   `json:"confidential,omitempty"`
}

// --- header sealing ---------------------------------------------------------------

// sealHeaders encrypts the header map with the tenant KEK through the key custodian
// (custodian.go), returning the ciphertext and the key reference. Wrap/Unwrap are
// AES-256-GCM over opaque bytes with the keyRef as AAD — nominally a DEK envelope, used
// here for the secret field itself, which is exactly the shape docs/log/48 §3.2 asks for.
//
// With no master key (dev / single-node without a configured secret) the map is stored
// as plaintext JSON with an empty KeyRef, the same way the Agent's secret store degrades
// rather than refusing to work.
func (a ServerAPI) sealHeaders(ctx context.Context, tenantID string, h map[string]string) (enc, keyRef string, err error) {
	if len(h) == 0 {
		return "", "", nil
	}
	b, err := json.Marshal(h)
	if err != nil {
		return "", "", err
	}
	if len(a.cp.Master32()) == 0 || a.cp.Custodian() == nil {
		return string(b), "", nil
	}
	ct, err := a.cp.Custodian().Wrap(ctx, tenantID, b)
	if err != nil {
		return "", "", err
	}
	return ct, tenantID, nil
}

// openHeaders reverses sealHeaders. An unreadable row is an error, never an empty map:
// silently distributing a server with NO headers would turn an auth failure into a
// confusing "the server rejects everything" instead of naming the real cause.
func (a ServerAPI) openHeaders(ctx context.Context, enc, keyRef string) (map[string]string, error) {
	if enc == "" {
		return nil, nil
	}
	raw := []byte(enc)
	if keyRef != "" {
		// A row sealed under a tenant key, read back by a process that has no custodian
		// (the master key was removed / this is a different deployment). Say so instead of
		// dereferencing nil — a whole tenant's distribution failing over a key change is
		// exactly the case an operator needs named.
		if a.cp.Custodian() == nil {
			return nil, errors.New("row is sealed with a tenant key but no key custodian is configured")
		}
		b, err := a.cp.Custodian().Unwrap(ctx, keyRef, enc)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	var h map[string]string
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, err
	}
	return h, nil
}

// --- validation --------------------------------------------------------------------

// validateMCPBody enforces the tenant-distribution rules. transport is pinned to http:
// ADR0031 decision 2 refuses tenant stdio, and the table has no command columns to hold
// one, so this is the API half of a constraint the schema also carries.
func validateMCPBody(b mcpServerBody) *APIError {
	name := strings.TrimSpace(b.Name)
	if !mcpNameRe.MatchString(name) {
		return &APIError{http.StatusBadRequest, codeMCPNameInvalid,
			"name must be 1-48 chars of [a-zA-Z0-9_-] starting alphanumeric: " + b.Name}
	}
	if mcpReservedNames[strings.ToLower(name)] {
		return &APIError{http.StatusBadRequest, codeMCPNameReserved, name + " is a name reserved by Agent Fleet"}
	}
	switch strings.TrimSpace(b.Transport) {
	case "", "http":
	case "stdio":
		return &APIError{http.StatusBadRequest, codeMCPTenantStdio,
			"tenant-distributed MCP servers cannot use stdio (remote only)"}
	default:
		return &APIError{http.StatusBadRequest, codeMCPTransport, "unsupported transport: " + b.Transport}
	}
	if aerr := validateMCPURL(b.URL); aerr != nil {
		return aerr
	}
	switch b.Auth {
	case "":
	case mcpAuthOAuth:
		if len(b.Headers) > 0 {
			return &APIError{http.StatusBadRequest, codeMCPOAuthHeader, "an OAuth server takes no static headers"}
		}
		if b.UserSecret {
			return &APIError{http.StatusBadRequest, codeMCPOAuthSecret, "an OAuth server asks members for no header values"}
		}
		if c := b.OAuthClient; c != nil && !validOAuthClient(*c) {
			return &APIError{http.StatusBadRequest, codeMCPOAuthClient, "a pre-registered client needs a client id and an https issuer"}
		}
	default:
		return &APIError{http.StatusBadRequest, codeMCPAuthUnknown, "unknown authentication: " + b.Auth}
	}
	if b.Auth != mcpAuthOAuth && b.OAuthClient != nil {
		return &APIError{http.StatusBadRequest, codeMCPOAuthClient, "a pre-registered client belongs to an OAuth server"}
	}
	if len(b.Scopes) > 0 && (b.Auth != mcpAuthOAuth || !validDefScopes(b.Scopes)) {
		return &APIError{http.StatusBadRequest, codeMCPOAuthScopes, fmt.Sprintf(
			"scopes belong to an OAuth server and must be scope tokens without commas, %d bytes at most together with offline_access", maxScopeLen)}
	}
	switch b.Elicitation {
	case "":
	case mcpElicitationRelay:
		if b.Auth != mcpAuthOAuth {
			return &APIError{http.StatusBadRequest, codeMCPElicitOAuth, "the relay answers elicitation only for an OAuth server"}
		}
	default:
		return &APIError{http.StatusBadRequest, codeMCPElicitUnknown, "unknown elicitation handling: " + b.Elicitation}
	}
	if aerr := validGroupLabel(b); aerr != nil {
		return aerr
	}
	if n := b.DailyCallLimit; n != nil && *n != 0 && (*n < 0 || *n > maxDailyCallLimit || b.Auth != mcpAuthOAuth) {
		return &APIError{http.StatusBadRequest, codeMCPCallLimit, fmt.Sprintf(
			"a daily call limit belongs to an OAuth server and is a whole number from 1 to %d", maxDailyCallLimit)}
	}
	for k, v := range b.Headers {
		if strings.TrimSpace(k) == "" || strings.ContainsAny(k, "\r\n:") {
			return &APIError{http.StatusBadRequest, codeMCPHeaderName, "invalid header name: " + k}
		}
		if strings.ContainsAny(v, "\r\n") {
			return &APIError{http.StatusBadRequest, codeMCPHeaderValue, "a header value cannot contain a newline"}
		}
	}
	for _, k := range b.Kinds {
		if !mcpKnownKinds[k] {
			return &APIError{http.StatusBadRequest, codeMCPKindUnknown, "unknown agent kind: " + k}
		}
	}
	if b.TimeoutMS != 0 && (b.TimeoutMS < 1000 || b.TimeoutMS > 120000) {
		return &APIError{http.StatusBadRequest, codeMCPTimeoutRange, "timeout must be between 1000 and 120000 ms"}
	}
	return nil
}

// validOAuthClient mirrors the Agent's validTenantClient, stricter on the issuer: https only,
// since the CP itself fetches its metadata for a confidential client. The client id is RFC 6749
// VSCHAR; the secret may hold anything but a control character.
func validOAuthClient(c mcpOAuthClientBody) bool {
	u, err := url.Parse(c.Issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if strings.TrimSpace(c.ClientID) == "" || len(c.ClientID) > 255 || len(c.ClientSecret) > 1024 {
		return false
	}
	for _, s := range []string{c.ClientID, c.ClientSecret} {
		for _, r := range s {
			if r < 0x20 || r > 0x7e {
				return false
			}
		}
	}
	return true
}

// maxDailyCallLimit is the Agent's bound on a daily call limit (mcpreg/def.go): a larger one would
// make the Agent drop the definition, ending every member's sign-in to it.
const maxDailyCallLimit = 1_000_000_000

// maxScopeLen is the Agent's bound on the scope parameter of an authorization request.
const maxScopeLen = 1024

// validDefScopes mirrors the Agent's rule of the same name (mcpreg/def.go): each entry one RFC 6749
// scope token (NQCHAR, no space) without a comma, and the joined list within maxScopeLen once
// offline_access is appended. The two are held equal by cases shared with the Agent
// (TestValidDefScopesMatchesTheAgent).
//
// The rule must not drift looser here: the Agent drops a definition it refuses, which ends every
// member's sign-in to it on the next fetch.
func validDefScopes(scopes []string) bool {
	hasOffline := false
	for _, s := range scopes {
		if s == "" || strings.ContainsRune(s, ',') {
			return false
		}
		for i := 0; i < len(s); i++ {
			if c := s[i]; c < 0x21 || c == 0x22 || c == 0x5c || c > 0x7e {
				return false
			}
		}
		hasOffline = hasOffline || s == "offline_access"
	}
	n := len(strings.Join(scopes, " "))
	if !hasOffline {
		n += len(" offline_access")
	}
	return n <= maxScopeLen
}

// joinScopes / splitScopes convert between the wire list and the column, which holds the tokens
// space-separated; a valid token contains no space.
func joinScopes(s []string) string { return strings.Join(s, " ") }

func splitScopes(s string) []string { return strings.Fields(s) }

// validateMCPURL keeps a distributed definition to an absolute http(s) URL with no
// embedded credentials — those would land in every member's materialized config file in
// plain sight, where the masking contract cannot reach them.
func validateMCPURL(raw string) *APIError {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return &APIError{http.StatusBadRequest, codeMCPURLRequired, "a remote server needs a URL"}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return &APIError{http.StatusBadRequest, codeMCPURLInvalid, "cannot parse URL: " + err.Error()}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return &APIError{http.StatusBadRequest, codeMCPURLScheme, "URL must be http / https: " + raw}
	}
	if u.Host == "" {
		return &APIError{http.StatusBadRequest, codeMCPURLHost, "URL has no host: " + raw}
	}
	if u.User != nil {
		return &APIError{http.StatusBadRequest, codeMCPURLCredentials, "do not embed credentials in the URL (use a header)"}
	}
	return nil
}

// --- row <-> wire ------------------------------------------------------------------

func joinTargets(t mcpTargets) string {
	var on []string
	if t.Assistant {
		on = append(on, "assistant")
	}
	if t.Session {
		on = append(on, "session")
	}
	return strings.Join(on, ",")
}

func splitTargets(s string) mcpTargets {
	var t mcpTargets
	for _, p := range strings.Split(s, ",") {
		switch strings.TrimSpace(p) {
		case "assistant":
			t.Assistant = true
		case "session":
			t.Session = true
		}
	}
	return t
}

func splitKinds(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// mergeHeaders resolves an incoming (masked) header map against the stored one: a value
// still equal to MaskedValue (or `Bearer ***`) keeps its stored counterpart, anything else is a new
// secret, and a key absent from the incoming map is a deletion. A masked value with
// nothing behind it is DROPPED rather than stored — otherwise the literal "***" would be
// sent to the MCP server as if it were a credential.
func mergeHeaders(incoming, stored map[string]string) map[string]string {
	if len(incoming) == 0 {
		return nil
	}
	out := make(map[string]string, len(incoming))
	for k, v := range incoming {
		if isMaskedHeader(v) {
			if old, ok := stored[k]; ok {
				out[k] = old
			}
			continue
		}
		out[k] = v
	}
	return out
}

// urlHostChanged reports whether a stored header value could reach a different destination
// when a server URL changes from oldURL to newURL: another host, another effective port under
// the same scheme, or a step from https down to anything else (the values would then travel in
// the clear). An upgrade to https on the same host with default ports is not a change, a path
// or query change is not, and a default port equals the explicit one.
func urlHostChanged(oldURL, newURL string) bool {
	o, err1 := url.Parse(strings.TrimSpace(oldURL))
	n, err2 := url.Parse(strings.TrimSpace(newURL))
	if err1 != nil || err2 != nil {
		return true
	}
	if !strings.EqualFold(o.Hostname(), n.Hostname()) {
		return true
	}
	fromScheme, toScheme := strings.ToLower(o.Scheme), strings.ToLower(n.Scheme)
	if fromScheme == "https" && toScheme != "https" {
		return true
	}
	// Same scheme: the effective ports must match. A scheme upgrade: only a port that is not
	// its own scheme's default counts, so an explicit :80 or :443 reads the same as none.
	if fromScheme == toScheme {
		return effectivePort(o) != effectivePort(n)
	}
	return nonDefaultPort(o) != nonDefaultPort(n)
}

func nonDefaultPort(u *url.URL) string {
	if p := u.Port(); p != effectivePortDefault(u) {
		return p
	}
	return ""
}

func effectivePortDefault(u *url.URL) string {
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// maskedHeaderNames lists the header names whose incoming value is the stored-value stand-in,
// sorted. Names only: a value never goes into an error or an audit line.
func maskedHeaderNames(incoming map[string]string) []string {
	var out []string
	for k, v := range incoming {
		if isMaskedHeader(v) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// stripValues keeps the header NAMES and drops every value. It is what user_secret=1
// stores: the tenant describes WHICH headers the server needs, each member supplies the
// values into their own encrypted store (docs/log/48 §5.2). Dropping values on the way in
// (rather than only on the way out) matters — a token the admin pasted before flipping
// the flag would otherwise sit in the DB forever with nothing ever reading it.
func stripValues(h map[string]string) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k := range h {
		out[k] = ""
	}
	return out
}

func maskHeaders(h map[string]string) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		if v == "" {
			out[k] = "" // user_secret: no value is stored, so there is nothing to mask
			continue
		}
		if m := bearerRe.FindStringSubmatch(v); m != nil {
			out[k] = m[1] + " " + MaskedValue
			continue
		}
		out[k] = MaskedValue
	}
	return out
}

// --- admin face --------------------------------------------------------------------

// AdminList (GET /api/admin/mcp-servers?tenant=<slug>) lists a tenant's distributed
// definitions with every header value masked.
func (a ServerAPI) AdminList(w http.ResponseWriter, r *http.Request) {
	_, t, ok := a.cp.TenantAdminFor(w, r, a.mcpTenantSlug(r, ""))
	if !ok {
		return
	}
	rows, err := a.store.ListMCPServers(r.Context(), t.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := make([]mcpServerBody, 0, len(rows))
	for _, row := range rows {
		h, herr := a.openHeaders(r.Context(), row.HeadersEnc, row.KeyRef)
		body := rowToBody(row, maskHeaders(h))
		if herr != nil {
			// A row whose headers will not decrypt is still listed — hiding it would leave
			// an admin unable to see or delete the thing that is failing for every member.
			body.Headers = nil
			body.Label = strings.TrimSpace(body.Label + " (headers unreadable)")
		}
		out = append(out, body)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant": t.Slug, "servers": out,
		"google_workspace": workspacePreset(a.cp.ServerIdentity(r.Context()).PublicBaseURL),
	})
}

func rowToBody(row store.MCPServerRow, headers map[string]string) mcpServerBody {
	return mcpServerBody{
		ID: row.ID, Name: row.Name, Label: row.Label, Transport: row.Transport, URL: row.URL,
		Headers: headers, Targets: splitTargets(row.Targets), Kinds: splitKinds(row.Kinds),
		TimeoutMS: row.TimeoutMS, Enabled: row.Enabled, UserSecret: row.UserSecret, Auth: row.Auth,
		CreatedBy: row.CreatedBy, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		OAuthClient: maskedOAuthClient(row), Scopes: distScopesOf(row), Elicitation: distElicitationOf(row),
		GroupLabel: labelPtr(distGroupLabelOf(row)), DailyCallLimit: limitPtr(distLimitOf(row)), Revision: row.Revision,
		CatalogRef: distCatalogRefOf(row), CatalogIssuerPending: row.Catalog.IssuerPending,
	}
}

func maskedOAuthClient(row store.MCPServerRow) *mcpOAuthClientBody {
	if row.Auth != mcpAuthOAuth || row.OAuthClientID == "" {
		return nil
	}
	c := &mcpOAuthClientBody{Issuer: row.OAuthIssuer, ClientID: row.OAuthClientID}
	if row.OAuthSecretEnc != "" {
		c.ClientSecret = MaskedValue
	}
	return c
}

// resolveOAuthClient fills row's client columns from the request. A masked secret keeps the
// stored one only while the issuer and the client id are unchanged: otherwise an admin could point
// a secret somebody else entered at an authorization server of their choosing. Any other masked
// secret is refused rather than dropped: dropping it would quietly turn a confidential client
// into a public one, and "***" is never stored as a secret.
func (a ServerAPI) resolveOAuthClient(ctx context.Context, tenantID string, b mcpServerBody, stored *store.MCPServerRow, row *store.MCPServerRow) *APIError {
	if b.Auth != mcpAuthOAuth || b.OAuthClient == nil {
		return nil
	}
	row.OAuthIssuer = strings.TrimSpace(b.OAuthClient.Issuer)
	row.OAuthClientID = strings.TrimSpace(b.OAuthClient.ClientID)
	secret := strings.TrimSpace(b.OAuthClient.ClientSecret)
	switch {
	case secret == MaskedValue:
		if stored == nil || stored.OAuthSecretEnc == "" || stored.OAuthIssuer != row.OAuthIssuer || stored.OAuthClientID != row.OAuthClientID {
			return &APIError{http.StatusBadRequest, codeMCPOAuthReenter,
				"enter the client secret again: the issuer or client id changed, or no secret is stored"}
		}
		row.OAuthSecretEnc, row.OAuthKeyRef = stored.OAuthSecretEnc, stored.OAuthKeyRef
	case secret != "":
		enc, ref, err := a.sealHeaders(ctx, tenantID, map[string]string{oauthSecretKey: secret})
		if err != nil {
			return internalErr(err)
		}
		row.OAuthSecretEnc, row.OAuthKeyRef = enc, ref
	}
	return nil
}

// oauthSecretKey is the single entry of the sealed map a client secret is kept in, so it is sealed
// and opened by the same code as headers.
const oauthSecretKey = "client_secret"

// mcpTenantSlug picks the tenant slug: the query param (GET / DELETE, which have no
// body) or the decoded body's tenant_slug (POST / PUT). Falling back to the header-based
// tenant selection lets the Console omit it entirely when the admin is working in the
// tenant already selected in the UI.
func (a ServerAPI) mcpTenantSlug(r *http.Request, fromBody string) string {
	if v := strings.TrimSpace(fromBody); v != "" {
		return v
	}
	if v := strings.TrimSpace(r.URL.Query().Get("tenant")); v != "" {
		return v
	}
	return a.cp.TenantSel(r)
}

// AdminUpsert handles POST (create) and PUT /{id} (replace).
func (a ServerAPI) AdminUpsert(w http.ResponseWriter, r *http.Request) {
	var b mcpServerBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<18)).Decode(&b); err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_body", "invalid JSON"})
		return
	}
	ident, t, ok := a.cp.TenantAdminFor(w, r, a.mcpTenantSlug(r, b.TenantSlug))
	if !ok {
		return
	}
	if aerr := validateMCPBody(b); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	id := r.PathValue("id")
	rows, err := a.store.ListMCPServers(r.Context(), t.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	name := strings.TrimSpace(b.Name)
	var stored *store.MCPServerRow
	for i := range rows {
		if rows[i].ID == id && id != "" {
			stored = &rows[i]
			continue
		}
		if strings.EqualFold(rows[i].Name, name) {
			writeAPIErr(w, mcpNameConflict(name))
			return
		}
	}
	if id != "" && stored == nil {
		writeAPIErr(w, &APIError{http.StatusNotFound, codeMCPNotFound, "unknown MCP server"})
		return
	}

	// A stored row that already holds the URL stays editable (disable, rename); only a
	// new row or a changed URL is checked.
	if stored == nil || stored.URL != strings.TrimSpace(b.URL) {
		if aerr := refuseOwnMCP(b.URL, a.cp.ServerIdentity(r.Context()).PublicBaseURL); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}

	// Resolve the incoming (masked) headers against what is stored, then apply the
	// user_secret rule. Order matters: merge first so an untouched "***" survives, strip
	// second so flipping the flag on actually discards the stored values.
	var storedHeaders map[string]string
	if stored != nil {
		if storedHeaders, err = a.openHeaders(r.Context(), stored.HeadersEnc, stored.KeyRef); err != nil {
			// Unreadable stored headers must not silently become the incoming set: say so,
			// so the admin re-enters the values instead of shipping a half-merged map.
			writeAPIErr(w, &APIError{http.StatusConflict, "mcp_headers_unreadable",
				"the stored headers cannot be decrypted — re-enter every header value"})
			return
		}
	}
	// A header value entered for one host is not carried to another: with the URL host changed,
	// a masked value (the stand-in for a stored secret) is refused rather than filled in from
	// the stored row, the same shape as a client secret whose issuer changed. A user_secret row
	// keeps no values at all, so there is nothing to carry.
	if stored != nil && !b.UserSecret && urlHostChanged(stored.URL, b.URL) {
		if names := maskedHeaderNames(b.Headers); len(names) > 0 {
			writeAPIErr(w, &APIError{http.StatusBadRequest, codeMCPHeaderReenter,
				"enter the header values again: the server URL points at a different host, so the stored values " +
					"are not carried over (" + strings.Join(names, ", ") + ")"})
			return
		}
	}
	headers := mergeHeaders(b.Headers, storedHeaders)
	if b.UserSecret {
		headers = stripValues(headers)
	}
	enc, keyRef, err := a.sealHeaders(r.Context(), t.ID, headers)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}

	sort.Strings(b.Kinds)
	row := store.MCPServerRow{
		ID: id, TenantID: t.ID, Name: name, Label: strings.TrimSpace(b.Label),
		Transport: "http", URL: strings.TrimSpace(b.URL), HeadersEnc: enc, KeyRef: keyRef,
		Targets: joinTargets(b.Targets), Kinds: strings.Join(b.Kinds, ","), TimeoutMS: b.TimeoutMS,
		Enabled: b.Enabled, UserSecret: b.UserSecret, Auth: b.Auth, OAuthScopes: joinScopes(b.Scopes),
		Elicitation: b.Elicitation, GroupLabel: groupLabelFor(b, stored), DailyCallLimit: callLimitFor(b, stored),
		UpdatedAt: store.NowTS(),
	}
	if aerr := a.resolveOAuthClient(r.Context(), t.ID, b, stored, &row); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if stored == nil {
		row.ID = store.NewID()
		row.CreatedBy = ident.Email
		row.CreatedAt = row.UpdatedAt
		row.Revision = 1 // the column's default for a new row
		err = a.store.CreateMCPServer(r.Context(), row)
	} else {
		row.CreatedBy = stored.CreatedBy
		row.CreatedAt = stored.CreatedAt
		row.KeepGroupLabel = keepGroupLabel(b, stored)
		row.KeepDailyCallLimit = keepCallLimit(b)
		var saved store.MCPServerSaved
		// The store sets the revision, and keeps columns a body left out: answer and audit with
		// what this write stored.
		if saved, err = a.store.UpdateMCPServerSaved(r.Context(), row); err == nil && saved.Revision != 0 {
			row.Revision, row.GroupLabel, row.DailyCallLimit = saved.Revision, saved.GroupLabel, saved.DailyCallLimit
		}
	}
	if err != nil {
		if errors.Is(err, store.ErrMCPServerNameTaken) {
			writeAPIErr(w, mcpNameConflict(row.Name))
			return
		}
		if errors.Is(err, store.ErrMCPServerCatalogPinned) {
			writeAPIErr(w, &APIError{http.StatusConflict, codeMCPCatalogPinned,
				"this server was added from the MCP catalog: its URL, sign-in, issuer and who enters the credential stay as added. Remove it and add it again to change them"})
			return
		}
		writeAPIErr(w, mcpServerWriteError(err))
		return
	}
	a.recordMCPUpsert(r.Context(), ident, row, stored)
	writeJSON(w, http.StatusOK, rowToBody(row, maskHeaders(headers)))
}

func mcpNameConflict(name string) *APIError {
	return &APIError{http.StatusConflict, codeMCPNameTaken, "a server named " + name + " is already distributed in this tenant"}
}

func mcpServerWriteError(err error) *APIError {
	if errors.Is(err, store.ErrMCPTenantNotFound) {
		return &APIError{http.StatusNotFound, "no_tenant", "unknown tenant"}
	}
	if errors.Is(err, store.ErrMCPServerLimit) {
		return &APIError{http.StatusConflict, codeMCPServerLimit, fmt.Sprintf("a tenant distributes at most %d MCP servers", store.MaxTenantMCPServers)}
	}
	return internalErr(err)
}

// Audit detail names the server and the flags, never a header value (docs/log/48 §9).
func (a ServerAPI) recordMCPUpsert(ctx context.Context, ident store.Identity, row store.MCPServerRow, stored *store.MCPServerRow) {
	changed := ""
	if stored != nil && stored.URL != row.URL {
		changed = " old_url=" + stored.URL + " host_changed=" + boolStr(urlHostChanged(stored.URL, row.URL))
	}
	a.auditMCP(ctx, ident, row.TenantID, "mcp.upsert", row.Name,
		"url="+row.URL+changed+" targets="+row.Targets+" enabled="+boolStr(row.Enabled)+" user_secret="+boolStr(row.UserSecret)+" auth="+row.Auth+
			" oauth_client="+row.OAuthClientID+" confidential="+boolStr(row.OAuthSecretEnc != "")+
			" scopes="+strings.ReplaceAll(row.OAuthScopes, " ", ",")+" elicitation="+row.Elicitation+" group_label="+row.GroupLabel+
			" daily_call_limit="+strconv.FormatInt(row.DailyCallLimit, 10))
}

// AdminDelete (DELETE /api/admin/mcp-servers/{id}?tenant=<slug>).
func (a ServerAPI) AdminDelete(w http.ResponseWriter, r *http.Request) {
	ident, t, ok := a.cp.TenantAdminFor(w, r, a.mcpTenantSlug(r, ""))
	if !ok {
		return
	}
	id := r.PathValue("id")
	row, found, err := a.store.GetMCPServer(r.Context(), t.ID, id)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found {
		writeAPIErr(w, &APIError{http.StatusNotFound, codeMCPNotFound, "unknown MCP server"})
		return
	}
	if err := a.store.DeleteMCPServer(r.Context(), t.ID, id); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	a.auditMCP(r.Context(), ident, t.ID, "mcp.delete", row.Name, "")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id, "name": row.Name})
}

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// auditMCP records one admin mutation. Tenant-scoped so a tenant_admin sees their own
// changes in the audit view. Best-effort: a ledger failure must not fail the edit.
func (a ServerAPI) auditMCP(ctx context.Context, ident store.Identity, tenantID, action, target, detail string) {
	_ = a.store.InsertAudit(ctx, store.AuditLog{
		ID: store.NewID(), TenantID: tenantID, ActorKind: "admin", ActorID: ident.ID,
		Action: action, Target: target, Detail: detail, At: store.NowTS(),
	})
}

// --- distribution face -------------------------------------------------------------

func distClientOf(row store.MCPServerRow) *distOAuthClient {
	if row.Auth != mcpAuthOAuth || row.OAuthClientID == "" {
		return nil
	}
	return &distOAuthClient{Issuer: row.OAuthIssuer, ClientID: row.OAuthClientID, Confidential: row.OAuthSecretEnc != ""}
}

// distScopesOf is an oauth row's scope list, for the admin list and the distribution alike. The API
// never stores scopes on another row; one edited into the table directly is left out rather than
// shown, where a client would send it back and be refused, or distributed, where the Agent would
// drop the definition.
func distScopesOf(row store.MCPServerRow) []string {
	if row.Auth != mcpAuthOAuth {
		return nil
	}
	return splitScopes(row.OAuthScopes)
}

// distElicitationOf hides a stale mode left behind if an older Control Plane changed
// the row's authentication during a rollback. The Agent would reject the entire row.
func distElicitationOf(row store.MCPServerRow) string {
	if row.Auth != mcpAuthOAuth {
		return ""
	}
	return row.Elicitation
}

// maxGroupLabelRunes bounds a group label: it is a card heading, not a description.
const maxGroupLabelRunes = 64

// validGroupLabel refuses a label on a server with no sign-in (it would never be shown) and one that
// is too long or holds a control character.
func validGroupLabel(b mcpServerBody) *APIError {
	label := ""
	if b.GroupLabel != nil {
		label = strings.TrimSpace(*b.GroupLabel)
	}
	if label == "" {
		return nil
	}
	bad := b.Auth != mcpAuthOAuth || utf8.RuneCountInString(label) > maxGroupLabelRunes
	for _, r := range label {
		bad = bad || unicode.IsControl(r)
	}
	if bad {
		return &APIError{http.StatusBadRequest, codeMCPGroupLabel, fmt.Sprintf(
			"a group name belongs to an OAuth server and is %d characters at most, without control characters", maxGroupLabelRunes)}
	}
	return nil
}

// groupLabelFor is the label a save stores: the body's, trimmed, when it sent one; otherwise what
// the stored row has (an older Console or API client that never heard of the field must not clear
// it by saving something else).
func groupLabelFor(b mcpServerBody, stored *store.MCPServerRow) string {
	if b.Auth != mcpAuthOAuth {
		return ""
	}
	if b.GroupLabel != nil {
		return strings.TrimSpace(*b.GroupLabel)
	}
	if stored != nil && stored.Auth == mcpAuthOAuth {
		return stored.GroupLabel // the response's best view; the UPDATE keeps the column itself (keepGroupLabel)
	}
	return ""
}

// keepGroupLabel: an OAuth save of an OAuth row that sent no label leaves the column to the database,
// so a label another admin saved after this handler read the row is not put back.
func keepGroupLabel(b mcpServerBody, stored *store.MCPServerRow) bool {
	return b.GroupLabel == nil && b.Auth == mcpAuthOAuth && stored != nil && stored.Auth == mcpAuthOAuth
}

func labelPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// callLimitFor is the limit a save stores: the body's when it sent one, otherwise the stored row's
// (an older Console or API client must not clear it by saving something else). Only an OAuth row
// keeps one.
func callLimitFor(b mcpServerBody, stored *store.MCPServerRow) int64 {
	if b.Auth != mcpAuthOAuth {
		return 0
	}
	if b.DailyCallLimit != nil {
		return *b.DailyCallLimit
	}
	if stored != nil && stored.Auth == mcpAuthOAuth {
		return stored.DailyCallLimit // the UPDATE keeps the column itself (keepCallLimit)
	}
	return 0
}

// keepCallLimit asks the UPDATE to keep the stored limit: the body omits it and the row stays
// OAuth. Whether the row was OAuth is decided by the UPDATE against the row as it is then, not the
// earlier read: another admin may have made it OAuth with a limit in between.
func keepCallLimit(b mcpServerBody) bool {
	return b.DailyCallLimit == nil && b.Auth == mcpAuthOAuth
}

// distLimitOf hides a limit left on a row whose authentication was changed away from OAuth: the
// Agent would drop the whole definition.
func distLimitOf(row store.MCPServerRow) int64 {
	if row.Auth != mcpAuthOAuth || row.DailyCallLimit < 0 || row.DailyCallLimit > maxDailyCallLimit {
		return 0
	}
	return row.DailyCallLimit
}

func limitPtr(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

// distGroupLabelOf hides a label left on a row whose authentication was changed away from OAuth.
func distGroupLabelOf(row store.MCPServerRow) string {
	if row.Auth != mcpAuthOAuth {
		return ""
	}
	return row.GroupLabel
}

// Distribute (GET /internal/mcp-servers) serves the caller's tenant's ENABLED
// definitions to their Workspace agent, which caches them (docs/log/48 §6). The tenant comes
// from the token's membership, never the request, so this can never read another
// tenant's headers.
//
// A row whose headers will not decrypt is OMITTED rather than sent without them: the
// agent would otherwise materialize a server that authenticates with nothing, and the
// member would debug the MCP server instead of the key configuration. The count of such
// rows is reported so the Console can say the set is incomplete.
func (a ServerAPI) Distribute(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	rows, err := a.store.ListMCPServers(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := make([]distDef, 0, len(rows))
	broken := 0
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		h, herr := a.openHeaders(r.Context(), row.HeadersEnc, row.KeyRef)
		if herr != nil {
			broken++
			continue
		}
		if row.UserSecret {
			h = stripValues(h)
		}
		out = append(out, distDef{
			ID: row.ID, Name: row.Name, Label: row.Label, Origin: "tenant",
			Transport: "http", URL: row.URL, Headers: h, Enabled: true,
			Targets: splitTargets(row.Targets), Kinds: splitKinds(row.Kinds),
			TimeoutMS: row.TimeoutMS, UserSecret: row.UserSecret, Auth: row.Auth,
			OAuthClient: distClientOf(row), Scopes: distScopesOf(row), Elicitation: distElicitationOf(row),
			GroupLabel: distGroupLabelOf(row), DailyCallLimit: distLimitOf(row), Revision: row.Revision,
			CatalogRef: distCatalogRefOf(row),
		})
	}
	// The tenant switch for member-added watch sources rides on the same poll. A read that fails
	// is "off": the Agent only turns the feature on when told so.
	watchSources, werr := a.cp.Store().GetTenantWatchSources(r.Context(), mv.TenantID)
	assistantSources, aerr := a.cp.Store().GetTenantAssistantSources(r.Context(), mv.TenantID)
	writeJSON(w, http.StatusOK, map[string]any{"servers": out, "unreadable": broken, "watchSources": werr == nil && watchSources,
		"assistantSources": aerr == nil && assistantSources})
}

// refuseOwnMCP refuses a URL that is this deployment's own /mcp endpoint: distributing it
// would give every member's sessions that member's full /mcp authority. A guardrail against
// the self-loop, not a security boundary; an unset public base refuses nothing, and another
// deployment passes. The scheme is ignored, an absent port equals 80 and 443, and a trailing
// slash does not matter.
//
// The memory-only endpoint (MemoryPath) is refused too, for a smaller reason: sessions already
// reach the same memory through their local af server, so it would only add a second copy of
// those tools.
func refuseOwnMCP(raw, publicBase string) *APIError {
	if sameMCPEndpoint(raw, publicBase) {
		return &APIError{http.StatusBadRequest, codeMCPURLOwnMCP,
			"this is this deployment's own /mcp endpoint: distributing it would give sessions the member's full /mcp authority"}
	}
	if sameEndpointPath(raw, publicBase, MemoryPath) {
		return &APIError{http.StatusBadRequest, codeMCPURLOwnMemory,
			"this is this deployment's own /mcp/memory endpoint: sessions already have Agent Fleet memory through their local af tools"}
	}
	return nil
}

// sameMCPEndpoint reports whether raw reaches base's /mcp. Hosts compare without a trailing
// dot and as parsed IPs, and both paths are cleaned because the server's mux redirects
// /mcp/../mcp and //mcp to /mcp. An empty or unparsable base never matches.
func sameMCPEndpoint(raw, base string) bool { return sameEndpointPath(raw, base, "/mcp") }

// sameEndpointPath is sameMCPEndpoint for any path below base.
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
	return mcpEndpointHost(a) == mcpEndpointHost(b) && mcpEndpointPort(a) == mcpEndpointPort(b) &&
		mcpCleanPath(a.Path) == mcpCleanPath(b.Path)+endpoint
}

func mcpCleanPath(p string) string {
	if c := path.Clean("/" + p); c != "/" {
		return c
	}
	return ""
}

func mcpEndpointHost(u *url.URL) string {
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.Unmap().String()
	}
	return h
}

func mcpEndpointPort(u *url.URL) string {
	switch p := u.Port(); p {
	case "", "80", "443":
		return ""
	default:
		return p
	}
}
