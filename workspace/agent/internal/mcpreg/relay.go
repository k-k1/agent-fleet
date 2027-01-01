package mcpreg

// The local relay for OAuth MCP servers (ADR 0119 decisions 6 and 7).
//
// A CLI reads its MCP config once, at start-up, so a bearer token written there dies inside a
// long session, and a CLI that meets a 401 starts its own OAuth flow whose loopback callback the
// member's browser cannot reach. Instead the config names this listener and a relay key; the
// relay holds the grant (AccessToken / RefreshAccessToken) and forwards each request to the
// registered URL. It is transport-level: no body is logged and an answer passes unchanged. It reads
// only what the check that an answer carries a response for the request's id needs (relay_watch.go:
// the request's id, and an event stream's id, result and error members). A definition flagged for
// form elicitation (ADR 0146 decision 6) also has its requests and tool results processed to
// answer confirmations (relay_elicit.go).
//
// Rules that must not erode:
//
//   - 127.0.0.1 only, one path per server (/mcp/<server id>), nothing appended to the target.
//   - A request needs a loopback Host (DNS rebinding) AND the relay key (any other local
//     process or web page). Either failure is a bare 403.
//   - Whatever Authorization the CLI sent is dropped; the grant's token is set.
//   - Upstream redirects are never followed and never passed on (a CLI would follow Location with
//     the relay key header to another host): the CLI gets a 502 naming the problem.
//   - The upstream's WWW-Authenticate never reaches the CLI. A 401, a 403, a missing grant all
//     become statuses that cannot start the CLI's own OAuth flow (see relayGrantProblem).
//   - An answer that finished without a response for the request's id (a 202, or a 200 event
//     stream with no such message) is not passed on as complete: see relay_watch.go.
//   - Streamed responses are flushed as they arrive; the connection is aborted, not closed
//     cleanly, when the upstream stream breaks, so the CLI reconnects instead of reading a
//     truncated stream as complete.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// RelayKeyHeader carries the relay key in a materialized config. It is a plain static header, which
// every kind's remote entry already supports.
const RelayKeyHeader = "X-Af-Relay-Key"

// relayMaxBody caps the request body the relay buffers. The body is held so a 401 can be
// retried with a fresh token: MCP requests are single JSON-RPC messages, and a stream-tee would
// have to give up the retry once the first attempt had consumed part of it.
var relayMaxBody int64 = 32 << 20 // a var so a test can lower it

const relayPathPrefix = "/mcp/"

// relayIDRe is what a server id looks like in a path. Registry ids are "mcp-" + hex; the pattern
// is wider only so a tenant row could not be locked out, and narrow enough that nothing in it can
// act as a separator in a header or a URL.
var relayIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// OnGrantChange is called (on its own goroutine) when the relay itself ends a grant, so the
// configs that name it can be rewritten. The registry code cannot import the layer that
// owns "when to materialize", so it is a seam. nil in tests.
var OnGrantChange func()

// relayConfig is what survives a restart. The key is generated once per workspace; the port is
// remembered because a running CLI keeps the config it read at start-up, so a port that moved
// at every boot would break every live session.
type relayConfig struct {
	Key  string `json:"key"`
	Port int    `json:"port,omitempty"`
}

func relayConfigPath() string {
	return filepath.Join(paths.AgentConfigDir(), "mcp-relay.json")
}

func loadRelayConfig() relayConfig {
	var c relayConfig
	if b, err := os.ReadFile(relayConfigPath()); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	if len(c.Key) < 32 {
		c = relayConfig{}
	}
	return c
}

func saveRelayConfig(c relayConfig) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(relayConfigPath()), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(relayConfigPath(), b, 0o600)
}

var relay struct {
	mu   sync.RWMutex
	key  string
	port int
	// meter is the published relay's store: a stop withdraws the endpoint only while it is its own.
	meter *meterStore
}

// relayEndpoint is the base URL and key a materialized config names, while the listener is up.
func relayEndpoint() (base, key string, ok bool) {
	relay.mu.RLock()
	defer relay.mu.RUnlock()
	if relay.port == 0 || relay.key == "" {
		return "", "", false
	}
	return "http://127.0.0.1:" + strconv.Itoa(relay.port) + relayPathPrefix, relay.key, true
}

