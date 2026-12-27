// events.go — the single push channel to the Console, to cut its traffic.
//
// GET /api/events is SSE (text/event-stream) and folds the four permanent polls the Console
// used to run separately every 4-5s (workspace / sessions / stats / notifications) into one
// connection. The server drives the same payload builders (workspacePayload /
// sessionsPayload / workspaceStats / listPayload) and frames only
// the streams whose JSON changed since the last send, so an unchanged tick costs zero bytes
// between browser and CP. The workspace, stats and session-list payloads are built once per
// tick per workspace by a push hub (internal/pushhub) and shared by its subscribers; the
// per-member parts stay per connection. That beats even 304 polling, because on a mobile link the request
// headers and cookie round trip are the bulk of the cost.
//
// A frame is `data: {"stream":"<name>","data":<same shape as the REST reply>}\n\n`. Keeping
// the shape identical to the REST responses lets the Console reuse one store-apply path for
// both this and the polling fallback — and against an older CP the client sees 404 here and
// falls back on its own, which is what makes a version skew survivable.
//
// Both the gzip and etagJSON middlewares pass text/event-stream through untouched (gzip.go
// / etag.go). Auth is the same withResolved gate as the rest of the REST surface (cookie +
// X-AF-Tenant header). Like polling, this connection must not touch the idle clock: a tab
// left open may not block the idle reaper's decision to stop the workspace.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/pushhub"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
)

const (
	eventsTick      = 4 * time.Second  // the same floor the Console's polling used
	eventsPingEvery = 20 * time.Second // silence this long: a comment ping shows we are alive
)

type eventsAPI struct {
	memberAuth
	ws    workspaceAPI
	notif notificationAPI
	wi    workItemsAPI
	tick  time.Duration
	ping  time.Duration
	// engines is the shared registry buildMux wires in (ADR 0084 decision 1). nil on a
	// deployment with no self-hosted engines at all — enginesMemberPayload is nil-safe on it,
	// so the stream still frames one empty snapshot rather than nothing.
	engines *engineRegistry
}

func newEventsAPI(m *manager, autostart bool, engines *engineRegistry) eventsAPI {
	return eventsAPI{memberAuth{m}, newWorkspaceAPI(m, autostart), newNotificationAPI(m),
		newWorkItemsAPI(m), eventsTick, eventsPingEvery, engines}
}

func registerEventsRoutes(mux *http.ServeMux, cfg config) {
	ev := newEventsAPI(cfg.mgr, cfg.autostart, cfg.engineReg)
	mux.HandleFunc("GET /api/events", ev.withResolved(ev.stream))
}

// statsPayload rounds the jittery gauges before diffing: memory.current moves
// by bytes on every read and cpu_pct by fractions, so diffing the raw values
// would push a stats frame every tick and defeat the suppression. The WS-bar
// chip displays rounded percent / 0.1 GiB anyway — an 8 MiB floor and integer
// CPU percent lose nothing visible. The REST endpoint keeps serving raw values.
//
// state is handed in — the State workspacePayload already resolved on this tick
// (docs/log/63 §63.9). On ecs-ec2, State() is real DescribeVolumes + DescribeServices calls
// running once per subscriber every 4 seconds, so resolving it twice within one tick would
// double those AWS calls for a value that cannot have changed.
func statsPayload(ctx context.Context, m *manager, rt runtime.Runtime, state string) map[string]any {
	return roundStats(workspaceStats(ctx, m, rt, func() string { return state }))
}

func roundStats(m map[string]any) map[string]any {
	if v, ok := m["mem_used"].(uint64); ok {
		m["mem_used"] = v &^ (8<<20 - 1)
	}
	if v, ok := m["cpu_pct"].(float64); ok {
		m["cpu_pct"] = math.Round(v)
	}
	if mp, ok := m["mem_pressure"].(*memPressure); ok {
		m["mem_pressure"] = roundMemPressure(mp)
	}
	return m
}

// roundMemPressure coarsens the pressure axis for the same reason mem_used is floored: a frame
// is sent whenever the payload changes, and PSI averages and a latency in microseconds change on
// every tick. Whole percent / whole milliseconds keep an idle workspace silent. The sample time
// is dropped from the push (the Console stamps frames itself) for the same reason.
func roundMemPressure(mp *memPressure) *memPressure {
	c := *mp
	c.SampledAtMs = 0
	r := func(p **float64) {
		if *p != nil {
			v := math.Round(**p)
			*p = &v
		}
	}
	r(&c.SomeAvg10)
	r(&c.SomeAvg60)
	r(&c.FullAvg10)
	r(&c.FullAvg60)
	r(&c.AgentLatencyMs)
	if c.WorkingSet != nil {
		v := *c.WorkingSet &^ (8<<20 - 1)
		c.WorkingSet = &v
	}
	if c.RefaultRate != nil {
		v := math.Round(*c.RefaultRate)
		c.RefaultRate = &v
	}
	return &c
}

