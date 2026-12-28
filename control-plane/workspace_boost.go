// workspace_boost.go — the member's Boost (ADR 0139 decision 5): one rung up from the box the
// next start would use, in the same class, for a limited time, plus the sizing answer the Console
// reads instead of recomputing the box itself, and the tenant admin's policy for it.
//
// A boost is stored apart from the member's stored size (workspace_size_override) and applied by
// overlaySizeOverrides at the NEXT start only. Nothing here restarts or shrinks a running
// workspace.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/sizing"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	boostDefaultHours = 4
	boostMaxHours     = 24
)

// boostHoursCounter counts the hours a member actually RAN on a box a boost put them on,
// including hours after the boost expired while the workspace kept running (ADR 0139 decision
// 5). main wires boostHoursFor; a manager built without one does not enforce the budget.
//
// counted=false means "this deployment cannot count", and the caller must neither block on it
// nor show a number.
type boostHoursCounter interface {
	BoostedRunningHours(ctx context.Context, membershipID string, from, to time.Time) (hours float64, counted bool, err error)
	// TenantBoostedRunningHours is the same count for every member of the tenant who has any,
	// most first. It must agree with BoostedRunningHours member by member: the tenant admin
	// reads an overrun from it that the member's own refusal was decided on.
	TenantBoostedRunningHours(ctx context.Context, tenantID string, from, to time.Time) (members []memberBoostHours, counted bool, err error)
}

// memberBoostHours is one member's boosted running hours in a tenant-wide count.
type memberBoostHours struct {
	MembershipID, UserKey, Email string
	Hours                        float64
}

// launchBoostHours counts from the CP's launch records (ADR 0139 decision 3): a launch the
// boost chose the box for keeps override "boost" until it stops, so the hours after the boost
// expired are in it, and a launch whose Start failed was closed at its own start and adds
// nothing. A launch the sampler adopted with no record of its start does not count: what chose
// its box is unknown, and a guess must not lock a member out.
type launchBoostHours struct{ st launchSecsReader }

type launchSecsReader interface {
	OverrideRunningSecs(ctx context.Context, membershipID, override string, from, to int64) (int64, error)
	TenantOverrideRunningSecs(ctx context.Context, tenantID, override string, from, to int64) ([]store.MemberRunningSecs, error)
}

// boostHoursFor is the counter main wires: launchBoostHours while the usage sampler runs, nil
// when it does not (AF_USAGE_SAMPLE_INTERVAL=0, or under a second, which sample() treats as
// off). The sampler is what moves an open launch's last sighting; without it a boosted
// workspace would read 0 hours for as long as it runs, so the budget is reported as not counted
// instead of as counted and never reached.
func boostHoursFor(st launchSecsReader, sampleInterval time.Duration) boostHoursCounter {
	if int(sampleInterval.Seconds()) <= 0 {
		return nil
	}
	return launchBoostHours{st}
}

func (c launchBoostHours) BoostedRunningHours(ctx context.Context, membershipID string, from, to time.Time) (float64, bool, error) {
	secs, err := c.st.OverrideRunningSecs(ctx, membershipID, store.SizeOverrideBoost, from.Unix(), to.Unix())
	if err != nil {
		return 0, false, err
	}
	return float64(secs) / 3600, true, nil
}

func (c launchBoostHours) TenantBoostedRunningHours(ctx context.Context, tenantID string, from, to time.Time) ([]memberBoostHours, bool, error) {
	rows, err := c.st.TenantOverrideRunningSecs(ctx, tenantID, store.SizeOverrideBoost, from.Unix(), to.Unix())
	if err != nil {
		return nil, false, err
	}
	out := make([]memberBoostHours, len(rows))
	for i, r := range rows {
		out[i] = memberBoostHours{MembershipID: r.MembershipID, UserKey: r.UserKey, Email: r.Email, Hours: float64(r.Secs) / 3600}
	}
	return out, true, nil
}

// boostMonth is the window the budget counts: the current UTC month, up to now.
func boostMonth() (from, now time.Time) {
	now = boostNow().UTC()
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), now
}

