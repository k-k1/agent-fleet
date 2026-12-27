package main

// engine_gateway.go — /engine/<key>/v1/* , the only way a Workspace reaches a self-hosted
// engine (ADR 0071 decisions 4 and 5).
//
// Why a gateway rather than letting the Workspace dial the engine directly:
//
//	(a) the route already exists — a Workspace reaches the CP today for git, MCP and memos —
//	    so nothing has to be added to no_proxy or to the tenant egress allowlist;
//	(b) SOMEBODY has to hold the first request while a GPU box comes up, and the CP is the
//	    only party in the path that outlives the request;
//	(c) the usage a member spends is in the response, and this is where it can be counted;
//	(d) llama-server has mutating endpoints and no authentication of its own. Reachability is
//	    its access control, and a Workspace is not on the list.
//
// ## Holding the first request (decision 5, as revised by the review's R1)
//
// A cold engine takes 527 seconds to answer (measured, from S3, with the image already
// pulled). opencode gives up at 300 — but NOT on elapsed time. Measured three ways against
// the real client: holding the connection with nothing sent is cut at 300.1 s; sending the
// 200 and the headers and then nothing is cut at 306.9 s; sending the headers and then one
// SSE comment line every 10 seconds is not cut at all, and a 400-second wait produced the
// answer on the FIRST attempt.
//
// So a streaming request is answered immediately with 200 and text/event-stream, and a
// comment line goes out every 10 seconds until the first byte of the real answer arrives —
// through the engine start AND through the prefill silence that follows it, since neither is
// distinguishable from the client's side. 300 seconds is the maximum SILENCE, not the
// maximum wait.
//
// 503 + Retry-After is therefore NOT the normal path. It is for a non-streaming request
// (which has nowhere to put a heartbeat) and for a start that genuinely failed. A 503 spends
// one of the client's finite retries, and how many it has is not something this side knows.
//
// ## The non-streaming path cannot hold for 900 seconds (measured 2026-09-07, ADR 0071 P1)
//
// The first real generate_image call against a stopped image engine came back as
// `POST /engine/image/v1/images/generations 503 59.998s` — the CP's own hold is 900 s, so
// something else cut it: the ingress ALB's `idle_timeout.timeout_seconds`, which
// 30-ingress.yaml sets to 60. A request that has sent no response byte for 60 seconds is
// closed under both ends, and the image engine needed 165 s to come up. The streaming path
// never noticed because its heartbeat is a byte every 10 s — written for opencode's 300 s
// ceiling, and it turns out to have been carrying the ALB too.
//
// So the hold on THIS path is bounded below the ingress's idle timeout and the answer is the
// 503 + Retry-After the design already called for, which the caller retries against its own
// (much longer) budget. Bounding it here rather than raising the ALB's timeout is what keeps
// this working behind a CloudFront, an nginx or a customer's own reverse proxy, none of which
// this process can interrogate.
//
// The engine keeps coming up across those retries: every attempt records demand and finds
// desired already at 1, so a retry costs one ECS read, not another start.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/comfyguard"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// engineHeartbeatInterval is how often a comment line goes out while the answer is not yet
// flowing. 10 s against a measured 300 s tolerance: thirty times the margin, and an SSE
// comment is a handful of bytes, so there is nothing to buy by cutting it finer. A variable
// only so a test can measure the mechanism instead of the wall clock.
var engineHeartbeatInterval = 10 * time.Second

// engineHeartbeatLine is a comment in the SSE grammar — a line beginning with ':'. Every
// conforming client discards it, so it cannot be mistaken for content, and it is a byte on
// the wire, which is all the client's idle timer is watching for.
var engineHeartbeatLine = []byte(": af-engine waking\n\n")

// engineWakeTimeout bounds the whole hold. 900 s is the measured 527 s cold start plus room
// for the pull to be slower than the day it was measured; below it, the deployment's own
// hardware decides, so it is a knob (ADR 0071 decision 5).
func engineWakeTimeout() time.Duration {
	return time.Duration(runtime.EnvInt("AF_ENGINE_WAKE_TIMEOUT", 900)) * time.Second
}

// enginePlainHold bounds the hold on the NON-streaming path, and it exists because that path
// has no heartbeat and therefore no way to survive an ingress idle timeout (see the note at
// the top of this file). 45 s against the ALB's 60 leaves room for the 503 to be written and
// travel; a deployment whose ingress is more generous can raise it, and one behind a proxy
// that cuts at 30 s must lower it — this process cannot ask, so it is a knob with a default
// that matches the ingress this repository ships.
//
// It never RAISES the wait: the effective bound is the smaller of this and the wake timeout,
// so setting AF_ENGINE_WAKE_TIMEOUT low still means what it says.
const engineManagedPlainHoldSeconds = 45

// engineRemotePlainHoldSeconds is that same bound for a BORROWED row (ADR 0079 decision 6). The
// far deployment's own plain path holds for 45 s before answering `engine_waking`, and a local
// hold of 45 s expires first every time — so the answer a borrower gets would always be this
// side's, one round trip before the far side had said anything. A little more than the far
// default lets the far sentence through, and there is no ALB in the way of it: the number that
// has to stay under an ingress idle timeout is the one a MANAGED row uses, which is why this is
// a second default rather than a new one.
//
// 🔴 Comfort, not correctness. The far side's 45 s is AF_ENGINE_PLAIN_HOLD *over there*, a knob
// this process cannot read: a far operator who raised theirs puts the local expiry first again
// whatever is chosen here. What makes a borrowed cold start work is the engine_waking mapping
// below, not this number.
const engineRemotePlainHoldSeconds = 75

// enginePlainHoldFor is the hold for ONE row. Per row rather than per process because 75 s as a
// global default would raise managed rows above the ecs-ec2 ingress ALB's 60-second idle timeout
// (deploy/aws/ecs/cfn/30-ingress.yaml) and reintroduce exactly the 504 the 45 s exists to avoid.
func enginePlainHoldFor(eng *engineRuntimeState) time.Duration {
	if eng != nil && eng.def.Remote() {
		return enginePlainHoldOf(engineRemotePlainHoldSeconds)
	}
	return enginePlainHoldOf(engineManagedPlainHoldSeconds)
}

// enginePlainHoldOf applies the operator's override and the wake-timeout cap to one default.
func enginePlainHoldOf(def int) time.Duration {
	hold := time.Duration(runtime.EnvInt("AF_ENGINE_PLAIN_HOLD", def)) * time.Second
	if wake := engineWakeTimeout(); hold > wake {
		return wake
	}
	return hold
}

// errEngineWaking says the hold ran out while the engine was on its way up, as opposed to a
// start that failed. The two are the same status to a client that cannot retry and opposite
// facts to one that can, which is the whole point of answering with a code it can read.
var errEngineWaking = errors.New("the engine is still coming up")

// engineReadyPoll is how often the engine's health endpoint is asked while it starts. Fast
// enough that the first answer is not held back by the poll itself, slow enough that a
// 527-second start is ~175 requests against a service that is mostly not there yet.
var engineReadyPoll = 3 * time.Second

// engineWakingRetryAfter is the Retry-After seconds that ride on an `engine_waking` refusal.
// A function rather than a constant because engineReadyPoll is swapped in tests, and one
// function rather than the expression at each site because the refusal LOG prints this
// number too — a header and a log line that disagree about when to come back is a bug the
// operator has no way to see.
func engineWakingRetryAfter() int { return int(engineReadyPoll.Seconds() * 2) }

// engineMaxRequestBody bounds what is buffered before being forwarded. The body has to be
// read in full to answer "is this streaming" and to be replayed upstream after the wait, and
// an unbounded read here is a way to spend the CP's memory from a Workspace. opencode's
// largest measured request is 70 KB, with 18.7k tokens of context in it.
const engineMaxRequestBody = 32 << 20

// engineClient is the upstream client. No timeout at all, and that is deliberate: a
// generation legitimately runs for many minutes, and the bound that matters (the wake
// timeout, and the caller hanging up) is carried on the context instead. Only the connection
// phase is bounded.
var engineClient = &http.Client{
	Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		ResponseHeaderTimeout: 0,
		IdleConnTimeout:       90 * time.Second,
		// The engine is one task behind one Cloud Map name; more than a handful of idle
		// connections to it is pointless.
		MaxIdleConnsPerHost: 4,
	},
	CheckRedirect: engineCheckRedirect,
}

type engineGateway struct {
	mgr *manager
	reg *engineRegistry
}

// registerEngineRoutes wires the gateway (called from buildMux).
//
// The GATEWAY is registered only when the deployment has engines: a 404 from an unregistered
// path and a 404 from a handler that found no engine read the same to a client, and not
// registering keeps the surface off a deployment that never asked for it.
//
// 🔴 The ADMIN routes are registered either way, and that is a deliberate exception. They used
// to sit behind the same return, so a deployment without 60-engines answered 404 to
// `GET /api/admin/engines` — the panel could not even say "no engines here", and ADR 0072
// decision 11's browse (which needs no engine, no token and no bucket) was unreachable exactly
// where it is most useful: deciding whether to stand the stack up at all. Every one of those
// handlers is nil-safe on the registry and answers "there is no such engine" by itself. The
// member fallback (engine_member.go) is registered the same unconditional way, for the same
// reason (ADR 0084 decision 1).
//
// It answers the registry it built, so registerEventsRoutes — called earlier in buildMux — can
// wire the SAME registry into the `engines` SSE stream rather than building a second one. Two
// registries would mean two controller goroutines per engine, each buying its own box.
func registerEngineRoutes(mux *http.ServeMux, cfg config) *engineRegistry {
	reg := newEngineRegistry(context.Background(), cfg.mgr)
	// The super-admin panel. Registered before the gateway's own guard because it is the one
	// part that has something to say when there is no engine at all.
	registerEngineAdminRoutes(mux, cfg, reg)
	registerEngineMemberRoutes(mux, cfg, reg)
	if reg == nil {
		return nil
	}
	g := engineGateway{mgr: cfg.mgr, reg: reg}
	// Session-exempt, like /mcp and /git/*: the caller is a Workspace with a token, not a
	// browser with a login cookie, and the ingress passes both through untouched.
	exemptPrefix("/engine/", "/internal/engine/")
	mux.HandleFunc("POST /internal/engine/token", g.issueSessionToken)
	mux.HandleFunc("GET /internal/engine/catalog", g.catalog)
	// Registered as its own literal route, not folded into the /v1/{path...} wildcard above:
	// llama-server's /props lives at the engine's ROOT, and engineUpstreamPrefix always prepends
	// /v1/ for that wildcard's target (ADR 0093 decision 7, docs/log/99 §4.11). There is no path
	// through serve()'s prefix that reaches it.
	mux.HandleFunc("GET /engine/{key}/props", g.props)
	mux.HandleFunc("/engine/{key}/v1/{path...}", g.serve)
	return reg
}