// StartRelay opens the listener on 127.0.0.1, preferring the port used last time, and serves in
// the background. The returned function closes it. A caller must run it before the first
// materialization of the boot: until it is up no OAuth definition is written anywhere.
func StartRelay() (stop func(), err error) {
	cfg := loadRelayConfig()
	var ln net.Listener
	newKey := func() error {
		var kb [32]byte
		if _, err := rand.Read(kb[:]); err != nil {
			return err
		}
		cfg.Key = hex.EncodeToString(kb[:])
		return nil
	}
	if cfg.Port != 0 {
		ln, err = net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(cfg.Port))
		if err != nil {
			// A new key with the new port: configs written earlier still name the old port and
			// key, and whoever holds that port now would receive the old key from a CLI that
			// reconnects. With a new key it opens nothing here.
			log.Printf("mcp relay: port %d is taken (%v); choosing another and a new key, the configs are rewritten", cfg.Port, err)
			cfg.Key = ""
		}
	}
	if ln == nil {
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, err
		}
		if cfg.Key == "" {
			if err := newKey(); err != nil {
				_ = ln.Close()
				return nil, err
			}
		}
	}
	cfg.Port = ln.Addr().(*net.TCPAddr).Port
	// Saving, opening the counter and publishing are one step: a relay started alongside cannot
	// supersede this one's store between them, so what is published always meters.
	meterLife.Lock()
	if err := saveRelayConfig(cfg); err != nil {
		meterLife.Unlock()
		_ = ln.Close()
		return nil, err
	}
	// The counter is open before the first request is served (ADR 0149 decision 2), and belongs
	// to this listener: its stop closes this store, not whichever is current then. The endpoint
	// is held from the moment the previous relay's store is sealed until this one is published,
	// so a config written meanwhile waits rather than naming a relay that refuses tool calls.
	relay.mu.Lock()
	meter := openMeterLocked()
	stopped := new(atomic.Bool)
	srv := &http.Server{
		Handler:           relayHandler(cfg.Key, meter, stopped),
		ReadHeaderTimeout: 15 * time.Second,
	}
	if relayBuilt != nil {
		relayBuilt(srv.Handler)
	}
	if relayBeforePublish != nil {
		relayBeforePublish()
	}
	relay.key, relay.port, relay.meter = cfg.Key, cfg.Port, meter
	relay.mu.Unlock()
	meterLife.Unlock()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("mcp relay: %v", err)
		}
	}()
	return func() {
		meterLife.Lock()
		defer meterLife.Unlock()
		relay.mu.Lock()
		if relay.meter == meter {
			// A relay that superseded this one keeps its endpoint, even on the same port.
			relay.key, relay.port, relay.meter = "", 0, nil
		}
		relay.mu.Unlock()
		stopped.Store(true) // before the Close: see relayServing
		_ = srv.Close()
		_ = ln.Close() // Serve may not have registered it yet; the port is free when stop returns
		meter.close()
	}, nil
}

// relayBeforePublish, when set, runs between opening a relay's counter and publishing it; a test
// holds a start there.
var relayBeforePublish func()

// relayBuilt, when set, is given the handler of a relay being started; a test calls it after the
// stop, as a connection that read its request just before would.
var relayBuilt func(http.Handler)

// relayDef is how an OAuth definition is spelled in a CLI's config: the relay URL and the key
// header, nothing of the real server. ok is false when the definition may not be written now:
// no listener, a server id that is not path-safe, or no live grant.
func relayDef(d ServerDef) (ServerDef, bool) { return relayDefFor(d, "") }

// relayDefFor is relayDef for one of the Agent's own consumers (callerAssistant, callerWatch),
// named in the URL so the detail log can attribute its calls; "" names none (a session).
func relayDefFor(d ServerDef, via string) (ServerDef, bool) {
	if !relayIDRe.MatchString(d.ID) || !(d.Auth == AuthOAuth || catalogOpen(d)) || catalogRefLost(d) {
		return ServerDef{}, false
	}
	base, key, ok := relayEndpoint()
	if !ok {
		return ServerDef{}, false
	}
	if catalogOpen(d) {
		// No grant to hold: the relay passes the server's answers on, minus any challenge that
		// would send the CLI into a sign-in of its own (relayOpenExchange).
		return relayed(d, base, key, via), true
	}
	data, err := secrets.Load()
	if err != nil {
		return ServerDef{}, false
	}
	g := findGrantFor(data, d)
	if g == nil || g.SignInAgain || (g.AccessToken == "" && g.RefreshToken == "") {
		return ServerDef{}, false
	}
	// A grant made for another URL, a shared one this server joined after the sign-in, or one whose
	// token was issued for the others with nothing to renew it for this one, is not live for it:
	// the relay would refuse every request, so the CLI is better off not seeing the server at all.
	if res, ok := grantResource(g, d); !ok || !grantRenewableFor(g, res) {
		return ServerDef{}, false
	}
	return relayed(d, base, key, via), true
}

