package main

// engine_member.go — what a plain member (no engine role at all) may see of the fleet's
// self-hosted engines (ADR 0084 P0-A): the `engines` stream on /api/events, its REST fallback
// GET /api/engines/status, and the CP gateway's own in-flight counter (decision 6-A).
//
// The row is built WITHOUT a single ECS call of its own. engineController already calls
// c.eng.View every tick to decide whether to start or stop the engine; this reads that same
// observation back (engineController.MemberSnapshot) rather than asking ECS again. Asking again
// here would multiply DescribeServices by the number of open tabs instead of by the number of
// engines — internal/enginectl/ecs.go's viewTTL note already recorded this mistake once, for TTS.

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginegw"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// engineMemberAPI serves the REST fallback (ADR 0084 decision 1): a CP too old to have the
// `engines` SSE stream answers /api/events with 404 (events.go), and this is what the Console
// falls back to polling in that window. Behind etagJSON like every other JSON GET, so an
// unchanged answer costs a 304 rather than a body.
type engineMemberAPI struct {
	memberAuth
	reg *engineRegistry
}

// registerEngineMemberRoutes wires the fallback. Called unconditionally, like the admin panel's
// routes next door (registerEngineAdminRoutes) and for the same reason: a deployment with no
// engines at all still has to be able to say so, rather than 404 on the one route that would
// tell a client that.
func registerEngineMemberRoutes(mux *http.ServeMux, cfg config, reg *engineRegistry) {
	a := engineMemberAPI{memberAuth{cfg.mgr}, reg}
	mux.HandleFunc("GET /api/engines/status", a.withMembership(a.status))
}

func (a engineMemberAPI) status(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	writeJSON(w, http.StatusOK, enginesMemberPayload(r.Context(), a.reg, memberEngineGateFor(r.Context(), a.mgr, mv)))
}

// engineMemberFields is what a member may see of one engine row (ADR 0084 decision 3): the
// admin/tenant_admin row, trimmed to the keys nobody who cannot press a button needs. Reused
// through PickKeys exactly the way engineadmin.TenantAdminRow is (internal/engineadmin/ingest_perm.go) — a third
// hand-written copy would be a second list that has to be kept in step with this one, and
// PickKeys' own contract (a key absent from the source stays absent) is what makes decision 4's
// "say nothing" possible without a special case here.
var engineMemberFields = []string{"key", "api", "state", "warm", "warm_model", "warm_model_label",
	"stop_eta", "idle_secs", "lifecycle", "queue"}

// engineMemberRow trims one source row (engineMemberSourceRow's output) to what every member may see.
func engineMemberRow(full map[string]any) map[string]any {
	return engineadmin.PickKeys(full, engineMemberFields)
}

