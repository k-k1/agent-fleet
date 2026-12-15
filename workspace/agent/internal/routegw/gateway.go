package routegw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/awsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// RouteBedrock is the only route this gateway serves so far (ADR 0128 P2a).
const RouteBedrock = "bedrock"

// Deps is everything the gateway reads from outside itself, so a test drives every check with
// fakes and the Agent wires the real ones (Wire).
type Deps struct {
	Registry *Registry
	Now      func() time.Time
	// ReadMeta reads a session's stored meta: its existence, incarnation and selection.
	ReadMeta func(name string) (session.Meta, bool)
	// Settings is the member's Settings profiles as fresh as the Agent can make them; ok false
	// means it cannot say (the CP has been unreachable too long), and the call is refused.
	Settings func() (map[string]awsx.Profile, bool)
	// FreshSettings is Settings from a pull that began after the call: what a create, a start and
	// a credential resolution are checked against, so a profile edit, unmark or delete the member
	// saved before them is enforced at once rather than after Settings' interval. Nil: Settings.
	FreshSettings func() (map[string]awsx.Profile, bool)
	// Held and Ask are ADR 0126's approval: Held reads a grant without waiting; Ask files the
	// request so the member sees it.
	Held func(settings map[string]awsx.Profile, profile string, m session.Meta, now time.Time) bool
	Ask  func(settings map[string]awsx.Profile, profile, sessionName, what string) error
	// Credentials resolves the profile's credentials the way af-aws-exec does, never logging in.
	Credentials func(p awsx.Profile, region string, settings map[string]awsx.Profile) (awsx.RouteCredentials, error)
	// Append writes ledger rows.
	Append func([]usagex.Record) error
	// SpoolDir keeps the rows Append refused until a sweep gets them in (spool.go).
	SpoolDir string
	// Endpoint is the upstream base URL for a region (a test points it at a fake).
	Endpoint func(region string) string
	Client   *http.Client
	// CPClient carries the calls forwarded to the Control Plane's route gateway (cpClient).
	CPClient *http.Client
	// Socket is the Unix socket a session is told to call; set by Start once it listens.
	Socket func() string
	// Loopback is the base URL of the loopback TCP listener ("http://127.0.0.1:<port>"), for a
	// harness that cannot use a Unix socket; set by Start once it listens, "" when it does not.
	Loopback func() string
	// Roots is the root processes of a session's running runtime (its launch pane's process),
	// none when it is not running. A call is served only to a process in that tree, and a token
	// is renewed only while there is one.
	Roots func(session string) []int
	// ProcRoot is where process parents are read (/proc; a test may point it elsewhere).
	ProcRoot string
	// CP is the Control Plane's side of the provided routes (cproutes.go); nil refuses them.
	CP CPRoutes
}

// Gateway checks and forwards model calls.
type Gateway struct {
	d Deps

	askMu sync.Mutex
	asked map[string]time.Time // session|profile id → last time a request was filed

	spool *rowSpool

	credMu sync.Mutex
	creds  map[string]cachedCreds
	flight map[string]*credFlight

	prov provState
}

type cachedCreds struct {
	c      awsx.RouteCredentials
	usable time.Time // use until
}

// credReserve is how long before their expiry cached credentials stop being used.
const credReserve = 5 * time.Minute

// credMaxAge bounds credentials that report no expiry.
const credMaxAge = 5 * time.Minute

// credShortReuse is how long credentials already inside credReserve are reused (credUsableUntil).
const credShortReuse = 30 * time.Second

// askEvery is how often one session's call may file a confirmation request: a harness that
// retries a refused call must not put a card back every time.
const askEvery = 10 * time.Second

