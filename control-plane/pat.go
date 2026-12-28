package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/oauthwire"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/tenantsrv"
)

// Personal Access Tokens (docs/decisions/0006, P3-6). A user issues PATs in the
// Console; they authenticate the MCP endpoint. The token carries the issuer's
// identity+membership; role is resolved live at call time. scope is fixed at
// issuance and clamped to the issuer's ceiling.
//
// scope ladder (read < write < admin:dangerous): a token grants its level and
// every level below it. member/drive read tools need `read`, send_to_session
// needs `write`; admin mutating tools (P3-6 later phases) need higher levels.
const (
	scopeRead      = "read"
	scopeWrite     = "write"
	scopeDangerous = "admin:dangerous"
)

func scopeRank(s string) int {
	switch s {
	case scopeRead:
		return 1
	case scopeWrite:
		return 2
	case scopeDangerous:
		return 3
	}
	return 0
}

// ceilingScope is the highest scope a person may mint, from their deployment role.
func ceilingScope(role string) string {
	if role == "super_admin" {
		return scopeDangerous
	}
	return scopeWrite
}

// clampScope normalizes a requested scope and caps it at the ceiling.
func clampScope(requested, ceiling string) string {
	if scopeRank(requested) == 0 {
		requested = scopeRead
	}
	if scopeRank(requested) > scopeRank(ceiling) {
		return ceiling
	}
	return requested
}

// newPATToken mints a fresh token and its storage hash. The plaintext is shown
// to the user exactly once; only the hash is persisted.
func newPATToken() (token, hash string) {
	var b [32]byte
	_, _ = rand.Read(b[:])
	token = "af_pat_" + base64.RawURLEncoding.EncodeToString(b[:])
	return token, hashPAT(token)
}