// --- token issue --------------------------------------------------------------

// issueSessionToken exchanges the Workspace's issuing token for a session-scoped one. The
// session name is the caller's to state and is NOT verified against the Agent's session
// list: the token it produces is worth exactly the same as the issuing token that bought it
// (the same membership's engine access), so a wrong name costs a mislabelled usage row, not
// access to anything. Verifying it would mean a CP→Agent round trip on every session launch.
func (g engineGateway) issueSessionToken(w http.ResponseWriter, r *http.Request) {
	mv, epoch, aerr := g.issuerMembership(r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	var req struct {
		Session string `json:"session"`
		Key     string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid body"})
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		key = "llm"
	}
	eng := g.reg.get(key)
	if eng == nil {
		writeAPIErr(w, &apiError{http.StatusNotFound, "engine_unknown", "no engine " + key})
		return
	}
	// ADR 0084 decision 8, gate 2: a safety net for the up-to-ten-minute window the catalogue
	// (gate 1) stays cached on the Agent side. Without this, a tenant denied mid-window could
	// still buy a session token for the role it no longer holds.
	gate, aerr := g.engineGateFor(r.Context(), mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if aerr := gate.forbidden(eng.def.APIFamily()); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	exp := time.Now().Add(engineSessionTokenTTL)
	// Bound to the epoch the issuing token verified under (issue #3452), not to one read now:
	// a rotation while the body was read leaves this token dead on arrival instead of buying a
	// current one with a revoked credential.
	tok := mintEngineSessionToken(bridgeKeyAt(g.reg.signKey, epoch), mv.MembershipID, strings.TrimSpace(req.Session), key, exp)
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      tok,
		"expires_at": exp.UTC().Format(time.RFC3339),
		"base_url":   "/engine/" + key + "/v1",
		"models":     eng.modelIDs(r.Context()),
	})
}