// relayed is d as a CLI sees it through the relay.
func relayed(d ServerDef, base, key, via string) ServerDef {
	d.URL = base + d.ID
	if via != "" {
		d.URL += "?" + RelayViaParam + "=" + via
	}
	d.Headers = map[string]string{RelayKeyHeader: key}
	d.Auth = ""
	return d
}

// viaRelay reports whether d reaches a CLI only through the relay: an OAuth definition, and any
// definition added from the MCP catalog. A catalog definition is never written as its own URL:
// a CLI that met a 401 there would start a sign-in of its own, at an issuer nobody confirmed.
func viaRelay(d ServerDef) bool {
	return d.Auth == AuthOAuth || d.CatalogRef != nil
}

// relayServing counts the requests being served by the handlers of every relay of the process. A
// stop closes the connections and does not wait for their handlers, so a test waits for zero
// before it puts back a package variable a handler reads.
//
// A handler may not have counted itself yet when that zero is read. It therefore counts first and
// looks at its relay's stopped flag second, and the stop sets the flag first: a handler the wait
// could not see serves nothing.
var relayServing atomic.Int64

func relayHandler(key string, meter *meterStore, stopped *atomic.Bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relayServing.Add(1)
		defer relayServing.Add(-1)
		if stopped.Load() {
			relayFail(w, http.StatusServiceUnavailable, "the MCP relay is stopping")
			return
		}
		serveRelay(w, r, key, meter)
	})
}

func keysEqual(got, want string) bool {
	if want == "" {
		return false
	}
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func relayHostOK(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	return isLoopbackHost(strings.Trim(h, "[]"))
}

func relayFail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, "Agent Fleet: "+msg+"\n")
}

const consoleHint = "open the Agent Fleet Console, Settings > Connections > MCP servers, and sign in to this server again"

// relayGrantProblem is what the CLI is told when the grant cannot serve the request. It is a
// 502, not a 401: a CLI answers a 401 by trying OAuth against the relay's own origin, and a 403
// reads as a scope problem. 502 means "the upstream failed", which is true, and carries the text.
func relayGrantProblem(id string, err error) *relayProblem {
	switch {
	case errors.Is(err, ErrNotSignedIn), errors.Is(err, ErrSignInAgain):
		return &relayProblem{status: http.StatusBadGateway, msg: "this MCP server is not signed in (or its sign-in expired); " + consoleHint}
	case errors.Is(err, ErrCatalogPinUnconfirmed):
		return &relayProblem{status: http.StatusServiceUnavailable, msg: "the Control Plane could not confirm where this MCP server signs in now (" +
			OAuthErrCatalogPinUnconfirmed + "), so its sign-in is not used; try again shortly"}
	case errors.Is(err, ErrCatalogPinMoved):
		return &relayProblem{status: http.StatusBadGateway, msg: "the tenant's administrator changed where this MCP server signs in (" +
			OAuthErrCatalogPinMoved + "); " + consoleHint}
	case errors.Is(err, ErrMorePermission):
		return &relayProblem{status: http.StatusBadGateway, msg: "this MCP server's sign-in does not cover it as it is now (more permission needed); " + consoleHint}
	default:
		// The authorization server could not be reached or refused for another reason.
		log.Printf("mcp relay: %s: the grant could not be renewed", id)
		return &relayProblem{status: http.StatusBadGateway, msg: "the sign-in for this MCP server could not be renewed right now; try again, and if it persists " + consoleHint}
	}
}

