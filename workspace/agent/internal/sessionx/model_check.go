package sessionx

import (
	"context"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// modelCheckWire is GET /agents/{kind}/models/check: whether a create of kind with this model is
// known to be refused, with the create's own error code and message. Refused false means "would
// pass" or "cannot tell": a caller must not read it as a promise.
type modelCheckWire struct {
	Refused bool   `json:"refused"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// HandleModelCheck (GET /agents/{kind}/models/check?model=&route=) lets the Control Plane refuse a
// memo queue's model when it is saved instead of when the run is created.
func HandleModelCheck(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	httpx.WriteJSON(w, http.StatusOK, checkModelFits(r.Context(), r.PathValue("kind"), q.Get("model"), q.Get("route")))
}

// wholeCatalogs are the live catalogs that can be vouched for as whole and current, by exact
// normalized kind; ok false is "cannot tell". Every row has one in liveCatalogs too. Without a row:
// copilot, whose list is scraped from the part of a terminal picker that was drawn; lcpp, whose
// server may have loaded another model by the time a queue runs; and the kinds whose create takes
// any model.
var wholeCatalogs = map[string]func(context.Context) (choices []agents.ModelChoice, ok bool){
	session.KindCodex: func(ctx context.Context) ([]agents.ModelChoice, bool) {
		snap, ok := codexFreshCatalogFn(ctx)
		return snap.List, ok
	},
	session.KindOpencode: func(context.Context) ([]agents.ModelChoice, bool) {
		ids, ok := opencodeWholeModelsFn()
		choices := make([]agents.ModelChoice, 0, len(ids))
		for _, id := range ids {
			choices = append(choices, agents.ModelChoice{ID: id, Label: id})
		}
		return choices, ok
	},
}

// checkModelFits answers as createRun.checkModel would, but only from a catalog in wholeCatalogs:
// the create may refuse a model because its list was partial, and the sender tries again, while a
// refusal here drops what the caller was about to save.
func checkModelFits(ctx context.Context, kind, model, route string) modelCheckWire {
	kind, model = NormalizeKind(kind), strings.TrimSpace(model)
	if model == "" {
		return modelCheckWire{}
	}
	if ModelHidden(kind, model) {
		return modelCheckWire{Refused: true, Code: "model_hidden", Message: hiddenModelError(model)}
	}
	// A route that owns its models is not judged by the kind's catalog. The member's default route
	// counts even when no policy applies it now, since one may by the time the run is created.
	sel := defaultRouteOf(kind)
	if route = strings.TrimSpace(route); route != "" {
		sel = &routes.Selection{Route: route}
	}
	whole, ok := wholeCatalogs[kind]
	if !ok || routeOwnsModels(kind, sel) {
		return modelCheckWire{}
	}
	choices, ok := whole(ctx)
	if !ok {
		return modelCheckWire{}
	}
	choices = FilterVisibleModels(kind, choices)
	if _, err := resolveLiveModel(model, choices); err != nil {
		return modelCheckWire{Refused: true, Code: "bad_model", Message: liveCatalogs[kind].refusalText(model, choices, err)}
	}
	return modelCheckWire{}
}
