package pi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

const executable = "/usr/local/lib/agent-fleet/pi/node_modules/.bin/pi"
const geminiModel = modelfallback.PiGeminiAPI

type apiModelRoute struct {
	route memberAPIRoute
	model string
	label string
}

var apiModelRoutes = []apiModelRoute{
	{geminiAPI, geminiModel, "Gemini 4 Hydrogen"},
	{openAIAPI, modelfallback.PiOpenAIAPI, "GPT-6 Luna"},
}

func apiModelRouteFor(route string) (apiModelRoute, bool) {
	for _, p := range apiModelRoutes {
		if string(p.route) == route {
			return p, true
		}
	}
	return apiModelRoute{}, false
}

type agentImpl struct{}

func New() agents.Agent { return agentImpl{} }

func (agentImpl) Kind() string { return session.KindPi }
func (agentImpl) Caps() agents.Caps {
	return agents.Caps{ManagedOnly: true, CanTranscript: true, MCPClient: agents.TriNo}
}

func (agentImpl) BuildLaunch(session.Meta, agents.LaunchOpts) (agents.LaunchPlan, error) {
	return agents.LaunchPlan{}, errors.New("Pi requires a Managed session")
}

func (agentImpl) WireLive(m session.Meta, alive bool) agents.LiveInfo {
	li := agents.LiveInfo{Resumable: session.DirExists(m.CWD())}
	if alive {
		sid := session.UUID(m.Dir, m.Name)
		li.State = status.EffectiveModal(sid, status.LiveState(sid))
		if live := (agentImpl{}).LiveState(m); live != "" {
			li.State = live
		}
	}
	return li
}

func (agentImpl) LiveState(m session.Meta) string {
	if h, ok := lifecycle.Get(m.Name); ok {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.activeApprovalLocked() != nil {
			return "permission"
		}
	}
	return ""
}

func (agentImpl) ClearResume(sid string) {
	if dir, ok := slotDir(sid); ok {
		_ = os.Remove(filepath.Join(dir, "conversation.json"))
	}
}

func (agentImpl) PurgeSlot(m session.Meta, trashed []session.Meta) {
	store := openStore(m)
	for _, other := range trashed {
		if openStore(other) == store {
			return
		}
	}
	_ = os.RemoveAll(store.dir)
}

func (agentImpl) Transcript(m session.Meta) (agents.TranscriptData, bool) {
	recorded := ""
	if h, ok := lifecycle.Get(m.Name); ok {
		recorded = h.recordedInput(openStore(m))
	}
	t, err := readSessionHistory(m, false)
	t.DurableQueue = true
	if h, ok := lifecycle.Get(m.Name); ok {
		h.mu.Lock()
		if inter := h.activeApprovalLocked(); inter != nil {
			t.PendingApproval, t.PendingApprovalID = inter.Approval, inter.ID
		}
		t.QueuedItems, t.Discards = h.queueItemsLocked(recorded), h.q.Discards()
		h.mu.Unlock()
	} else {
		t.QueuedItems = agents.DurableQueueItems(m.Name)
	}
	for _, item := range t.QueuedItems {
		t.Queued = append(t.Queued, item.Text)
	}
	return t, err == nil || errors.Is(err, os.ErrNotExist) || len(t.Turns) > 0
}

func (agentImpl) UsageTurns(m session.Meta) []transcript.Turn {
	t, _ := (agentImpl{}).SettleUsage(m)
	return t
}

func (agentImpl) SettleUsage(m session.Meta) ([]transcript.Turn, bool) {
	t, err := readSessionHistory(m, true)
	return t.Turns, err == nil || errors.Is(err, os.ErrNotExist)
}

func (a agentImpl) UsageSource(m session.Meta) (agents.UsageSource, bool) {
	return agents.UsageSource{Turns: func() ([]transcript.Turn, bool) { return a.SettleUsage(m) }}, true
}

func (agentImpl) UsageMeasured() string { return usagex.MeasuredExact }
func (agentImpl) NoHeadlessChat()       {}

func (agentImpl) MigratesPositionalUsage() {}