// meter is the store of the relay serving r: calls are counted there, never in a later relay's.
func serveRelay(w http.ResponseWriter, r *http.Request, key string, meter *meterStore) {
	// Both gates answer the same bare 403 and look at nothing else first: a page that is
	// rebinding a name to 127.0.0.1, or a process that guessed the port, learns nothing.
	if !relayHostOK(r.Host) || !keysEqual(r.Header.Get(RelayKeyHeader), key) {
		relayFail(w, http.StatusForbidden, "forbidden")
		return
	}
	switch r.Method {
	case http.MethodPost, http.MethodGet, http.MethodDelete:
	default:
		w.Header().Set("Allow", "POST, GET, DELETE")
		relayFail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, relayPathPrefix)
	if !strings.HasPrefix(r.URL.Path, relayPathPrefix) || !relayIDRe.MatchString(id) {
		relayFail(w, http.StatusNotFound, "no such MCP server")
		return
	}
	def, target, err := relayTarget(id)
	if err != nil {
		relayFail(w, http.StatusNotFound, err.Error())
		return
	}

	// The sign-in the request may be sent as: any, unless a source pinned one (source.go).
	gen, ok := boundGen(def, r.Header.Get(relayBindHeader))
	if !ok {
		relayChanged(id).write(w)
		return
	}
	fromSource := relayVia(r) == callerSource

	var body []byte
	if r.Body != nil && r.Method == http.MethodPost {
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, relayMaxBody))
		if err != nil {
			relayFail(w, http.StatusRequestEntityTooLarge, "the request is too large to relay")
			return
		}
	}

	// Sorted before anything is forwarded, for every definition (ADR 0149 decision 1). A POST is
	// counted only once it is certain to be forwarded: what the checks below refuse never is.
	var post postClass
	var mc *meterCall
	// The detail row is made on every way out once the call is over (meter_log.go).
	defer func() { mc.finish() }()
	if r.Method == http.MethodPost {
		switch post = classifyPOST(r.Header, body); {
		case post.toolCall():
			id, _ := watchedCallID(body)
			tool := post.tool
			if fromSource {
				tool = sourceToolLabel(tool)
			}
			mc = newMeterCall(meter, def, tool, true, id, r.Header, body).from(r, body, false)
		case post.kind == postUnclassifiable:
			mc = newMeterCall(meter, def, "", false, nil, r.Header, body)
		}
	}

	if def.Elicitation == ElicitationRelay && r.Method == http.MethodPost {
		// The relay has to read every tool call of this server: one it cannot read would reach
		// the server with the CLI's own capabilities, and its confirmation the CLI's own way.
		if contentEncoded(r.Header) {
			relayFail(w, http.StatusUnsupportedMediaType, "the relay reads this MCP server's requests and cannot read a compressed one")
			return
		}
		switch call, verdict, why := readFlagged(body); verdict {
		case flaggedRefuse:
			relayRefuse(w, why)
			return
		case flaggedElicit:
			if fromSource {
				// The Assistant's sources read with nobody watching: the server is told of no
				// elicitation capability, so a call that needs a confirmation ends at the caller
				// instead of waiting for a person. Never more permissive than the held path, so a
				// session that names this caller in the URL gains nothing.
				body = call.plain
				break
			}
			// What is sent is the rewritten body, and it alone decides: a tool call, or an
			// unclassifiable POST that is never counted as one (ADR 0149 decision 1).
			sent := classifyPOST(r.Header, call.body)
			mc = newMeterCall(meter, def, call.tool, sent.toolCall(), call.id, r.Header, call.body).from(r, call.body, true)
			serveElicitingCall(w, r, def, target, call, mc)
			return
		}
	}

	// A tool call whose confirmation request the relay must read is sent for plain bytes, as the
	// held path does: a compressed stream cannot be read.
	guard := def.Elicitation == ElicitationRelay && isToolsCall(body)
	up := r
	if guard {
		up = r.Clone(r.Context())
		up.Header.Set("Accept-Encoding", "identity")
	}
	resp, p := relayExchange(r.Context(), up, def, target, body, &gen, mc)
	if p != nil {
		mc.end(problemOutcome(mc, p))
		p.write(w)
		return
	}
	var callID json.RawMessage
	if r.Method == http.MethodPost {
		callID, _ = watchedCallID(body)
	}
	relayFinish(w, r, id, resp, callID, callKey(body), gen, target.String(), guard, mc)
}

// problemOutcome is how a counted call that ended on a relay problem is logged: unknown when the
// CLI left or the deadline cut the write, so whether the server ran it cannot be told.
func problemOutcome(mc *meterCall, p *relayProblem) string {
	if p.status == 0 || mc.deadlineHit() {
		return outcomeUnknown
	}
	return outcomeUpstreamError
}

// relayProblem is a request the relay could not complete: the status and text the CLI is told.
// A zero status means the CLI went away and is told nothing. With result set, the CLI is told a
// complete JSON-RPC result for the request id instead, with 200 (a tool call a daily limit
// refused: a CLI may retry a 429 or read it as a broken transport, ADR 0149 decision 5).
type relayProblem struct {
	status int
	msg    string
	id     json.RawMessage
	result json.RawMessage
}

func (p *relayProblem) write(w http.ResponseWriter) {
	switch {
	case p.result != nil:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rawObject(map[string]json.RawMessage{"jsonrpc": json.RawMessage(`"2.0"`), "id": p.id, "result": p.result}))
	case p.status != 0:
		relayFail(w, p.status, p.msg)
	}
}

