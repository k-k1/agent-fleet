package agents

import (
	"context"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// RouteSelection is a session's explicit route choice (ADR 0128 decision 3).
type RouteSelection = routes.Selection

// RouteAdapter is an optional Agent capability (ADR 0128 decision 4): the harness accepts an
// explicit route selection. A kind without it accepts none, and every create, fork and switch
// naming a route for it is refused: never ignored, never run on its default route instead.
// Resolved by exact registry key, never through the claude fallback.
//
// The allow-list is the harness's to declare and is not a cartesian product: the Claude
// subscription login is for Claude Code only, so anthropic-subscription is never on another
// harness's list.
type RouteAdapter interface {
	// Routes are the catalogue ids this harness may run on. Every id must be in routes.Catalogue
	// (TestRouteAdaptersDeclareCataloguedRoutes). The CP snapshot is generated from it.
	Routes() []string
	// ApplyRoute turns a validated selection into what the launch needs, for this session only. A
	// credential reaches this session and no other (decision 5), and never the Agent's own
	// environment.
	ApplyRoute(m session.Meta, sel RouteSelection) (RoutePlan, error)
	// ResolveRoute says what a turn actually ran on, from that turn's own evidence. It is what
	// the usage ledger records, so it must not read the session's current settings.
	ResolveRoute(m session.Meta, turn TurnInfo) ResolvedRoute
}

// ExplicitRouteRequired marks a kind that never starts without a route selected by the member.
type ExplicitRouteRequired interface {
	RequiresExplicitRoute()
}

// RouteModelBinder binds a selection and checks the model against that same
// credential. A provider's catalog can differ between two connections.
type RouteModelBinder interface {
	BindModelRoute(ctx context.Context, sel RouteSelection, model string) (RouteSelection, *RouteRefusal)
}

// FixedRouter is an optional Agent capability (ADR 0138 D2): the routes a session of this kind
// runs on WITHOUT an explicit selection, which is what its own rules resolve to (a CLI-locked
// login, the provider keys a shared daemon carries). A kind with no RouteAdapter declares these
// only, and its sessions are recorded on them; a kind with one declares the routes its empty
// selection can resolve to. Which one a given session runs on is resolved per login mode when the
// session starts, never assumed from the kind. Every id must be in routes.Catalogue.
type FixedRouter interface {
	FixedRoutes() []string
}

// FixedRoutesOf returns a's fixed routes, nil when it declares none.
func FixedRoutesOf(a Agent) []string {
	if fr, ok := a.(FixedRouter); ok {
		return fr.FixedRoutes()
	}
	return nil
}

// CredentialResolver is the execution-time half of FixedRouter (ADR 0138 D2, D5b, D11): which of
// its fixed routes the kind runs on now, and with which credential instance. A kind with more
// than one login mode resolves per mode from the credential itself (codex's auth_mode, muse's
// mechanism), never from the kind.
type CredentialResolver interface {
	// ResolveLaunch says what a session with NO explicit selection runs on if it is launched now:
	// one of FixedRoutes and the binding of the credential behind it (credbind.Key,
	// credbind.Account). It must read no secret into the result. An empty Route is "cannot
	// tell"; an empty Binding is a route whose credential instance cannot be identified.
	ResolveLaunch(m session.Meta) routes.Launch
	// UsableRoutes are the routes, selectable or fixed, whose credential this Workspace holds
	// now, for the kind catalog. Cheap: it reads files and cached probes, never the network.
	UsableRoutes() []string
}

// DefaultLaunchResolver is an optional capability of a CredentialResolver whose ResolveLaunch
// cannot tell the route of a session that names no model from what it holds (opencode: the model
// opencode picks depends on the directory's providers). ResolveDefaultLaunch may ask the
// running tool, so it is called only where the session's working directory is known and the
// caller can afford to wait: the launch record, and a restricted launch's judgement once its
// directory exists (sessionx deferredDefaultRefusal). It is never called from a resume or a
// Managed input revalidation, which must not wait on a probe. A zero Launch is "cannot tell".
// start is when the caller began waiting for the record: the probe's budget runs from it, so work
// done before this call spends the caller's budget instead of granting the probe a fresh one
// after the caller has stopped waiting.
//
// The record is read before the session exists, so the second result (nil when there is nothing
// to check) says afterwards whether the session started on what was read.
type DefaultLaunchResolver interface {
	ResolveDefaultLaunch(m session.Meta, start time.Time) (routes.Launch, LaunchCheck)
}

// LaunchEvidencePreparer is an optional capability of a CredentialResolver whose answers rest on a
// runtime the Agent starts by itself (opencode: the shared serve knows the account and the
// directory's providers). ResolveLaunch and ResolveDefaultLaunch only read that runtime, so while
// it is down they cannot tell, and under a restriction the launch that would start it is refused.
// PrepareLaunchEvidence starts it, when it is allowed to run, and returns once those answers can
// be given for m: m.Dir empty asks for the credentials alone, m.Dir set also for what that
// directory offers. It may take as long as the runtime's start, so it is called only where a launch follows
// or the member waits for a menu, never for input to a live session. nil when there is nothing to
// prepare; an error says why the runtime could not answer.
type LaunchEvidencePreparer interface {
	PrepareLaunchEvidence(ctx context.Context, m session.Meta) error
}

// LaunchCheck reports that the thing a launch record was read from is still the one there. It is
// asked after the Managed session has started and before its meta is published: false means the
// record says nothing about what the session started on. It bounds its own wait, and answers
// false when it cannot tell.
type LaunchCheck func() bool

// DefaultLaunchHolder is DefaultLaunchResolver's check for a session that already carries its
// record: HoldsDefaultLaunch reports that rec, the record ResolveDefaultLaunch gave a session that
// names no model, is still what that session would start on, from what af holds alone (no probe, no
// network: it runs at every start under a restriction). false when it cannot tell, which is a
// refusal there.
type DefaultLaunchHolder interface {
	HoldsDefaultLaunch(m session.Meta, rec routes.Launch) bool
}

// LiveLaunchResolver is an optional capability of a CredentialResolver whose ResolveLaunch counts
// only a recent reading of its runtime (opencode: the account its shared serve reports).
// ResolveLiveLaunch answers for input to a session that is already running: what ResolveLaunch, or
// HoldsDefaultLaunch on rec for a session that names no model, would say on the last reading for as
// long as nothing says the credential changed since. A reading that grew old between two messages
// is no change, and must not refuse the second. Like them it never waits on the runtime. The zero
// Launch when it cannot tell.
type LiveLaunchResolver interface {
	ResolveLiveLaunch(m session.Meta, rec routes.Launch) routes.Launch
}

// OneRouteResolver marks a CredentialResolver whose launch with no selection runs on exactly the
// one route its current login mode or connection resolves to (ADR 0138 D11b: agy, copilot,
// cursor, kiro, muse and codex by their login mode, lcpp by its connection). Under a restriction
// such a create is judged on that route. A kind without it (claude, whose empty selection keeps
// the CLI's own rules; opencode, whose route follows the model) must name its route instead.
type OneRouteResolver interface {
	CredentialResolver
	ResolvesOneRoute()
}

// PerCallRouter marks a kind whose calls within one session may run on another route or another
// credential than the one it was launched on (opencode: the route follows the model's provider,
// and the model can be changed mid-session; lcpp: every call resolves its endpoint anew). The
// ledger never fills such a call's route or binding from the session's launch record.
type PerCallRouter interface {
	RoutesPerCall()
}

// ModelRouteLister is an optional capability of a PerCallRouter: the routes a launch on model can
// end up on when ResolveLaunch cannot prove which payer pays (a key beside a signed-in account, an
// account state not known, and so on). The list is every route the launch might run on, empty when the
// model's destination cannot be told. A restriction that forbids all of them can refuse the
// create as forbidden without knowing the payer; one that allows any of them still needs the
// route named.
type ModelRouteLister interface {
	ModelRoutes(model string) []string
}

// ExplicitRouteModels is an optional Agent capability: the explicit routes a model can run on
// by naming the route in the selection. Nil means the model has no explicit route.
// ResolveLaunch is empty for such a model, as it must be with no selection, so a policy filter of
// the launch menu would drop it; the menu keeps it when the policy allows the route it names.
type ExplicitRouteModels interface {
	ExplicitRoutes(model string) []string
}

// LaunchBinder is an optional capability of a CredentialResolver: the launch record's binding of
// an explicit selection, where the stored connection does not identify the credential instance
// (a subscription selection names no connection) or is not fit to travel (a plain key
// fingerprint, credbind). handled=false leaves the stored connection as the record's binding;
// handled=true makes the answer authoritative, so "" there is unproven, never the stored form.
type LaunchBinder interface {
	LaunchBinding(sel RouteSelection) (binding string, handled bool)
}

// RoutePlan is what ApplyRoute adds to a launch.
type RoutePlan struct {
	// Env is KEY=VALUE pairs for this session's process only (LaunchPlan.Env).
	Env []string
	// Unset names environment variables the launch removes from the process before the CLI
	// starts (`env -u`). A route that must not be overridden by something the Agent's own
	// environment or the tmux server carries lists them here: the credential of the OTHER route
	// is the case that matters.
	Unset []string
	// Settings are KEY=VALUE pairs, none of them secret, that the harness also pins in its own
	// settings layer, so a settings file edited while the session runs cannot change them. A
	// route whose variables the harness reads from its settings needs this beside Unset, which
	// pins names to empty.
	Settings []string
	// Args are extra program arguments.
	Args []string
	// Daemon names the shared runtime the session must run on when the route needs a daemon of
	// its own (a daemon reads its credentials once, at start). Empty: the harness's usual one.
	Daemon string
}

// TurnInfo is what ResolveRoute is told about one turn.
type TurnInfo struct {
	Model string
}

// ResolvedRoute is what a turn ran on. An empty Route means the harness cannot prove it.
type ResolvedRoute struct {
	Route      string
	Connection string
}

// RouteOfferer is an optional capability of a RouteAdapter: the routes offered for a new session
// now, a subset of Routes. A route can be declared (so a stored selection and the Control Plane's
// snapshot know it) while it is not yet offered, because it has not passed its live acceptance
// (ADR 0128 decision 14); the live kind catalog lists only the offered ones.
type RouteOfferer interface {
	OfferedRoutes() []string
}

// RouteWarmer is an optional capability of a RouteAdapter: a route whose model menu is slow to
// build prepares it ahead of the launch dialog. The live kind catalog calls it with the offered
// routes it lists for the member, after the credential policy and the member's switches, so
// nothing is prepared for a route they cannot choose. It must not block.
type RouteWarmer interface {
	WarmRoutes(listed []string)
}

// RouteChecker is the live half of the validation (ADR 0128 decision 12), an optional
// capability of a RouteAdapter. It runs after the wake, before anything starts, and again at a
// fork: what the static list cannot know. The model has already been resolved against the
// kind's live catalogue when it is called.
//
// An implementation refuses with a *RouteRefusal, in this order of concern:
//   - the model is not one this route serves (routes.CodeRouteModel);
//   - the caller may not USE the referenced connection (routes.CodeRouteForbidden). Permission
//     is use, not ownership: a member's private connection is usable by its owner only, a tenant
//     connection by the members the tenant allows, a deployment route by its own gates;
//   - the connection is gone, expired or not ready (routes.CodeRouteUnavailable).
//
// It must never fall back to another connection.
type RouteChecker interface {
	CheckRoute(ctx context.Context, sel RouteSelection, model string) *RouteRefusal
}

// RouteRefusal is a refused selection: an HTTP status, one of the routes.Code* values and a
// message the member can act on.
type RouteRefusal struct {
	Status  int
	Code    string
	Message string
}

// Error makes a refusal usable as the error ApplyRoute returns.
func (r *RouteRefusal) Error() string { return r.Message }

// RouteBinder is an optional capability of a RouteAdapter: it turns a selection that has just
// been accepted into the form that is STORED, binding it to the connection instance it was
// chosen on (ADR 0128 decision 3). A connection reference that names a slot ("the API key
// connection") would otherwise follow whatever is in the slot later, so replacing the key would
// move a stored session to another account's bill; a bound reference no longer matches the
// replacement and CheckRoute refuses it. The bound form must carry no secret.
type RouteBinder interface {
	BindRoute(sel RouteSelection) (RouteSelection, *RouteRefusal)
}

// RouteWatcher is an optional capability of a RouteAdapter: a check that an explicit selection
// STILL holds on a session that is running. A route's credential is fixed when the process
// starts, but the CLI re-reads its own settings while it runs, so something other than the
// route can take over afterwards; the Agent stops such a session rather than let it spend on
// another account. nil means the route still holds.
type RouteWatcher interface {
	RouteHeld(m session.Meta) *RouteRefusal
}

// LaunchGuard is an optional capability of an Agent: a refusal of launching m on the driver it
// names (m.Driver), judged before anything of a running session is stopped. An execution-method
// switch asks it for the target driver, so a launch the target would refuse leaves the session
// as it was. The launch itself still checks (a race).
type LaunchGuard interface {
	LaunchRefusal(m session.Meta) error
}

// RouteSwitcher is an optional capability of a RouteAdapter (ADR 0128 decision 10): the harness
// declares the metered route a session on a subscription route may be moved to when the
// subscription stops on a window. The caller has already established that there is limit
// evidence and that waiting clears it; this answers only the harness's half.
type RouteSwitcher interface {
	// SwitchTarget returns the selection to move the session to (the connection may be empty: it
	// is bound by RouteBinder once checked), or a refusal when the session's resolved route is
	// not a subscription the harness can prove. A session with no explicit selection is offered
	// only when the harness can show the subscription is what it runs on.
	SwitchTarget(m session.Meta) (RouteSelection, *RouteRefusal)
}

// RouteDriverChecker is an optional capability of a RouteAdapter: whether a route may run under an
// execution method. A route whose isolation holds only for the harness's own process in a pane
// (decision 5: a shared daemon carries one credential and sits in no session's process tree)
// refuses the other methods. Asked at create, fork, recreate, move, every start and an
// execution-method switch, with the method the session will run under.
type RouteDriverChecker interface {
	CheckRouteDriver(route, driver string) *RouteRefusal
}

// RouteModelOwner is an optional capability of a RouteAdapter: the route, not the kind's live
// catalogue, decides which models a session on it may name. A create with such a selection skips
// the catalogue lookup and leaves the model to the adapter's CheckRoute.
type RouteModelOwner interface {
	RouteOwnsModels(route string) bool
}