// New returns a gateway over d.
func New(d Deps) *Gateway {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Registry == nil {
		d.Registry = NewRegistry(d.Now)
	}
	if d.Held == nil {
		d.Held = awsx.ApprovalHeld
	}
	if d.Ask == nil {
		d.Ask = awsx.AskApproval
	}
	if d.ReadMeta == nil {
		d.ReadMeta = session.ReadMeta
	}
	if d.Append == nil {
		d.Append = usagex.AppendRows
	}
	if d.SpoolDir == "" {
		d.SpoolDir = filepath.Join(paths.AgentStateDir(), "route-gateway-spool")
	}
	if d.Endpoint == nil {
		d.Endpoint = bedrockEndpoint
	}
	if d.Client == nil {
		d.Client = upstreamClient()
	}
	if d.CPClient == nil {
		d.CPClient = cpClient()
	}
	if d.FreshSettings == nil {
		d.FreshSettings = d.Settings
	}
	if d.Roots == nil {
		d.Roots = func(string) []int { return nil }
	}
	if d.ProcRoot == "" {
		d.ProcRoot = "/proc"
	}
	return &Gateway{d: d, asked: map[string]time.Time{}, creds: map[string]cachedCreds{}, flight: map[string]*credFlight{},
		spool: &rowSpool{dir: d.SpoolDir, append: d.Append},
		prov:  provState{toks: map[string]heldCPToken{}, checks: map[string]cachedCheck{}}}
}

// Registry is the gateway's token registry.
func (g *Gateway) Registry() *Registry { return g.d.Registry }

// refusal is why a call or an issue was refused: an HTTP status, a stable code and a message
// the member can act on. It never carries a token or a credential.
type refusal struct {
	status int
	code   string
	msg    string
}

func (r *refusal) Error() string { return r.msg }

var regionRe = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)

// connection is what a selection resolves to: the profile and the region the calls go to.
type connection struct {
	profile  awsx.Profile
	region   string
	settings map[string]awsx.Profile
}

// resolve is the part of the check that depends on Settings and the selection alone, shared by
// issuing a token and by every call: the selection is this route on this connection, the profile
// is one of the member's own, marked as a model route, and a region is known. fresh reads
// Settings through FreshSettings rather than the interval-capped Settings.
func (g *Gateway) resolve(sel *routes.Selection, fresh bool) (connection, *refusal) {
	if sel == nil || sel.Route != RouteBedrock {
		return connection{}, &refusal{http.StatusUnauthorized, routes.CodeBadRoute, "the session does not select the bedrock route"}
	}
	id, region, bound, ok := routes.ParseBoundAWSConnection(sel.Connection)
	if !ok {
		return connection{}, &refusal{http.StatusUnauthorized, routes.CodeRouteUnavailable, "the session's route connection is not an AWS profile reference"}
	}
	read := g.d.Settings
	if fresh {
		read = g.d.FreshSettings
	}
	settings, ok := read()
	if !ok {
		return connection{}, &refusal{http.StatusServiceUnavailable, routes.CodeRouteUnavailable,
			"the Agent cannot read the AWS profiles in Settings right now; the route is refused until it can"}
	}
	p, ok := awsx.ProfileByID(settings, id)
	if !ok {
		// Another member's profile and a deleted one look the same from here, on purpose: a
		// member's profiles are theirs alone to use (ADR 0128 decision 12).
		return connection{}, &refusal{http.StatusForbidden, routes.CodeRouteForbidden,
			"the route's AWS profile is not one of your Settings profiles (it was deleted, or is not yours)"}
	}
	if !p.ModelRoute {
		return connection{}, &refusal{http.StatusForbidden, routes.CodeRouteForbidden, fmt.Sprintf(
			"profile %q is not marked as a model route; mark it in Settings > AWS profiles/SSM (it must carry only bedrock:InvokeModel*)", p.Name)}
	}
	if region == "" {
		region = p.Region
	}
	if !regionRe.MatchString(region) || strings.HasPrefix(region, "cn-") {
		return connection{}, &refusal{http.StatusForbidden, routes.CodeRouteUnavailable, fmt.Sprintf(
			"no usable AWS region for profile %q (%q); set the profile's default region in Settings", p.Name, region)}
	}
	c := connection{profile: p, region: region, settings: settings}
	if bound != "" && bound != c.fingerprint() {
		return connection{}, &refusal{http.StatusConflict, "route_connection_changed", fmt.Sprintf(
			"profile %q changed in Settings since this session was started on it (account, role, sign-in or region); "+
				"a session never moves to another account. Start a new session on the profile as it is now", p.Name)}
	}
	return c, nil
}