// relayExchange sends body to target with the grant's token, renewing it once on a 401, and
// returns the server's answer. A non-nil problem means there is none.
//
// gen, when not nil, binds the exchange to one sign-in: empty, it is set to the generation of the
// grant used; set, a token of any other sign-in is refused (a call confirmed for one account must
// not be sent as another signed in at the same URL meanwhile).
//
// mc, when not nil, is what the counter sees of this exchange: a tool call's reservation is taken
// once a usable token is held, before the first attempt, and every later attempt shares it.
func relayExchange(ctx context.Context, r *http.Request, def ServerDef, target *url.URL, body []byte, gen *string, mc *meterCall) (*http.Response, *relayProblem) {
	id := def.ID
	if catalogOpen(def) {
		return relayOpenExchange(ctx, r, def, target, body, mc)
	}
	bound := func(res, g string) *relayProblem {
		if !relayBound(res, target) {
			return relayChanged(id)
		}
		if gen != nil {
			if *gen == "" {
				*gen = g
			} else if *gen != g {
				return relayChanged(id)
			}
		}
		return nil
	}
	token, res, g, err := refreshGrantGen(ctx, id, "")
	if err != nil {
		return nil, relayGrantProblem(id, err)
	}
	if p := bound(res, g); p != nil {
		return nil, p
	}
	fctx, metered, p := mc.firstAttempt(ctx)
	if p != nil {
		return nil, p
	}
	mc.attribute()
	resp, err := relayForwardFenced(fctx, id, g, res, r, target, body, token)
	if metered != nil {
		metered(resp, err)
	}
	if errors.Is(err, errGrantMoved) {
		return nil, relayChanged(id)
	}
	if err != nil {
		if mc.deadlineHit() && ctx.Err() == nil {
			log.Printf("mcp relay: %s: the call could not be sent within %s", id, meterWriteDeadline)
			return nil, relayTooSlow
		}
		return nil, relayUpstreamDown(r, id, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		// Once: the token the server just refused is named, so a caller that already renewed
		// it is not followed by a second renewal, and a second 401 ends the exchange.
		next, res, g, rerr := refreshGrantGen(ctx, id, token)
		if rerr != nil {
			return nil, relayGrantProblem(id, rerr)
		}
		// The server may have been re-pointed or signed in again while the first attempt was
		// out: the renewed token is for whatever grant exists now, the target is the old URL.
		if p := bound(res, g); p != nil {
			return nil, p
		}
		// The retry shares the call's reservation: it is already counted.
		if resp, err = relayForwardFenced(ctx, id, g, res, r, target, body, next); errors.Is(err, errGrantMoved) {
			return nil, relayChanged(id)
		} else if err != nil {
			return nil, relayUpstreamDown(r, id, err)
		}
		if resp.StatusCode == http.StatusUnauthorized {
			_ = resp.Body.Close()
			return nil, &relayProblem{status: http.StatusBadGateway, msg: "the MCP server refused the renewed sign-in; " + consoleHint}
		}
	}
	return resp, nil
}

// relayFinish passes the server's answer on to the CLI, minus what the relay never forwards.
//
// guardElicit: the request is a tools/call of a definition the relay holds confirmations for, and
// the relay did not hold it (relay_watch.go refuseElicitation).
//
// callID, when set, is the id of the JSON-RPC request this answers: a 2xx that is not a 200 carries
// no response for it, and a stream must end with one (relay_watch.go).
//
// mc, when it is a tool call, is told how the call ended, for the detail log.
func relayFinish(w http.ResponseWriter, r *http.Request, id string, resp *http.Response, callID json.RawMessage, key, gen, resource string, guardElicit bool, mc *meterCall) {
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		mc.end(outcomeUpstreamError)
		relayFail(w, http.StatusBadGateway, relayRedirectMsg)
		return
	}
	// Judged from the address the call went to, which is already checked against the sign-in.
	google := googleHost(resource)
	if resp.StatusCode == http.StatusForbidden {
		// A refusal with a reason the relay can name is told to the CLI as text, never as a 403 it
		// would read as a sign-in problem (relay_refusal.go). A Google event stream is not read
		// ahead (the watch below reads it as it passes); its challenge still counts.
		mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		// Only a stream the watch below will read is spared the read-ahead; anything else keeps the
		// body-based judgement.
		watched := google && mt == "text/event-stream" && key != "" && len(callID) > 0 && !contentEncoded(resp.Header)
		if p := refusalOf(id, resp, key, gen, resource, watched); p != nil {
			mc.end(outcomeUpstreamError)
			p.write(w)
			return
		}
		// An unnamed 403 still records a named step-up, as it always did, for the same sign-in only.
		noteInsufficientScope(id, resp.Header.Values("Www-Authenticate"), gen, resource)
	}
	// Only a Google server's answers are read for the disabled-service answer (relay_refusal.go):
	// the sentence is free text, so it counts only from a host that can say it.
	var watch *respWatch
	if len(callID) > 0 {
		if resp.StatusCode/100 == 2 && resp.StatusCode != http.StatusOK {
			mc.end(outcomeUpstreamError)
			relayFail(w, http.StatusBadGateway, "the MCP server answered HTTP "+strconv.Itoa(resp.StatusCode)+" to a request, which carries no response")
			return
		}
		// A server that compresses a stream it was asked not to compress cannot be guarded: an error
		// now, before any header, rather than a confirmation request that reaches the CLI unread.
		if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); guardElicit && resp.StatusCode == http.StatusOK && mt == "text/event-stream" && contentEncoded(resp.Header) {
			mc.end(outcomeUnknown)
			relayFail(w, http.StatusBadGateway, "the MCP server compressed an answer the relay has to read for confirmation requests")
			return
		}
		// A compressed stream is passed through untouched (relayTransport) and cannot be read here.
		if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); resp.StatusCode == http.StatusOK && mt == "text/event-stream" && !contentEncoded(resp.Header) {
			watch = newRespWatch(callID)
			watch.guardElicit = guardElicit
			watch.fromSource = relayVia(r) == callerSource
			watch.classify = google
		}
	}
	// A refusal is resolved by a success of the request it answered, read from the answer: an
	// initialize, a notification, an error or another tool says nothing about it.
	if watch == nil && resp.StatusCode == http.StatusOK && key != "" && len(callID) > 0 && !contentEncoded(resp.Header) {
		if google || relayHasRefusalFor(id, key) {
			mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
			watch = newObserveWatch(callID, mt == "text/event-stream")
			watch.classify = google
		}
	}
	// An error status is read for the disabled-service answer too, and only for that: an error
	// answer never resolves a refusal.
	if watch == nil && google && resp.StatusCode >= 400 && key != "" && len(callID) > 0 && !contentEncoded(resp.Header) {
		mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		watch = newObserveWatch(callID, mt == "text/event-stream")
		watch.classify = true
	}
	if watch != nil && (resp.StatusCode == http.StatusOK || resp.StatusCode >= 400) {
		status := resp.StatusCode
		// Settled once, as soon as the answer for the call has been read: a stream the upstream keeps
		// open after it, or one that breaks, must not leave the row as it was.
		watch.onAnswered = func() {
			switch {
			case watch.succeeded && status == http.StatusOK:
				resolveRefusal(id, key, gen, resource)
			case watch.disabled && key != "":
				if status != http.StatusOK {
					log.Printf("mcp relay: %s: a disabled-service answer arrived with HTTP %d", id, status)
				}
				noteRefusal(id, disabledRefusal(watch.disabledService), key, gen, resource)
			}
		}
	}
	// A tool call's answer is read for its outcome even when nothing else reads it. Added after
	// the watches above are set up, so it never resolves or records a refusal.
	if watch == nil && mc.isToolCall() && len(callID) > 0 && !contentEncoded(resp.Header) {
		mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		watch = newObserveWatch(callID, mt == "text/event-stream")
	}
	relayCopyResponse(w, r, resp, watch)
	switch {
	case resp.StatusCode != http.StatusOK:
		// An HTTP error is the server's failure whatever its body holds, except a JSON-RPC error
		// for the call, which says more and is kept.
		if watch != nil && watch.outcome == outcomeRPCError {
			mc.end(outcomeRPCError)
		} else {
			mc.end(outcomeUpstreamError)
		}
	case watch != nil && watch.outcome != "":
		mc.end(watch.outcome)
	}
}