// catalog is what the Agent asks so it can write the provider block into opencode's config:
// which engines exist, what provider id they answer to, and which model ids they offer. It
// never touches the engines themselves — the whole point is that the launch menu can be
// drawn while every engine is asleep.
func (g engineGateway) catalog(w http.ResponseWriter, r *http.Request) {
	mv, _, aerr := g.issuerMembership(r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	gate, aerr := g.engineGateFor(r.Context(), mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	out := []map[string]any{}
	for _, e := range g.reg.list() {
		if e.mode(r.Context()) == engineModeOff {
			continue // an engine an admin switched off is not offered, rather than offered and refused
		}
		// ADR 0084 decision 7/8, gate 1 (the main one): a role this tenant or member was denied is
		// dropped from the catalogue exactly like an engine switched off — never offered and
		// then refused, which is the shape decision 8 rules out.
		if !gate.engineRoleAllowed(e.def.APIFamily()) {
			continue
		}
		served, _ := e.servedModel()
		row := engineCatalogRowFor(e.def, e.catalog.Enabled(r.Context()), served, e.negativeAlways(r.Context()))
		if row == nil {
			continue // nothing enabled: the same as switched off, from a Workspace's point of view
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"engines": out})
}

// engineCatalogRowFor is one engine as the Agent reads it, built from the CATALOGUE rather
// than from the stack (ADR 0072 decision 7).
//
// Two shapes ride together, and they are not redundant:
//
//   - `models` stays a flat list of ids, because that is what an Agent old enough to predate
//     this ADR reads to write opencode's provider block. Removing it would take the launch
//     menu away from every workspace image not yet rebuilt.
//   - `model_rows` carries the same models with the per-model window, description and declared
//     sizes. The window is per MODEL now, which is what removes ADR 0071's "two models with
//     different windows are two engines".
//
// The window is reported only when it was declared. A zero is not a small context, it is
// "nobody said" — and forwarding it has the Agent advertise a context of 0 to opencode, which
// switches auto-compaction off, i.e. exactly the state the field exists to fix.
//
// nil when nothing is enabled. An engine with an empty catalogue cannot serve anything, so
// offering it would put a model in a launch menu that answers 503 (decision 1).
func engineCatalogRowFor(d engineDef, models []store.EngineModel, warm, negativeAlways string) map[string]any {
	ids := []string{}
	rows := []map[string]any{}
	loras := []map[string]any{}
	for _, m := range models {
		if engineModelIsLora(m) {
			loras = append(loras, engineCatalogModelRow(m, warm))
			continue
		}
		ids = append(ids, m.ID)
		rows = append(rows, engineCatalogModelRow(m, warm))
	}
	if len(ids) == 0 {
		return nil
	}
	row := map[string]any{
		"key":        d.Key,
		"api":        d.APIFamily(),
		"provider":   d.Provider,
		"base_url":   "/engine/" + d.Key + "/v1",
		"models":     ids,
		"model_rows": rows,
	}
	if len(loras) > 0 {
		row["loras"] = loras
	}
	// What this deployment excludes from every image on this engine (ADR 0072 follow-up,
	// negative prompts). It rides with the catalogue rather than being fetched on its own
	// because it is read at exactly the same moment and changes just as rarely — and because an
	// Agent that failed to fetch it would compose a request WITHOUT the administrator's list and
	// have no way to know it had.
	if negativeAlways != "" {
		row["negative_always"] = negativeAlways
	}
	// The engine-wide window, kept for an Agent that has no per-model reader yet. It is the
	// window of whichever model the engine will start with, which for a one-model role is the
	// same number ADR 0071 published.
	if c, mo := engineStartWindow(models); c > 0 {
		row["context_tokens"] = c
		row["max_output_tokens"] = mo
	}
	return row
}

// engineStartWindow is the window of the model the engine is started with — the selected or
// default one, falling back to the first. It exists so the engine-wide fields above describe
// the model that will actually answer, rather than an arbitrary row.
func engineStartWindow(models []store.EngineModel) (int, int) {
	var first store.EngineModel
	found := false
	for _, m := range models {
		if engineModelIsLora(m) {
			continue
		}
		if !found {
			first, found = m, true
		}
		if m.Selected || m.Default {
			return m.ContextTokens, m.MaxOutputTokens
		}
	}
	if !found {
		return 0, 0
	}
	return first.ContextTokens, first.MaxOutputTokens
}

// tenantLimitsFor reads and parses the caller's tenant limits (ADR 0084 decision 7). An
// unreadable tenant is answered as an internal error rather than as allowed or forbidden —
// GPU spend is a cost decision, and a stale or missing row here must never silently open a
// gate the operator closed, nor silently close one they left open.
func (g engineGateway) tenantLimitsFor(ctx context.Context, tenantID string) (tenantLimits, *apiError) {
	if g.mgr == nil || g.mgr.store == nil {
		return tenantLimits{}, internalErr(errors.New("no store"))
	}
	t, err := g.mgr.store.GetTenant(ctx, tenantID)
	if err != nil {
		return tenantLimits{}, internalErr(err)
	}
	return parseLimits(t.Limits), nil
}

// engineForbiddenErr is what gates 2 and 3 (ADR 0084 decision 8) answer when a tenant has
// been denied the engine's role. Its own code, not `engine_off`: an operator switch and a
// tenant grant are different axes, and the operator-facing panel (`/api/admin/engines`)
// never changes because of this — knowing which one applies is the caller's only way to
// tell "nobody may use this" from "you may not".
func engineForbiddenErr(role string) *apiError {
	return &apiError{http.StatusForbidden, "engine_forbidden", "this tenant is not allowed to use the " + role + " engine"}
}

func (g engineGateway) issuerMembership(r *http.Request) (store.MembershipView, int64, *apiError) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	// The epoch the token verified under is returned with the membership: a session token
	// minted from it must be signed under that same epoch, never one read again later (a
	// rotation in between would otherwise turn a revoked credential into a current one).
	mid, epoch, ok := g.mgr.verifyBridgeAt(r.Context(), g.reg.signKey, tok, verifyEngineIssueToken)
	if !ok {
		return store.MembershipView{}, 0, &apiError{http.StatusUnauthorized, "unauthenticated", "invalid engine token"}
	}
	mv, aerr := g.liveMembership(r.Context(), mid)
	return mv, epoch, aerr
}

// liveMembership resolves the membership from the store rather than from the token, so a
// member who was removed loses the engine at once rather than at the token's expiry.
func (g engineGateway) liveMembership(ctx context.Context, mid string) (store.MembershipView, *apiError) {
	if g.mgr == nil || g.mgr.store == nil {
		return store.MembershipView{}, internalErr(errors.New("no store"))
	}
	mv, ok, err := g.mgr.store.GetMembershipByID(ctx, mid)
	if err != nil {
		return store.MembershipView{}, internalErr(err)
	}
	if !ok {
		return store.MembershipView{}, &apiError{http.StatusUnauthorized, "unauthenticated", "membership not active"}
	}
	return mv, nil
}

// engineAuthFailure names, for the log only, why a token was refused. It never reaches the
// client.
func engineAuthFailure(signKey []byte, tok, key string) string {
	switch {
	case tok == "":
		return "no bearer token — the workspace's AF_ENGINE_TOKEN is unset, so {env:…} resolved to nothing"
	case !strings.HasPrefix(tok, "afe_"):
		if strings.HasPrefix(tok, "afei_") {
			return "the issuing token was presented as a session token"
		}
		return "not an engine token at all"
	}
	// Order matters, and getting it wrong is how a diagnostic misleads: verifying against the
	// epoch succeeds for EVERY unexpired token, so asking that first labels all of them
	// "expired". Ask about now first — if it passes, signature and clock are both fine and the
	// engine is the only thing left.
	if c, ok := verifyEngineSessionToken(signKey, tok, time.Now()); ok {
		if c.Key != key {
			return "a token for engine " + c.Key + " was used on " + key
		}
		return "the token verifies now — the caller was refused for something else"
	}
	if _, ok := verifyEngineSessionToken(signKey, tok, time.Unix(0, 0)); ok {
		return "the token expired"
	}
	return "bad signature (a token from another deployment, or the CP's signing master changed)"
}

// --- the proxy ----------------------------------------------------------------

func (g engineGateway) serve(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	eng := g.reg.get(key)
	if eng == nil {
		writeAPIErr(w, &apiError{http.StatusNotFound, "engine_unknown", "no engine " + key})
		return
	}
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	claims, ok := g.verifyEngineSession(r.Context(), tok, time.Now())
	if !ok || claims.Key != key {
		// One message for "not a token", "expired" and "a token for the other engine": the
		// caller can do nothing different about any of them, and saying which is a probing
		// aid. The OPERATOR does need to tell them apart, though — a 401 with no reason on
		// the server side cost a live debugging round when the managed route turned out not
		// to be carrying the token at all — so the distinction is logged, never returned.
		log.Printf("engine %s: refusing a request (%s)", key, engineAuthFailure(g.reg.signKey, tok, key))
		writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "invalid engine session token"})
		return
	}
	mv, aerr := g.liveMembership(r.Context(), claims.MembershipID)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	// A generation can stream for minutes on a token issued before a removal; filing it
	// under the membership lets the removal end it (member_removal.go).
	rctx, untrack := g.mgr.memberConns.track(r.Context(), mv.MembershipID)
	defer untrack()
	r = r.WithContext(rctx)
	// ADR 0084 decision 8, gate 3: the other safety net, for the session token's own 30-day
	// life. It costs two small reads per request — the tenant row and this member's grant
	// (#1215), the latter narrowed to at most one row per role.
	gate, aerr := g.engineGateFor(r.Context(), mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if aerr := gate.forbidden(eng.def.APIFamily()); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if eng.mode(r.Context()) == engineModeOff {
		writeAPIErr(w, &apiError{http.StatusServiceUnavailable, "engine_off", "this engine is switched off"})
		return
	}
	// A ComfyUI engine is shared by every member with no user model of its own, so what may be
	// relayed and whose jobs a caller may touch is decided here, before anything is woken
	// (internal/comfyguard).
	var hook comfyguard.ResponseHook
	var guardBody []byte
	if eng.def.Provider == "comfy" {
		var gerr *apiError
		guardBody, gerr = comfyReadBody(r)
		if gerr != nil {
			writeAPIErr(w, gerr)
			return
		}
		dec := comfyguard.Check(eng.jobOwners(), mv.MembershipID, r.Method, r.PathValue("path"),
			r.Header.Get("Content-Type"), r.URL.Query(), r.URL.RawQuery, guardBody)
		if dec.Err != nil {
			writeAPIErr(w, &apiError{http.StatusForbidden, "engine_route_forbidden", dec.Err.Error()})
			return
		}
		hook = dec.Hook
		if dec.Body != nil {
			guardBody = dec.Body
		}
		if dec.ContentType != "" {
			r.Header.Set("Content-Type", dec.ContentType)
		}
		r.Body = io.NopCloser(bytes.NewReader(guardBody))
	}
	// Before the wake and the demand mark: a path that will never be relayed must not buy a box.
	if !enginePathSafe(r.PathValue("path")) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid engine path"})
		return
	}
	// An engine whose catalogue is empty has nothing to answer with, and waking it would buy a
	// GPU box to run `sleep infinity` (ADR 0072 decision 1). `engine_unavailable` rather than
	// `engine_waking`: the sdcpp provider retries the second for a quarter of an hour, and no
	// amount of waiting adds a model.
	if !eng.catalog.HasModels(r.Context()) {
		writeAPIErr(w, &apiError{http.StatusServiceUnavailable, "engine_unavailable",
			"this engine has no enabled model — an administrator has to select one"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, engineMaxRequestBody))
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "could not read the request body"})
		return
	}
	// A chat request naming a model the catalogue does not hold is refused HERE (ADR 0072
	// decision 7). The point is not validation for its own sake: with P1's router the engine
	// would happily load a file off disk by name, and "what this deployment offers" has to be
	// the catalogue rather than the contents of a directory. Refusing before the wake also
	// means a typo does not buy a GPU box.
	//
	// Only when a model is actually named, and only for chat: the image route deliberately
	// sends no `model` (sd-server holds one, chosen at startup), and a GET has no body.
	if eng.def.APIFamily() == engineAPIChat {
		if m := engineRequestModel(body); m != "" && !engineCatalogHolds(eng.catalog.Enabled(r.Context()), m) {
			writeAPIErr(w, &apiError{http.StatusNotFound, "model_unknown",
				"no model " + m + " in this engine's catalogue"})
			return
		}
	}
	// The request IS the demand (decision 5). Recorded before anything can fail, so an
	// engine that is mid-start does not read as unwanted and get stopped by the controller
	// on the very tick somebody is waiting for it.
	eng.demand.Record(r.Context(), 1)
	// And the request is also what the box gets BOUGHT for, so this is where it is attributed
	// (ADR 0079 decision 12).
	//
	// 🔴 Here and not in recordUsage, which the live run of 2026-09-13 found the hard way: three
	// early returns never reach it — a `dial` that fails, an upstream 3xx-or-worse on the streamed
	// path, and the plain path's refusal. Those are exactly the requests that bought a GPU and
	// then did not succeed, which is the most expensive case and the one a lending operator most
	// needs a name for. Measured: a borrowed request bought a g6.xlarge in 2 seconds, the model
	// failed to load 3m53s later, and nothing was attributed to anybody.
	//
	// The counters split on purpose: `requests` is what was admitted (and what bought the box),
	// while `ok_requests`, the milliseconds and the tokens are outcomes that only recordUsage
	// knows. `requests - ok_requests` is therefore the failure count, for free.
	g.noteEngineMembershipRequest(context.WithoutCancel(r.Context()), eng.def.Key, mv)

	// 🔴 And the model may not be ON the instance yet. The sidecar releases the engine once the
	// START model is down and keeps fetching the rest, so there is a window — measured at ~270
	// seconds for 12 files / 48 GB — in which the engine is up, health passes, and a request
	// for one of the other models gets ComfyUI's bare `Value not in list: …` 400 (ADR 0072 P2
	// 欠落 7). Answered here as `engine_waking`, which is the same retryable refusal the
	// caller already handles for a cold start, because that is what it is.
	//
	// After the demand mark on purpose: somebody IS waiting for this engine, and a controller
	// that stopped it mid-sync would make the wait permanent.
	if aerr := g.pendingGuard(r.Context(), eng, body, r); aerr != nil {
		w.Header().Set("Retry-After", strconv.Itoa(engineWakingRetryAfter()))
		writeAPIErr(w, aerr)
		return
	}

	// From here the request is actually held — waiting for a cold box or being answered — which
	// is decision 6-A's "A": the CP's own in-flight count (ADR 0084). Not started any earlier:
	// pendingGuard's refusal above sends the caller away to retry with a NEW request, and that is
	// not a request this process is holding.
	eng.inflight.begin()
	defer eng.inflight.end()

	if hook == nil && eng.def.Provider != "comfy" && engineWantsStream(body) {
		g.streamed(w, r, eng, claims, mv, askForStreamUsage(body))
		return
	}
	g.plainHooked(w, r, eng, claims, mv, body, hook)
}

// --- the read-only window bounce (ADR 0093 decision 7, docs/log/99 §4.11) -----

// enginePropsTimeout bounds ONE read of /props. This route never waits for a box to come up —
// no demand.Record, no ensureReady, no ensureStarted — so a stopped engine's Cloud Map name
// (or, on a borrowed row, a far gateway that is itself refusing) fails fast rather than being
// held the way a generation request is. The caller only wants to know the window that is
// ALREADY attached; if nothing is attached, the target's own `context_tokens` from the catalogue
// is what stands, exactly as before this route existed.
const enginePropsTimeout = 5 * time.Second

