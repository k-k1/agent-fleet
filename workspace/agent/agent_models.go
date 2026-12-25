package main

import (
	"context"
	"encoding/json"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"net/http"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

// handleAgentModels (GET /agents/{kind}/models) returns the launch-time model
// choices per kind:
//   - claude: fixed tier aliases (claude.Models) — no live catalog exists; launch
//     takes `--model <alias>` and the alias tracks its tier's newest model. The
//     Console picker keeps its own copy (settings.ts CLAUDE_MODELS); this serves
//     the MCP list_models so assistants resolve claude ids the same way as the
//     other kinds.
//   - codex: `codex debug models` — the /model picker's catalog, refreshed from
//     OpenAI's models endpoint with codex's own subscription auth (id + display name)
//   - opencode: `opencode models` — reflects the user's connected providers (ids only)
//   - agy: `agy models` — display names, accepted verbatim by `agy --model`
//
// An empty list is a valid answer (CLI absent / offline) — the Console picker then
// offers only the default entry.
//
// The order is whatever the upstream of each kind recommends, passed through as is
// (codex's priority order; the enumeration order of cursor / kiro / copilot / agy means
// "newest first, grouped by family"). Only opencode is normalized in the package itself
// (catalog.go), because it has two fetch paths and no single upstream order. The policy
// is explained in agents/modelsort.go.
// emptyReason names the step that emptied the menu, "" when there is one to show.
//
// Three causes render identically in the picker ("only the default model is available —
// check the connection and the plan"), and telling them apart took reading the Agent's log,
// which a member cannot do. The answer is the OUTERMOST step that was already empty, because
// that is the one to act on: nothing hid the models if there were none to begin with.
//
//	catalog_empty — the CLI/daemon answered with nothing. Not always a fault: an account with
//	                no plan, a kind whose enumeration is legitimately empty (Copilot Free
//	                offers Auto alone), a provider that cannot be reached, and an enumeration
//	                killed by its own timeout all land here. It is still worth saying,
//	                because it rules the other two out.
//	route         — opencode only: the catalog had ids and the selected billing route dropped
//	                every one (off, or own with no provider of the user's own).
//	hidden        — what survived is excluded in settings (hiddenModels).
//
// enumerated is -1 for the kinds that do no shaping of their own, so for them the first case
// reads "the kind itself offered nothing".
func emptyReason(enumerated, offered, final int) string {
	if final > 0 {
		return "" // a reason for a menu that works is noise
	}
	switch {
	case enumerated == 0 || (enumerated < 0 && offered == 0):
		return "catalog_empty"
	case offered == 0:
		return "route"
	default:
		return "hidden"
	}
}

// lcppModels reads the chat-role engine's own declared models straight off the catalog
// (engines.go's engineCatalogRows) — the same "llm" catalog key lcpp/driver.go's runTurn
// always resolves a token against. A deployment with no engines, or none of them
// chat-capable, returns nil (the caller's "empty is a valid answer" path).
//
// A member's own connection (docs/log/107) is checked FIRST: when set, the launch menu is
// built from THAT connection's GET {base}/v1/models, never the deployment's catalogue. This
// must never block the launch menu — lcppMemberFetchModelsCached's own client carries a 3s
// timeout, and a box that does not answer in time returns nil here exactly like "no models",
// not an error (the opencode 10s-timeout lesson, docs/log/54).
func lcppModels(ctx context.Context) []agents.ModelChoice {
	if conn, ok := harnessMemberConn(); ok {
		models := lcppMemberFetchModelsCached(ctx, conn)
		list := make([]agents.ModelChoice, 0, len(models))
		for _, m := range models {
			list = append(list, agents.ModelChoice{ID: m.ID, Label: m.ID})
		}
		return list
	}
	for _, e := range engineCatalogRows(ctx) {
		if e.Key != "llm" || e.api() != engineAPIChat {
			continue
		}
		labels := engineModelLabels(e)
		list := make([]agents.ModelChoice, 0, len(e.Models))
		for _, id := range e.Models {
			mc := agents.ModelChoice{ID: id, Label: id}
			if l, ok := labels[id]; ok {
				mc.Label = l
			}
			list = append(list, mc)
		}
		return list
	}
	return nil
}

func handleAgentModels(w http.ResponseWriter, r *http.Request) {
	// The Console asks with its CURRENT settings (?hidden=… and, for opencode, ?catalog=…),
	// which its debounced save may not have delivered here yet; the answer is computed for them,
	// so it is exactly the answer for what that screen shows (#972 review, rounds 3–5). Without
	// them — MCP list_models, an older Console — the saved ui-prefs apply, as before.
	hiddenRaw, hiddenGiven := requestHiddenModels(r)
	// claude's registered models travel the same way (?custom=): right after a member registers
	// one, the fail-safe and the "fall back to a registered model" recommendation must count it.
	// Either setting given makes the whole answer explicit, the other read from ui-prefs.
	claudeCustom, customGiven := requestClaudeCustomModels(r)
	if !customGiven {
		claudeCustom = uiprefs.ClaudeCustomModels()
	}
	if customGiven && !hiddenGiven {
		hiddenRaw, hiddenGiven = sessionx.HiddenModelsRaw(r.PathValue("kind")), true
	}
	catalogPref := uiprefs.OpencodeCatalog()
	if r.URL.Query().Has("catalog") {
		catalogPref = opencode.CatalogPref(r.URL.Query().Get("catalog"))
	}
	// The kind's own menu (agents.ModelLister), by exact registry key: a kind without the
	// capability, or a spelling that is no kind, has no catalog.
	a, _ := sessionx.RegisteredAgent(r.PathValue("kind"))
	lister, ok := a.(agents.ModelLister)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "unknown_kind", "no model catalog for this kind")
		return
	}
	routeScope := agents.RouteSelection{
		Route:      strings.TrimSpace(r.URL.Query().Get("route")),
		Connection: strings.TrimSpace(r.URL.Query().Get("connection")),
	}
	var selection *agents.RouteSelection
	if routeScope.Route != "" || routeScope.Connection != "" {
		if scoped, ok := lister.(agents.ScopedModelLister); !ok || !scoped.SupportsModelScope(routeScope) {
			httpx.WriteErr(w, http.StatusBadRequest, "model_route_scope_unsupported", "This catalog does not support the requested route or connection scope")
			return
		}
		selection = &routeScope
	}
	writeEmpty := func(reason string) {
		empty := map[string]any{"models": []agents.ModelChoice{}, "reason": reason}
		if selection != nil {
			empty["route"] = selection.Route
		}
		httpx.WriteJSON(w, http.StatusOK, empty)
	}
	// A harness the credential policy forbids altogether offers nothing, and its CLI is not asked
	// (ADR 0138 D10a).
	hide, hiding := routepolicy.Hiding()
	if hiding && (hide.HidesKind(kindRoutesOf(r.PathValue("kind"))) || (selection != nil && !hide.Allows(selection.Route))) {
		writeEmpty("route_policy")
		return
	}
	// One the member switched off is hidden the same way (the member layer, ADR 0138 D16), so a
	// switched-off kind's models are not offered anywhere a picker asks.
	if sessionx.KindSwitchedOff(r.PathValue("kind")) {
		writeEmpty("switched_off")
		return
	}
	if hiding && selection == nil {
		// policyVisibleModels drops every model whose payer cannot be told, and after a Workspace
		// start nothing has read that yet.
		sessionx.PrepareModelMenu(r.PathValue("kind"))
	}
	ml := lister.ListModels(agents.ModelQuery{Ctx: r.Context(), CustomModels: claudeCustom, CatalogPref: catalogPref, Selection: selection})
	if selection != nil && ml.CatalogRefusal != nil {
		ref := ml.CatalogRefusal
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	// enumerated is what the CLI/daemon answered before the kind's own shaping (opencode's
	// billing route), -1 for a kind that does none; route is the route the menu was actually
	// shaped by, "" for every other kind.
	list, enumerated, route := ml.Models, ml.Enumerated, ml.Route
	if selection != nil {
		route = selection.Route
	}
	// How many the kind itself offered, before this handler narrows it. An empty menu has
	// several causes that look identical on screen, and the Console has never been able to
	// tell them apart ("only the default model is available — check the connection and the
	// plan" is a guess it prints for all of them). Counting the two narrowing steps is
	// enough to name which one emptied it; see `reason` below.
	offered := len(list)
	// What the live catalog listed, for telling a recommendation it supplied from one that is a
	// built-in fallback (recommendedFromFallback below). Ids the kind's shaping left out count
	// too (ml.Listed): opencode's billing route narrows the menu, not what the account can run.
	listed := make(map[string]bool, len(list)+len(ml.Listed))
	for _, m := range list {
		listed[m.ID] = true
	}
	for _, id := range ml.Listed {
		listed[id] = true
	}
	// Drop the models the user hides (ui-prefs hiddenModels) last. This is where the
	// Console picker and the MCP list_models meet, so one place covers both (the same
	// shape as opencodeCatalog). An explicitly named hidden model is refused separately
	// by the guard in handleCreateSession.
	if hiddenGiven {
		list = sessionx.FilterVisibleModelsIn(sessionx.EffectiveHiddenWith(r.PathValue("kind"), hiddenRaw, claudeCustom), list)
	} else {
		list = sessionx.FilterVisibleModels(r.PathValue("kind"), list)
	}
	// What the credential policy forbids is not offered (ADR 0138 D10a), after the member's own
	// hiding: an empty menu then says so (reason "route_policy").
	policyEmptied := false
	// Read again: the preparation above can take seconds, and a policy may have arrived meanwhile.
	if hide, hiding = routepolicy.Hiding(); hiding {
		before := len(list)
		list = policyVisibleModels(r.PathValue("kind"), hide, list)
		policyEmptied = before > 0 && len(list) == 0
	}
	if list == nil {
		list = []agents.ModelChoice{}
	}
	// Who made each model, for the picker's brand marks (model_provider.go). Filled here
	// rather than in each kind's package: the answer comes from one catalog and one table, and
	// a kind's own list carries billing routes, not makers. Best-effort — an id that cannot be
	// placed keeps Provider empty and simply gets no mark.
	list = withModelDetail(r.PathValue("kind"), list, r.URL.Query().Get("info") == "1")
	out := map[string]any{"models": list}
	// What "recommended" resolves to on this kind, per tier (Issue #972) — the Agent's own
	// answer, so the Console's "推奨（現在: X）" names the model that actually runs instead of
	// re-deriving it. Only the kinds the assistant and AI assist can run; the rest have no
	// "recommended" choice to explain.
	if _, ok := chatx.ChatProviders[r.PathValue("kind")]; ok {
		var rec chatx.RecommendedSet
		if hiddenGiven {
			rec = chatx.RecommendedModelsWithHidden(r.PathValue("kind"), hiddenRaw, claudeCustom)
		} else {
			rec = chatx.RecommendedModels(r.PathValue("kind"))
		}
		out["recommended"] = rec
		if tiers := recommendedFromFallback(rec, listed); len(tiers) > 0 {
			out["recommendedFromFallback"] = tiers
		}
	}
	if route != "" {
		out["route"] = route
	}
	if ml.Connection != "" {
		out["connection"] = ml.Connection
	}
	if reason := emptyReason(enumerated, offered, len(list)); reason != "" {
		out["reason"] = reason
	}
	if policyEmptied {
		out["reason"] = "route_policy"
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// policyVisibleModels narrows a menu to models whose implicit or explicit route
// can be used under the credential policy (ADR 0138 D10a and D11).
func policyVisibleModels(kind string, p routepolicy.Policy, list []agents.ModelChoice) []agents.ModelChoice {
	if p.HidesKind(kindRoutesOf(kind)) {
		return nil
	}
	a, _ := sessionx.RegisteredAgent(kind)
	cr, resolves := a.(agents.CredentialResolver)
	_, perCall := a.(agents.PerCallRouter)
	_, oneRoute := a.(agents.OneRouteResolver)
	explicit, _ := a.(agents.ExplicitRouteModels)
	resolveByModel := resolves && perCall && !oneRoute
	if !resolveByModel && explicit == nil {
		return list
	}
	var out []agents.ModelChoice
	for _, m := range list {
		route := ""
		if resolveByModel {
			route = cr.ResolveLaunch(session.Meta{Kind: kind, Model: m.ID}).Route
		}
		allowed := route != "" && p.Allows(route)
		if route == "" && explicit != nil {
			allowed = slices.ContainsFunc(explicit.ExplicitRoutes(m.ID), p.Allows)
		}
		if allowed {
			out = append(out, m)
		}
	}
	return out
}

// recommendedFromFallback names the tiers of rec that are a pinned fallback
// (internal/modelfallback) the live catalog did not list — typically codex's chat default when
// its catalog cannot be read. Said in the answer so a caller of list_models knows that id was
// not confirmed by the account, rather than finding out when the launch fails. Additive: the
// key is absent when every tier came from the catalog (or names no model).
func recommendedFromFallback(rec chatx.RecommendedSet, listed map[string]bool) []string {
	var tiers []string
	for _, t := range []struct{ name, id string }{{"chat", rec.Chat}, {"prose", rec.Prose}, {"short", rec.Short}} {
		if t.id != "" && !listed[t.id] && modelfallback.Is(t.id) {
			tiers = append(tiers, t.name)
		}
	}
	return tiers
}

// requestHiddenModels reads ?hidden= — the Console's hiddenModels[kind] as a JSON array of
// strings. ok=false when absent or malformed — not an array (`null` included: json.Unmarshal
// accepts it into a nil slice), or an element that is not a string — and the saved ui-prefs
// apply instead (#972 review, round 6). Blank strings are skipped, as the Console skips them.
func requestHiddenModels(r *http.Request) (raw []string, ok bool) {
	q := r.URL.Query()
	if !q.Has("hidden") {
		return nil, false
	}
	var vals []any
	if json.Unmarshal([]byte(q.Get("hidden")), &vals) != nil || vals == nil {
		return nil, false
	}
	raw = []string{}
	for _, v := range vals {
		s, isString := v.(string)
		if !isString {
			return nil, false
		}
		if strings.TrimSpace(s) != "" {
			raw = append(raw, s)
		}
	}
	return raw, true
}

// requestClaudeCustomModels reads ?custom= — the Console's claudeCustomModels as a JSON array,
// normalized by the same rule as the saved list. ok=false when absent or not a JSON array, and
// the saved ui-prefs apply instead.
func requestClaudeCustomModels(r *http.Request) (ids []string, ok bool) {
	q := r.URL.Query()
	if !q.Has("custom") {
		return nil, false
	}
	var vals []any
	if json.Unmarshal([]byte(q.Get("custom")), &vals) != nil || vals == nil {
		return nil, false
	}
	return uiprefs.NormalizeClaudeCustomModels(vals), true
}