// engineMemberSourceRow is engineMemberRow's input. It answers ok=false for the two cases decision 5
// says must not produce a row at all — the pill has nothing to draw a control for, and "switched
// off" and "not offered" are the same fact to somebody who cannot press either button:
//
//   - the engine is switched off (mode == off);
//   - nothing is enabled to serve (the catalogue has no model), which is the same refusal the
//     gateway itself gives (engine_unavailable).
//
// Tenant permission (decision 7) is NOT checked here — that is P0-C's gate, layered on top of
// this stream rather than built into it (see the ADR's フェーズ note on why A lands before C).
func engineMemberSourceRow(ctx context.Context, e *engineRuntimeState) (map[string]any, bool) {
	mode := e.Mode(ctx)
	if mode == engineModeOff {
		return nil, false
	}
	if !e.Catalog.HasModels(ctx) {
		return nil, false
	}
	warm := e.Warm(ctx)
	row := map[string]any{
		"key":   e.Def.Key,
		"api":   e.Def.APIFamily(),
		"warm":  warm,
		"queue": engineQueueRow(e),
	}
	// Which model is in VRAM right now (ADR 0072 decision 7's warm_model), and the name a member
	// reads it by (ADR 0090 decision 2 — the id rides too, and is what every reader falls back
	// to). "Warm" alone is not the fact somebody about to ask a question needs: `--models-max 1`
	// means the box holds ONE, and asking for the other pays the reload the warm badge promises
	// is over (ADR 0072 decision 3).
	//
	// Gated on warm here rather than trusting ServedModel's own gate, because that one only
	// knows about a controller: an external or borrowed row has none, so its last served model
	// would otherwise outlive the box that held it and read as "cheap" about an engine that is
	// down. Same omission, same reason as the admin row (internal/engineadmin/row.go).
	if warm {
		if served, _ := e.ServedModel(); served != "" {
			row["warm_model"] = served
			if label := e.ModelLabel(ctx, served); label != "" {
				row["warm_model_label"] = label
			}
		}
	}
	if e.Def.NotManagedHere() {
		// Decision 4: a row this deployment does not manage carries no state, no idle window and
		// no stop time — the same omission internal/engineadmin/row.go's Row() makes and for the same reason,
		// nothing here started it, so nothing here may say when it will stop.
		row["lifecycle"] = e.Def.LifecycleKind()
		return row, true
	}
	cfg := e.ControlCfg(ctx)
	row["idle_secs"] = int(enginectl.IdleWindow(cfg).Seconds())
	// The controller's OWN last tick, never a fresh e.ECS.View(ctx) here — see
	// engineController.MemberSnapshot for why a member request must not pay a second
	// DescribeServices next to the controller's own.
	if state, desired, ok := e.Ctrl.MemberSnapshot(); ok {
		row["state"] = engineadmin.DisplayState(state, mode)
		if eta := enginectl.StopETA(mode, desired >= 1, engineadmin.DemandAt(ctx, e), cfg); !eta.IsZero() {
			row["stop_eta"] = eta.UTC().Format(time.RFC3339)
		}
	}
	return row, true
}

// engineQueueRow is decision 6-A, P0's whole answer to "how many are waiting": the CP gateway's own
// in-flight count for this row (A). B (the box's own /queue) and C (a member's own pending
// batch) are P1. The wire shape is pinned in decision 6 (commit e68fece6, after the ADR briefly
// wrote it two ways — nested here, flat `queue_counted_secs` in the ⚠️ paragraph):
//
//	queue: { count: number, counted_secs?: number }
//
// counted_secs rides ONLY while this process cannot yet vouch for the whole count — the same
// honesty internal/engineadmin/row.go's window_counted_secs carries for the demand window, so a CP
// mid-rolling-deployment does not draw a confident 0 while the OTHER process still holds half
// the traffic. It disappears once that grace period has passed rather than settling on a large
// steady number: a field that counted up forever would be exactly the self-ticking value
// decision 2 forbids.
func engineQueueRow(e *engineRuntimeState) map[string]any {
	row := map[string]any{"count": e.Inflight.Count()}
	if secs, ok := e.Inflight.CountedSecs(); ok {
		row["counted_secs"] = secs
	}
	return row
}

// enginesMemberPayload is the whole of what a member sees of the fleet's engines: the
// `engines` stream on /api/events and the GET /api/engines/status fallback both build their
// body from this one function (ADR 0084 decision 1). nil-safe on reg — a deployment with no
// engines at all answers an empty list rather than 404, the same shape as every other one.
//
// One row per PROVIDER, never folded by role (decision 11): an `image` role with a LAN box and a
// borrowed one produces two entries here, each with its own queue count. Folding those into one
// pill is the Console's job, not this function's — collapsing them here would throw away exactly
// the per-row truth decision 11's popover needs.
//
// gate is the CALLER's tenant limits and member grant (ADR 0084 decision 7, #1215), read once
// per call — not once per row here — so both callers (the events tick and the REST fallback)
// pay exactly one tenant lookup per invocation, cached or not, rather than this loop
// multiplying it by the row count.
func enginesMemberPayload(ctx context.Context, reg *engineRegistry, gate enginegw.RoleGate) map[string]any {
	out := []map[string]any{}
	for _, e := range reg.List() {
		// ADR 0084 decision 7/8, gate 4: a role this tenant or member was denied gets no row, the
		// same "do not offer and then refuse" rule gate 1 applies to the catalogue (decision 5).
		if !gate.EngineRoleAllowed(e.Def.APIFamily()) {
			continue
		}
		full, ok := engineMemberSourceRow(ctx, e)
		if !ok {
			continue
		}
		out = append(out, engineMemberRow(full))
	}
	return map[string]any{"engines": out}
}

