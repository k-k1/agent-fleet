package sessionx

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Route selection (ADR 0128 decisions 3, 4, 12, 13). A session may carry an explicit selection
// (session.Meta.Route). Nil means the kind's own resolution rules, unchanged, and no code here
// runs for it. A non-nil selection is refused, with a reason, wherever it is not provably valid:
// there is no path on which it is dropped or replaced by the default route.

// routesOf is the allow-list kind declares, by exact registry key; nil for a kind with no
// RouteAdapter, which therefore accepts no explicit selection.
func routesOf(kind string) []string {
	a, _ := RegisteredAgent(NormalizeKind(kind))
	if ra, ok := a.(agents.RouteAdapter); ok {
		return ra.Routes()
	}
	return nil
}

// RoutesOf is routesOf for a caller that holds a stored choice to it.
func RoutesOf(kind string) []string { return routesOf(kind) }

// checkRouteStatic is the part of the validation that needs no state. The Control Plane has
// already run it over its snapshot; it runs again here because the snapshot may be older than
// this Agent.
func checkRouteStatic(kind string, sel *routes.Selection) *agents.RouteRefusal {
	code, err := routes.CheckStatic(NormalizeKind(kind), sel, routesOf(kind))
	if err == nil {
		return nil
	}
	return &agents.RouteRefusal{Status: http.StatusBadRequest, Code: code, Message: err.Error()}
}

// checkRouteLive is what needs live state: the model against the route, whether the caller may
// use the connection, and whether it is available. It runs the static list first, then the
// execution method the session will run under (driver; "" is Terminal), then the adapter's
// RouteChecker. An adapter without a checker has no live condition of its own.
func checkRouteLive(ctx context.Context, kind string, sel *routes.Selection, model, driver string) *agents.RouteRefusal {
	a, _ := RegisteredAgent(NormalizeKind(kind))
	if sel == nil {
		if _, required := a.(agents.ExplicitRouteRequired); required {
			return &agents.RouteRefusal{Status: http.StatusBadRequest, Code: routes.CodePolicyRequired, Message: "Select a model route for " + kind}
		}
		return nil
	}
	if ref := checkRouteStatic(kind, sel); ref != nil {
		return ref
	}
	if ref := checkRouteDriver(kind, sel, driver); ref != nil {
		return ref
	}
	if rc, ok := a.(agents.RouteChecker); ok {
		return rc.CheckRoute(ctx, *sel.Normalize(), model)
	}
	return nil
}

// checkRouteDriver asks the adapter whether sel may run under driver ("" is Terminal). The CP's
// snapshot is per kind, not per execution method, so this is where a Terminal-only row is held.
func checkRouteDriver(kind string, sel *routes.Selection, driver string) *agents.RouteRefusal {
	if sel == nil {
		return nil
	}
	if driver == "" {
		driver = session.DriverTUI
	}
	a, _ := RegisteredAgent(NormalizeKind(kind))
	if dc, ok := a.(agents.RouteDriverChecker); ok {
		return dc.CheckRouteDriver(sel.Route, driver)
	}
	return nil
}

// routeOwnsModels reports that sel's adapter checks the model itself (agents.RouteModelOwner), so
// the kind's live catalogue is not asked.
func routeOwnsModels(kind string, sel *routes.Selection) bool {
	if sel == nil {
		return false
	}
	a, _ := RegisteredAgent(NormalizeKind(kind))
	mo, ok := a.(agents.RouteModelOwner)
	return ok && mo.RouteOwnsModels(sel.Route)
}