// boostBudget is a member's month so far against the tenant's budget.
type boostBudget struct {
	MonthlyHours int     `json:"monthly_hours"`
	Counted      bool    `json:"counted"`
	UsedHours    float64 `json:"used_hours"`
	Spent        bool    `json:"spent"`
}

func (m *manager) boostBudgetOf(ctx context.Context, membershipID string, lim tenantLimits) boostBudget {
	b := boostBudget{MonthlyHours: lim.BoostMonthlyHours}
	if m.boostHours == nil || lim.BoostMonthlyHours <= 0 {
		return b
	}
	from, now := boostMonth()
	h, counted, err := m.boostHours.BoostedRunningHours(ctx, membershipID, from, now)
	if err != nil || !counted {
		return b // an unreadable count never locks a member out
	}
	b.Counted, b.UsedHours = true, h
	b.Spent = h >= float64(lim.BoostMonthlyHours)
	return b
}

type sizingNextStart struct {
	Box *sizing.Box `json:"box"`
	// Source is "stored", "boost" or (later) "auto". Until is when the override ends.
	Source string `json:"source"`
	Until  string `json:"until,omitempty"`
	// Note says why an override that exists was not applied.
	Note string `json:"note,omitempty"`
}

type sizingBoost struct {
	Enabled bool `json:"enabled"`
	Active  bool `json:"active"`
	// Available: pressing Boost would do something. Otherwise Reason says why not:
	// "disabled" | "class" | "top_rung" | "limit" | "budget_spent".
	Available    bool        `json:"available"`
	Reason       string      `json:"reason,omitempty"`
	Target       *sizing.Box `json:"target,omitempty"`
	DefaultHours int         `json:"default_hours"`
	MaxHours     int         `json:"max_hours"`
	Budget       boostBudget `json:"budget"`
}

// workspaceSizingWire is the response of GET /api/workspace/sizing: the stored, next-start and
// running boxes, and where an override came from. Supported is false where there are no rungs.
type workspaceSizingWire struct {
	Supported bool             `json:"supported"`
	Runtime   string           `json:"runtime"`
	Stored    *sizing.Box      `json:"stored,omitempty"`
	NextStart *sizingNextStart `json:"next_start,omitempty"`
	Running   *sizing.Box      `json:"running,omitempty"`
	// RestartOffered: the workspace is running on a box SMALLER than the next start's, so a
	// restart would land on a bigger one. A restart ends the sessions running in it, which is
	// why it is an offer and never done on its own.
	RestartOffered bool        `json:"restart_offered"`
	Boost          sizingBoost `json:"boost"`
}

// boostPolicy is what the tenant's limits and the deployment allow a boost.
func (m *manager) boostPolicy(lim tenantLimits) sizing.Policy {
	return sizing.Policy{Enabled: lim.BoostEnabled, AllowedClasses: lim.AllowedSlotClasses,
		TenantMaxMem: lim.MaxWorkspaceMem, DeploymentMaxMem: m.memMaxBytes, MaxMemMiB: lim.BoostMaxMemMiB}
}

// runningBox is the declared rung the running workspace is on, nil when it cannot be told.
func (m *manager) runningBox(ctx context.Context, res *resolved, p runtime.WorkspaceSizing, preferClass string) *sizing.Box {
	if res.rt == nil || res.rt.State(ctx) != "running" {
		return nil
	}
	meas, err := m.agentMachine(ctx, res.rt)
	if err != nil || meas == nil {
		return nil
	}
	return sizing.RunningBox(p, preferClass, meas.InstanceType, meas.MemMax)
}

