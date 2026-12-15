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

// wholeCatalog is a live catalog that can be vouched for as whole and current.
type wholeCatalog struct {
	// read gives the catalog now; ok false is "cannot tell". retired is liveCatalog's, of the same
	// read, or nil.
	read func(context.Context) (choices []agents.ModelChoice, retired func(id string) bool, ok bool)
	// cached is what a create made now would read instead of read's answer: the create's catalogs
	// are cached for a minute. held is false when it would read again, known false when that cannot
	// be told without waiting.
	cached func() (choices []agents.ModelChoice, held, known bool)
}

// wholeCatalogs is keyed by exact normalized kind. Every row has one in liveCatalogs too. Without
// a row: copilot, whose list is scraped from the part of a terminal picker that was drawn; lcpp,
// whose server may have loaded another model by the time a queue runs; and the kinds whose create
// takes any model.
var wholeCatalogs = map[string]wholeCatalog{
	session.KindCodex: {
		read: func(ctx context.Context) ([]agents.ModelChoice, func(string) bool, bool) {
			snap, ok := codexFreshCatalogFn(ctx)
			return snap.List, nil, ok
		},
		cached: func() ([]agents.ModelChoice, bool, bool) { return codexHeldModelsFn() },
	},
	session.KindOpencode: {
		read: func(ctx context.Context) ([]agents.ModelChoice, func(string) bool, bool) {
			cat, ok := opencodeWholeModelsFn(ctx)
			return modelIDChoices(cat.IDs), func(id string) bool { return cat.Retired[id] }, ok
		},
		cached: func() ([]agents.ModelChoice, bool, bool) {
			ids, held, known := opencodeHeldModelsFn()
			return modelIDChoices(ids), held, known
		},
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
	choices, retired, ok := whole.read(ctx)
	if !ok {
		return modelCheckWire{}
	}
	choices = FilterVisibleModels(kind, choices)
	_, err := resolveLiveModel(model, choices)
	if err == nil {
		return modelCheckWire{}
	}
	// A create made now may still take the model from the list it holds (a short name that a newer
	// list made ambiguous, any model while that list is empty): what it would accept is not refused
	// here.
	cached, held, known := whole.cached()
	if !known {
		return modelCheckWire{}
	}
	if held {
		if _, herr := resolveLiveModel(model, FilterVisibleModels(kind, cached)); herr == nil {
			return modelCheckWire{}
		}
	}
	return modelCheckWire{Refused: true, Code: "bad_model", Message: refusalText(model, choices, err, retired)}
}