// MoveTarget refuses a handoff while the Managed runtime disables file tools.
func (agentImpl) MoveTarget() agents.MoveTargetState { return agents.MoveTargetCannotRead }

func (agentImpl) Routes() []string {
	ids := []string{routes.RouteChatGPTSubscription}
	for _, p := range apiModelRoutes {
		ids = append(ids, string(p.route))
	}
	return ids
}

func (agentImpl) RequiresExplicitRoute() {}

func (agentImpl) RouteOwnsModels(route string) bool {
	_, ok := apiModelRouteFor(route)
	return ok || route == routes.RouteChatGPTSubscription
}

func (a agentImpl) SupportsModelScope(selection agents.RouteSelection) bool {
	if selection.Connection != "" {
		return selection.Route == routes.RouteChatGPTSubscription
	}
	return a.RouteOwnsModels(selection.Route)
}

func (agentImpl) ExplicitRoutes(model string) []string {
	var explicit []string
	if piOpenAIModelID.MatchString(model) {
		explicit = append(explicit, routes.RouteChatGPTSubscription)
	}
	for _, p := range apiModelRoutes {
		if p.model == model {
			explicit = append(explicit, string(p.route))
		}
	}
	return explicit
}

func (agentImpl) ListModels(query agents.ModelQuery) agents.ModelListing {
	ctx := query.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	list := agents.ModelListing{Enumerated: -1}
	policy, hides := routepolicy.Hiding()
	if query.Selection != nil && query.Selection.Route == routes.RouteChatGPTSubscription {
		list.Route = query.Selection.Route
		login, ref := checkChatGPTRoute(ctx, *query.Selection, "")
		if ref != nil {
			if ref.Status == http.StatusServiceUnavailable {
				list.CatalogRefusal = ref
			}
			return list
		}
		models, err := chatGPTModelChoices(ctx, login)
		if err != nil {
			list.CatalogRefusal = &agents.RouteRefusal{
				Status: http.StatusServiceUnavailable, Code: "model_catalog_unavailable",
				Message: "The selected model catalog is temporarily unavailable",
			}
			if errors.Is(err, errChatGPTCatalogSaveUnconfirmed) {
				list.CatalogRefusal = &agents.RouteRefusal{
					Status: http.StatusConflict, Code: "model_catalog_reconnect_required",
					Message: "Pi could not confirm the ChatGPT credential update. Reconnect ChatGPT in Settings to list models.",
				}
			}
			return list
		}
		list.Models, list.Connection = models, login.bound.Connection
		return list
	}
	for _, p := range apiModelRoutes {
		if (!hides || policy.Allows(string(p.route))) && (query.Selection == nil || query.Selection.Route == string(p.route)) {
			provider, _ := p.route.provider()
			list.Models = append(list.Models, agents.ModelChoice{ID: p.model, Label: p.label, Provider: provider})
		}
	}
	if query.Selection == nil {
		if hides && !policy.Allows(routes.RouteChatGPTSubscription) {
			return list
		}
		sel := agents.RouteSelection{Route: routes.RouteChatGPTSubscription}
		if login, ref := checkChatGPTRoute(ctx, sel, ""); ref == nil {
			if models, err := chatGPTModelChoices(ctx, login); err == nil {
				for _, model := range models {
					if !slices.ContainsFunc(list.Models, func(existing agents.ModelChoice) bool { return existing.ID == model.ID }) {
						list.Models = append(list.Models, model)
					}
				}
			}
		}
	}
	return list
}

func (a agentImpl) UsableRoutes() []string {
	if _, err := os.Stat(executable); err != nil {
		return nil
	}
	return a.usableCredentialRoutes()
}