// validateRoute is stage 1's second half: the static selection check, ahead of the idempotency
// claim for the same reason the kind check is, since a refused create must leave no ledger entry.
func (c *createRun) validateRoute() bool {
	if ref := checkRouteStatic(c.req.Kind, c.req.Route); ref != nil {
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	return true
}

// checkRoute is stage 5's second half: the live checks, once the model is resolved against the
// kind's catalogue and before any side effect.
func (c *createRun) checkRoute() bool {
	if ref := checkRouteLive(c.r.Context(), c.req.Kind, c.req.Route, c.req.Model, c.driver); ref != nil {
		// A default route whose connection is gone or unavailable is the member's setting failing,
		// not a request to fix: route_required, never a fallback (applyDefaultRoute).
		if c.fromDefault {
			ref = defaultRouteRefusal(c.req.Kind)
		}
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	// The credential policy, once the selection is known valid (ADR 0138 D11, D12). The launch it
	// judged is the one recorded (armMeta).
	judge := judgeNewLaunch
	if c.req.noProbe {
		judge = judgeNewLaunchNow // under the move's lock; checkMoveRequest has prepared it
	}
	ref, judged, deferred := judge(c.req.Kind, c.req.Route, session.Meta{Kind: c.kind, Model: c.req.Model, Driver: c.driver})
	if deferred && c.canJudgeInPlace() {
		// Only the working directory is missing: judgeDeferredDefault decides once it exists.
		c.deferredDefault, ref = true, nil
	}
	ref = c.fromDefaultRefusal(c.checkDefaultFixed(ref, judged))
	if ref != nil {
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	c.judgedLaunch = judged
	// Stored in the form the adapter binds to the connection instance it was just checked on.
	if c.req.Route != nil {
		bound, ref := bindSelection(c.r.Context(), c.req.Kind, *c.req.Route.Normalize(), c.req.Model)
		if ref != nil {
			if c.fromDefault {
				ref = defaultRouteRefusal(c.req.Kind)
			}
			httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
			return false
		}
		c.req.Route = &bound
	}
	return true
}

// bindSelection binds sel to the connection instance it is on now, where the kind's adapter can.
func bindSelection(ctx context.Context, kind string, sel routes.Selection, model string) (routes.Selection, *agents.RouteRefusal) {
	a, _ := RegisteredAgent(NormalizeKind(kind))
	if b, ok := a.(agents.RouteModelBinder); ok {
		return b.BindModelRoute(ctx, sel, model)
	}
	if b, ok := a.(agents.RouteBinder); ok {
		return b.BindRoute(sel)
	}
	return sel, nil
}

// canJudgeInPlace reports that the create runs in a directory that already exists and is not
// made by this create: a worktree, a clone, a new space or a new folder in one would have to be made before the serve
// can be asked, and a refusal could then no longer leave it untouched (another request may have
// started using it meanwhile). Those stay route_required. A create that runs under a lock (a
// move's target) never waits on the serve.
func (c *createRun) canJudgeInPlace() bool {
	r := c.req
	if r.noProbe || r.Worktree || strings.TrimSpace(r.RemoteURL) != "" {
		return false
	}
	return r.Space == nil || (r.Space.Folder != "" && r.Space.NewSubdir == "")
}

// judgeDeferredDefault is the credential policy's judgement of a create checkRoute deferred for
// want of its working directory (judgeNewLaunch), run once resolveWorkingCopy has made it and
// before anything else is written. Nothing has been made for the create by then (canJudgeInPlace), so a
// refusal leaves nothing behind.
func (c *createRun) judgeDeferredDefault() bool {
	if !c.deferredDefault {
		return true
	}
	ref, judged, check := deferredDefaultRefusal(c.req.Kind, session.Meta{Kind: c.kind, Dir: c.req.Dir, Subdir: c.subdir,
		SubdirOwned: c.subdir != "" && c.req.subdirOwned, Model: c.req.Model, Driver: c.driver})
	if ref != nil {
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	c.judgedLaunch, c.launchCheck = judged, check
	return true
}

// startRefusalOf is startRefusal for a launch of a stored session: the kind's own refusal, then
// the session's stored route selection checked again (static list and live checks). A selection
// is persisted, so an adapter that has since stopped declaring the route, an Agent rolled back
// to a version without it, or a connection that expired must stop the start with the reason,
// never launch the session on its default route. A nil selection is refused for kinds that
// require an explicit route. Used by every
// start that relaunches a stored session: the start endpoints, a Managed input that resumes
// the runtime, and an execution-method switch (before the old runtime is stopped).
func startRefusalOf(m session.Meta) *SpawnRefusal {
	// A folder an unfinished delete took is reserveLaunch's to refuse: archiving the session ends
	// that, putting the folder back does not.
	if ref := subdirGoneRefusal(m); ref != nil && !gitx.LaunchHeldByDelete(m.Name, m) {
		return ref
	}
	if ref := startRefusal(m.Kind); ref != nil {
		return ref
	}
	if ref := checkRouteLive(context.Background(), m.Kind, m.Route, m.Model, m.DriverKind()); ref != nil {
		return &SpawnRefusal{Status: ref.Status, Code: ref.Code, Message: ref.Message}
	}
	// The credential policy, on the session's launch-time evidence (ADR 0138 D11).
	if ref := startingLaunchPolicyRefusal(m); ref != nil {
		return &SpawnRefusal{Status: ref.Status, Code: ref.Code, Message: ref.Message}
	}
	return nil
}

// SweepRouteGuards is one pass over every running session (the reconciler's tick). Two guards:
//   - The credential policy (ADR 0138 D12): every live session, with or without a stored route,
//     is judged on its evidence (runningPolicyRefusal) and halted when the policy forbids it.
//   - The route's own guard: a route's credential is fixed at process start, but the CLI re-reads
//     its settings while it runs; when the kind's RouteWatcher says an explicit route no longer
//     holds, the session is halted.
//
// Halted is the same halt as the stop button, so the session stays resumable, and the member is
// told why. Starting it again is refused while the cause remains (startRefusalOf). Fail closed:
// a session that could be spending on another account, or on a route the policy forbids, is not
// left running.
func SweepRouteGuards(now time.Time) {
	for _, m := range session.ListMetas() {
		// Liveness is judged on the process, never on StoppedAt: a Terminal resume (/start) leaves
		// the old mark in place until the next session list clears it, and a session that is
		// running must not escape the guard until somebody reads the list. It is asked only once a
		// guard would halt the session: the judgements read no process state.
		if m.Archived || !session.ValidName(m.Name) {
			continue
		}
		ref := runningPolicyRefusal(m)
		if ref == nil && m.Route != nil {
			a, _ := RegisteredAgent(NormalizeKind(m.Kind))
			if w, ok := a.(agents.RouteWatcher); ok {
				ref = w.RouteHeld(m)
			}
		}
		if ref == nil || !SessionAlive(m) {
			continue
		}
		halted, err := haltSessionMeta(m)
		if err != nil {
			log.Printf("route-guard: %s: halt failed, retrying next tick: %v", m.Name, err)
			continue
		}
		log.Printf("route-guard: stopped %s at %s: %s", m.Name, now.Format(time.RFC3339), ref.Message)
		ev := notice.New("route-stopped", halted.Name, halted.Kind, session.Display(halted))
		ev.Payload["route"] = routeNameOf(m.Route)
		if m.Route == nil && m.LaunchRoute != nil {
			ev.Payload["route"] = m.LaunchRoute.Route
		}
		ev.Payload["reason"] = ref.Message
		ev.Payload["code"] = ref.Code
		_ = notice.Put(ev)
	}
}
