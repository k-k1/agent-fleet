// deps.go — declares what this package needs from the CP, on this side of the seam.
//
// internal/mcpsrv covers the three MCP faces (the JSON-RPC tool server at `/mcp`, the
// tenant distribution CRUD under `/api/admin/mcp-servers`, and the distribution face at
// `/internal/mcp-servers`) and does not depend on the CP's `manager` / `memberAuth` /
// handlers. manager is the CP's god object and its methods are spread over resolver.go,
// workspace_lifecycle.go, reaper.go and others — it cannot be moved here, and should not
// be.
//
// So the outward dependency is collected into the single interface CP. Not a struct of
// exported function fields, per the proviso in ADR 0067 decision 5: one field left unset
// stays nil and silently becomes a no-op, which nothing notices without a separate
// reflect-based completeness check. With an interface, a missing member is a compile
// error, so the check itself is unnecessary.
//
// The other direction — main calling into mcpsrv — needs no seam: main names mcpsrv.X
// directly.
package mcpsrv

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// CP is everything mcpsrv needs from the control plane. The implementation is
// control-plane/mcp_wiring.go's adapter over *manager.
// MemoRef is a memo's typed reference as a tool call carries it: the fields before validation,
// which the memo core does the same for every face.
type MemoRef struct{ Provider, Key, URL string }

// MemoRecipe is the run recipe a tool call asks for (agentKind, model, effort, route). On a create
// an empty string is no field; on an update nil leaves a field and "" clears it. The memo core
// validates it for every face.
type MemoRecipe struct{ AgentKind, Model, Effort, Route *string }