func hashPAT(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// patAPI holds the PAT handlers (docs/decisions/0006 P3-6). Identity resolution comes
// from the embedded memberAuth (registration wraps these in withIdentity) and the store
// is only the narrow PATStore view; create picks its tenant through a.mgr.membershipsFor,
// which memberAuth carries.
type patAPI struct {
	memberAuth
	store store.PATStore
}

func newPATAPI(m *manager) patAPI { return patAPI{memberAuth{m}, m.store} }

// defaultPATMaxDays is the longest a PAT lives when AF_PAT_MAX_DAYS is unset; hardPATMaxDays is
// the largest value accepted (ten years keeps every computed expiry a four-digit RFC3339 year).
const (
	defaultPATMaxDays = 365
	hardPATMaxDays    = tenantsrv.MaxPATDays
)

// parsePATMaxDays validates AF_PAT_MAX_DAYS: "" is the default, anything else must be an integer in
// [1, hardPATMaxDays]. A typo must stop startup rather than silently become some other lifetime.
func parsePATMaxDays(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > hardPATMaxDays {
		return 0, fmt.Errorf("AF_PAT_MAX_DAYS=%q: want an integer from 1 to %d", raw, hardPATMaxDays)
	}
	return n, nil
}

// patMaxLifetimeDays is the deployment's cap on a PAT's lifetime. No token is exempt: a
// credential that never expires outlives every offboarding step that is not an explicit revoke.
func (m *manager) patMaxLifetimeDays() int {
	if m.patMaxDays > 0 {
		return min(m.patMaxDays, hardPATMaxDays)
	}
	return defaultPATMaxDays
}

// effectivePATCap is the lower of the deployment cap and a tenant's pat_max_days. A tenant value
// outside 1..hardPATMaxDays (unset, 0, negative, absurd) is "no tenant cap", so a missing or
// unreadable limits blob can only ever fall back to the deployment cap, never to no cap at all.
func (m *manager) effectivePATCap(tenantLimitsJSON string) int {
	capDays := m.patMaxLifetimeDays()
	if t := parseLimits(tenantLimitsJSON).PATMaxDays; t >= 1 && t <= hardPATMaxDays && t < capDays {
		capDays = t
	}
	return capDays
}

// patCapForTenant resolves the cap that applies to a tenant, by id. An empty id (a token bound to
// no membership) has no tenant to ask and gets the deployment cap. A store error is returned, not
// swallowed: the caller authenticates with this and must fail closed.
func (m *manager) patCapForTenant(ctx context.Context, tenantID string) (int, error) {
	if tenantID == "" {
		return m.patMaxLifetimeDays(), nil
	}
	t, err := m.store.GetTenant(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	return m.effectivePATCap(t.Limits), nil
}

// PATMaxDaysFor implements mcpsrv.CP: the cap on use for one stored PAT. The tenant is the one the
// PAT's own membership belongs to (resolved from the token, never from anything the caller sent),
// so a super_admin's token is capped by the tenant it was issued under like anyone else's; a token
// with no membership gets the deployment cap only.
func (d cpDeps) PATMaxDaysFor(ctx context.Context, patID string) (int, error) {
	tenantID, err := d.m.store.PATTenantID(ctx, patID)
	if err != nil {
		return 0, err
	}
	return d.m.patCapForTenant(ctx, tenantID)
}

// patEffectiveExpiry is when the token stops working: its stored expiry or its creation time plus
// the cap, whichever is first — the same rule mcpsrv enforces on use.
func patEffectiveExpiry(p store.PAT, maxDays int) string {
	c, err := time.Parse(time.RFC3339, p.CreatedAt)
	if err != nil {
		return p.ExpiresAt
	}
	capped := c.AddDate(0, 0, maxDays).UTC()
	if e, err := time.Parse(time.RFC3339, p.ExpiresAt); p.ExpiresAt == "" || (err == nil && capped.Before(e)) {
		return capped.Format(time.RFC3339)
	}
	return p.ExpiresAt
}

// maxActivePATs caps how many unrevoked tokens one identity may hold, so a pile of
// throwaway issuances cannot grow the set of hashes every lookup has to compare against.
const maxActivePATs = 20

// auditPAT records a PAT lifecycle event to the audit ledger (best-effort).
func (a patAPI) auditPAT(ctx context.Context, tenantID, actorID, action, target, detail string) {
	_ = a.mgr.store.InsertAudit(ctx, store.AuditLog{
		ID: store.NewID(), TenantID: tenantID, ActorKind: "user", ActorID: actorID,
		Action: action, Target: target, Detail: detail, At: store.NowTS(),
	})
}

// list (GET /api/pat) — the caller's tokens (no secrets/hashes).
func (a patAPI) list(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	pats, err := a.store.ListPATsByIdentity(r.Context(), ident.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	// Each token is shown with the cap of the tenant it was issued under; max_ttl_days is the
	// cap for the tenant the Console has selected (the deployment's when none resolves).
	capByMembership := map[string]int{}
	capOf := func(p store.PAT) int {
		if v, ok := capByMembership[p.MembershipID]; ok {
			return v
		}
		v := a.mgr.patMaxLifetimeDays()
		if tid, err := a.store.PATTenantID(r.Context(), p.ID); err == nil {
			if c, err := a.mgr.patCapForTenant(r.Context(), tid); err == nil {
				v = c
			}
		}
		capByMembership[p.MembershipID] = v
		return v
	}
	maxTTL := a.mgr.patMaxLifetimeDays()
	if ms, aerr := a.mgr.membershipsFor(r.Context(), ident); aerr == nil {
		if mv, aerr := selectMembership(ms, r.Header.Get("X-AF-Tenant")); aerr == nil {
			if c, err := a.mgr.patCapForTenant(r.Context(), mv.TenantID); err == nil {
				maxTTL = c
			}
		}
	}
	out := make([]map[string]any, 0, len(pats))
	for _, p := range pats {
		out = append(out, map[string]any{
			"id": p.ID, "name": p.Name, "scope": p.Scope, "endpoint": p.Resource,
			"created_at": p.CreatedAt, "expires_at": patEffectiveExpiry(p, capOf(p)),
			"revoked_at": p.RevokedAt, "last_used_at": p.LastUsedAt,
			"revoked": p.RevokedAt != "",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out, "ceiling": ceilingScope(ident.Role),
		"max_ttl_days": maxTTL})
}

// create (POST /api/pat {name, scope, tenant, ttl_days, endpoint}) mints a token.
// scope is clamped to the issuer's ceiling. ttl_days: omitted/0 = 90 days (or the
// effective cap when that is lower), positive = that many days up to the cap (the lower of the
// deployment's and the tenant's pat_max_days); a negative value or one above the cap is refused. endpoint is "mcp" (the
// default, /mcp) or "memory" (/mcp/memory only, #2764). Returns the secret once.
func (a patAPI) create(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	var body struct {
		Name     string `json:"name"`
		Scope    string `json:"scope"`
		Tenant   string `json:"tenant"`
		TTLDays  *int   `json:"ttl_days"`
		Endpoint string `json:"endpoint"`
	}
	// An empty body is a valid request (every field defaults); a malformed one, or a ttl_days that
	// is not an int, must not silently become the default lifetime.
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid json"})
		return
	}
	switch body.Endpoint {
	case "":
		body.Endpoint = store.PATResourceMCP
	case store.PATResourceMCP, store.PATResourceMemory:
	default:
		writeAPIErr(w, &apiError{http.StatusBadRequest, "invalid_endpoint", `endpoint must be "mcp" or "memory"`})
		return
	}

	ms, aerr := a.mgr.membershipsFor(r.Context(), ident)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	tenantSel := body.Tenant
	if tenantSel == "" {
		tenantSel = r.Header.Get("X-AF-Tenant") // Console injects the active tenant
	}
	mv, aerr := selectMembership(ms, tenantSel)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}

	// Issuing is a use of the tenant like any other request: its sign-in method and network
	// rules apply here too. (Using the token later on /mcp is exempt from the network rule
	// by design — see checkTenantIP.)
	if aerr := a.mgr.checkTenantProvider(r.Context(), mv); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if aerr := a.mgr.checkTenantIP(r.Context(), ident, mv); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}

	maxDays, err := a.mgr.patCapForTenant(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	days := 90
	if days > maxDays {
		days = maxDays
	}
	if body.TTLDays != nil && *body.TTLDays != 0 {
		if *body.TTLDays < 0 || *body.TTLDays > maxDays {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "invalid_ttl",
				"ttl_days must be between 1 and " + strconv.Itoa(maxDays)})
			return
		}
		days = *body.TTLDays
	}

	// At the cap, tell the caller to revoke something before issuing another.
	existing, err := a.store.ListPATsByIdentity(r.Context(), ident.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	active := 0
	for _, p := range existing {
		if p.RevokedAt == "" {
			active++
		}
	}
	if active >= maxActivePATs {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "too_many_tokens",
			"active token limit reached; revoke unused tokens first"})
		return
	}

	ceiling := ceilingScope(ident.Role)
	if body.Endpoint == store.PATResourceMemory {
		// The memory tools stop at write; a higher tier would only be a misleading label.
		ceiling = clampScope(ceiling, scopeWrite)
	}
	scope := clampScope(body.Scope, ceiling)
	expires := time.Now().UTC().AddDate(0, 0, days).Format(time.RFC3339)

	token, hash := newPATToken()
	p := store.PAT{
		ID:           store.NewID(),
		IdentityID:   ident.ID,
		MembershipID: mv.MembershipID,
		Scope:        scope,
		Name:         strings.TrimSpace(body.Name),
		CreatedAt:    store.NowTS(),
		ExpiresAt:    expires,
		Resource:     body.Endpoint,
	}
	if err := a.store.CreatePAT(r.Context(), p, hash); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	a.auditPAT(r.Context(), mv.TenantID, ident.ID, "pat.create", p.ID,
		"scope="+scope+" endpoint="+p.Resource+" name="+p.Name)
	writeJSON(w, http.StatusOK, map[string]any{
		"token": token, // shown once
		"id":    p.ID, "name": p.Name, "scope": scope, "endpoint": p.Resource,
		"tenant": mv.TenantSlug, "expires_at": expires,
	})
}