// relayHasRefusalFor reports whether server id shows a refusal of the request key.
func relayHasRefusalFor(id, key string) bool {
	lr := LastRefusal(id)
	return lr != nil && lr.key == key
}

const relayRedirectMsg = "the MCP server answered with a redirect, which the relay does not follow; check the registered URL"

// relayBound reports whether a token made for resource may be sent to target. The token and the
// destination come from two reads of the store; this is the check that they are the same
// registration, so a URL changed or a sign-in redone between them can never send a token to a
// host it was not issued for. Nothing else is trusted to close that window.
func relayBound(resource string, target *url.URL) bool {
	a, ok1 := canonicalResource(resource)
	b, ok2 := canonicalResource(target.String())
	return ok1 && ok2 && a == b
}

func relayChanged(id string) *relayProblem {
	log.Printf("mcp relay: %s: the registered URL and the sign-in no longer match", id)
	return &relayProblem{status: http.StatusBadGateway, msg: "this MCP server's address or sign-in changed while the request was in flight; " + consoleHint}
}

// noteInsufficientScope records a 403 whose challenge says insufficient_scope, with the scope it
// asked for, so the Console can offer to sign in again with it. The challenge itself is dropped
// by the caller either way: passed on, it would be the very thing that sends a CLI into its own
// step-up flow against the relay. The CLI still sees the 403 and the server's body.
func noteInsufficientScope(id string, challenges []string, gen, resource string) {
	for _, c := range parseBearerChallenges(challenges) {
		if strings.EqualFold(c.errCode, "insufficient_scope") && strings.TrimSpace(c.scope) != "" {
			if err := noteInsufficientScopeGen(id, c.scope, gen, resource); err != nil {
				log.Printf("mcp relay: %s: the scope request could not be recorded", id)
			}
			return
		}
	}
}

