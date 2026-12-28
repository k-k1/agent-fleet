package main

// engine_usage.go — what the Control Plane does beside the gateway's own bookkeeping
// (internal/enginegw/usage.go): telling the Workspaces that the catalogue moved, and reading back
// whose work the engines were doing.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// engineUsageClient is separate from the upstream one: this call must not sit behind a
// generation's worth of idle connections, and it has a real timeout because nothing is
// waiting on it.
//
// ⚠️ newAgentTransport, not a bare client. A Service Connect alias is not DNS — the ECS agent
// writes it into /etc/hosts once, at CP task start — so a workspace created after the CP came
// up does not resolve, and only agent_dial.go's Cloud Map fallback finds it. Measured on the
// live deployment: a plain client lost the row with
// `dial tcp: lookup af-ws-… on 10.20.0.2:53: no such host`, which is precisely the failure
// that file exists to prevent, and it is silent — a dropped usage row looks like no usage.
var engineUsageClient = newAgentClient(10*time.Second, newAgentTransport())

// --- telling the workspaces the catalogue moved (ADR 0072 decision 7) --------------

// engineCatalogPushConcurrency bounds the fan-out. A deployment can hold hundreds of
// workspaces and this is a background nicety — the Agent's own 10-minute TTL is what
// guarantees convergence — so it is deliberately slow and cheap rather than a burst of
// connections from the CP the moment an administrator presses a button.
const engineCatalogPushConcurrency = 8

// notifyEngineCatalogChanged tells every RUNNING workspace to re-read /internal/engine/catalog.
//
// The reverse direction already exists (PostUsage above) and this uses the same transport for
// the same reason: a Service Connect alias is written into /etc/hosts once, at CP task start,
// so a plain client cannot resolve a workspace created afterwards — newAgentTransport's Cloud
// Map fallback is what finds it, and getting this wrong is silent.
//
// Best-effort by construction. A workspace that is stopped, unreachable or running an image
// older than the route simply catches up at its next TTL, so nothing here retries and nothing
// blocks the administrator's request.
// A var, like gitBackendServe: the push is a goroutine reaching real Workspaces, so the only
// way a test can state "this route tells running sessions" is to watch the call.
var notifyEngineCatalogChanged = func(ctx context.Context, mgr *manager, key string) {
	if mgr == nil || mgr.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	tenants, err := mgr.store.ListTenants(ctx)
	if err != nil {
		log.Printf("engines: listing tenants for the catalogue push failed: %v", err)
		return
	}
	sem := make(chan struct{}, engineCatalogPushConcurrency)
	var wg sync.WaitGroup
	sent := 0
	for _, t := range tenants {
		wss, err := mgr.store.ListWorkspaces(ctx, t.ID)
		if err != nil {
			continue
		}
		for _, ws := range wss {
			// The DB's state column, not a live probe: asking the runtime would be one ECS or
			// Docker call per workspace before a notification nobody is waiting for. A stale
			// "running" costs one refused connection.
			if ws.State != "running" {
				continue
			}
			rt := mgr.runtimeFor(ws, noSecretKeys)
			if rt == nil || rt.Endpoint() == "" {
				continue
			}
			sent++
			wg.Add(1)
			go func(endpoint, token string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				postEngineCatalogChanged(ctx, endpoint, token, key)
			}(rt.Endpoint(), rt.Token())
		}
	}
	wg.Wait()
	if sent > 0 {
		log.Printf("engines: catalogue change for %s pushed to %d workspace(s)", key, sent)
	}
}