func (a agentImpl) usableCredentialRoutes() []string {
	offered := a.Routes()
	if policy, hides := routepolicy.Hiding(); hides {
		offered = policy.Filter(offered)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var subscription <-chan bool
	if slices.Contains(offered, routes.RouteChatGPTSubscription) {
		// A cold registration read and the API key store can each use the
		// probe budget without delaying the start of the other check.
		ready := make(chan bool, 1)
		subscription = ready
		go func() {
			_, ref := checkChatGPTRoute(ctx, agents.RouteSelection{Route: routes.RouteChatGPTSubscription}, "")
			ready <- ref == nil
		}()
		offered = slices.DeleteFunc(offered, func(route string) bool { return route == routes.RouteChatGPTSubscription })
	}
	var usable []string
	if len(offered) > 0 {
		if data, err := secrets.LoadContext(ctx); err == nil {
			for _, route := range offered {
				p, _ := apiModelRouteFor(route)
				key, err := p.keyFromStore(data, agents.RouteSelection{Route: route})
				if err == nil && key.checkModel(p.model) == nil {
					usable = append(usable, route)
				}
			}
		}
	}
	if subscription != nil && <-subscription {
		usable = append([]string{routes.RouteChatGPTSubscription}, usable...)
	}
	return usable
}

func (a agentImpl) ConnectionStatus(in agents.StatusInputs) map[string]any {
	_, err := os.Stat(executable)
	offered := a.Routes()
	if policy, hides := routepolicy.Hiding(); hides {
		offered = policy.Filter(offered)
	}
	supported := err == nil && len(offered) > 0
	connected := false
	if supported && slices.Contains(offered, routes.RouteChatGPTSubscription) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, ref := checkChatGPTRoute(ctx, agents.RouteSelection{Route: routes.RouteChatGPTSubscription}, "")
		cancel()
		connected = ref == nil
	}
	if supported && !connected && in.Secrets != nil {
		for _, route := range offered {
			p, ok := apiModelRouteFor(route)
			if !ok {
				continue
			}
			if key, err := p.keyFromStore(in.Secrets, agents.RouteSelection{Route: route}); err == nil && key.checkModel(p.model) == nil {
				connected = true
				break
			}
		}
	}
	return map[string]any{"supported": supported, "connected": connected}
}

// Pi requires an explicit selection. ResolveLaunch therefore has no implicit route to report.
func (agentImpl) ResolveLaunch(session.Meta) routes.Launch { return routes.Launch{} }