func (m *manager) sizingFor(ctx context.Context, res *resolved) workspaceSizingWire {
	p := m.workspaceSizing()
	out := workspaceSizingWire{Runtime: p.Runtime}
	ns := m.resolveNextStart(ctx, res.ws)
	if res.ws.MemBytes != ns.MemBytes || res.ws.SlotClass != ns.SlotClass {
		// The memoized runtime was built before a boost ended (or an admin change landed): drop
		// it so its own "declared" box, which the Machine screen reads, is rebuilt.
		m.evictMembershipCache(res.ws.MembershipID)
	}
	if p.MemMeaning != runtime.MemMeaningSlot || len(ns.BaseLadder) == 0 {
		out.Boost = sizingBoost{DefaultHours: boostDefaultHours, MaxHours: boostMaxHours, Available: false, Reason: "unsupported"}
		return out
	}
	out.Supported = true
	lim := m.tenantLimitsOf(ctx, res.ws.TenantID)
	out.Stored = sizing.BoxOf(p, ns.BaseClass, ns.BaseLadder[ns.BaseIdx])
	nextIdx := sizing.RungIndex(ns.BaseLadder, ns.MemBytes)
	out.NextStart = &sizingNextStart{
		Box:    sizing.BoxOf(p, ns.SlotClass, ns.BaseLadder[nextIdx]),
		Source: ns.Source, Until: ns.Until, Note: ns.Note,
	}
	out.Running = m.runningBox(ctx, res, p, ns.SlotClass)
	out.RestartOffered = out.Running != nil && sizing.Bigger(out.NextStart.Box, out.Running)

	b := sizingBoost{Enabled: lim.BoostEnabled, Active: ns.Source == store.SizeOverrideBoost,
		DefaultHours: boostDefaultHours, MaxHours: boostMaxHours,
		Budget: m.boostBudgetOf(ctx, res.ws.MembershipID, lim)}
	target, reason := sizing.Plan(m.workspaceSizing(), m.boostPolicy(lim), ns)
	switch {
	case target == nil:
		b.Reason = reason
	case b.Budget.Spent:
		b.Reason = "budget_spent"
		b.Target = sizing.BoxOf(p, ns.BaseClass, *target)
	default:
		b.Available = true
		b.Target = sizing.BoxOf(p, ns.BaseClass, *target)
	}
	if b.Active {
		b.Target = out.NextStart.Box // an active boost shows the box it gave, not the next rung
	}
	out.Boost = b
	return out
}

// sizing (GET /api/workspace/sizing) — the caller's OWN workspace only.
func (a workspaceAPI) sizing(w http.ResponseWriter, r *http.Request, res *resolved) {
	writeJSON(w, http.StatusOK, a.mgr.sizingFor(r.Context(), res))
}