type CP interface {
	// --- Data ------------------------------------------------------------------
	// Store is the CP metadata store. mcpsrv reads PATs, identities, memberships,
	// tenants, sessions, memos, audit, egress and the MCP server rows through it.
	Store() store.Store
	// Custodian wraps/unwraps the tenant KEK for sealed header maps; nil in dev
	// (no master key), which sealHeaders/openHeaders handle explicitly.
	Custodian() KeyCustodian
	// Master32 is the deployment master key digest (nil in dev). Only its
	// emptiness is consulted — it decides whether headers are sealed at all.
	Master32() []byte
	// TokenSignMaster is the root the AF_MCP_TOKEN signing key is derived from.
	TokenSignMaster() []byte
	// BridgeKeyFor is signKey bound to the CURRENT bridge epoch of the membership the token
	// names (issue #3452), so a token minted under an earlier epoch fails the tag check.
	// ok=false when the token names no readable active membership.
	BridgeKeyFor(ctx context.Context, signKey []byte, token string) (key []byte, ok bool)

	// ServerIdentity is the build version, brand label and public origin that
	// serverInfo reports. The brand label can change at runtime, hence the context.
	ServerIdentity(ctx context.Context) ServerIdentity

	// CallLog is the per-replica ring of recent /mcp calls the member API reads back. It lives
	// on the CP because that API is not part of this package; nil drops the records.
	CallLog() *CallLog

	// --- Resolution / lifecycle (manager's methods) -----------------------------
	RuntimeFor(ws store.Workspace, secretKey string, extraEnv ...string) runtime.Runtime
	// PATMaxDaysFor is the longest the stored PAT patID may live: the lower of the deployment's
	// cap and its tenant's, the tenant being the one the PAT's own membership belongs to. A token
	// is honored only within that many days of its creation (and within its own expiry, if
	// sooner); one with no expiry is treated as expiring then. An error must fail the
	// authentication closed.
	PATMaxDaysFor(ctx context.Context, patID string) (int, error)
	// BearerEntryAllowed reports whether the person behind a PAT / OAuth grant may still
	// sign in (the allowlist half of offboarding). When it answers false the CP has already
	// revoked their credentials.
	BearerEntryAllowed(ctx context.Context, identityID string) bool
	ResolveByMembership(ctx context.Context, identityID, membershipID string) (*Resolved, *APIError)
	WorkspaceStateByMembership(ctx context.Context, membershipID string) (container, state string)
	StopWorkspaceByMembership(ctx context.Context, membershipID string) error
	ResolveWorkspaceSize(ctx context.Context, ws store.Workspace) (memBytes int64, cpuUnits, diskGB int)
	// ResizeHomeByMembership pushes a just-saved disk request at the home the member
	// already has, after PutUserLimit and never instead of it. The zero value means
	// this runtime has no persistent home to grow.
	ResizeHomeByMembership(ctx context.Context, membershipID string) (runtime.HomeResize, error)
	ResolveSlotClass(ctx context.Context, ws store.Workspace) (id, note string)
	EvictMembershipCache(membershipID string)
	CountRunningInTenant(ctx context.Context, tenantID string) (int, error)
	AgentSessions(ctx context.Context, rt runtime.Runtime) ([]Session, error)

	// --- HTTP authorization / tenant selection (memberAuth, httpapi.go) ---------
	// TenantAdminFor gates the admin face. It writes the 401/403 itself and
	// returns ok=false, exactly as memberAuth does for every other feature API.
	TenantAdminFor(w http.ResponseWriter, r *http.Request, slug string) (store.Identity, store.Tenant, bool)
	// TenantSel is the CP-wide tenant selection convention (header, then query).
	// Taken from the CP rather than copied: a divergence here would silently send
	// an admin's edit to a different tenant than the rest of the console.
	TenantSel(r *http.Request) string

	// --- CP→Agent ---------------------------------------------------------------
	// AgentText performs an authenticated CP→Agent request and returns the body.
	//
	// It deliberately stays in package main (control-plane/mcp_agent_text.go). The
	// error it returns is *agentHTTPError, whose status/body are UNEXPORTED and are
	// read back by memo.go through errors.As; moving the type here would leave that
	// assertion compiling and silently returning false.
	AgentText(ctx context.Context, rt runtime.Runtime, method, path string, body []byte) (string, error)

	// --- Service layers of other families (called as is; no logic here) ---------
	ScheduleGuardErr(ctx context.Context, membershipID, repoName, sessionName string) error
	// ProvidedRouteErr is the create paths' pre-wake refusal of a provided route the member
	// cannot use now (ADR 0129 D3); nil for every other route and for a usable one.
	ProvidedRouteErr(ctx context.Context, membershipID, route string) error
	// RoutePolicyErr is the credential policy's refusal of a create (ADR 0138 D12): its explicit
	// route ("" for none, which the Agent judges) and, for a restricted member, an Agent at rt
	// that does not enforce the policy. kind is the create's kind; one that runs no model is not
	// judged.
	RoutePolicyErr(ctx context.Context, mv store.MembershipView, rt runtime.Runtime, kind, route string) error
	// HiddenKinds is the set of harnesses the tenant's credential policy forbids altogether
	// (ADR 0138 D10a), which the tool texts leave out (#4241). An error means it cannot be read;
	// one wrapping ErrPolicyUnsettled that it can be shortly.
	HiddenKinds(ctx context.Context, tenantID string) (map[string]bool, error)
	// AllowedRoutes is, per harness, the routes the tenant's effective policy allows (the tenant
	// view's owners[].allowed), for create_session's route text (#4323).
	AllowedRoutes(ctx context.Context, tenantID string) (map[string][]string, error)
	MemoList(ctx context.Context, membershipID string) (any, error)
	// MemoCreate's connection is the authenticated connection id, recorded as the producer.
	// ref is the typed reference of a create (nil for none). An update's ref is three-way: nil
	// leaves the reference, an empty MemoRef clears it, a full one sets it. after is the
	// prerequisites (ids or reference keys of the same queue); on an update nil leaves them and an
	// empty list clears them. startAfter is the start time (RFC 3339 with an offset); on an update
	// nil leaves it and "" clears it. recipe is the run recipe (agent, model, effort, route).
	// runNext marks the message the create adds to run next; an update has no such argument.
	MemoCreate(ctx context.Context, mv store.MembershipView, connection, repo, category, kind, body, refPath string, ref *MemoRef, after []string, startAfter string, recipe MemoRecipe, runNext bool) (any, error)
	MemoUpdate(ctx context.Context, membershipID, id string, repo, category, body, refPath *string, position *int, ref *MemoRef, after *[]string, startAfter *string, recipe MemoRecipe) (any, error)
	MemoFlush(ctx context.Context, rt runtime.Runtime, membershipID, sessionName string, ids []string) (map[string]any, error)
	// MemoDelete is delete_memo through the shared core, which refuses a message in a queue.
	MemoDelete(ctx context.Context, membershipID, id string) error

	// --- Policy and primary sources (a copy becomes a second source of truth) ---
	// ScopeRank is the PAT scope ladder (pat.go). Taken from the CP because a tier
	// inserted there must move this package's tool visibility with it.
	ScopeRank(scope string) int
	// HashPAT is the PAT storage hash. Taken from the CP for the same reason a
	// password hash is never re-implemented: a drift makes every token invalid.
	HashPAT(token string) string
	// TenantLimits parses tenant.limits JSON. mcpsrv only reports two of the quotas.
	TenantLimits(raw string) (maxWorkspaces, maxSessions int)
	// EgressDefaults is the built-in egress allowlist (egress_policy.go): the product
	// defaults and the CP's own hosts, reported verbatim by the list_allowlist tool.
	EgressDefaults() []string
	// HostStats is the super_admin-only host load/memory reading (metrics.go).
	HostStats() (load1 float64, ncpu int, memUsed, memTotal uint64)
}

