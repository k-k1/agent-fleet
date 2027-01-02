package main

import (
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// GET /agents/kinds — the kind catalog (#1077): one entry per registered kind, built from the
// registry and each kind's Caps so the CP and the Console can derive their kind lists instead
// of hand-keeping copies that drift. Presentation (colour, icon, wording) stays with them.
//
// The static part is also checked in as control-plane/internal/agentkinds/catalog.json,
// which the CP embeds because it validates tenant definitions with no Workspace to ask;
// TestKindCatalogSnapshot keeps that file equal to this answer.

// kindCatalogWire is the response envelope.
type kindCatalogWire struct {
	Kinds []kindEntryWire `json:"kinds"`
	// Access is what the member's launch screens may say about what is hidden (ADR 0138 D10a).
	// Live only.
	Access *memberAccessWire `json:"access,omitempty"`
}

// memberAccessWire is the member-facing summary behind the launch dialog's one line and the
// "hidden by your own settings" line. A member's screens never name a layer or list an item the
// policy hides (D10a), so nothing here says that one is hidden by the policy: the only kinds named
// are ones it allows (OffByOwnSettings).
type memberAccessWire struct {
	// NoRouteAvailable: no harness has a route the policy allows. The member is sent to an
	// administrator.
	NoRouteAvailable bool `json:"noRouteAvailable"`
	// AllOffByOwnSettings: the policy allows some harness, and the member's own switches have
	// turned every such harness off. The member is offered the reset, not sent to an
	// administrator.
	AllOffByOwnSettings bool `json:"allOffByOwnSettings"`
	// SomeOffByOwnSettings: the member's own switches hide at least one harness the policy
	// allows. A harness the policy forbids anyway never counts, so this cannot reveal one.
	SomeOffByOwnSettings bool `json:"someOffByOwnSettings"`
	// OffByOwnSettings are the harnesses SomeOffByOwnSettings counts, in the catalogue's order. The
	// settings keep a page for each, or the member could not switch it on again there. One the
	// policy forbids is never in it.
	OffByOwnSettings []string `json:"offByOwnSettings,omitempty"`
	// PolicyConfirmed: the held policy is confirmed and recorded (routepolicy Gate), so the kinds
	// and routes beside it are filtered by the policy in force. False while it cannot be: the
	// catalogue may then be unfiltered (no policy held yet) or filtered by a stale one, and a
	// member's settings pages list nothing from it (D10a, D12).
	PolicyConfirmed bool `json:"policyConfirmed"`
	// Restricted: a policy restricting routes is held, so a create with no route selection runs
	// on the member's saved default or is refused (sessionx applyDefaultRoute). The launch dialog
	// then offers no "Default" over a saved default it cannot use. Absent with no restriction.
	Restricted bool `json:"restricted,omitempty"`
	// AddableRoutes are the per-connection routes the policy does not allow on the connection
	// stored now (or with none stored) but would allow on a host it approves, for a harness the
	// member has not switched off, sorted. A member's credentials page offers their entry from it;
	// it names no host. Empty with no restriction.
	AddableRoutes []string `json:"addableRoutes,omitempty"`
}

// kindEntryWire is one kind. The tri-state fields carry "yes" / "no" / "unverified"
// (agents.Tri): a consumer must treat "unverified" as unknown, not as unsupported.
type kindEntryWire struct {
	Kind string `json:"kind"`
	// ManagedOnly: no Terminal (CLI) route at all (Caps.ManagedOnly).
	ManagedOnly bool `json:"managedOnly"`
	// ManagedDefault: the driver a caller that cannot drive a pane should ask for is
	// managed — ManagedOnly kinds included, since they have nothing else.
	ManagedDefault bool         `json:"managedDefault"`
	MCPClient      string       `json:"mcpClient"`
	Instructions   string       `json:"instructions"`
	Caps           kindCapsWire `json:"caps"`
	// InstructionDelivery is instrDeliveryOf's answer ("file" / "compose" / "config" /
	// "prompt"). Live only: opencode's depends on the installed major version, so the
	// checked-in snapshot leaves it out.
	InstructionDelivery string `json:"instructionDelivery,omitempty"`
	// Routes are the model routes the harness's RouteAdapter declares (ADR 0128), sorted. Live
	// only, like InstructionDelivery: the Control Plane's own copy is agentroutes/catalog.json,
	// so the kind snapshot does not carry them twice. The Console offers a route picker only for
	// a kind that lists some.
	Routes []string `json:"routes,omitempty"`
	// ProvidedRoutes are the provided routes among Routes, with their models and what is left of
	// the budget (ADR 0129 Q2). Live only.
	ProvidedRoutes []kindProvidedRouteWire `json:"providedRoutes,omitempty"`
	// FixedRoutes are the routes the kind runs on with no selection (agents.FixedRouter, ADR
	// 0138 D2), sorted. Live only, for the same reason as Routes.
	FixedRoutes []string `json:"fixedRoutes,omitempty"`
	// UsableRoutes are the routes, selectable or fixed, whose credential this Workspace holds now
	// (agents.CredentialResolver), sorted. Live only. Absent when the kind has no resolver or did
	// not answer within usableRoutesBudget (unknown, not "none"); an empty list is "none".
	UsableRoutes *[]string `json:"usableRoutes,omitempty"`
	// CoordinatorDrivers are the execution methods ("tui", "managed") under which a session of the
	// kind can be a project's coordinator (agents.Coordinating). Live only: the Console offers none
	// where the Agent could not start one.
	CoordinatorDrivers []string `json:"coordinatorDrivers,omitempty"`
	// CoordinatorOpens says that the Agent writes a coordinator's first prompt itself, so that the
	// Console asks for none. Absent from an Agent that refuses a launch without a task.
	CoordinatorOpens bool `json:"coordinatorOpens,omitempty"`
	// Chat says whether the kind's assistant chat backend is offered: true when it has one and the
	// policy allows one of the backend's routes. Absent for a kind with no chat backend. Live only.
	Chat *bool `json:"chat,omitempty"`
	// AssistantChat is false for a kind whose backend does not run assistant chats although Chat is
	// true (chatx.ChatOffered): the AI-assist one-shots still use it. Absent with Chat.
	AssistantChat *bool `json:"assistantChat,omitempty"`
	// InstructionsReason is instrUnsupportedOf's reason when Instructions is "no".
	InstructionsReason string `json:"instructionsReason,omitempty"`
}

// kindProvidedRouteWire is one provided route of a kind (agents.ProvidedAllowance). An exhausted
// entry is a route that is not in the kind's routes: it is listed only to say when it resets.
type kindProvidedRouteWire struct {
	Route          string   `json:"route"`
	Models         []string `json:"models"`
	RemainingMicro int64    `json:"remainingMicro"`
	Reset          string   `json:"reset"`
	// Reservations is each priced model's smallest one-call reservation.
	Reservations []kindModelMinimumWire `json:"reservations,omitempty"`
	Exhausted    bool                   `json:"exhausted,omitempty"`
}

type kindModelMinimumWire struct {
	Model    string `json:"model"`
	MinMicro int64  `json:"minMicro"`
}

// providedRoutesOf is the allowance of each provided route in routes, which the caller has
// already filtered by gate and policy.
func providedRoutesOf(routes []string) []kindProvidedRouteWire {
	var out []kindProvidedRouteWire
	for _, r := range routes {
		a, ok := agents.GatewayAllowance(r)
		if !ok {
			continue
		}
		models := a.Models
		if models == nil {
			models = []string{}
		}
		var mins []kindModelMinimumWire
		for _, m := range a.Minimums {
			mins = append(mins, kindModelMinimumWire{Model: m.Model, MinMicro: m.MinMicro})
		}
		out = append(out, kindProvidedRouteWire{Route: r, Models: models, RemainingMicro: a.RemainingMicro, Reset: a.Reset, Reservations: mins})
	}
	return out
}

// dropUsedUpFromUsable removes the used-up routes of e from its usable routes. Those were read
// before the offer, so the gateway's cached check may have turned over in between, and one answer
// must not call a route both usable and used up.
func dropUsedUpFromUsable(e *kindEntryWire) {
	for _, p := range e.ProvidedRoutes {
		if p.Exhausted && e.UsableRoutes != nil {
			u := slices.DeleteFunc(*e.UsableRoutes, func(r string) bool { return r == p.Route })
			e.UsableRoutes = &u
		}
	}
}

// usedUpRoutesOf is an entry for each of candidates that is used up and not already in offered.
func usedUpRoutesOf(candidates, offered []string) []kindProvidedRouteWire {
	var out []kindProvidedRouteWire
	for _, r := range candidates {
		if slices.Contains(offered, r) {
			continue
		}
		if reset, ok := agents.GatewayUsedUp(r); ok {
			out = append(out, kindProvidedRouteWire{Route: r, Models: []string{}, Reset: reset, Exhausted: true})
		}
	}
	return out
}

// kindCapsWire is the boolean half of agents.Caps that endpoints already gate on.
type kindCapsWire struct {
	CanFork          bool `json:"canFork"`
	CanForkAt        bool `json:"canForkAt"`
	CanTranscript    bool `json:"canTranscript"`
	UsesLabel        bool `json:"usesLabel"`
	PermissionChoice bool `json:"permissionChoice"`
}

// buildKindCatalog assembles the catalog. live=false is the snapshot form: only what is fixed
// at build time, so the checked-in copy does not depend on the machine that generated it.
func buildKindCatalog(live bool) kindCatalogWire {
	kinds := sessionx.RegisteredKinds()
	out := kindCatalogWire{Kinds: make([]kindEntryWire, 0, len(kinds))}
	var usable map[string][]string
	if live {
		usable = usableRoutesOf(kinds)
	}
	// The live catalog hides what the credential policy forbids (ADR 0138 D10a): a kind none of
	// whose routes is allowed is absent, and one with some allowed lists only those.
	// The member's own switches hide a kind the same way (the member layer, D7 layer 4).
	hide, hiding := routepolicy.Hiding()
	chatRoutes := chatx.ChatBackendRoutes()
	if live {
		a := memberAccessOf(kinds, hide, hiding, sessionx.KindSwitchedOff)
		a.PolicyConfirmed = routepolicy.Active().Gate() == nil
		a.Restricted = hiding
		if hiding {
			a.AddableRoutes = addableRoutesOf(kinds, hide, sessionx.KindSwitchedOff)
		}
		out.Access = &a
	}
	for _, k := range kinds {
		if live && (hiding && hide.HidesKind(listedRoutesOf(k)) || sessionx.KindSwitchedOff(k)) {
			continue
		}
		c := sessionx.AgentOf(k).Caps()
		e := kindEntryWire{
			Kind:           k,
			ManagedOnly:    c.ManagedOnly,
			ManagedDefault: sessionx.ManagedDefaultKind(k),
			MCPClient:      c.MCPClient.Wire(),
			Instructions:   instrSupport(k).Wire(),
			Caps: kindCapsWire{
				CanFork:          c.CanFork,
				CanForkAt:        c.CanForkAt,
				CanTranscript:    c.CanTranscript,
				UsesLabel:        c.UsesLabel,
				PermissionChoice: c.PermissionChoice,
			},
		}
		e.InstructionsReason = instrUnsupportedOf(k)
		if live {
			e.InstructionDelivery = instrDeliveryOf(k)
			e.CoordinatorDrivers = sessionx.CoordinatorDrivers(k)
			e.CoordinatorOpens = len(e.CoordinatorDrivers) > 0
			if ro, ok := sessionx.AgentOf(k).(agents.RouteOfferer); ok {
				e.Routes = slices.Sorted(slices.Values(ro.OfferedRoutes()))
			} else if ra, ok := sessionx.AgentOf(k).(agents.RouteAdapter); ok {
				e.Routes = slices.Sorted(slices.Values(ra.Routes()))
			}
			if f := agents.FixedRoutesOf(sessionx.AgentOf(k)); len(f) > 0 {
				e.FixedRoutes = slices.Sorted(slices.Values(f))
			}
			if u, ok := usable[k]; ok {
				u = slices.Sorted(slices.Values(u))
				if hiding {
					u = hide.Filter(u)
				}
				if u == nil {
					u = []string{}
				}
				e.UsableRoutes = &u
			}
			if hiding {
				e.Routes, e.FixedRoutes = hide.Filter(e.Routes), hide.Filter(e.FixedRoutes)
				// Listed only to say when a used-up route resets (listedRoutesOf): nothing here can
				// be launched, and that has to be said even when the probe missed its budget, since
				// an absent list reads as "unknown", which a caller may offer.
				if hide.HidesKind(kindRoutesOf(k)) {
					e.UsableRoutes = &[]string{}
				}
			}
			e.ProvidedRoutes = providedRoutesOf(e.Routes)
			if uo, ok := sessionx.AgentOf(k).(agents.UsedUpOfferer); ok {
				cands := uo.BudgetRoutes()
				if hiding {
					cands = hide.Filter(cands)
				}
				e.ProvidedRoutes = append(e.ProvidedRoutes, usedUpRoutesOf(cands, e.Routes)...)
				dropUsedUpFromUsable(&e)
			}
			// After the filtering: a hidden or switched-off route costs no preparation.
			if rw, ok := sessionx.AgentOf(k).(agents.RouteWarmer); ok {
				warmRoutes(k, rw, e.Routes)
			}
			if rs, ok := chatRoutes[k]; ok {
				offered := !hiding || !hide.HidesKind(rs)
				e.Chat = &offered
				assistant := offered && chatx.ChatOffered(k)
				e.AssistantChat = &assistant
			}
		}
		out.Kinds = append(out.Kinds, e)
	}
	return out
}

// memberAccessOf folds the policy and the member's switches into memberAccessWire, over the kinds
// that run on a model (a kind with no route, shell or ssm, is not a harness here).
func memberAccessOf(kinds []string, hide routepolicy.Policy, hiding bool, switchedOff func(string) bool) memberAccessWire {
	allowed := 0
	var off []string
	for _, k := range kinds {
		rs := listedRoutesOf(k)
		if len(rs) == 0 || hiding && hide.HidesKind(rs) {
			continue
		}
		allowed++
		if switchedOff(k) {
			off = append(off, k)
		}
	}
	return memberAccessWire{
		NoRouteAvailable:     allowed == 0,
		AllOffByOwnSettings:  allowed > 0 && len(off) == allowed,
		SomeOffByOwnSettings: len(off) > 0,
		OffByOwnSettings:     off,
	}
}

// addableRoutesOf is memberAccessWire.AddableRoutes over kinds.
func addableRoutesOf(kinds []string, hide routepolicy.Policy, switchedOff func(string) bool) []string {
	var out []string
	for _, k := range kinds {
		if switchedOff(k) {
			continue
		}
		for _, r := range kindRoutesOf(k) {
			if !hide.Allows(r) && hide.AddableOnEndpoint(r) && !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	slices.Sort(out)
	return out
}

// kindRoutesOf is every route kind may run on: the selectable routes it offers or declares and the
// fixed ones it resolves to with no selection. Empty for a kind that runs no model.
func kindRoutesOf(kind string) []string {
	a, ok := sessionx.RegisteredAgent(kind)
	if !ok {
		return nil
	}
	var out []string
	if ro, ok := a.(agents.RouteOfferer); ok {
		out = append(out, ro.OfferedRoutes()...)
	} else if ra, ok := a.(agents.RouteAdapter); ok {
		out = append(out, ra.Routes()...)
	}
	return append(out, agents.FixedRoutesOf(a)...)
}

// listedRoutesOf decides whether the kind catalog and its member summary hide a kind: kindRoutesOf
// plus a provided route that is only used up until its reset. Without it, whether the policy hides
// a kind would turn on the month's budget, and a member allowed only that route would lose the
// harness with no reason given. The model and connection listings keep kindRoutesOf: a row kept to
// say why launches nothing.
func listedRoutesOf(kind string) []string {
	out := kindRoutesOf(kind)
	a, ok := sessionx.RegisteredAgent(kind)
	if !ok {
		return out
	}
	if uo, ok := a.(agents.UsedUpOfferer); ok {
		for _, p := range usedUpRoutesOf(uo.BudgetRoutes(), out) {
			out = append(out, p.Route)
		}
	}
	return out
}

// warmRoutes is the call to agents.RouteWarmer; a seam so tests can see which routes the catalog
// asked a kind to prepare.
var warmRoutes = func(_ string, w agents.RouteWarmer, listed []string) { w.WarmRoutes(listed) }

// usableRoutesBudget bounds how long the catalog waits for the kinds' UsableRoutes. Some read a
// cached CLI probe that is cold right after the Agent starts (cursor, kiro: seconds); the catalog
// is on the Console's boot path, so a kind that misses the budget is reported as unknown rather
// than holding the answer up.
var usableRoutesBudget = 2 * time.Second

// kindProbes counts the UsableRoutes goroutines still running. The catalog stops waiting for them
// after usableRoutesBudget but cannot stop them, and a slow probe can write under HOME later
// (measured: under load it removed a test's temporary HOME from beneath it). Production never
// waits on it; tests drain it with awaitKindProbes before their temporary directories go.
var kindProbes sync.WaitGroup

// awaitKindProbes blocks until every probe the catalog started has returned, including the CLI
// status probes (agents.SWRProbe) that a kind's UsableRoutes starts and does not wait for.
func awaitKindProbes() {
	kindProbes.Wait()
	agents.AwaitProbes()
}

// usableRoutesOf asks every kind with an agents.CredentialResolver for its usable routes, in
// parallel, and returns the answers that arrived within usableRoutesBudget.
func usableRoutesOf(kinds []string) map[string][]string {
	type answer struct {
		kind   string
		routes []string
	}
	ch := make(chan answer, len(kinds))
	n := 0
	for _, k := range kinds {
		a, ok := sessionx.RegisteredAgent(k)
		if !ok {
			continue
		}
		cr, ok := a.(agents.CredentialResolver)
		if !ok {
			continue
		}
		n++
		kindProbes.Add(1)
		go func() {
			defer kindProbes.Done()
			ch <- answer{k, cr.UsableRoutes()}
		}()
	}
	out := map[string][]string{}
	timeout := time.After(usableRoutesBudget)
	for ; n > 0; n-- {
		select {
		case a := <-ch:
			out[a.kind] = a.routes
		case <-timeout:
			return out
		}
	}
	return out
}

// instrSupport answers from instrSupportedKinds and agents.InstructionsUnsupported. A kind on
// neither (shell, ssm, or one just added) is unverified rather than "no": nobody has said.
func instrSupport(kind string) agents.Tri {
	if slices.Contains(instrSupportedKinds, kind) {
		return agents.TriYes
	}
	if instrUnsupportedOf(kind) != "" {
		return agents.TriNo
	}
	return agents.TriUnverified
}

func handleAgentKinds(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, buildKindCatalog(true))
}