// props answers GET /engine/{key}/props. It is the one bounce ADR 0093's phase 0 adds: the
// window llama-server actually started with (`default_generation_settings.n_ctx`) has had no way
// back to the Agent since ADR 0072 — the catalogue's `context_tokens` only ever travels the other
// direction, through the active set and the sidecar preset to `--ctx-size`.
//
// The gate is the same five steps serve() runs, in the same order (the comments there say why the
// order matters), plus one this route adds of its own: provider. A provider check comes after the
// tenant gate and not before it, matching serve()'s own "who may even ask" before "what can be
// asked" ordering.
//
// 🔴 What is deliberately missing, compared to serve(): eng.demand.Record, g.ensureReady,
// g.pendingGuard, eng.inflight. This is a READ of whatever is already running — recording demand
// or waiting for a start would buy a GPU box just to answer a question about one that either is
// not there or already answers on its own.
func (g engineGateway) props(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	eng := g.reg.get(key)
	if eng == nil {
		writeAPIErr(w, &apiError{http.StatusNotFound, "engine_unknown", "no engine " + key})
		return
	}
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	claims, ok := g.verifyEngineSession(r.Context(), tok, time.Now())
	if !ok || claims.Key != key {
		// Same one-message-out, reason-in-the-log split as serve() (:482) and for the same
		// reason: the caller can do nothing different about any of "not a token", "expired" or
		// "a token for the other engine", and the operator is the one who needs to tell them
		// apart.
		log.Printf("engine %s: refusing a props request (%s)", key, engineAuthFailure(g.reg.signKey, tok, key))
		writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "invalid engine session token"})
		return
	}
	mv, aerr := g.liveMembership(r.Context(), claims.MembershipID)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	// A generation can stream for minutes on a token issued before a removal; filing it
	// under the membership lets the removal end it (member_removal.go).
	rctx, untrack := g.mgr.memberConns.track(r.Context(), mv.MembershipID)
	defer untrack()
	r = r.WithContext(rctx)
	gate, aerr := g.engineGateFor(r.Context(), mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if aerr := gate.forbidden(eng.def.APIFamily()); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if eng.mode(r.Context()) == engineModeOff {
		writeAPIErr(w, &apiError{http.StatusServiceUnavailable, "engine_off", "this engine is switched off"})
		return
	}
	// /props is llama-server's own endpoint. Every other provider this gateway carries (comfy,
	// sdcpp) has no such route, and relaying to one would ask a server that was never a
	// llama-server for something it does not have.
	if eng.def.Provider != "llamacpp" {
		writeAPIErr(w, &apiError{http.StatusNotFound, "engine_no_props",
			"engine " + key + " has no /props (provider " + eng.def.Provider + ")"})
		return
	}

	// The bound covers the mint too, not just the GET: a borrowed row's bearer is a round trip
	// to the far deployment (internal/engine/remote_token.go's SessionToken), and this route's whole reason to
	// exist — never holding the way a generation request does — is only half kept if a slow far
	// mint can still sit outside it.
	ctx, cancel := context.WithTimeout(r.Context(), enginePropsTimeout)
	defer cancel()

	// The bearer, then the target — in that order, matching dial(): a BORROWED row's session
	// token mint is also what learns the far side's own base path (internal/engine/remote_token.go), so
	// the target has to be built after it, not before.
	bearer := eng.apiKey
	if eng.def.Remote() {
		far, err := eng.remote.SessionToken(ctx, claims.Session)
		if err != nil {
			writeAPIErr(w, &apiError{http.StatusServiceUnavailable, "engine_unavailable", err.Error()})
			return
		}
		bearer = far
	}
	target, err := enginePropsTarget(eng)
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusServiceUnavailable, "engine_unavailable", err.Error()})
		return
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := engineDo(eng, req)
	if err != nil {
		// A box that is asleep (or, borrowed, a far gateway that is itself down) answers here,
		// fast, because enginePropsTimeout never gives it the minutes ensureReady would. This is
		// the "asleep" branch decision 7 calls for: no wake, no retry, just the fact reported.
		writeAPIErr(w, &apiError{http.StatusServiceUnavailable, "engine_unavailable",
			"the engine did not answer /props: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, engineMaxRequestBody))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	// The upstream's answer is relayed as it stands — status, headers and all — the same rule
	// writeEngineUpstreamError follows for a generation request's error body: this route's job is
	// to carry /props through the gateway, not to parse and rebuild it.
	//
	// The ONE exception (ADR 0093 段0 追补, docs/log/99 §4.11 follow-up): a router-mode
	// llama-server's /props describes the router, not the loaded model, and comes back with
	// default_generation_settings.n_ctx = 0 — the exact case this whole route exists to answer.
	// enginePropsAugmentRouterWindow adds ONE key when that happens; everything else about the
	// body is untouched.
	augmented := body
	if resp.StatusCode == http.StatusOK {
		augmented = g.enginePropsAugmentRouterWindow(ctx, eng, bearer, body)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	if len(augmented) != len(body) {
		// The upstream's own Content-Length, copied above, described the UNAUGMENTED body —
		// leaving it would either truncate the added key or hang a client that trusts the header
		// over what actually arrives.
		w.Header().Set("Content-Length", strconv.Itoa(len(augmented)))
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(augmented)
}

// enginePropsRouterWindowField is the key enginePropsAugmentRouterWindow adds to a /props body.
// workspace/agent/engines.go's enginePropsWindow reads it, so a far deployment's OLD /props (no
// such key, or the older singular router_selected_model this superseded) still reads exactly as
// it always has.
const enginePropsRouterWindowField = "router_models"

// enginePropsModelWindow is one entry of enginePropsRouterWindowField: an id GET {base}/v1/models
// actually listed, and the window it reported for it.
type enginePropsModelWindow struct {
	ID   string `json:"id"`
	NCtx int    `json:"n_ctx"`
}

// enginePropsAugmentRouterWindow enriches a /props body that came back windowless
// (default_generation_settings.n_ctx == 0, the shape a ROUTER-mode llama-server answers with —
// see the ADR follow-up this file's props() doc comment links) with the window of every model
// GET {base}/v1/models actually reports loaded — measured against a real router deployment:
// 262144, in data[].meta.n_ctx.
//
// This used to ask the CATALOGUE which model SHOULD be running (selected, else default, mirroring
// engineStartWindow's own pick) and look for only THAT id in /v1/models. That guess broke the
// moment a caller actually loaded anything else: the router's own max_instances: 1 means
// /v1/models only ever lists what is ACTUALLY loaded, so the id this route went looking for was
// never in the list, the lookup came back empty, and the whole field silently vanished — measured
// live (2026-09-20): 3 requests in a row, right after a successful generation on a non-default
// model, all came back with no window at all. The fix is to stop guessing: relay whatever
// /v1/models actually says is there, under every id it names, and let the caller — who knows
// which model it asked for — pick the one it wants.
//
// Three shapes were considered for this addition:
//   - (a) chosen: read /props first, and read /v1/models ONLY when /props came back windowless.
//     A single-model (non-router) engine's /props already carries a real n_ctx, so this never
//     costs it a second upstream round trip — only a router deployment, which has none to lose,
//     pays for the extra read.
//   - (b) always read both and merge: rejected — it would double the upstream calls on every
//     single-model deployment, the common case, for a number that call already had.
//   - (c) stop relaying /props verbatim and answer a normalized "here is the window" envelope
//     instead: rejected because it breaks the rule props()'s own doc comment states — "carry
//     /props through the gateway, not parse and rebuild it" — for every OTHER field /props
//     carries (total_slots, model_path, ...), which a caller may still want verbatim. Adding one
//     key keeps that promise for the rest of the body and costs the reader one extra field.
//
// A BORROWED row is never augmented here: eng.remote.UpstreamBase() is the FAR deployment's own
// /v1/, and reading it directly from THIS process would mean dialing the far gateway's serve() —
// exactly the demand-record-and-wake path this whole route exists to avoid (a far engine's
// demand and lifecycle belong to the far deployment, not to a caller borrowing its row). A
// borrowed row's /props already goes to the far deployment's OWN /engine/{key}/props
// (enginePropsTarget); once THAT deployment carries this same patch, ITS answer already carries
// router_models, and there is nothing further for this side to add. Until it does, a borrowed
// router reads windowless — the version-skew case this ADR follow-up calls out, and one this
// deployment cannot itself close.
func (g engineGateway) enginePropsAugmentRouterWindow(ctx context.Context, eng *engineRuntimeState,
	bearer string, body []byte) []byte {

	if eng.def.Remote() {
		return body
	}
	var props struct {
		DefaultGenerationSettings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if json.Unmarshal(body, &props) != nil || props.DefaultGenerationSettings.NCtx > 0 {
		// Either not JSON — leave it exactly as it arrived — or a single-model engine that
		// already answered its real window, which is the common case this never touches.
		return body
	}
	models := enginePropsLiveModelWindows(ctx, eng, bearer)
	if len(models) == 0 {
		return body
	}
	// map[string]json.RawMessage, not map[string]any: every OTHER key's value rides through as
	// the exact bytes the upstream sent — an any would decode every number as float64 and
	// re-encode it in Go's own formatting, which is lossy for anything /props sends outside
	// float64's 53-bit mantissa (llama-server's own `seed` is a full 64-bit value) and changes
	// formatting even for the values that survive the round trip. This is the ONE key this route
	// adds; nothing else about the body may change shape, which a RawMessage map is what actually
	// guarantees rather than merely documents.
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return body
	}
	added, err := json.Marshal(models)
	if err != nil {
		return body
	}
	doc[enginePropsRouterWindowField] = added
	out, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}

// enginePropsLiveModelWindows reads GET {base}/v1/models directly against the engine's own URL —
// never through serve(), so never through demand.Record or ensureReady, matching props()'s own
// rule — and returns the window of every model it actually lists, in the order it lists them. A
// router's own max_instances: 1 means this is normally exactly one entry, the one model currently
// loaded; nothing here picks which one that is, because the CATALOGUE'S guess at that is exactly
// what this function replaces. nil on anything that is not a clean 200 with a readable body, or
// one that lists nothing with a positive n_ctx: a box that went to sleep between the /props call
// and this one, or a router whose /v1/models answers a shape this cannot read.
func enginePropsLiveModelWindows(ctx context.Context, eng *engineRuntimeState, bearer string) []enginePropsModelWindow {
	base := strings.TrimRight(eng.def.URL, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
	if err != nil {
		return nil
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := engineDo(eng, req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var out struct {
		Data []struct {
			ID   string `json:"id"`
			Meta struct {
				NCtx int `json:"n_ctx"`
			} `json:"meta"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, engineMaxRequestBody)).Decode(&out) != nil {
		return nil
	}
	windows := make([]enginePropsModelWindow, 0, len(out.Data))
	for _, m := range out.Data {
		if m.ID == "" || m.Meta.NCtx <= 0 {
			continue
		}
		windows = append(windows, enginePropsModelWindow{ID: m.ID, NCtx: m.Meta.NCtx})
	}
	return windows
}

// enginePropsTarget is where GET /engine/{key}/props relays to — unlike engineUpstreamTarget,
// NEVER through engineUpstreamPrefix's /v1/, because llama-server's /props lives at the engine's
// root (decision 7).
//
// 🔴 A BORROWED row goes to the far gateway's OWN /engine/{key}/props (ADR 0079 decision 4's
// rule applies here exactly as it does in engineUpstreamTarget): what is upstream is another
// fleet's gateway, not an engine, and this deployment does not get to invent its route layout —
// which includes the KEY: eng.def.Key is this deployment's own spelling for the role and is
// never asserted to be the far side's. eng.remote.UpstreamBase() is the far side's own
// `/engine/<their-key>/v1`, READ from its token answer (internal/engine/remote_token.go:81-83) and never
// composed here; its /props sits one segment up, so this drops the trailing /v1 that same string
// carries rather than guessing a path out of the local key. Empty means the far side has not been
// asked yet (or answered without a base_url), and an unknown one is an error rather than a guess.
func enginePropsTarget(eng *engineRuntimeState) (string, error) {
	base := strings.TrimRight(eng.def.URL, "/")
	if eng.def.Remote() {
		far := strings.TrimRight(eng.remote.UpstreamBase(), "/")
		if far == "" {
			return "", fmt.Errorf("%s has not said where its %s engine lives (no base_url on its token answer)",
				base, eng.def.Key)
		}
		return base + strings.TrimSuffix(far, "/v1") + "/props", nil
	}
	return base + "/props", nil
}

// askForStreamUsage adds stream_options.include_usage to a streaming request that did not
// already ask for it.
//
// Measured against the real engine: with stream_options.include_usage the last chunk before
// [DONE] carries `usage`, and WITHOUT it there is no usage chunk at all — the stream simply
// ends. The AI SDK's openai-compatible provider does set it, but the accounting is the CP's
// job (ADR 0071 decision 9), and a feature that only works because some other codebase
// happens to send the right flag is a feature that breaks silently when it stops.
//
// Additive and safe for the caller: the extra chunk has an empty `choices`, which every
// client of this API already skips. A body that cannot be parsed is returned untouched —
// the engine is the one entitled to reject it, not this.
func askForStreamUsage(body []byte) []byte {
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil || doc == nil {
		return body
	}
	opts, _ := doc["stream_options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
	}
	if _, already := opts["include_usage"]; already {
		return body
	}
	opts["include_usage"] = true
	doc["stream_options"] = opts
	out, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}

// engineRequestModel is the model an OpenAI-compatible request named, or "" when it named none
// or the body is not JSON at all. Unparseable is "" rather than an error: the engine is the one
// entitled to reject a body this gateway could not read (the same rule askForStreamUsage
// follows), and refusing here would turn a bad request into a confusing 404.
func engineRequestModel(body []byte) string {
	var probe struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &probe) != nil {
		return ""
	}
	return strings.TrimSpace(probe.Model)
}

// pendingGuard refuses — retryably — a request for a model whose files the instance is still
// downloading (ADR 0072 P2 欠落 7).
//
// It answers nil for everything it cannot establish: no pending parameter (a deployment whose
// engine stack predates it), a request that names no model, an id the catalogue does not hold
// (the 404 above is that request's answer), and a row with no declared files. Each of those is
// the behaviour the fleet had before this check, which is the only safe direction — a guard
// that guesses "still syncing" holds requests an engine could have served.
func (g engineGateway) pendingGuard(ctx context.Context, eng *engineRuntimeState, body []byte,
	r *http.Request) *apiError {

	if eng.pending == nil {
		return nil
	}
	id := engineRequestedModelID(eng, body, r)
	if id == "" {
		return nil
	}
	for _, m := range eng.catalog.Enabled(ctx) {
		if m.ID != id || engineModelIsLora(m) {
			continue
		}
		missing := eng.pending.Missing(ctx, m)
		if len(missing) == 0 {
			return nil
		}
		// 🔴 Say so in the CP's own log as well. Until now this refusal went out through
		// writeAPIErr and nothing else, so it left no trace on the server at all — and the
		// one caller that hits it in practice, generate_image, retries on every Retry-After
		// for up to a quarter of an hour and returns only the eventual success. The body was
		// therefore observable nowhere: reproducing it (PR #535) meant driving raw HTTP by
		// hand. Throttled per (role, model), because those retries arrive every few seconds.
		if eng.pending.ClaimLogSlot(eng.def.Key, id, time.Now()) {
			log.Printf("engines: %s: refusing a request for %s with engine_waking — %d file(s) still syncing onto the instance; Retry-After %ds",
				eng.def.Key, id, len(missing), engineWakingRetryAfter())
		}
		// The count, not the keys: the caller cannot act on a bucket path, and the operator
		// reads the sidecar's own log. What the sentence has to carry is that waiting is the
		// right thing to do, which "still being synced" says and a 400 never could.
		return &apiError{http.StatusServiceUnavailable, "engine_waking", fmt.Sprintf(
			"%s is still being synced onto this engine's instance (%d file(s) to go); retry",
			id, len(missing))}
	}
	return nil
}

// engineRequestedModelID is which catalogue row this request is for.
//
// Two sources because the two roles ask differently: a chat request names its model in the
// body, and an image request does not name one at all — ComfyUI's native API has no such field
// — so the Agent states it in `X-AF-Model`, which is the same header the usage accounting
// reads to know which model answered.
func engineRequestedModelID(eng *engineRuntimeState, body []byte, r *http.Request) string {
	if eng.def.APIFamily() == engineAPIChat {
		if m := engineRequestModel(body); m != "" {
			return m
		}
	}
	return strings.TrimSpace(r.Header.Get("X-AF-Model"))
}

// engineCatalogHolds reports whether one of the enabled models answers to this id. LoRAs are
// skipped: they are not something a chat request can be routed to.
func engineCatalogHolds(models []store.EngineModel, id string) bool {
	for _, m := range models {
		if !engineModelIsLora(m) && m.ID == id {
			return true
		}
	}
	return false
}

// engineWantsStream reports whether the caller asked for a streamed answer. Read from the
// body because that is where OpenAI-compatible clients put it; anything unparseable is
// treated as non-streaming, which is the conservative direction (a 503 the client can retry,
// rather than an event-stream a plain client cannot read).
func engineWantsStream(body []byte) bool {
	var probe struct {
		Stream *bool `json:"stream"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return false
	}
	return probe.Stream != nil && *probe.Stream
}

// upstreamStart is the outcome of "wake the engine, send the request, wait for its first
// byte" — everything that has to happen before there is anything to relay.
type upstreamStart struct {
	resp  *http.Response
	first []byte // the first chunk, already read off the body
	err   error
}

func (g engineGateway) streamed(w http.ResponseWriter, r *http.Request, eng *engineRuntimeState,
	claims engineSessionClaims, mv store.MembershipView, body []byte) {

	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		// No flusher means no heartbeat, and no heartbeat means the client cuts us off at
		// 300 seconds with no way to say why. Fall back to the honest path rather than
		// pretending to stream.
		g.plain(w, r, eng, claims, mv, body)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// nginx and every other buffering proxy will otherwise hold the heartbeat back, which
	// turns the whole mechanism off without changing anything visible here.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	started := time.Now()
	var ctx context.Context
	var cancel context.CancelFunc
	if f := engineMakeWakeContext; f != nil {
		ctx, cancel = f()
	} else {
		ctx, cancel = context.WithTimeout(r.Context(), engineWakeTimeout())
	}
	defer cancel()
	ch := make(chan upstreamStart, 1)
	go func() { ch <- g.dialThroughWaking(ctx, eng, r, body, claims) }()

	tick := time.NewTicker(engineHeartbeatInterval)
	defer tick.Stop()
	var start upstreamStart
	for waiting := true; waiting; {
		select {
		case <-r.Context().Done():
			// The client hung up. Nothing to report to anyone.
			return
		case <-tick.C:
			if _, err := w.Write(engineHeartbeatLine); err != nil {
				return
			}
			flusher.Flush()
		case start = <-ch:
			waiting = false
		}
	}
	if start.err != nil {
		// The 200 is long gone, so the failure has to be said inside the stream. The shape is
		// the OpenAI error object every client of this API already knows how to surface, and
		// the text is written to be read by a person AND by the model that will see it.
		log.Printf("%s: waking for session %s failed after %s: %v",
			eng.logKey(), claims.Session, time.Since(started).Truncate(time.Second), start.err)
		writeEngineStreamError(w, flusher, start.err)
		return
	}
	defer start.resp.Body.Close()
	if start.resp.StatusCode >= 300 {
		rest, _ := io.ReadAll(io.LimitReader(start.resp.Body, 1<<16))
		writeEngineUpstreamError(w, flusher, start.resp.Status,
			append(append([]byte{}, start.first...), rest...))
		return
	}

	// From here the engine is talking, and the only job left is to get its bytes out
	// unchanged while reading the usage out of them on the way past.
	scan := &engineUsageScanner{}
	if len(start.first) > 0 {
		scan.feed(start.first)
		if _, err := w.Write(start.first); err != nil {
			return
		}
		flusher.Flush()
	}
	buf := make([]byte, 32<<10)
	for {
		n, rerr := start.resp.Body.Read(buf)
		if n > 0 {
			scan.feed(buf[:n])
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			flusher.Flush()
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				log.Printf("%s: the stream ended early: %v", eng.logKey(), rerr)
			}
			break
		}
	}
	g.recordUsage(r.Context(), eng, claims, mv, scan.usage, time.Since(started), true, r.Header.Get("X-AF-Model"))
}

// writeEngineStreamError puts a failure of THIS deployment's own — a wake that never finished,
// a relay that could not be made — into an already-open event stream, then closes it the way the
// protocol expects so the client stops waiting instead of timing out.
func writeEngineStreamError(w http.ResponseWriter, flusher http.Flusher, err error) {
	writeEngineStreamErrorObject(w, flusher, map[string]any{
		"type":    "engine_unavailable",
		"message": "the fleet's own inference engine did not come up in time: " + err.Error(),
	})
}

// writeEngineUpstreamError puts the UPSTREAM's own refusal into the stream, unchanged wherever
// it can be read.
//
// 🔥 A refusal the engine composed must never be dressed as this deployment's own failure.
// writeEngineStreamError is for the latter: it prefixes "did not come up in time" and types the
// result `engine_unavailable`, which for an engine that answered is false twice over. Measured
// while borrowing af-sandbox's llm from another deployment, llama-server's
//
//	400 {"error":{"code":400,"message":"request (33565 tokens) exceeds the available context size
//	(32768 tokens), try increasing it","type":"exceed_context_size_error","n_prompt_tokens":33565,
//	"n_ctx":32768}}
//
// reached opencode as "the fleet's own inference engine did not come up in time" — the engine was
// up, answering, and telling the caller exactly what to change, and all three facts were lost. So
// the engine's error object is relayed as it stands: its `type`, its `code`, its numbers. Only a
// body this cannot read as an OpenAI-shaped error is described from the outside, and that one says
// what the status was rather than guessing why.
func writeEngineUpstreamError(w http.ResponseWriter, flusher http.Flusher, status string, body []byte) {
	if obj := engineUpstreamErrorObject(body); obj != nil {
		writeEngineStreamErrorObject(w, flusher, obj)
		return
	}
	writeEngineStreamErrorObject(w, flusher, map[string]any{
		"type":    "engine_error",
		"message": "the engine answered " + status + ": " + strings.TrimSpace(string(body)),
	})
}

// writeEngineStreamErrorObject is the shape both of those share: one `error` object in a `data:`
// event, then `[DONE]`.
func writeEngineStreamErrorObject(w http.ResponseWriter, flusher http.Flusher, obj map[string]any) {
	payload, _ := json.Marshal(map[string]any{"error": obj})
	_, _ = w.Write([]byte("data: " + string(payload) + "\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	flusher.Flush()
}

// engineUpstreamErrorObject reads an OpenAI-shaped `{"error":{…}}` out of an upstream body, or
// nil when there is none to read.
//
// A `message` is what makes it one: the field is the only part a person or a model actually
// reads, and an object without it says less than the status line it would be replacing. Nothing
// else is required, because the two upstreams this sees put different things in the rest —
// llama-server's `code` is the NUMBER 400 while a far Control Plane's is a string like
// `engine_waking`, and neither is this process's to normalise.
func engineUpstreamErrorObject(body []byte) map[string]any {
	var doc struct {
		Error map[string]any `json:"error"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Error == nil {
		return nil
	}
	if msg, _ := doc.Error["message"].(string); strings.TrimSpace(msg) == "" {
		return nil
	}
	return doc.Error
}

// engineUpstreamErrorCode is the STRING code an upstream named itself, from either field it
// might be in. Empty when the body holds no error object, or one whose code is a number (a
// llama.cpp HTTP status) — which is the answer this wants, since the codes read here are the
// fleet's own vocabulary.
func engineUpstreamErrorCode(body []byte) string {
	obj := engineUpstreamErrorObject(body)
	if obj == nil {
		return ""
	}
	if c, _ := obj["code"].(string); strings.TrimSpace(c) != "" {
		return strings.TrimSpace(c)
	}
	t, _ := obj["type"].(string)
	return strings.TrimSpace(t)
}

// plain is the non-streaming path. There is nowhere to put a heartbeat, so this one really
// does have to answer 503 when the wait runs out — which is why the streaming path exists.
func (g engineGateway) plain(w http.ResponseWriter, r *http.Request, eng *engineRuntimeState,
	claims engineSessionClaims, mv store.MembershipView, body []byte) {
	g.plainHooked(w, r, eng, claims, mv, body, nil)
}

// plainHooked is plain with a response hook (see comfyguard.ResponseHook).
func (g engineGateway) plainHooked(w http.ResponseWriter, r *http.Request, eng *engineRuntimeState,
	claims engineSessionClaims, mv store.MembershipView, body []byte, hook comfyguard.ResponseHook) {

	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), enginePlainHoldFor(eng))
	defer cancel()
	start := g.dial(ctx, eng, r, body, claims)
	if start.err != nil {
		// Two different facts behind one status. "Still waking" is the ordinary answer on this
		// path and says come back; anything else is a failure the caller should surface.
		if errors.Is(start.err, errEngineWaking) {
			w.Header().Set("Retry-After", strconv.Itoa(int(engineReadyPoll.Seconds()*2)))
			writeAPIErr(w, &apiError{http.StatusServiceUnavailable, "engine_waking",
				"the fleet's own inference engine is starting; retry: " + start.err.Error()})
			return
		}
		retry := int(engineReadyPoll.Seconds() * 10)
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeAPIErr(w, &apiError{http.StatusServiceUnavailable, "engine_unavailable",
			"the fleet's own inference engine did not come up in time: " + start.err.Error()})
		return
	}
	defer start.resp.Body.Close()
	rest, _ := io.ReadAll(start.resp.Body)
	full := append(append([]byte{}, start.first...), rest...)
	sent := full
	if hook != nil {
		if repl := hook(start.resp.StatusCode, full); repl != nil {
			sent = repl
		}
	}
	for k, vs := range start.resp.Header {
		if hook != nil && strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(start.resp.StatusCode)
	_, _ = w.Write(sent)
	g.recordUsage(r.Context(), eng, claims, mv, parseEngineUsage(full), time.Since(started),
		start.resp.StatusCode < 300, r.Header.Get("X-AF-Model"))
}

// engineStreamWakingFloor and engineStreamWakingCap bound what one `Retry-After` from an
// upstream may ask the streamed path to wait between attempts. The floor keeps a header of `0`
// — or one this process could not read — from turning the hold into a spin against a far
// gateway; the cap keeps a large one from spending the whole budget on a single sleep, since
// the wait is re-checked against the deadline after every attempt anyway.
//
// Vars only so a test can run the loop in milliseconds. Never written at runtime.
var (
	engineStreamWakingFloor = time.Second
	engineStreamWakingCap   = 30 * time.Second
)

// onEngineWakingSaved is nil at runtime. When set by a test, it is called in
// dialThroughWaking right after the far refusal body is captured and before the retry
// wait begins — the exact moment to cancel the budget context and guarantee that
// ctx.Done() carries the far sentence. Never written outside tests.
var onEngineWakingSaved func()

// engineMakeWakeContext is nil at runtime. When set by a test, streamed calls it to build
// the wake budget context instead of context.WithTimeout(r.Context(), ...). This keeps the
// budget context separate from r.Context(), so cancelling the budget does not also trip
// the "client hung up" case in the select loop. Never written outside tests.
var engineMakeWakeContext func() (context.Context, context.CancelFunc)

// dialThroughWaking is dial, plus the one retry this path can afford: an upstream answering
// `engine_waking` is not a failure, it is the word "again".
//
// 🔥 Why it has to be here. A BORROWED row's upstream is another fleet's gateway, and that
// gateway refuses with `503 engine_waking` + `Retry-After` for as long as the model is still
// being synced onto its instance — measured on af-sandbox on 2026-09-19: a request 2m20s into a
// cold start was told "1 file(s) to go", and the file landed three minutes later. The image
// providers retry that refusal for a quarter of an hour (imagegen/sdcpp.go's sdcppRetryable), so
// ADR 0079 decision 6 could rest on `plain` copying the far status and body through. A CHAT
// client has no such retry, and on the streamed path the 200 has already gone out — so the far
// side's "ask again" arrived as a terminal error in the stream and the turn died. Measured with
// opencode, which ended the turn with `UnknownError`.
//
// So the wait happens on this side, where there is a heartbeat going out every ten seconds to
// hold the connection open. That is the same promise decision 5 makes for a cold box: the
// caller's FIRST request gets the answer, without a resend it has no way to know it owes.
//
// Bounded by the caller's context — the wake budget, or the client hanging up — and the refusal
// that ran out of budget is reported as what it is: still waking, with the far side's own
// sentence carried along so the operator reads which model and how many files were left.
func (g engineGateway) dialThroughWaking(ctx context.Context, eng *engineRuntimeState, r *http.Request,
	body []byte, claims engineSessionClaims) upstreamStart {

	waitedFrom := time.Now()
	for attempt := 1; ; attempt++ {
		start := g.dial(ctx, eng, r, body, claims)
		if start.err != nil || start.resp.StatusCode != http.StatusServiceUnavailable ||
			engineUpstreamErrorCode(start.first) != "engine_waking" {
			return start
		}
		// The refusal is small and complete in the first chunk, so the body is finished with.
		said := strings.TrimSpace(string(start.first))
		start.resp.Body.Close()
		wait := engineUpstreamRetryAfter(start.resp)
		if f := onEngineWakingSaved; f != nil {
			f()
		}
		if attempt == 1 {
			// Once per held request, not once per attempt: this repeats every few seconds for
			// as long as the far sync takes, and the far side logs its own side of it already.
			log.Printf("%s: upstream is still waking, holding the stream and asking again every %s: %s",
				eng.logKey(), wait, said)
		}
		select {
		case <-ctx.Done():
			return upstreamStart{err: fmt.Errorf("%s after %s and %d attempt(s): %s: %w",
				strings.TrimRight(eng.def.URL, "/"), time.Since(waitedFrom).Truncate(time.Second),
				attempt, said, errEngineWaking)}
		case <-time.After(wait):
		}
	}
}

// engineUpstreamRetryAfter is how long that upstream asked to be left alone for, clamped. Only
// the delta-seconds form is read: it is what this fleet's own gateway sends (engineWakingRetryAfter),
// and an HTTP-date here would be a far side this process has no reason to guess for.
func engineUpstreamRetryAfter(resp *http.Response) time.Duration {
	wait := time.Duration(engineWakingRetryAfter()) * time.Second
	if resp != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil {
			wait = time.Duration(n) * time.Second
		}
	}
	return min(max(wait, engineStreamWakingFloor), engineStreamWakingCap)
}

// dial waits for the engine and sends the request, returning once its first byte is in hand.
// Everything slow lives in here so the caller can spend the wait writing heartbeats.
func (g engineGateway) dial(ctx context.Context, eng *engineRuntimeState, r *http.Request, body []byte,
	claims engineSessionClaims) upstreamStart {

	if err := g.ensureReady(ctx, eng); err != nil {
		return upstreamStart{err: err}
	}
	// The bearer. Two of the three lifecycles present one string fixed when the row was built;
	// a BORROWED row presents a far session token bought per (engine key, local session name),
	// which is what puts this deployment's session on the far side's usage rows (ADR 0079
	// decisions 4 and 8). Bought first, because the far gateway states its own base path in the
	// same answer and the URL below is built from it.
	bearer := eng.apiKey
	if eng.def.Remote() {
		tok, err := eng.remote.SessionToken(ctx, claims.Session)
		if err != nil {
			return upstreamStart{err: engineRelayErr(ctx, eng, err)}
		}
		bearer = tok
	}
	target, err := engineUpstreamTarget(eng, r)
	if err != nil {
		return upstreamStart{err: err}
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(body))
	if err != nil {
		return upstreamStart{err: err}
	}
	// The caller's own Content-Type, not a hard-coded application/json: /v1/images/edits is
	// multipart/form-data and its boundary parameter lives in that header, so replacing it
	// makes the body unreadable at the far end — a failure that only shows up on the one
	// endpoint that is not JSON (ADR 0071 P1). JSON is the fallback for a caller that sent
	// none, which is what every OpenAI-compatible client does anyway.
	ctype := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ctype == "" {
		ctype = "application/json"
	}
	req.Header.Set("Content-Type", ctype)
	if v := r.Header.Get("Accept"); v != "" {
		req.Header.Set("Accept", v)
	}
	// Which catalogue row this request is for. The engines in this deployment ignore it, but a
	// FAR gateway reads it twice — its usage accounting, and the pending guard that answers
	// `engine_waking` while a model is still being synced onto its instance (ADR 0072 P2 欠落 7).
	// Dropping it fails nothing and silently degrades both, which is the worst shape a bug has.
	if v := strings.TrimSpace(r.Header.Get("X-AF-Model")); v != "" {
		req.Header.Set("X-AF-Model", v)
	}
	// The Workspace's token never goes upstream: it authenticates to the CP, and the CP
	// presents the engine's own key. Two different secrets, so one leaking is not the other.
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := engineDo(eng, req)
	if err != nil {
		return upstreamStart{err: engineRelayErr(ctx, eng, err)}
	}
	// Read until there is at least one byte, so the caller's heartbeat covers the prefill
	// silence too — measured at 12.1 seconds to the first token for a 23k-token prompt on an
	// L4, and minutes on anything slower.
	first := make([]byte, 8<<10)
	n, rerr := resp.Body.Read(first)
	if n == 0 && rerr != nil && !errors.Is(rerr, io.EOF) {
		resp.Body.Close()
		return upstreamStart{err: engineRelayErr(ctx, eng, rerr)}
	}
	return upstreamStart{resp: resp, first: first[:n]}
}

// engineUpstreamTarget is where one request goes upstream.
//
// The decoded path after /engine/<key>/v1/ is appended once enginePathSafe has passed it (an
// encoded "/" therefore goes upstream as a plain one), so /v1/chat/completions,
// /v1/models and llama.cpp's /v1/messages all work without this file knowing about them —
// PROVIDED the upstream engine's own API actually lives under /v1, which llama-server and
// sd-server's OpenAI-compatible faces do. ComfyUI's native API (ADR 0072 decision 4, phase
// P2) does not: /prompt, /history/<id> and /view live at the engine's root. The route's own
// literal `/v1/` stays fixed either way — only what gets prepended to the UPSTREAM path
// differs — so a comfy provider's request still arrives at /engine/<key>/v1/prompt and the
// Workspace side never needs to know this distinction exists.
//
// 🔴 A BORROWED row is the one case where that prefix must NOT be applied (ADR 0079 decision 4).
// What is upstream there is another fleet's gateway, not an engine, and it does this same rewrite
// itself when the request reaches it — applying it twice is how /v1/v1/chat/completions happens.
// Its middle segment is the far side's own `base_url`, READ from the token answer and never
// composed here: guessing `/engine/<key>/v1` would be this deployment asserting the other one's
// route layout. So an unknown one is an error rather than a guess — the far side has not yet been
// asked, or answered without it, and a URL invented from that reaches whatever happens to live
// there.
func engineUpstreamTarget(eng *engineRuntimeState, r *http.Request) (string, error) {
	base := strings.TrimRight(eng.def.URL, "/")
	middle := engineUpstreamPrefix(eng.def.Provider)
	if eng.def.Remote() {
		far := strings.TrimRight(eng.remote.UpstreamBase(), "/")
		if far == "" {
			return "", fmt.Errorf("%s has not said where its %s engine lives (no base_url on its token answer)",
				base, eng.def.Key)
		}
		middle = far + "/"
	}
	rest := r.PathValue("path")
	if !enginePathSafe(rest) {
		return "", errors.New("invalid engine path")
	}
	target := base + middle + rest
	if q := r.URL.RawQuery; q != "" {
		target += "?" + q
	}
	return target, nil
}

// enginePathSafe reports whether the decoded path after /engine/<key>/v1/ can be appended to an
// upstream URL without leaving the prefix engineUpstreamTarget puts in front of it. ServeMux does
// not fold %2e%2e, so a dot segment does arrive here, and an upstream that normalizes paths would
// then serve its root endpoints with the engine's own key attached.
//
// The value is parsed as a URL a second time, so what is still an escape after one decoding is an
// escape for the upstream: %252e%252e arrives as %2e%2e. None of the routes this gateway is used
// for needs a literal "%", so it is refused outright rather than decoded to some chosen depth.
func enginePathSafe(p string) bool {
	if strings.HasPrefix(p, "/") || strings.ContainsAny(p, `%\?#`) || unsafeRelayPath(p) {
		return false
	}
	return !strings.ContainsFunc(p, func(c rune) bool { return c < 0x20 || c == 0x7f })
}

// engineRelayErr maps the LOCAL hold running out while relaying to a borrowed engine onto
// `engine_waking` (ADR 0079 decision 6).
//
// 🔴 This, and not the longer hold, is what makes a borrowed cold start work. Without it the
// deadline fires inside engineClient.Do and `plain` reports `engine_unavailable` — which both
// image providers refuse to retry (workspace/agent/internal/imagegen/sdcpp.go's sdcppRetryable,
// shared with comfy), while they retry `engine_waking` for sixteen minutes. A GPU on its way up
// over there would be a permanent failure over here, reported as a start that failed.
//
// ⚠️ The caller hanging up is NOT that, and the two arrive as errors on the SAME context. Asking
// about the deadline specifically is already enough to tell them apart — a cancelled request never
// produces context.DeadlineExceeded — so the first branch is belt-and-braces against the obvious
// loosening of the second ("the context ended, so it must be waking"), which is the shape this
// mapping would take if somebody wrote it quickly. Measured with both mutations: the loosening
// alone stays correct, the loosening without this branch answers `engine_waking` to a caller who
// is no longer there.
func engineRelayErr(ctx context.Context, eng *engineRuntimeState, err error) error {
	if err == nil || eng == nil || !eng.def.Remote() {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s did not answer for %s within this deployment's own hold: %w",
			strings.TrimRight(eng.def.URL, "/"), eng.def.Key, errEngineWaking)
	}
	return err
}

// logKey names one engine in a log line, for every lifecycle.
//
// 🔴 eng.ecs.logKey() is nil-safe but ANONYMOUS: a row with no ECS adapter — external, and every
// borrowed row — prints as the bare word "engine", so two roles borrowed from the same fleet
// cannot be told apart in the one place an operator learns that a borrowed role is misbehaving
// (ADR 0079 review R11).
func (e *engineRuntimeState) logKey() string {
	if e == nil {
		return "engine"
	}
	if e.ecs != nil {
		return e.ecs.LogKey()
	}
	if k := strings.TrimSpace(e.def.Key); k != "" {
		return "engine " + k
	}
	return "engine"
}

// engineUpstreamPrefix is what dial prepends to the path after /engine/<key>/v1/ before
// forwarding upstream. "/v1/" for every OpenAI-compatible engine (llamacpp, sdcpp); "/" for
// comfy, whose native API has no /v1 of its own (ADR 0072 decision 4, phase P2).
func engineUpstreamPrefix(provider string) string {
	if provider == "comfy" {
		return "/"
	}
	return "/v1/"
}

// ensureReady starts the engine if it is stopped and waits until it answers its health
// endpoint. Returns as soon as it is up, and only errors when the wake timeout or the
// caller's own deadline runs out.
func (g engineGateway) ensureReady(ctx context.Context, eng *engineRuntimeState) error {
	// 🔴 A BORROWED row is ready by definition: there is nobody here to start it and nothing to
	// probe (ADR 0079 decision 5). engineHealthy would ask the row's URL plus /health, and what is
	// at that URL is another fleet's Control Plane, which publishes nothing there about an engine.
	//
	// 🔥 And on one shape the probe is not merely useless but expensive. A row whose URL already
	// contains the engine path — AF_COMFY_URL=https://<far>/engine/image/v1, the no-code-change
	// way an operator reaches for this first — puts the probe on the far GATEWAY as
	// /engine/image/v1/health, which records demand over there and buys a GPU box. Before
	// engineHealthy, therefore, and not inside it.
	if eng.def.Remote() {
		return nil
	}
	// 🔥 An EXTERNAL row that was just found not answering is refused without probing again
	// (ADR 0082 unresolved 1). ensureStarted below is what produces the refusal either way —
	// nothing here can start such a row — so the probe's only effect would be to spend its
	// budget first, and that budget sits in front of the PREFERRED route: a member whose LAN box
	// is switched off pays it before every single picture, and falling through to the next
	// provider is meant to be the cheap part. Measured: 3.05-3.11 s per attempt against a
	// switched-off LAN host (see engineExternalDownTTL).
	//
	// Managed rows never take this branch: theirs is the wait for a box being bought, where "not
	// answering" is the expected state and remembering it would refuse the engine mid-start.
	if eng.def.External() && eng.downRecently() {
		return eng.ensureStarted(ctx)
	}
	waitStarted := time.Now()
	for {
		healthy := engineHealthy(ctx, eng)
		if eng.def.External() {
			eng.noteProbe(healthy)
		}
		if healthy {
			return nil
		}
		if err := eng.ensureStarted(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			// Wrapped, not replaced: the streaming path turns this into the text a person and a
			// model both read, and the non-streaming one turns it into a code a client retries
			// on. Both need to know it was the WAIT that ended, not the start that failed.
			return engineReadyWaitError(ctx, eng, waitStarted)
		case <-time.After(engineReadyPoll):
		}
	}
}

// engineReadyWaitError makes one bounded, fresh read after the wait expires. The caller's
// context can no longer read ECS, and the cached view may predate the failed start.
func engineReadyWaitError(ctx context.Context, eng *engineRuntimeState, waitedFrom time.Time) error {
	base := fmt.Sprintf("gave up waiting for the engine after %s", time.Since(waitedFrom).Truncate(time.Second))
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", base, errEngineWaking)
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	view, err := eng.ecs.Describe(readCtx)
	if err == nil {
		var reasons []string
		for _, event := range view.Events {
			if !view.LastStart.IsZero() && (event.At.IsZero() || event.At.Before(view.LastStart)) {
				continue
			}
			reasons = append(reasons, event.Message)
		}
		if len(reasons) > 0 {
			return fmt.Errorf("%s; ECS service reported: %s: %w", base, strings.Join(reasons, " | "), errEngineWaking)
		}
	}
	return fmt.Errorf("%s: %w", base, errEngineWaking)
}

// ensureStarted moves the desired count to 1 when it is not there already. It reads the
// service through the adapter's short cache first, so a hundred requests arriving during a
// cold start make one UpdateService call between them rather than a hundred.
func (e *engineRuntimeState) ensureStarted(ctx context.Context) error {
	// Nothing here owns this engine (ADR 0076 decision 4), so there is nothing to wait for: a
	// LAN ComfyUI that is not answering does not come up because the fleet held the request.
	// `engine_waking` would be worse than useless — the provider retries it for sixteen minutes
	// (ADR 0071 decision 5), a budget meant for buying a box and pulling weights from S3 — so
	// this fails at once and names the URL and the path the operator has to go and look at.
	if e.ecs == nil {
		return errors.New(engineExternalUnreachableMsg(e.def))
	}
	view, err := e.ecs.View(ctx)
	if err != nil {
		if ctx.Err() != nil {
			// The caller's own wait ended mid-read: "not yet", so ensureReady's loop reports the
			// wait running out (errEngineWaking, which a client retries) rather than a service
			// that could not be read (engine_unavailable, which it does not).
			return nil
		}
		return fmt.Errorf("could not read the engine service: %w", err)
	}
	if view.State == "none" {
		return errors.New("the engine's ECS service does not exist")
	}
	if view.Desired >= 1 {
		return nil
	}
	// The third start path, and it needs the same gate as the controller's and the admin
	// panel's (ADR 0074 decision 4): a request arriving right after an instance class change
	// would otherwise buy the previous rung's box, or collide with the one still draining.
	//
	// Not an error. The caller is a wait loop that polls this, so "not yet" means it comes back
	// — and the request ends in the retryable `503 engine_waking` the provider already knows
	// how to answer, rather than in a failure that names a class change nobody asked about.
	if e.offers.StartInFlight() {
		// The box for this start is bought and is joining the cluster (ADR 0077 decision 2). The
		// controller finishes it; asking the gate again here would begin the walk again on every
		// poll of this wait loop, which is every three seconds for as long as the request is
		// held — and each lap of it would buy a GPU.
		return nil
	}
	if ok, why := e.startGate(ctx); !ok {
		log.Printf("%s: a request is waiting, but the start is held back (%s)", e.ecs.LogKey(), why)
		return nil
	}
	// Through the engine's own start, like the other two: the gate above has just chosen an
	// offer, and this is where the box is bought and — once it has registered — the desired
	// count written (ADR 0077 decisions 1 and 2). Moving the count alone here would ask for a
	// task on a cluster with no box in it.
	if err := e.startEngine(ctx); err != nil {
		if errors.Is(err, errEngineBoxRegistering) {
			// Half done and not an error: the box is bought and the desired count follows on the
			// controller's next tick. The caller is a wait loop, so "not yet" is an answer it
			// already knows how to hold — the same shape as the start gate's refusal above.
			log.Printf("%s: a request is waiting; its box is bought and registering", e.ecs.LogKey())
			return nil
		}
		return fmt.Errorf("could not start the engine: %w", err)
	}
	log.Printf("%s: started on demand", e.ecs.LogKey())
	return nil
}

// engineHealthPath is where this engine says whether it is up. "/health" is the default every
// table written before the image role relied on; the comfy role declares /system_stats.
func engineHealthPath(d engineDef) string {
	if p := strings.TrimSpace(d.Health); p != "" {
		return p
	}
	return "/health"
}

// engineHealthURL is that path against the engine's own base. Built in one place because the
// refusal an externally managed engine answers with names it (ADR 0076 decision 4), and a
// message pointing at a URL nothing actually dialled would send the operator to the wrong box.
func engineHealthURL(d engineDef) string {
	return strings.TrimRight(d.URL, "/") + engineHealthPath(d)
}

// engineExternalUnreachableMsg is what an externally managed row's own URL means when it does
// not answer: nothing here started it and nothing here will (ADR 0076 decision 4). Shared with
// the discovery probe (ADR 0082 decision 7, engine_discover.go) so the two ways an operator
// learns "that PC is off" say exactly the same sentence.
func engineExternalUnreachableMsg(d engineDef) string {
	return fmt.Sprintf("%s is not answering; this engine is externally managed and nothing here can start it",
		engineHealthURL(d))
}

// engineHealthy asks the engine's health endpoint. A short timeout on purpose: while the
// service is at desired 0 the Cloud Map name does not resolve at all, and that lookup
// failing fast is the normal case, not an error worth logging.
func engineHealthy(ctx context.Context, eng *engineRuntimeState) bool {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, engineHealthURL(eng.def), nil)
	if err != nil {
		return false
	}
	if eng.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+eng.apiKey)
	}
	resp, err := engineDo(eng, req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	// llama-server answers 503 with {"status":"loading model"} while the weights go into
	// VRAM — the 267 seconds that dominate a cold start. That is precisely NOT ready, and
	// treating any answer as ready would send the first request into it.
	return resp.StatusCode == http.StatusOK
}

// warmProbe is the controller's readiness gate for this engine.
//
// Without a WarmPath it is the same health check the gateway waits on, so the two cannot
// disagree about whether the engine is up. With one — the llm role, which is a llama.cpp ROUTER
// since ADR 0072 P1 — health and warmth stop being the same question: measured on b10853, a
// router holding NO models at all answers /health with {"status":"ok"}. Reading warmth off that
// would report an engine as ready through its whole 527-second cold start, tell the panel it is
// warm while nothing is loaded, and defuse the `unwarmed` rule that exists to stop a box which
// reached RUNNING and never came up.
func (e *engineRuntimeState) warmProbe(ctx context.Context, _ bool) bool {
	if strings.TrimSpace(e.def.WarmPath) == "" {
		return engineHealthy(ctx, e)
	}
	return len(engineLoadedModels(ctx, e)) > 0
}

// engineLoadedModels asks the router which models have weights in memory right now.
//
// ⚠️ This is the one question the CP does put to an engine, and it is legitimate under ADR 0053
// because it is not a DECLARATION: what may be loaded is the catalogue's answer, given while the
// box is asleep; what IS loaded is a fact only the running process holds. Nothing here decides
// what may be offered.
//
// "Loaded" is the only value that counts as warm. `sleeping` (the router's idle unload) and
// `loading` both mean the next request pays for weights again, which is exactly what warm is
// supposed to promise it will not.
func engineLoadedModels(ctx context.Context, eng *engineRuntimeState) []string {
	path := strings.TrimSpace(eng.def.WarmPath)
	if path == "" {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, strings.TrimRight(eng.def.URL, "/")+path, nil)
	if err != nil {
		return nil
	}
	if eng.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+eng.apiKey)
	}
	resp, err := engineDo(eng, req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var doc struct {
		Data []struct {
			ID     string `json:"id"`
			Status struct {
				Value string `json:"value"`
			} `json:"status"`
		} `json:"data"`
	}
	// Capped: the router lists every model it knows with its full argument list and metadata,
	// and this runs on a 30-second timer.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return nil
	}
	var out []string
	for _, m := range doc.Data {
		if strings.EqualFold(m.Status.Value, "loaded") {
			out = append(out, m.ID)
		}
	}
	return out
}

// verifyEngineSession verifies a session token under its membership's current bridge epoch.
func (g engineGateway) verifyEngineSession(ctx context.Context, tok string, now time.Time) (engineSessionClaims, bool) {
	mid, ok := engineSessionMembership(tok)
	if !ok {
		return engineSessionClaims{}, false
	}
	epoch, ok := g.mgr.bridgeEpoch(ctx, mid)
	if !ok {
		return engineSessionClaims{}, false
	}
	claims, ok := verifyEngineSessionToken(bridgeKeyAt(g.reg.signKey, epoch), tok, now)
	if !ok || claims.MembershipID != mid {
		return engineSessionClaims{}, false
	}
	return claims, true
}

// comfyReadBody reads the request body once (bounded) so the guard can inspect it and the relay
// can still send it.
func comfyReadBody(r *http.Request) ([]byte, *apiError) {
	b, err := io.ReadAll(io.LimitReader(r.Body, engineMaxRequestBody))
	if err != nil {
		return nil, &apiError{http.StatusBadRequest, "bad_request", "could not read the request body"}
	}
	return b, nil
}