// boost (POST /api/workspace/boost {hours}) grants, or extends, the caller's own boost.
func (a workspaceAPI) boost(w http.ResponseWriter, r *http.Request, res *resolved) {
	ctx := r.Context()
	var body struct {
		Hours int `json:"hours"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid json"})
			return
		}
	}
	if body.Hours == 0 {
		body.Hours = boostDefaultHours
	}
	if body.Hours < 1 || body.Hours > boostMaxHours {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_hours", fmt.Sprintf("hours must be between 1 and %d", boostMaxHours)})
		return
	}
	m := a.mgr
	lim := m.tenantLimitsOf(ctx, res.ws.TenantID)
	ns := m.resolveNextStart(ctx, res.ws)
	target, reason := sizing.Plan(m.workspaceSizing(), m.boostPolicy(lim), ns)
	switch reason {
	case "unsupported":
		writeAPIErr(w, &apiError{http.StatusConflict, "boost_unsupported", "this runtime has no machine sizes to boost between"})
		return
	case "disabled":
		writeAPIErr(w, &apiError{http.StatusForbidden, "boost_disabled", "boost is not enabled for this tenant"})
		return
	case "class":
		writeAPIErr(w, &apiError{http.StatusConflict, "boost_class", "this machine class is not allowed for the tenant, so it cannot be boosted"})
		return
	case "top_rung":
		writeAPIErr(w, &apiError{http.StatusConflict, "boost_top_rung", "there is no bigger machine size in this class"})
		return
	case "limit":
		writeAPIErr(w, &apiError{http.StatusConflict, "boost_limit", "the next size up is above a limit set for this tenant"})
		return
	}
	if m.boostBudgetOf(ctx, res.ws.MembershipID, lim).Spent {
		writeAPIErr(w, &apiError{http.StatusConflict, "boost_budget_spent", "this month's boost hours are used up"})
		return
	}
	now := boostNow().UTC()
	until := now.Add(time.Duration(body.Hours) * time.Hour)
	ov := store.SizeOverride{MembershipID: res.ws.MembershipID, Source: store.SizeOverrideBoost,
		SlotClass: ns.BaseClass, ExpiresAt: until.Format(time.RFC3339)}
	if ns.Source == store.SizeOverrideBoost {
		// Boosting while a boost is live extends it and does not climb further. It keeps the
		// box it has even if the recommender has since moved the base. A row the stored size has
		// caught up with is shadowed (ns.Source is not boost): it boosts nothing, so pressing
		// again is a new boost from the next-start box, not an extension of it.
		ov.SlotClass, ov.MemMiB = ns.SlotClass, ns.MemBytes/mib
		if cur, perr := time.Parse(time.RFC3339, ns.Until); perr == nil && cur.After(until) {
			ov.ExpiresAt = ns.Until
		}
	} else {
		ov.MemMiB = target.MemMiB
	}
	if err := m.store.PutSizeOverride(ctx, ov); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	m.evictMembershipCache(res.ws.MembershipID)
	_ = m.store.InsertAudit(ctx, store.AuditLog{
		ID: store.NewID(), TenantID: res.ws.TenantID, ActorKind: "user", ActorID: res.ident.ID,
		Action: "workspace.boost", Target: res.ws.MembershipID, At: store.NowTS(),
		Detail: fmt.Sprintf("class=%s mem_mib=%d until=%s", ov.SlotClass, ov.MemMiB, ov.ExpiresAt),
	})
	writeJSON(w, http.StatusOK, m.sizingFor(ctx, res))
}

// cancelBoost (DELETE /api/workspace/boost) ends the caller's boost for the next start. A
// running workspace keeps the box it is on.
func (a workspaceAPI) cancelBoost(w http.ResponseWriter, r *http.Request, res *resolved) {
	ctx := r.Context()
	if err := a.mgr.store.DeleteSizeOverride(ctx, res.ws.MembershipID, store.SizeOverrideBoost); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	a.mgr.evictMembershipCache(res.ws.MembershipID)
	_ = a.mgr.store.InsertAudit(ctx, store.AuditLog{
		ID: store.NewID(), TenantID: res.ws.TenantID, ActorKind: "user", ActorID: res.ident.ID,
		Action: "workspace.boost_cancel", Target: res.ws.MembershipID, At: store.NowTS(),
	})
	writeJSON(w, http.StatusOK, a.mgr.sizingFor(ctx, res))
}

// tenantBoostWire is GET/PUT /api/admin/tenants/{slug}/boost.
type tenantBoostWire struct {
	Tenant       string `json:"tenant"`
	Enabled      bool   `json:"enabled"`
	MaxMemMiB    int64  `json:"max_mem_mib"`
	MonthlyHours int    `json:"monthly_hours"`
	// Editable is false on a runtime with no rungs, where a boost has nothing to move between.
	Editable bool `json:"editable"`
	// BudgetCounted is false on a CP with no boostHoursCounter: the monthly budget is stored
	// but not enforced.
	BudgetCounted bool `json:"budget_counted"`
	// Month ("2006-01", UTC) and Members are this month's boosted running hours of every member
	// who has any, most first, from the count the budget is enforced on. Month is set only when
	// the hours were read, and Members is then the whole answer (absent = nobody boosted); with
	// no Month a screen shows no hours at all rather than a confident 0.
	Month   string             `json:"month,omitempty"`
	Members []tenantBoostUsage `json:"members,omitempty"`
}

// tenantBoostUsage is one member's month on the tenant's Boost card. OverHours is how far the
// hours went past the budget: a running boosted workspace is never stopped at the budget, so
// the count can pass it (ADR 0139 decision 5). It is 0 with no budget.
type tenantBoostUsage struct {
	UserKey   string  `json:"user_key"`
	Email     string  `json:"email,omitempty"`
	UsedHours float64 `json:"used_hours"`
	Spent     bool    `json:"spent"`
	OverHours float64 `json:"over_hours"`
}

// tenantBoostUsageOf is the Members of the wire, nil when it cannot be told. Spent uses the
// same comparison boostBudgetOf refuses on.
func (m *manager) tenantBoostUsageOf(ctx context.Context, tenantID string, monthlyHours int) (string, []tenantBoostUsage) {
	if m.boostHours == nil {
		return "", nil
	}
	from, now := boostMonth()
	rows, counted, err := m.boostHours.TenantBoostedRunningHours(ctx, tenantID, from, now)
	if err != nil || !counted {
		return "", nil
	}
	out := make([]tenantBoostUsage, 0, len(rows))
	for _, r := range rows {
		u := tenantBoostUsage{UserKey: r.UserKey, Email: r.Email, UsedHours: r.Hours}
		if monthlyHours > 0 {
			u.Spent = r.Hours >= float64(monthlyHours)
			u.OverHours = max(0, r.Hours-float64(monthlyHours))
		}
		out = append(out, u)
	}
	return from.Format("2006-01"), out
}

func (a workspaceAPI) tenantBoost(w http.ResponseWriter, r *http.Request) {
	_, t, ok := a.tenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	a.writeTenantBoost(w, r.Context(), t, parseLimits(t.Limits))
}

// writeTenantBoost answers from the limits the caller hands it, never a re-read: after a PUT those
// are the limits just saved, and a re-read that failed would fall back to the ones before the save
// and judge the overrun against the old budget.
func (a workspaceAPI) writeTenantBoost(w http.ResponseWriter, ctx context.Context, t store.Tenant, lim tenantLimits) {
	p := a.mgr.workspaceSizing()
	out := tenantBoostWire{
		Tenant: t.Slug, Enabled: lim.BoostEnabled, MaxMemMiB: lim.BoostMaxMemMiB, MonthlyHours: lim.BoostMonthlyHours,
		Editable:      p.MemMeaning == runtime.MemMeaningSlot,
		BudgetCounted: a.mgr.boostHours != nil,
	}
	if out.Editable {
		out.Month, out.Members = a.mgr.tenantBoostUsageOf(ctx, t.ID, lim.BoostMonthlyHours)
	}
	writeJSON(w, http.StatusOK, out)
}

// setTenantBoost (PUT /api/admin/tenants/{slug}/boost) — tenant_admin of THAT tenant only
// (tenantAdminFor resolves the tenant from the path and checks the caller against it).
func (a workspaceAPI) setTenantBoost(w http.ResponseWriter, r *http.Request) {
	caller, t, ok := a.tenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	var body struct {
		Enabled      bool  `json:"enabled"`
		MaxMemMiB    int64 `json:"max_mem_mib"`
		MonthlyHours int   `json:"monthly_hours"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid json"})
		return
	}
	if body.MonthlyHours < 0 || body.MaxMemMiB < 0 {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_limit", "monthly_hours and max_mem_mib cannot be negative (0 = no limit)"})
		return
	}
	p := a.mgr.workspaceSizing()
	if p.MemMeaning != runtime.MemMeaningSlot {
		writeAPIErr(w, &apiError{http.StatusConflict, "boost_unsupported", "this runtime has no machine sizes to boost between"})
		return
	}
	if body.MaxMemMiB > 0 && !sizing.DeclaresRung(p, body.MaxMemMiB) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_rung", "max_mem_mib must be the memory of a declared machine size"})
		return
	}
	// Read-modify-write of the whole blob: the quotas live in the same JSON.
	fresh, err := a.mgr.store.GetTenant(r.Context(), t.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	lim := parseLimits(fresh.Limits)
	lim.BoostEnabled, lim.BoostMaxMemMiB, lim.BoostMonthlyHours = body.Enabled, body.MaxMemMiB, body.MonthlyHours
	lj, err := json.Marshal(lim)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if err := a.mgr.store.SetTenantLimits(r.Context(), t.ID, string(lj)); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	a.mgr.evictTenantCache(t.ID)
	_ = a.mgr.store.InsertAudit(r.Context(), store.AuditLog{
		ID: store.NewID(), TenantID: t.ID, ActorKind: "user", ActorID: caller.ID,
		Action: "tenant.boost", Target: t.Slug, At: store.NowTS(),
		Detail: fmt.Sprintf("enabled=%t max_mem_mib=%d monthly_hours=%d", body.Enabled, body.MaxMemMiB, body.MonthlyHours),
	})
	a.writeTenantBoost(w, r.Context(), t, lim)
}