// fingerprint identifies the profile's identity and the region the calls go to, without
// revealing either: what a stored selection is bound to (routes.BindAWSConnection).
func (c connection) fingerprint() string {
	h := sha256.Sum256([]byte(awsx.ProfileIdentity(c.settings, c.profile) + "\x00" + c.region))
	return hex.EncodeToString(h[:])[:16]
}

// Bind is agents.RouteGateway's: the stored form of an accepted selection, bound to the profile's
// identity and the region as they are now (an empty region becomes the profile's own). A
// selection already bound is accepted only while its binding still holds, so a session forked or
// recreated from one keeps the account it started on.
func (g *Gateway) Bind(sel agents.RouteSelection) (agents.RouteSelection, *agents.RouteRefusal) {
	if isProvided(sel.Route) {
		return g.bindProvided(sel)
	}
	c, ref := g.resolve(&sel, true)
	if ref != nil {
		return sel, &agents.RouteRefusal{Status: ref.status, Code: ref.code, Message: ref.msg}
	}
	sel.Connection = routes.BindAWSConnection(c.profile.ID, c.region, c.fingerprint())
	return sel, nil
}

// Issue mints the token a session's launch hands to its harness, after the same checks every
// call repeats. m is the session's stored meta: the selection is read from it, never from the
// caller, so a token can only be had for the connection the session actually selected. Only the
// Agent's own launch code calls it; there is no HTTP route that mints, because the Agent's HTTP
// token is in every session's shell.
func (g *Gateway) Issue(m session.Meta) (Issued, *agents.RouteRefusal) {
	return g.issue(m, transportUnix)
}

// LoopbackReady implements agents.RouteLoopback.
func (g *Gateway) LoopbackReady() bool { return g.d.Loopback != nil && g.d.Loopback() != "" }

// IssueLoopback is Issue for a harness that can only speak TCP (opencode): the token is served
// on the loopback port only, to a caller /proc attributes to the session's tree (peer_tcp.go),
// and the grant's BaseURL is that port.
func (g *Gateway) IssueLoopback(m session.Meta) (Issued, *agents.RouteRefusal) {
	return g.issue(m, transportTCP)
}

func (g *Gateway) issue(m session.Meta, transport string) (Issued, *agents.RouteRefusal) {
	if m.Route != nil && isProvided(m.Route.Route) {
		return g.issueProvided(m, transport)
	}
	c, ref := g.resolve(m.Route, true)
	if ref != nil {
		return Issued{}, &agents.RouteRefusal{Status: ref.status, Code: ref.code, Message: ref.msg}
	}
	// Only a bound selection is issued for: an unbound one would follow the profile's current
	// identity at every launch, so an edit in Settings would move the session to another account.
	if _, _, fp, ok := routes.ParseBoundAWSConnection(selConnection(m)); !ok || fp == "" {
		return Issued{}, &agents.RouteRefusal{Status: http.StatusConflict, Code: routes.CodeRouteUnavailable,
			Message: "this session's bedrock connection is not bound to a profile identity; start a new session on the bedrock route"}
	}
	// A profile that asks before use (ADR 0126) is asked now, at the launch, so the card is
	// waiting when the first model call comes; that call is still refused until it is allowed.
	if !g.d.Held(c.settings, c.profile.Name, m, g.d.Now()) {
		_ = g.approvalRefusal(c, m)
	}
	inc := awsx.Incarnation(m)
	b := Binding{Session: m.Name, Incarnation: inc, Route: RouteBedrock, Connection: m.Route.Connection,
		ProfileID: c.profile.ID, Region: c.region, Identity: awsx.ProfileIdentity(c.settings, c.profile), Model: pinnedModel(m), Transport: transport}
	sock, base, listening := "", SocketBaseURL, false
	switch {
	case transport == transportTCP && g.d.Loopback != nil:
		base = g.d.Loopback()
		listening = base != ""
	case transport != transportTCP && g.d.Socket != nil:
		sock = g.d.Socket()
		listening = sock != ""
	}
	if !listening {
		return Issued{}, &agents.RouteRefusal{Status: http.StatusServiceUnavailable, Code: routes.CodeRouteUnavailable,
			Message: "the route gateway is not listening"}
	}
	tok, exp, err := g.d.Registry.Mint(b, TokenTTL)
	if err != nil {
		return Issued{}, &agents.RouteRefusal{Status: http.StatusInternalServerError, Code: routes.CodeRouteUnavailable, Message: err.Error()}
	}
	return Issued{Socket: sock, BaseURL: base, Token: tok, Region: c.region, Expires: exp}, nil
}