// KeyCustodian is the CP's envelope-encryption seam as this package consumes it —
// declared here, structurally satisfied by control-plane/custodian.go's KeyCustodian.
type KeyCustodian interface {
	Wrap(ctx context.Context, keyRef string, dek []byte) (string, error)
	Unwrap(ctx context.Context, keyRef, ciphertext string) ([]byte, error)
}

// Resolved is the part of the CP's per-request resolution the member/drive tools
// use: the caller's own workspace runtime and their membership. The CP's own
// `resolved` also carries the workspace row and identity; those are deliberately
// absent here, so a tool that starts needing one shows up as a seam change rather
// than reaching through.
type Resolved struct {
	RT runtime.Runtime
	MV store.MembershipView
}

// Session is the Agent's live session as the admin tools report it — the subset of
// the CP's agentsession.Session that reaches an MCP answer.
type Session struct {
	Name    string
	Display string
	Kind    string
	Label   string
	Alive   bool
}

// APIError carries an HTTP status + machine code, mirroring the CP's apiError
// (manager.go). It is a copy rather than an import because apiError's fields are
// unexported and the CP is package main; the adapter converts at the seam, and the
// field ORDER matches so the positional literals in this package read the same.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func internalErr(err error) *APIError {
	return &APIError{Status: http.StatusInternalServerError, Code: "internal", Message: errref.Message(errref.Log(err))}
}

// writeJSON / writeAPIErr mirror httpapi.go. They are five-line, side-effect-free
// encoders and duplicating them is cheaper — and far less coupling — than putting
// an HTTP writer on the CP seam (the same call internal/runtime made for its own
// small helpers). The response SHAPE is the contract, and it is identical.
func writeJSON(w http.ResponseWriter, status int, v any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIErr(w http.ResponseWriter, e *APIError) {
	// A 5xx body may carry only a fixed message; the log keeps the status and code so the
	// operator sees what was answered (internalErr logs the cause under the same ref).
	if e.Status >= 500 {
		log.Printf("api error %d %s: %q", e.Status, e.Code, e.Message)
	}
	writeJSON(w, e.Status, map[string]any{
		"error": map[string]string{"code": e.Code, "message": e.Message},
	})
}

// The 1024-based size units and the human rendering of a byte count, copied from
// mem.go for the same reason as above (pure, and only used to format one audit
// detail string here).
const (
	kib = 1024
	mib = kib * 1024
	gib = mib * 1024
)

func formatMemHuman(b int64) string {
	switch {
	case b >= gib && b%gib == 0:
		return strconv.FormatInt(b/gib, 10) + "g"
	case b >= mib && b%mib == 0:
		return strconv.FormatInt(b/mib, 10) + "m"
	case b >= kib && b%kib == 0:
		return strconv.FormatInt(b/kib, 10) + "k"
	default:
		return strconv.FormatInt(b, 10)
	}
}