// --- the resolver (its rules are internal/sizing) ---
//
// Precedence is boost > auto > the stored choice > the tenant default. The stored choice and the
// tenant default are what resolveWorkspaceSize / resolveSlotClass already answer; this layer sits on
// top and never edits them. Only the boost has a writer today: the right-sizing recommender (#4334)
// will store its result as source "auto", and overlaySizeOverrides is the one place that has to
// learn it. An override that fails a check is NOT applied and says why in Note; it never falls
// through to the deployment default, which could be on another architecture. That strictness is the
// override path's contract; the non-override resolution is unchanged.

// boostNow is the clock the boost resolver reads. A test replaces it.
var boostNow = time.Now

func (m *manager) tenantLimitsOf(ctx context.Context, tenantID string) tenantLimits {
	if t, err := m.store.GetTenant(ctx, tenantID); err == nil {
		return parseLimits(t.Limits)
	}
	return tenantLimits{}
}

// overlaySizeOverrides applies the live, still-valid overrides on top of the box the stored
// choice resolved to (baseMem, baseClass).
func (m *manager) overlaySizeOverrides(ctx context.Context, ws store.Workspace, baseMem int64, baseClass string) sizing.NextStart {
	p := m.workspaceSizing()
	if ws.MembershipID == "" {
		return sizing.NextStart{MemBytes: baseMem, SlotClass: baseClass, Source: "stored", BaseClass: baseClass}
	}
	ns := sizing.Stored(p, baseMem, baseClass)
	if len(ns.BaseLadder) == 0 {
		return ns
	}
	// Precedence boost > auto. The auto override (#4334) is applied FIRST by the recommender's
	// own code path when it lands: it moves the base box, and a boost is one rung above that.
	ov, ok, err := m.store.GetSizeOverride(ctx, ws.MembershipID, store.SizeOverrideBoost)
	if err != nil {
		ns.Note = "boost could not be read"
		return ns
	}
	if !ok || !sizing.Live(ov, boostNow()) {
		return ns
	}
	return ns.WithBoost(p, m.boostPolicy(m.tenantLimitsOf(ctx, ws.TenantID)), ov)
}