// pinnedModel is the model id a session's calls are held to: its model when that is a bare
// Bedrock model id (routes.ParseBedrockModelID), which is what the claude bedrock route requires
// and pins for every call the CLI makes. A model in another form (opencode's
// "amazon-bedrock/<id>", where the harness picks among its own catalogue) pins nothing.
//
// Holding the calls to it here, not only in the CLI's settings, is what makes "the session runs
// on the model the member chose" hold whatever the CLI does: a later CLI that adds a tier
// variable, /model to an id the member types, or a subagent definition naming its own id is
// refused before it reaches Bedrock, instead of becoming another model on the member's bill.
func pinnedModel(m session.Meta) string {
	if _, err := routes.ParseBedrockModelID(m.Model); err != nil {
		return ""
	}
	return m.Model
}

// SocketBaseURL is the base URL a harness is given beside the socket. The connection goes to
// the socket whatever the URL says; the host is one that never resolves, so a harness that
// ignored the socket would fail visibly instead of handing the bearer to whatever listens on
// a loopback port.
const SocketBaseURL = "http://af-route-gateway.invalid"

func selConnection(m session.Meta) string {
	if m.Route == nil {
		return ""
	}
	return m.Route.Connection
}

// Issued is what a launch gets (agents.RouteGrant).
type Issued = agents.RouteGrant

var _ agents.RouteGateway = (*Gateway)(nil)

// CheckRoute is agents.RouteChecker for the bedrock route: the live half of ADR 0128 decision 12
// for a selection, before anything starts. The model is not checked here: Bedrock's model list
// is per account and region and the gateway never calls it.
func (g *Gateway) CheckRoute(_ context.Context, sel agents.RouteSelection, model string) *agents.RouteRefusal {
	if isProvided(sel.Route) {
		return g.checkProvided(sel, model)
	}
	if _, ref := g.resolve(&sel, true); ref != nil {
		return &agents.RouteRefusal{Status: ref.status, Code: ref.code, Message: ref.msg}
	}
	return nil
}

// call is a call that passed every check.
type call struct {
	b     Binding
	meta  session.Meta
	conn  connection
	token string
	// provided: forwarded to the CP (cproutes.go), never signed here.
	provided bool
}