// relayTarget resolves the registered URL to forward to. The id is looked up in the effective
// registry, so a member's own row and a tenant-distributed one are relayed alike (a member's
// opt-out reads as switched off), and a path that names anything else (a builtin, a server with
// a static header, a user row shadowed by a tenant one) is not a relayed server.
func relayTarget(id string) (ServerDef, *url.URL, error) {
	reg, err := Load()
	if err != nil {
		return ServerDef{}, nil, errors.New("the credential store could not be read")
	}
	for _, d := range reg.Servers {
		if d.ID != id || !(d.Auth == AuthOAuth || catalogOpen(d)) || d.Transport != TransportHTTP || catalogRefLost(d) {
			continue
		}
		if !d.Enabled {
			return ServerDef{}, nil, errors.New("this MCP server is switched off")
		}
		u, perr := url.Parse(d.URL)
		if perr != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return ServerDef{}, nil, errors.New("this MCP server's URL is not usable")
		}
		return d, u, nil
	}
	return ServerDef{}, nil, errors.New("no such MCP server")
}

// Hop-by-hop headers (RFC 9110 §7.6.1) plus what the relay owns itself.
var relayHopHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Connection": true, "Proxy-Authenticate": true,
	"Proxy-Authorization": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
}

// relayRequestDrop are the request headers that must not reach the server: the CLI's own
// credentials, the relay key, and forwarding metadata that would tell the server about the relay.
// Expect is the CLI's question to the relay, which has read the whole body already. Passed on, it
// lets the server refuse before the body is sent, and the call counter sees a request it cannot
// tell from one sent whole (ADR 0149 decision 2).
var relayRequestDrop = map[string]bool{
	"Authorization": true, "Cookie": true, "Host": true, "Content-Length": true,
	"Origin": true, "Referer": true, "Forwarded": true, "Expect": true,
	relayBindHeader: true,
}

func relayDropRequestHeader(name string) bool {
	c := http.CanonicalHeaderKey(name)
	return relayHopHeaders[c] || relayRequestDrop[c] || c == http.CanonicalHeaderKey(RelayKeyHeader) ||
		strings.HasPrefix(c, "X-Forwarded-")
}

// relayTransport is the process's default transport (the workspace's own egress, with its
// proxy and so its allowlist, exactly as the probe) with compression passed through untouched.
func relayTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true
	return t
}