// calls (GET /api/pat/{id}/calls) is the recent /mcp requests made with one of the caller's own
// tokens, newest first; another member's id answers 404 like an unknown one. Per replica, in
// memory (mcpsrv/mcp_calls.go).
func (a patAPI) calls(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	oauthwire.NoStore(w)
	id := r.PathValue("id")
	pats, err := a.store.ListPATsByIdentity(r.Context(), ident.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	for _, p := range pats {
		if p.ID == id {
			writeJSON(w, http.StatusOK, mcpCallsOut{Calls: a.mgr.mcpCalls.Recent(mcpsrv.CallKey(false, id))})
			return
		}
	}
	writeAPIErr(w, &apiError{http.StatusNotFound, "not_found", "unknown token"})
}

// revoke (DELETE /api/pat/{id}) revokes one of the caller's tokens.
func (a patAPI) revoke(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	id := r.PathValue("id")
	owned := false
	if pats, err := a.store.ListPATsByIdentity(r.Context(), ident.ID); err == nil {
		for _, p := range pats {
			owned = owned || p.ID == id
		}
	}
	if err := a.store.RevokePAT(r.Context(), id, ident.ID); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if owned { // only the owner's revoke may drop a ring
		a.mgr.mcpCalls.Forget(mcpsrv.CallKey(false, id))
	}
	// Under the tenant pat.create used, so the tenant's administrators see the revocation too;
	// a lookup failure leaves it deployment-wide rather than losing the row.
	tenantID := ""
	if owned {
		tenantID, _ = a.store.PATTenantID(r.Context(), id)
	}
	a.auditPAT(r.Context(), tenantID, ident.ID, "pat.revoke", id, "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