// authorize is the check every upstream call runs, in this order, and the reason a token is
// revoked on the spot: it is what makes "revoked when the session ends, the selection changes or
// the connection changes" take effect on the next call, not on a timer. caller is the calling
// process as pinned at accept (ok false: unknown) and transport the listener it came in on.
// fresh reads Settings through FreshSettings: what a call that is about to resolve credentials
// is checked with (credentials says when).
func (g *Gateway) authorize(token string, caller procID, transport string, callerOK, fresh bool) (*call, *refusal) {
	b, ok := g.d.Registry.Lookup(token)
	if !ok {
		return nil, &refusal{http.StatusUnauthorized, "route_token_invalid", "the route token is unknown, expired or revoked; restart the session"}
	}
	// Before anything that reads the owner's state or files an approval request on its behalf.
	// The token is not revoked: a process that only read it must not be able to end the owner's
	// route by presenting it. A token is served only on the transport it was issued for.
	if !callerOK || transport != bindingTransport(b) || !inTree(g.d.ProcRoot, caller, g.d.Roots(b.Session)) {
		return nil, &refusal{http.StatusUnauthorized, "route_caller_forbidden",
			"this route token belongs to another session's process; only the session it was issued to may use it"}
	}
	revoke := func(status int, code, msg string) (*call, *refusal) {
		g.d.Registry.Revoke(token)
		return nil, &refusal{status, code, msg}
	}
	m, ok := g.d.ReadMeta(b.Session)
	if !ok || awsx.Incarnation(m) != b.Incarnation {
		return revoke(http.StatusUnauthorized, "route_session_ended", "the session this route token belongs to has ended")
	}
	if m.Route == nil || m.Route.Route != b.Route || m.Route.Connection != b.Connection {
		return revoke(http.StatusUnauthorized, "route_selection_changed", "the session no longer selects this route connection")
	}
	if isProvided(b.Route) {
		// The CP checks the rest on every call: grant, source, contract and budget.
		return &call{b: b, meta: m, token: token, provided: true}, nil
	}
	c, ref := g.resolve(m.Route, fresh)
	if ref != nil {
		// A deleted profile, a lost mark and a bad region all end the token; only an unreadable
		// Settings list is left for the next call to settle.
		if ref.status == http.StatusServiceUnavailable {
			return nil, ref
		}
		return revoke(ref.status, ref.code, ref.msg)
	}
	if c.profile.ID != b.ProfileID || awsx.ProfileIdentity(c.settings, c.profile) != b.Identity || c.region != b.Region {
		return revoke(http.StatusUnauthorized, "route_connection_changed", fmt.Sprintf(
			"profile %q changed in Settings after this route token was issued; restart the session", c.profile.Name))
	}
	if !g.d.Held(c.settings, c.profile.Name, m, g.d.Now()) {
		return nil, g.approvalRefusal(c, m)
	}
	return &call{b: b, meta: m, conn: c, token: token}, nil
}

// bindingTransport is the transport b's token is served on; empty is the socket.
func bindingTransport(b Binding) string {
	if b.Transport == "" {
		return transportUnix
	}
	return b.Transport
}

// approvalRefusal files the confirmation request (at most once per askEvery per session and
// profile) and refuses the call. The token stays: the member's press is what lets it through.
func (g *Gateway) approvalRefusal(c connection, m session.Meta) *refusal {
	key := m.Name + "|" + c.profile.ID
	g.askMu.Lock()
	last, seen := g.asked[key]
	now := g.d.Now()
	due := !seen || now.Sub(last) >= askEvery
	if due {
		g.asked[key] = now
	}
	g.askMu.Unlock()
	msg := fmt.Sprintf("profile %q asks for confirmation before use; it is waiting in the Agent Fleet Console (try again after it is allowed)", c.profile.Name)
	if due {
		if err := g.d.Ask(c.settings, c.profile.Name, m.Name, "model route"); err != nil && errors.Is(err, awsx.ErrConfirmRequired) {
			msg = err.Error()
		}
	}
	return &refusal{http.StatusUnauthorized, "route_confirmation_required", msg}
}

func credKey(identity, region string) string { return identity + "|" + region }

// errNeedFresh is credentials' answer to a call checked against the interval-capped Settings
// when the credentials have to be resolved: the call is checked again with FreshSettings first.
var errNeedFresh = &refusal{http.StatusServiceUnavailable, routes.CodeRouteUnavailable, "settings must be read fresh"}