// relayHTTP is the relay's client. No Timeout: an SSE stream lives as long as the session, and
// the request's context ends it. A test swaps it.
var relayHTTP = &http.Client{
	Transport:     relayTransport(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// relayForward sends the CLI's request on with the bearer token, or, for a definition without
// one, with its static headers.
func relayForward(ctx context.Context, client *http.Client, in *http.Request, target *url.URL, body []byte, token string, static map[string]string) (*http.Response, error) {
	req, err := relayRequest(ctx, in, target, body, token, static)
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}

// relayForwardFenced is relayForward for a bearer of the sign-in gen issued for resource: it is
// sent only while that sign-in still serves the definition as it is now, over the network the
// definition is reached by now (sendFenced).
func relayForwardFenced(ctx context.Context, id, gen, resource string, in *http.Request, target *url.URL, body []byte, token string) (*http.Response, error) {
	req, err := relayRequest(ctx, in, target, body, token, nil)
	if err != nil {
		return nil, err
	}
	return sendFenced(req, id, gen, resource, relayHTTP, relayCatalogHTTP,
		func() error { return sourceFence(in, id) })
}

// relayRequest is the request relayForward sends.
func relayRequest(ctx context.Context, in *http.Request, target *url.URL, body []byte, token string, static map[string]string) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, in.Method, target.String(), rd)
	if err != nil {
		return nil, err
	}
	// Names listed in Connection are hop-by-hop too.
	extra := map[string]bool{}
	for _, v := range in.Header.Values("Connection") {
		for _, f := range strings.Split(v, ",") {
			extra[http.CanonicalHeaderKey(strings.TrimSpace(f))] = true
		}
	}
	for k, vs := range in.Header {
		if relayDropRequestHeader(k) || extra[http.CanonicalHeaderKey(k)] {
			continue
		}
		req.Header[k] = append([]string(nil), vs...)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range static {
		req.Header.Set(k, v)
	}
	return req, nil
}

// relayCatalogHTTP is relayHTTP under the catalog's network rules (catalog_net.go), for the
// definitions added from the MCP catalog.
var relayCatalogHTTP = func() *http.Client {
	t := catalogTransport(func(t *http.Transport) { t.DisableCompression = true })
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}()

func relayClientFor(d ServerDef) *http.Client {
	if d.CatalogRef != nil {
		return relayCatalogHTTP
	}
	return relayHTTP
}

// relayOpenExchange forwards a call of a catalog definition the add found no OAuth for. A 401 is
// not passed on: the server now asks for a sign-in the add did not see, and its authorization
// server has to be confirmed by the member (ConfirmCatalogIssuer) before anyone signs in there.
// Passed on, its challenge would start the CLI's own sign-in.
func relayOpenExchange(ctx context.Context, r *http.Request, def ServerDef, target *url.URL, body []byte, mc *meterCall) (*http.Response, *relayProblem) {
	fctx, metered, p := mc.firstAttempt(ctx)
	if p != nil {
		return nil, p
	}
	mc.attribute()
	if err := sourceFence(r, def.ID); err != nil {
		if metered != nil {
			metered(nil, err) // gives the reservation back: no connection was asked for
		}
		return nil, relayChanged(def.ID)
	}
	resp, err := relayForward(fctx, relayClientFor(def), r, target, body, "", def.Headers)
	if metered != nil {
		metered(resp, err)
	}
	if err != nil {
		if mc.deadlineHit() && ctx.Err() == nil {
			return nil, relayTooSlow
		}
		return nil, relayUpstreamDown(r, def.ID, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		return nil, &relayProblem{status: http.StatusBadGateway, msg: catalogSignInMsg}
	}
	return resp, nil
}

const catalogSignInMsg = "this MCP server now asks for a sign-in it did not ask for when it was added from the MCP catalog; " +
	"open it in the Console and confirm its authorization server first"

func relayUpstreamDown(r *http.Request, id string, err error) *relayProblem {
	if errors.Is(err, context.Canceled) {
		return &relayProblem{} // the CLI went away
	}
	// url.Error's text carries the full URL; log the cause only.
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if relayVia(r) == callerSource {
		// A source's failures name no text of the server's: a malformed answer is quoted in err.
		log.Printf("mcp relay: %s: upstream: the request failed", id)
	} else {
		log.Printf("mcp relay: %s: upstream: %v", id, err)
	}
	return &relayProblem{status: http.StatusBadGateway, msg: "the MCP server could not be reached"}
}

func relayCopyResponse(w http.ResponseWriter, r *http.Request, resp *http.Response, watch *respWatch) {
	copyResponseHeaders(w.Header(), resp.Header)
	if watch != nil && !watch.observe {
		// The relay may have to append an event, which a declared length or a digest would forbid.
		w.Header().Del("Content-Length")
		for _, h := range digestHeaders {
			w.Header().Del(h)
		}
	}
	w.WriteHeader(resp.StatusCode)
	rc := http.NewResponseController(w)
	// An SSE stream may send its headers and then wait for the first event: the CLI has to see
	// the 200 now, not with the first byte.
	_ = rc.Flush()
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if watch != nil && watch.guardElicit {
				refuse, werr := watch.writeGuarded(w, buf[:n], func() { _ = rc.Flush() })
				if werr != nil {
					return
				}
				if refuse != refuseNone {
					watch.refuseElicitation(w, func() { _ = rc.Flush() }, refuse)
					return
				}
			} else {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
				_ = rc.Flush()
				watch.feed(buf[:n])
			}
		}
		if err == io.EOF {
			if watch != nil {
				watch.flushPending(w, func() { _ = rc.Flush() })
			}
			watch.finish(w, func() { _ = rc.Flush() })
			return
		}
		if err != nil {
			if r.Context().Err() == nil {
				// The upstream stream broke after the headers went out: end the CLI's
				// connection abnormally so it reconnects, rather than a clean EOF it would
				// take for a complete response.
				panic(http.ErrAbortHandler)
			}
			return
		}
	}
}