// notifyEngineCatalogChangedForTenant is notifyEngineCatalogChanged narrowed to one
// tenant (ADR 0084 decision 9): a super_admin flipping allow_engine_llm/allow_engine_image
// for a tenant must reach that tenant's running workspaces at once, or a revoked grant
// stays live in the Agent's cached catalogue and opencode config for up to the ten-minute
// TTL — the exact "shown in the menu, refused on pick" window decision 8 exists to close.
//
// `reason` is carried through to postEngineCatalogChanged's `key` field purely for the log
// line on the far side; unlike the per-engine push above, this is not scoped to one engine
// key, so it does not name one.
var notifyEngineCatalogChangedForTenant = func(ctx context.Context, mgr *manager, tenantID, reason string) {
	if mgr == nil || mgr.store == nil || tenantID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	wss, err := mgr.store.ListWorkspaces(ctx, tenantID)
	if err != nil {
		log.Printf("engines: listing workspaces for the tenant limits push failed: %v", err)
		return
	}
	sem := make(chan struct{}, engineCatalogPushConcurrency)
	var wg sync.WaitGroup
	sent := 0
	for _, ws := range wss {
		if ws.State != "running" {
			continue
		}
		rt := mgr.runtimeFor(ws, noSecretKeys)
		if rt == nil || rt.Endpoint() == "" {
			continue
		}
		sent++
		wg.Add(1)
		go func(endpoint, token string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			postEngineCatalogChanged(ctx, endpoint, token, reason)
		}(rt.Endpoint(), rt.Token())
	}
	wg.Wait()
	if sent > 0 {
		log.Printf("engines: tenant limits change pushed to %d workspace(s)", sent)
	}
}

func postEngineCatalogChanged(ctx context.Context, endpoint, token, key string) {
	body, _ := json.Marshal(map[string]string{"key": key})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/engine/catalog-changed", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := engineUsageClient.Do(req)
	if err != nil {
		return // stopped, or on its way there: the TTL covers it
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
}

// --- reading it back (ADR 0079 open question 7) ---------------------------------

// engineAttributionLimit bounds the undelivered list in one answer. A borrowing deployment
// writes one row per conversation and the window is fourteen days by default, so the honest
// failure is a truncated list with a total next to it rather than a multi-megabyte JSON the
// panel cannot draw.
const engineAttributionLimit = 500

// engineAttribution is what one engine's "whose work was this" question answers with.
//
// Two halves because the two roles are answerable to different depths (ADR 0079 decision 9):
// `memberships` covers BOTH roles, because requests and milliseconds are all an image answer
// can offer; `undelivered` is the chat role's own rows, kept whole, and is empty on a
// deployment nobody borrows from and whose members' workspaces were all running.
type engineAttribution struct {
	Engine      string                          `json:"engine"`
	From        string                          `json:"from"`
	To          string                          `json:"to"`
	Memberships []store.EngineMembershipHourRow `json:"memberships"`
	Undelivered []store.EngineUsageRow          `json:"undelivered"`
	// Truncated says the list hit engineAttributionLimit, so `undelivered` is the newest page
	// and not the whole window. Without it a capped list reads as a complete one.
	Truncated bool `json:"truncated,omitempty"`
}

// attribution (GET /api/admin/engines/{key}/attribution) answers "whose work was this engine
// doing", which is the question a deployment that LENDS its engines could not answer at all
// before ADR 0079 open question 7: engine_hourly says a GPU was up and has no membership axis,
// and the per-call rows went to a Workspace the borrowing membership does not have.
//
// super_admin, like the uptime route next door and for the same reason: it is a statement about
// the whole deployment's hardware, across every tenant.
func (a engineLendingAPI) attribution(w http.ResponseWriter, r *http.Request, _ store.Identity) {
	key := strings.TrimSpace(r.PathValue("key"))
	if a.reg.Get(key) == nil {
		writeAPIErr(w, &apiError{http.StatusNotFound, errCodeEngineUnknown, "no engine " + key})
		return
	}
	if a.mgr == nil || a.mgr.store == nil {
		writeAPIErr(w, internalErr(errors.New("no store")))
		return
	}
	fromDay, toDay, fromHour, toHour, aerr := usageHourWindow(r, time.Now().UTC())
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	hours, err := a.mgr.store.ListEngineMembershipHourly(r.Context(), key, fromHour, toHour)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	// The undelivered rows are timestamped to the second, not bucketed to the hour, so the
	// window is widened to whole days at both ends rather than reusing the hour strings.
	rows, err := a.mgr.store.ListEngineUsageUndelivered(r.Context(), "", key,
		fromDay+"T00:00:00Z", toDay+"T23:59:59Z", engineAttributionLimit+1)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := engineAttribution{Engine: key, From: fromDay, To: toDay, Memberships: hours, Undelivered: rows}
	if len(rows) > engineAttributionLimit {
		out.Undelivered, out.Truncated = rows[:engineAttributionLimit], true
	}
	writeJSON(w, http.StatusOK, out)
}