func selectedKey(ctx context.Context, sel agents.RouteSelection) (memberAPIKey, error) {
	p, ok := apiModelRouteFor(sel.Route)
	if !ok {
		return memberAPIKey{}, &agents.RouteRefusal{
			Status: http.StatusBadRequest, Code: routes.CodePolicyRequired, Message: "Select an API route for Pi",
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	stored, err := secrets.LoadContext(ctx)
	if err != nil {
		return memberAPIKey{}, errors.New("Pi could not read the selected API connection")
	}
	return p.keyFromStore(stored, sel)
}

func (p apiModelRoute) keyFromStore(stored *secrets.Data, sel agents.RouteSelection) (memberAPIKey, error) {
	_, variable := p.route.provider()
	key := strings.TrimSpace(stored.Opencode[variable])
	if key == "" {
		return memberAPIKey{}, &agents.RouteRefusal{
			Status: http.StatusConflict, Code: routes.CodeRouteUnavailable,
			Message: "Add the selected provider's API key in Settings → Connections",
		}
	}
	return memberAPIKey{Route: p.route, Key: key, BoundConnection: sel.Connection}, nil
}

func checkedKey(ctx context.Context, sel agents.RouteSelection, model string) (memberAPIKey, agents.RouteSelection, *agents.RouteRefusal) {
	key, err := selectedKey(ctx, sel)
	if err != nil {
		var refusal *agents.RouteRefusal
		if !errors.As(err, &refusal) {
			refusal = &agents.RouteRefusal{Status: http.StatusConflict, Code: routes.CodeRouteUnavailable, Message: err.Error()}
		}
		return memberAPIKey{}, sel, refusal
	}
	p, _ := apiModelRouteFor(sel.Route)
	if model != p.model {
		return memberAPIKey{}, sel, &agents.RouteRefusal{
			Status: http.StatusBadRequest, Code: routes.CodeRouteModel, Message: "Select " + p.label + " for this Pi route",
		}
	}
	bound, err := key.bind(model, false)
	if err != nil {
		return memberAPIKey{}, sel, &agents.RouteRefusal{
			Status: http.StatusConflict, Code: routes.CodeRouteUnavailable, Message: err.Error(),
		}
	}
	return key, bound, nil
}

func (agentImpl) CheckRoute(ctx context.Context, sel agents.RouteSelection, model string) *agents.RouteRefusal {
	var ref *agents.RouteRefusal
	if sel.Route == routes.RouteChatGPTSubscription {
		login, denial := checkChatGPTRoute(ctx, sel, model)
		if denial != nil {
			return denial
		}
		if !piOpenAIModelID.MatchString(model) {
			return &agents.RouteRefusal{Status: http.StatusBadRequest, Code: routes.CodeRouteModel, Message: "Select an OpenAI model on the Pi ChatGPT route"}
		}
		models, err := chatGPTModelChoices(ctx, login)
		if err != nil {
			return &agents.RouteRefusal{Status: http.StatusServiceUnavailable, Code: routes.CodeRouteUnavailable, Message: "Pi could not confirm this ChatGPT account's model catalog"}
		}
		if !slices.ContainsFunc(models, func(choice agents.ModelChoice) bool { return choice.ID == model }) {
			return &agents.RouteRefusal{Status: http.StatusBadRequest, Code: routes.CodeRouteModel, Message: "The selected model is unavailable on this Pi ChatGPT registration"}
		}
	} else {
		_, _, ref = checkedKey(ctx, sel, model)
	}
	if ref != nil {
		return ref
	}
	if _, err := os.Stat(executable); err != nil {
		return &agents.RouteRefusal{
			Status: http.StatusConflict, Code: routes.CodeRouteUnavailable,
			Message: "Pi is not installed in this workspace image",
		}
	}
	return nil
}

func (agentImpl) BindRoute(sel agents.RouteSelection) (agents.RouteSelection, *agents.RouteRefusal) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if sel.Route == routes.RouteChatGPTSubscription {
		login, ref := checkChatGPTRoute(ctx, sel, "")
		return login.bound, ref
	}
	p, _ := apiModelRouteFor(sel.Route)
	_, bound, refusal := checkedKey(ctx, sel, p.model)
	return bound, refusal
}

func (a agentImpl) BindModelRoute(ctx context.Context, sel agents.RouteSelection, model string) (agents.RouteSelection, *agents.RouteRefusal) {
	if sel.Route != routes.RouteChatGPTSubscription {
		return a.BindRoute(sel)
	}
	login, ref := checkChatGPTRoute(ctx, sel, model)
	if ref != nil {
		return agents.RouteSelection{}, ref
	}
	return login.bound, a.CheckRoute(ctx, login.bound, model)
}

func (agentImpl) ApplyRoute(m session.Meta, sel agents.RouteSelection) (agents.RoutePlan, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if ref := (agentImpl{}).CheckRoute(ctx, sel, m.Model); ref != nil {
		return agents.RoutePlan{}, ref
	}
	// The runtime passes the key directly to its own child.
	return agents.RoutePlan{}, nil
}

func (agentImpl) ResolveRoute(session.Meta, agents.TurnInfo) agents.ResolvedRoute {
	// UsageTurns reads the immutable route captured when the native child launched.
	return agents.ResolvedRoute{}
}

func (agentImpl) RouteHeld(m session.Meta) *agents.RouteRefusal {
	if m.Route == nil {
		return nil
	}
	if m.Route.Route == routes.RouteChatGPTSubscription {
		startChatGPTRead()
		chatGPTCurrent.RLock()
		defer chatGPTCurrent.RUnlock()
		if chatGPTCurrent.root != loginRoot() || chatGPTUnconfirmedLocked() {
			return nil // A cold or staged state has no confirmed revocation to report.
		}
		_, ref := checkChatGPTRouteLocked(*m.Route, m.Model)
		return ref
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return (agentImpl{}).CheckRoute(ctx, *m.Route, m.Model)
}
