// httpapi.go — the shared JSON response helpers (writeJSON / writeAPIErr, docs/log/23
// P2-W1) and memberAuth, the common base under every per-feature handler struct
// (docs/log/23 remainder 3). The resolution preamble that used to be copied to the top of
// each handler (membershipFor / resolvedFor / requireSuperAdmin) is folded into wrappers
// applied at registration instead. A feature API embeds memberAuth and holds only the
// smallest store sub-interface it needs (store.go) — internal/memosrv's memoAPI is the worked
// example.
package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	// Respect a JSON-family Content-Type the caller already set (LFS's
	// application/vnd.git-lfs+json, say); only fill in the default when it is unset.
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIErr(w http.ResponseWriter, e *apiError) {
	// A 5xx body may carry only a fixed message; the log keeps the status and code so the
	// operator sees what was answered (internalErr logs the cause under the same ref).
	if e.status >= 500 {
		log.Printf("api error %d %s: %q", e.status, e.code, e.message)
	}
	writeJSON(w, e.status, map[string]any{
		"error": map[string]string{"code": e.code, "message": e.message},
	})
}

// memberAuth is the shared resolution base every feature API embeds. Tenant
// selection: header for REST; query param for WS/new-tab (browsers can't set
// custom headers there).
type memberAuth struct{ mgr *manager }

func tenantSel(r *http.Request) string {
	if t := r.Header.Get("X-AF-Tenant"); t != "" {
		return t
	}
	return r.URL.Query().Get("tenant")
}

// withMembership adapts a handler needing (identity, active membership) —
// lightweight per-member CRUD, no workspace build. 401/403/409 mirror withResolved.
func (a memberAuth) withMembership(h func(http.ResponseWriter, *http.Request, store.Identity, store.MembershipView)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := a.mgr.resolveIdentity(r)
		if id.key == "" {
			writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"})
			return
		}
		ident, mv, aerr := a.mgr.resolveMembership(r.Context(), id.key, id.email, tenantSel(r))
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		h(w, r, ident, mv)
	}
}

// withResolved adapts a handler needing the full per-request resolution
// (runtime + workspace record + identity + membership), creating the workspace
// on first use.
func (a memberAuth) withResolved(h func(http.ResponseWriter, *http.Request, *resolved)) http.HandlerFunc {
	return a.withResolution(a.mgr.resolveFull, h)
}

// withExisting is withResolved for a request that must not create a workspace.
func (a memberAuth) withExisting(h func(http.ResponseWriter, *http.Request, *resolved)) http.HandlerFunc {
	return a.withResolution(a.mgr.resolveExisting, h)
}

func (a memberAuth) withResolution(resolve func(ctx context.Context, key, email, tenantSel string) (*resolved, *apiError), h func(http.ResponseWriter, *http.Request, *resolved)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := a.mgr.resolveIdentity(r)
		if id.key == "" {
			writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"})
			return
		}
		res, aerr := resolve(r.Context(), id.key, id.email, tenantSel(r))
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		// Filed under the membership so that removing it ends this request too — a
		// terminal or event stream opened before the removal (member_removal.go).
		// A relay that must outlive a disconnect but not a removal (an answer whose audit is
		// held for the Agent) gets a second context, filed in the same step as the first.
		detached := auditKeepsAnswer(r)
		ctx, kept, untrack := a.mgr.memberConns.trackBoth(r.Context(), detached, res.mv.MembershipID)
		defer untrack()
		if detached {
			// A removal committed after resolveFull's check but before the filing above ended
			// nothing; read the membership again now that a later one would.
			active, aerr := a.mgr.membershipActive(r.Context(), res.mv.MembershipID)
			if aerr != nil {
				writeAPIErr(w, aerr)
				return
			}
			if !active {
				writeAPIErr(w, &apiError{http.StatusForbidden, "membership_removed", "membership was removed"})
				return
			}
			ctx = context.WithValue(ctx, removalOnlyKey{}, kept)
		}
		h(w, r.WithContext(ctx), res)
	}
}

// removalOnlyKey carries the context withResolved files under the membership without the
// client's cancellation: it ends when the membership is removed or the handler returns.
type removalOnlyKey struct{}

// removalOnlyContext is that context, or r's own when the request did not come through
// withResolved (the caller then keeps today's behaviour: a disconnect cancels).
func removalOnlyContext(r *http.Request) context.Context {
	if c, ok := r.Context().Value(removalOnlyKey{}).(context.Context); ok {
		return c
	}
	return r.Context()
}

// withIdentity adapts a handler needing only the upserted caller identity
// (PAT CRUD, tenant picker).
func (a memberAuth) withIdentity(h func(http.ResponseWriter, *http.Request, store.Identity)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ident, aerr := a.mgr.identityFor(r.Context(), r)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		h(w, r, ident)
	}
}