// resolveNextStart answers what ws's NEXT start runs on, the same way withResolvedSize does.
func (m *manager) resolveNextStart(ctx context.Context, ws store.Workspace) sizing.NextStart {
	mem := m.resolveWorkspaceMemBytes(ctx, ws)
	class, _ := m.resolveSlotClass(ctx, ws)
	return m.overlaySizeOverrides(ctx, ws, mem, class)
}

// sizeUntil is when the override deciding ws's next-start box ends, zero when none does.
func (m *manager) sizeUntil(ctx context.Context, ws store.Workspace) time.Time {
	if ns := m.resolveNextStart(ctx, ws); ns.Until != "" {
		if t, err := time.Parse(time.RFC3339, ns.Until); err == nil {
			return t
		}
	}
	return time.Time{}
}

// workspaceSizing is what the size axes mean on this deployment's runtime.
func (m *manager) workspaceSizing() runtime.WorkspaceSizing { return runtime.SizingOf(m.rtFactory) }

// workspaceSizingProfile (GET /api/admin/workspace-sizing) — read-only description of
// this deployment's size axes. Any signed-in identity may read it: the member detail
// that consumes it is tenant_admin-only, but the instance type a person's own
// workspace runs on is visible from inside that workspace anyway (nproc, cgroup), so
// gating it would protect nothing while forcing the Console to guess.
func (a adminAPI) workspaceSizingProfile(w http.ResponseWriter, _ *http.Request, _ store.Identity) {
	writeJSON(w, http.StatusOK, a.mgr.workspaceSizing())
}