// credentials returns the call's credentials, from memory until shortly before they expire. The
// cache key is the profile's identity, so an edited profile never reads the old one's. fresh says
// c was authorized with FreshSettings; without it a cache miss resolves nothing and answers
// errNeedFresh, decided here under credMu rather than earlier, so time spent between the check and
// this point (reading the request body) can never put new credentials on a stale Settings copy.
func (g *Gateway) credentials(c *call, fresh bool) (awsx.RouteCredentials, *refusal) {
	key := credKey(c.b.Identity, c.conn.region)
	now := g.d.Now()
	g.credMu.Lock()
	if e, ok := g.creds[key]; ok && now.Before(e.usable) {
		g.credMu.Unlock()
		return e.c, nil
	}
	if !fresh {
		g.credMu.Unlock()
		return awsx.RouteCredentials{}, errNeedFresh
	}
	delete(g.creds, key)
	// One resolution per key at a time, outside credMu: it starts the AWS CLI, which can be slow,
	// and must not hold up other sessions' calls on other profiles.
	fl, running := g.flight[key]
	if !running {
		fl = &credFlight{done: make(chan struct{})}
		g.flight[key] = fl
	}
	g.credMu.Unlock()
	if running {
		<-fl.done
		return fl.c, fl.ref
	}
	// Publish in a defer: a panic in the resolution must not leave waiters blocked on fl.done.
	var cr awsx.RouteCredentials
	ref := &refusal{http.StatusBadGateway, "route_credentials_unavailable", "credential resolution failed"}
	defer func() {
		g.credMu.Lock()
		if ref == nil {
			usable := credUsableUntil(now, cr.Expires)
			if now.Before(usable) {
				g.creds[key] = cachedCreds{c: cr, usable: usable}
			}
		}
		delete(g.flight, key)
		fl.c, fl.ref = cr, ref
		g.credMu.Unlock()
		close(fl.done)
	}()
	var err error
	cr, err = g.d.Credentials(c.conn.profile, c.conn.region, c.conn.settings)
	switch {
	case err == nil:
		ref = nil
	case errors.Is(err, awsx.ErrLoginRequired):
		cr = awsx.RouteCredentials{}
		ref = &refusal{http.StatusUnauthorized, "route_login_required", fmt.Sprintf(
			"the SSO login for profile %q is required; sign in from the Console, or run `af-aws-exec --profile %s -- true` in a terminal", c.conn.profile.Name, c.conn.profile.Name)}
	default:
		cr = awsx.RouteCredentials{}
		ref = &refusal{http.StatusBadGateway, "route_credentials_unavailable", fmt.Sprintf(
			"could not get credentials for profile %q: %v", c.conn.profile.Name, err)}
	}
	return cr, ref
}

// credUsableUntil is how long resolved credentials are reused. Normally until credReserve before
// they expire; credentials already inside the reserve (the AWS CLI may hand back the same ones
// until it refreshes them) are still reused for credShortReuse, never closer than credShortReuse
// to their expiry. Without that, every call on them would resolve again, and each resolution
// costs an AWS CLI run and a fresh Settings pull: a pull per model call.
func credUsableUntil(now, expires time.Time) time.Time {
	if expires.IsZero() {
		return now.Add(credMaxAge)
	}
	if u := expires.Add(-credReserve); now.Before(u) {
		return u
	}
	return minTime(now.Add(credShortReuse), expires.Add(-credShortReuse))
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// credFlight is one in-progress resolution that concurrent callers of the same key wait on.
type credFlight struct {
	done chan struct{}
	c    awsx.RouteCredentials
	ref  *refusal
}

// Sweep ends the tokens whose session is gone, is another incarnation or selects something else,
// and those past their time, and renews those whose session is still running. The per-call
// check already refuses every ended one; this frees memory and the cached credentials with
// them, and the renewal is what keeps a running session's token alive past TokenTTL.
func (g *Gateway) Sweep() (dropped int) {
	// keep checks existence, incarnation and selection only. A token whose profile was unmarked or
	// edited stays in memory until its next call (which refuses and revokes it) or its TokenTTL;
	// it grants nothing meanwhile, because every call resolves the profile again.
	keep := func(b Binding) bool {
		m, ok := g.d.ReadMeta(b.Session)
		return ok && awsx.Incarnation(m) == b.Incarnation && m.Route != nil && m.Route.Route == b.Route && m.Route.Connection == b.Connection
	}
	// Renewed only while a root is a live process: tmux can keep listing a pane whose process
	// ended (remain-on-exit), and a root that is gone must let the token expire.
	alive := func(b Binding) bool { return len(liveRoots(g.d.ProcRoot, g.d.Roots(b.Session))) > 0 }
	n, _ := g.d.Registry.Sweep(keep, alive)
	g.renewProvided(alive)
	g.spool.replay()
	g.credMu.Lock()
	now := g.d.Now()
	for k, e := range g.creds {
		if !now.Before(e.usable) {
			delete(g.creds, k)
		}
	}
	g.credMu.Unlock()
	g.askMu.Lock()
	for k, t := range g.asked {
		if g.d.Now().Sub(t) > time.Hour {
			delete(g.asked, k)
		}
	}
	g.askMu.Unlock()
	return n
}