// superAdminFor resolves the caller and requires identity.Role ==
// "super_admin" (writes 401/403 and reports ok=false). withSuperAdmin is the
// wrapper form for handlers gated at the top; this callable form serves gates
// taken mid-handler (adminAPI.tenantScope).
func (a memberAuth) superAdminFor(w http.ResponseWriter, r *http.Request) (store.Identity, bool) {
	ident, aerr := a.mgr.identityFor(r.Context(), r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return store.Identity{}, false
	}
	if ident.Role != "super_admin" {
		writeAPIErr(w, &apiError{http.StatusForbidden, "forbidden", "super_admin required"})
		return store.Identity{}, false
	}
	return ident, true
}

// withSuperAdmin gates a deployment-wide admin handler on identity.Role.
func (a memberAuth) withSuperAdmin(h func(http.ResponseWriter, *http.Request, store.Identity)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ident, ok := a.superAdminFor(w, r)
		if !ok {
			return
		}
		h(w, r, ident)
	}
}

// anyTenantAdminFor gates a DEPLOYMENT-WIDE READ that a tenant administrator
// legitimately needs in order to administer their own tenant — currently only the
// list of the deployment's sign-in methods (docs/log/61 §61.17.9 ①). It allows a
// super_admin, or anyone holding an active tenant_admin membership of ANY tenant.
//
// It is a strictly weaker gate than withSuperAdmin, so it must never be put in
// front of a WRITE: which tenant the caller administers is not checked here (there
// is no slug to check it against), so the only thing it may authorize is reading
// something that is the same for every tenant. Anything scoped to one tenant keeps
// using tenantAdminFor, which does check.
//
// Plain members are refused. The list is not secret — the ids and button labels
// are on the unauthenticated /login — but "not secret" is not a reason to widen a
// gate; the caller has to have a use for it. Decision 19's *edit* gate is a
// separate one and stays on withSuperAdmin.
func (a memberAuth) anyTenantAdminFor(w http.ResponseWriter, r *http.Request) (store.Identity, bool) {
	ident, aerr := a.mgr.identityFor(r.Context(), r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return store.Identity{}, false
	}
	if ident.Role == "super_admin" {
		return ident, true
	}
	// ListMemberships returns ACTIVE rows only, so a tenant_admin who was taken off
	// the roster stops passing here as soon as the row is deactivated (docs/log/61
	// §61.10.7, the same property as gap 2).
	ms, err := a.mgr.store.ListMemberships(r.Context(), ident.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return store.Identity{}, false
	}
	// A tenant_admin membership counts only where the tenant would let this very request
	// in (sign-in method, network): otherwise an office-only tenant's admin role would
	// open the list from anywhere. When every admin tenant refuses, the first refusal is
	// what the caller is told, because it names the remedy.
	var refusal *apiError
	for _, mv := range ms {
		if mv.Role != "tenant_admin" {
			continue
		}
		if aerr := a.mgr.checkTenantAdminAccess(r.Context(), ident, mv.TenantID, mv.TenantSlug); aerr != nil {
			if refusal == nil {
				refusal = aerr
			}
			continue
		}
		return ident, true
	}
	if refusal != nil {
		writeAPIErr(w, refusal)
		return store.Identity{}, false
	}
	writeAPIErr(w, &apiError{http.StatusForbidden, "forbidden", "tenant admin required"})
	return store.Identity{}, false
}

// withAnyTenantAdmin is the wrapper form of anyTenantAdminFor.
func (a memberAuth) withAnyTenantAdmin(h func(http.ResponseWriter, *http.Request, store.Identity)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ident, ok := a.anyTenantAdminFor(w, r)
		if !ok {
			return
		}
		h(w, r, ident)
	}
}

// tenantAdminFor gates a per-tenant admin endpoint: allows a deployment
// super_admin (any tenant) or a tenant_admin of `slug`. Resolves and returns the
// caller's identity and the target tenant. Writes 401/403/404 and returns ok=false
// on failure. slug comes from the path on some routes and the body on others, so
// it is passed explicitly (hence a mid-handler call, not a with* wrapper).
func (a memberAuth) tenantAdminFor(w http.ResponseWriter, r *http.Request, slug string) (store.Identity, store.Tenant, bool) {
	ident, aerr := a.mgr.identityFor(r.Context(), r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return store.Identity{}, store.Tenant{}, false
	}
	t, ok, err := a.mgr.store.GetTenantBySlug(r.Context(), slug)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return store.Identity{}, store.Tenant{}, false
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusNotFound, "no_tenant", "unknown tenant"})
		return store.Identity{}, store.Tenant{}, false
	}
	if !a.mgr.tenantAdminFor(r.Context(), ident, t.ID) {
		writeAPIErr(w, &apiError{http.StatusForbidden, "forbidden", "tenant admin required"})
		return store.Identity{}, store.Tenant{}, false
	}
	if aerr := a.mgr.checkTenantAdminAccess(r.Context(), ident, t.ID, t.Slug); aerr != nil {
		writeAPIErr(w, aerr)
		return store.Identity{}, store.Tenant{}, false
	}
	return ident, t, true
}