// --- gate 4's tenant-limits cache (ADR 0084 decision 8) -----------------------------------
//
// engine_access.go's tenantLimitsFor reads GetTenant on every call with no cache at all,
// which is fine for its three callers — each is one request, spending one store read to
// authorize it. This is a different shape: the events stream calls its equivalent once per
// SUBSCRIBER every 4 seconds for as long as a tab stays open, so reading GetTenant directly
// here would turn "how many tabs are open" into "how many tenant reads per 4 seconds" — the
// exact multiplication decision 3 forbade for e.ECS.View() (a per-subscriber, per-tick cache
// miss multiplying one DescribeServices into one per open tab).
//
// The cache is keyed by TENANT, not by subscriber: two tabs open on the same tenant share one
// read. And it is a short TTL, not a read-once-per-connection cache — the latter was
// considered and rejected, because a grant revoked mid-connection would then never reach an
// already-open tab; the tenant would have to close and reopen it to see the pill disappear.
// invalidateTenantEngineLimits (called from cpTenant.PushEngineCatalogChanged, tenant_wiring.go,
// on every save of the tenant gate or the member grants) drops a tenant's entry at once, so in
// practice a change reaches an open tab on its very next tick — the TTL below is only the
// fallback bound for a write that skips that invalidation (there is none today; it exists so a
// future writer cannot regress to "stale until reconnect").
var tenantEngineLimitsCache sync.Map // tenantID (string) -> *tenantEngineLimitsEntry

// tenantEngineLimitsTTL matches viewTTL's order of magnitude (internal/enginectl/ecs.go): short
// enough that a missed invalidation still clears within about one events tick.
const tenantEngineLimitsTTL = 3 * time.Second

type tenantEngineLimitsEntry struct {
	mu  sync.Mutex
	at  time.Time
	lim tenantLimits
	acc store.EngineAccess // the tenant_admin's per-member layer (#1215), cached with lim
}

// tenantEngineAccessFor is gate 4's read of both layers — the tenant limits and the member
// grants (#1215) — cached as described above in one entry, so the member layer adds no read
// per tick. The entry is replaced only when both reads succeed, so it never pairs a fresh
// limits blob with stale grants. A read failure or a nil store keeps whatever was cached
// before (zero value on a first failure, which resolves every role as allowed) rather than
// treating the error as a denial — this stream is informational only, and the request-time
// gates (internal/enginegw/gateway.go) enforce access independently of what a tab happens to be showing.
func tenantEngineAccessFor(ctx context.Context, mgr *manager, tenantID string) (tenantLimits, store.EngineAccess) {
	if tenantID == "" {
		return tenantLimits{}, store.EngineAccess{}
	}
	v, _ := tenantEngineLimitsCache.LoadOrStore(tenantID, &tenantEngineLimitsEntry{})
	e := v.(*tenantEngineLimitsEntry)
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.at.IsZero() && time.Since(e.at) < tenantEngineLimitsTTL {
		return e.lim, e.acc
	}
	if mgr == nil || mgr.store == nil {
		return e.lim, e.acc
	}
	t, err := mgr.store.GetTenant(ctx, tenantID)
	if err != nil {
		return e.lim, e.acc
	}
	acc, err := mgr.store.GetEngineAccess(ctx, tenantID)
	if err != nil {
		return e.lim, e.acc
	}
	e.lim, e.acc, e.at = parseLimits(t.Limits), acc, time.Now()
	return e.lim, e.acc
}

// invalidateTenantEngineLimits drops one tenant's cached entry, so the very next tick after a
// save reads the fresh row instead of waiting out tenantEngineLimitsTTL.
func invalidateTenantEngineLimits(tenantID string) {
	tenantEngineLimitsCache.Delete(tenantID)
}