// stream serves one subscriber: initial full snapshot, then diff-only pushes.
// Returns when the client disconnects (request context cancellation).
func (a eventsAPI) stream(w http.ResponseWriter, r *http.Request, res *resolved) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeAPIErr(w, &apiError{http.StatusInternalServerError, "internal", "streaming unsupported"})
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	fl.Flush()

	ctx := r.Context()
	last := map[string]string{}
	lastWrite := time.Now()
	// emit sends one stream's frame when its serialized payload changed since the
	// last send. json.Marshal sorts map keys, so equal content gives equal bytes and a
	// plain string comparison is a sound diff.
	emit := func(stream string, payload any) bool {
		// A disconnect while this tick's payload was being built is an abort, not a
		// change. sessions falls back to the DB mirror (a different shape) when its
		// HTTP call to the Agent fails on context cancellation, so without this guard
		// a subscriber that is already gone still gets a "sessions changed" frame
		// written for it, and last[] is polluted with the fallback shape.
		if ctx.Err() != nil {
			return false
		}
		b, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if last[stream] == string(b) {
			return false
		}
		last[stream] = string(b)
		frame, _ := json.Marshal(map[string]any{"stream": stream, "data": json.RawMessage(b)})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
		return true
	}
	tickAll := func(snap *hubSnapshot) {
		state := snap.state
		wrote := emit("workspace", snap.workspace)
		wrote = emit("stats", snap.stats) || wrote
		// The list is the hub's; the inbox origins are this member's, written into a copy.
		wrote = emit("sessions", a.memberSessions(ctx, res, snap)) || wrote
		// A transient failure draining notifications (a DB error, say) drops this
		// tick only and leaves the stream up; the next tick recovers.
		if p, aerr := a.notif.listPayload(ctx, res); aerr == nil {
			wrote = emit("notifications", p) || wrote
		}
		// Work items (docs/log/80). This payload only reads the DB cache; fetching
		// from the provider is refreshAsync's job on its own goroutine. A tick that
		// waited on an external API round trip would stall every other stream this
		// subscriber has.
		if p, aerr := a.wi.Payload(ctx, workItemsResolved(res), state); aerr == nil {
			wrote = emit("workitems", p) || wrote
		}
		// ADR 0084 decision 8, gate 4: a row for a role this subscriber's tenant or seat was
		// denied (decision 7, #1215) must not be emit()ed, the same way gate 1 drops it from the catalogue.
		// memberEngineGateFor reads a short-TTL cache shared across every subscriber of this
		// tenant, not a per-connection read of GetTenant — this tick function runs once per
		// open tab every 4 seconds, and reading the tenant row that way would be the exact
		// shape decision 3 forbade for e.ecs.View(). Read ONCE per tick here, not once per
		// engine row inside enginesMemberPayload.
		wrote = emit("engines", enginesMemberPayload(ctx, a.engines, memberEngineGateFor(ctx, a.mgr, res.mv))) || wrote
		// ADR 0129 D3 gate 4: the subscriber's own tenant's provided-route revision, to its admins only.
		if p, ok := providedRoutesPayload(ctx, a.mgr, res.ident, res.mv.TenantID); ok {
			wrote = emit("provided_routes", p) || wrote
		}
		// The super_admin's own digest over every tenant and the source (#4371); a member and a
		// tenant_admin get no such frame.
		if p, ok := providedRoutesAdminPayload(ctx, a.mgr, res.ident); ok {
			wrote = emit("provided_routes_admin", p) || wrote
		}
		if wrote {
			lastWrite = time.Now()
		} else if time.Since(lastWrite) >= a.ping {
			_, _ = fmt.Fprint(w, ": ping\n\n")
			lastWrite = time.Now()
			wrote = true
		}
		if wrote {
			fl.Flush()
		}
	}
	sub, leave := a.mgr.eventsHub.Join(res.ws.ID, res, a.tick, a.buildSnapshot)
	defer leave()
	for {
		select {
		case <-ctx.Done():
			return
		case snap := <-sub.C:
			tickAll(snap)
		}
	}
}

// buildSnapshot is the per-workspace part of a tick, run once by the hub for all subscribers.
// ctx is the hub's, so no subscriber's cancellation reaches the Agent read.
func (a eventsAPI) buildSnapshot(ctx context.Context, res *resolved) *hubSnapshot {
	state := res.rt.State(ctx)
	return &hubSnapshot{
		state:     state,
		workspace: a.ws.workspacePayload(ctx, res, state),
		stats:     statsPayload(ctx, a.mgr, res.rt, state),
		sessions:  a.ws.sessionsShared(ctx, res),
	}
}

// hubSnapshot is what every subscriber of one workspace receives for a tick. Read-only: several
// connections marshal the same maps concurrently. sessions is the list before the per-member
// part (inbox origins); a subscriber copies it before applying its own.
type hubSnapshot struct {
	state     string
	workspace map[string]any
	stats     map[string]any
	sessions  []agentsession.Session
}

// eventsHub is keyed by workspace id. Only rt and ws of the resolved value are read to build a
// snapshot; anything per member (mv) is applied by the subscriber.
type eventsHub = pushhub.Hub[*resolved, *hubSnapshot]

// cloneSessions returns a list the caller may write into (applyInboxOrigins does). An empty
// list stays empty rather than null.
func cloneSessions(l []agentsession.Session) []agentsession.Session {
	if l == nil {
		return nil
	}
	return append(make([]agentsession.Session, 0, len(l)), l...)
}

// memberSessions applies this member's inbox origins to a copy of the shared list. The copy is
// the isolation boundary: snap is read by every subscriber of the workspace, and
// applyInboxOrigins writes into the slice it is given.
func (a eventsAPI) memberSessions(ctx context.Context, res *resolved, snap *hubSnapshot) map[string]any {
	return map[string]any{"sessions": a.ws.applyInboxOrigins(ctx, res.mv, cloneSessions(snap.sessions))}
}
