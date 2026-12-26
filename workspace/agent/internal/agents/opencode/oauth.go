package opencode

// OAuth device flow for the opencode Console account (the opencode.ai org = workspace). It is
// a second auth route that coexists with the API-key scheme (env injection in auth.go); either
// one alone or both together work (measured: the gate on paid models is the OR of
// `OPENCODE_API_KEY || Console connection || explicit apiKey`).
//
// The route is the HTTP API of `opencode serve`, not a PTY scrape of the CLI (measured on
// 1.18.13; the OpenAPI /doc is authoritative). The same flow shape as cursor/codex
// (start→poll) is available as structured JSON from the start:
//
//	POST /api/integration/opencode/connect/oauth {methodID:"device",inputs:{}}
//	  → {data:{attemptID,url,instructions,mode:"auto"|"code",time:{created,expires}}}
//	GET  /api/integration/opencode/connect/oauth/{attemptID}
//	  → {data:{status:"pending"|"complete"|"failed"|"expired", message?}}
//	DELETE /api/integration/opencode/connect/oauth/{attemptID}      … cancel
//	  (opencode 2.6.4 serves the attempt under the connect route and answers 404 on the older
//	  /api/integration/attempt/{attemptID}, even for a pending attempt — measured; the old path is
//	  kept as a fallback for daemons that still serve it)
//	GET  /api/integration/opencode
//	  → {data:{connections:[{type:"credential",id,label} | {type:"env",name}]}}
//	DELETE /api/credential/{credentialID}            … disconnect (connections[] carries the id)
//
// The device mode is "auto" (opencode polls for the token itself), so the Console never has to
// make the user paste a code — the same "show a URL and poll" shape as cursor.
//
// What going through the daemon buys is the timing of the update (docs/log/54): when the login
// succeeds the daemon publishes integration.connection.updated, and the opencode plugin
// subscribes to it, refetches the Console org's /api/config and calls catalog.reload(). So
// managed sessions on the shared daemon see the new model set without a restart. The only
// thing that goes stale on this side is the 60-second cache in models.go, which is therefore
// dropped explicitly when the login succeeds.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

// oauthIntegrationID / oauthMethodID are fixed IDs on the opencode side (measured): the
// opencode Console account is published as the oauth method "device" of integration
// "opencode".
const (
	oauthIntegrationID = "opencode"
	oauthMethodID      = "device"
)

// oauthDaemon returns the serve daemon that the auth API is called against, starting it if
// necessary. Seam the tests replace.
//
// This is the one place that wakes the daemon even while unconnected (ensure's allowUnauthed):
// this API group is precisely the route that turns unconnected into connected, so refusing on
// the grounds of being unconnected would make login impossible forever. Instead oauthTouch
// counts it as demand, and auto-stop reclaims the daemon once the flow ends.
var oauthDaemon = func() (string, error) {
	oauthTouch()
	addr, gen, err := Serve().ensure(true)
	if err == nil {
		// Every Agent flow that can sign the account in or out comes through here (the sign-in,
		// the disconnect, the stored-credential writes): the ledger stops binding this daemon's
		// calls to its key from here on (bind_intervals.go).
		noteAccount(time.Now(), acctTouch, gen)
	}
	return addr, err
}

// oauthHoldTTL is the window after the last OAuth operation during which a flow still counts
// as in progress. The Console polls the attempt every few seconds during the device flow, so
// the window keeps being refreshed.
const oauthHoldTTL = 3 * time.Minute

var (
	oauthTouchMu sync.Mutex
	oauthTouchAt time.Time
)

// oauthTouch marks the OAuth flow as active so the zero-demand watcher does not fold the
// daemon up mid-flow. Called at the entry of start / poll / cancel / disconnect.
func oauthTouch() {
	oauthTouchMu.Lock()
	oauthTouchAt = time.Now()
	oauthTouchMu.Unlock()
}

// oauthBusy reports whether an OAuth flow touched the daemon recently.
func oauthBusy() bool {
	oauthTouchMu.Lock()
	defer oauthTouchMu.Unlock()
	return !oauthTouchAt.IsZero() && time.Since(oauthTouchAt) < oauthHoldTTL
}

// oauthProbe returns the URL of a daemon that is already running, and never starts one. It is
// called from the /connections polling, which must not wake the daemon merely to display
// state. Seam the tests replace.
var oauthProbe = func() (string, bool) {
	addr := serveAddr()
	if !healthy(addr) {
		return "", false
	}
	return addr, true
}

// oauthClient is the short-timeout HTTP client for control calls (same character as
// serveClient).
var oauthClient = &http.Client{Timeout: 15 * time.Second, Transport: authTransport{}}

// --- daemon calls -----------------------------------------------------------

// attemptInfo is the `data` of a connect/oauth response (measured against the OpenAPI).
type attemptInfo struct {
	AttemptID    string `json:"attemptID"`
	URL          string `json:"url"`
	Instructions string `json:"instructions"`
	Mode         string `json:"mode"` // "auto" | "code"
	Time         struct {
		Created float64 `json:"created"`
		Expires float64 `json:"expires"`
	} `json:"time"`
}

// attemptStatus is the `data` of an attempt status response (measured against the OpenAPI).
type attemptStatus struct {
	Status  string `json:"status"` // pending | complete | failed | expired
	Message string `json:"message"`
}

// integrationInfo is the `data` of GET /api/integration/{id} (measured against the OpenAPI).
type integrationInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Methods []struct {
		ID   string `json:"id"`   // only oauth methods carry one
		Type string `json:"type"` // "oauth" | "key" | "env"
	} `json:"methods"`
	Connections []struct {
		Type  string `json:"type"` // "credential" (from key/oauth) | "env"
		ID    string `json:"id"`
		Label string `json:"label"` // Console org name on a device connection (measured label resolution)
		Name  string `json:"name"`  // variable name of an env connection
	} `json:"connections"`
}

// envelope is the {location, data} wrapper common to this API group.
type envelope[T any] struct {
	Data T `json:"data"`
}

// attemptCall reaches an attempt of the device flow. The connect-scoped route is current; a daemon
// that answers 404 there is retried on the older attempt-scoped route. A 404 from both means the
// attempt is unknown to the daemon.
func attemptCall[T any](method, addr, attemptID string, out *envelope[T]) error {
	id := url.PathEscape(attemptID)
	err := daemonJSON(method, addr, "/api/integration/"+oauthIntegrationID+"/connect/oauth/"+id, nil, out)
	var se *daemonStatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		// The answer of the route that was actually served wins: a legacy 500 must not read as 404.
		return daemonJSON(method, addr, "/api/integration/attempt/"+id, nil, out)
	}
	return err
}

// daemonStatusError is a non-2xx answer from `opencode serve`; callers branch on Code.
type daemonStatusError struct {
	Code int
	msg  string
}

func (e *daemonStatusError) Error() string { return e.msg }

func daemonJSON[T any](method, addr, path string, body any, out *envelope[T]) error {
	return daemonJSONContext(context.Background(), method, addr, path, body, out)
}

func daemonJSONContext[T any](ctx context.Context, method, addr, path string, body any, out *envelope[T]) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, addr+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := oauthClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2<<10))
		return &daemonStatusError{Code: res.StatusCode, msg: fmt.Sprintf("opencode serve %s %s: %s: %s", method, path, res.Status, bytes.TrimSpace(msg))}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, res.Body)
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// --- state ------------------------------------------------------------------

// oauthState is the cached view of the Console connection for /connections.
type oauthState struct {
	connected bool
	label     string
	// id is the Console-account credential's id: a new sign-in is a new credential, a token
	// refresh keeps it, so it is what the opencode-account binding hashes (ADR 0138 D5b).
	id    string
	known bool // whether the daemon was ever read successfully (drives stale-if-error)
}

// oauthCache is the view the Connections card shows: kept through errors (stale-if-error), and read
// again once oauthAt is older than oauthStatusTTL. What launches and running sessions are judged on
// is the held account below, never this.
var (
	oauthMu    sync.Mutex
	oauthCache oauthState
	oauthAt    time.Time
)

// oauthStatusTTL thins out the round trips to the daemon: /connections arrives every few
// seconds.
const oauthStatusTTL = 15 * time.Second

// invalidateOAuthStatus drops the cached connection view so the next /connections
// poll reflects a login/logout at once instead of after the TTL. The account may be another one
// from here on, so nothing vouches for the last reading any more (oauthHeld).
func invalidateOAuthStatus() {
	dropHeldAccount() // before oauthMu, which a read in flight can hold for seconds
	expireOAuthStatus()
}

// expireOAuthStatus has the account read again without saying that it changed: no reading is
// current any more, and the last one is still held.
func expireOAuthStatus() {
	heldMu.Lock()
	heldStale = heldReads
	heldMu.Unlock()
	oauthMu.Lock()
	oauthAt = time.Time{}
	oauthMu.Unlock()
}

// The held account is the last successful reading, whatever its age, until something says the
// account may have changed (invalidateOAuthStatus). It has a lock of its own because oauthMu is
// held over a daemon round trip. heldMu is a leaf lock and guards all of this:
//   - heldRead is the number of the held reading, in the order readings began (heldReads is the
//     last number given out): one overtaken by a later one is not held.
//   - heldEpoch counts the drops: a reading that began before one is not held, so it cannot bring
//     the old account back.
//   - heldStale is the last reading begun before expireOAuthStatus: up to it a reading is not
//     current, however young, and also when it lands later.
//   - heldAsked is when an expired reading was first used without a newer one having landed since.
//   - heldStream numbers the serve's event streams, 0 while none is connected, and heldSeen is the
//     stream that was connected when the held reading began: only while they are the same would a
//     change since then have been reported.
var (
	heldMu        sync.Mutex
	heldAccount   oauthState
	heldAt        time.Time
	heldStale     uint64
	heldAsked     time.Time
	heldRead      uint64
	heldReads     uint64
	heldEpoch     uint64
	heldSeen      uint64
	heldStream    uint64
	heldStreams   uint64 // the last stream number given out
	heldStreamGen int    // the newest serve generation that had a stream
)

// heldGrace bounds how long an expired reading answers while the refresh it started has not
// landed: a serve that does not answer leaves the account unknown, not as it was. It is one more
// TTL, far above the refresh's milliseconds, since one input asks several times.
const heldGrace = oauthStatusTTL

func dropHeldAccount() {
	heldMu.Lock()
	heldAccount, heldAt, heldAsked = oauthState{}, time.Time{}, time.Time{}
	heldEpoch++
	heldMu.Unlock()
}

// readingStart is what a reading must still find when it lands: taken before the daemon is asked.
type readingStart struct{ read, epoch, stream uint64 }

func startReading() readingStart {
	heldMu.Lock()
	defer heldMu.Unlock()
	heldReads++
	return readingStart{heldReads, heldEpoch, heldStream}
}

// startCover is startReading for the reading event stream n still needs; false when n ended or has
// one. Both are decided in one step: a reading numbered after n ended would pass for one that
// depends on no stream.
func startCover(n uint64) (readingStart, bool) {
	heldMu.Lock()
	defer heldMu.Unlock()
	if heldStream != n || heldSeen == n {
		return readingStart{}, false
	}
	heldReads++
	return readingStart{heldReads, heldEpoch, n}, true
}

// holdAccount holds st, the reading begun at r; false, and nothing held, when since then the account
// changed, a later reading landed, or the event stream it began on ended: a change in that gap was
// reported to nobody, so this answer may be from before it and must not renew the account.
func holdAccount(st oauthState, r readingStart) bool {
	heldMu.Lock()
	defer heldMu.Unlock()
	if heldEpoch != r.epoch || r.read < heldRead || r.stream != 0 && r.stream != heldStream {
		return false
	}
	heldAccount, heldAt, heldAsked = st, time.Now(), time.Time{}
	heldRead, heldSeen = r.read, r.stream
	return true
}

// overtaken reports whether a reading begun after r is held and nothing expired it: the account is
// known then, although r itself was refused or never answered. The epoch needs no check: a drop since
// leaves nothing held.
func overtaken(r readingStart) bool {
	heldMu.Lock()
	defer heldMu.Unlock()
	return heldAccount.known && heldRead > r.read && heldRead > heldStale
}

// currentAccount is the held reading and when it landed, while it is younger than max and nothing
// expired it; the zero values otherwise. It starts no refresh.
func currentAccount(max time.Duration) (oauthState, time.Time) {
	heldMu.Lock()
	defer heldMu.Unlock()
	if !heldAccount.known || heldRead <= heldStale || time.Since(heldAt) >= max {
		return oauthState{}, time.Time{}
	}
	return heldAccount, heldAt
}

// accountStreamUp records that an event stream of serve generation gen is connected, and returns its
// number; 0, and nothing recorded, when a later generation had one already (a superseded monitor
// whose connect was answered late): the later stream would not be recorded again.
func accountStreamUp(gen int) uint64 {
	heldMu.Lock()
	defer heldMu.Unlock()
	if gen < heldStreamGen {
		return 0
	}
	heldStreams++
	heldStream, heldStreamGen = heldStreams, gen
	return heldStream
}

// accountStreamDown ends stream n; nothing once a later stream took over.
func accountStreamDown(n uint64) {
	heldMu.Lock()
	defer heldMu.Unlock()
	if heldStream == n {
		heldStream = 0
	}
}

// coverTimeout bounds coverAccount's retries: a serve that has just started reports no account
// until its integrations are registered.
const coverTimeout = 30 * time.Second

// coverAccount reads the account in the background until one reading was begun on stream n, so the
// held reading is one whose later changes the stream reports.
func coverAccount(n uint64) {
	reconcileInflight.Add(1)
	go func() {
		defer reconcileInflight.Done()
		for end := time.Now().Add(coverTimeout); time.Now().Before(end); time.Sleep(accountPoll) {
			begun, needed := startCover(n)
			if !needed {
				return
			}
			if addr, up := oauthProbe(); up {
				if st, ok := fetchAccount(context.Background(), addr); ok {
					holdAccount(st, begun)
				}
			}
		}
	}()
}

// oauthHeld is the Console-account view for the shared serve's credential generation. Age alone is
// no change of the account, so an expired reading still answers, where oauthCached (a launch's
// evidence) says unknown and the serve was restarted for it. Unknown until the first reading, from
// a sign-in or a sign-out to the reading after it (one the Agent ran, or one the serve reported:
// noteCredentialEvent), and once an expired reading could not be renewed within heldGrace. It
// never waits on the daemon; an expired reading starts a refresh, so a change nobody reported
// (another process's sign-in) is seen as soon as that lands.
func oauthHeld() oauthState { return heldView(false) }

// oauthHeldLive is oauthHeld for input to a live session. An expired reading answers there only
// while the event stream has been connected without a break since it was taken: after a break, a
// sign-in in an attached TUI may be among the events nobody received. The generation does not ask
// for that, since a gap is no reason to restart the serve.
func oauthHeldLive() oauthState { return heldView(true) }

func heldView(live bool) oauthState {
	_ = oauthCached() // starts the refresh
	heldMu.Lock()
	defer heldMu.Unlock()
	if !heldAccount.known || time.Since(heldAt) < oauthStatusTTL {
		return heldAccount
	}
	if heldAsked.IsZero() {
		heldAsked = time.Now()
	}
	if time.Since(heldAsked) >= heldGrace || live && (heldStream == 0 || heldSeen != heldStream) {
		return oauthState{}
	}
	return heldAccount
}

// noteCredentialEvent handles the serve's credential.updated and credential.switched events. It is
// how a sign-in made in an attached TUI, or a device flow nobody polls any more, is noticed. A read
// made when the event arrives already sees the change (measured on 2.6.7). It runs on the event
// stream's goroutine and must not wait there.
func noteCredentialEvent(integrationID string) {
	if integrationID != oauthIntegrationID {
		return
	}
	dropHeldAccount()
	reconcileInflight.Add(1)
	go func() {
		defer reconcileInflight.Done()
		invalidateOAuthStatus()
		oauthStatus()
	}()
}

// oauthCached is the Console-account view for a create's launch record, which must not wait on
// the daemon: the last reading, only while it is current (landed within oauthStatusTTL and not
// expired or dropped by a login or a disconnect since). Anything else is unknown (known=false), never
// the stale-if-error view the Connections card keeps showing, which could name the previous
// account or call a new one signed out. A reading that is not current starts one refresh in the
// background for the next create.
func oauthCached() oauthState {
	st, _ := currentAccount(oauthStatusTTL)
	if !st.known {
		refreshOAuthAsync()
	}
	return st
}

// oauthRefreshing keeps refreshOAuthAsync to one refresh at a time.
var oauthRefreshing atomic.Bool

// refreshOAuthAsync reads the daemon's view in the background (oauthStatus), at most one at a
// time. A seam for tests.
var refreshOAuthAsync = func() {
	if !oauthRefreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer oauthRefreshing.Store(false)
		oauthStatus()
	}()
}

// oauthStatus reports the Console-account connection for Status(). When no daemon is running
// it is not worth waking one to find out: the last value read is returned as stale, and if
// nothing was ever read, unknown (connected=false, known=false).
func oauthStatus() oauthState {
	oauthMu.Lock()
	defer oauthMu.Unlock()
	if st, _ := currentAccount(oauthStatusTTL); st.known && !oauthAt.IsZero() && time.Since(oauthAt) < oauthStatusTTL {
		oauthCache = st // it may be newer than the card's (coverAccount)
		return st
	}
	begun := startReading()
	spawns := serveSpawns.Load() // before serveStarting, which is set first
	published := !serveStarting.Load()
	addr, up := oauthProbe()
	if !up {
		return oauthCache // stale-if-error: a stopped daemon must not clear the display
	}
	genBefore := int(genSnap.Load())
	st, ok := fetchAccount(context.Background(), addr)
	if !ok || !holdAccount(st, begun) {
		// Also a reading that was overtaken, by a change or by a later reading: it is no evidence
		// for the ledger below either.
		return oauthCache
	}
	oauthCache = st
	oauthAt = time.Now()
	// The reading belongs to the daemon life it came from only when no daemon was replaced meanwhile.
	// One from a daemon that is not published yet, or never was, belongs to no life; a start event is
	// stamped with its spawn, so an earlier line with a later time would read as a clock that went
	// back.
	if published && serveSpawns.Load() == spawns && int(genSnap.Load()) == genBefore {
		if st.connected {
			noteAccountID(oauthAt, acctIn, accountBinding(st.id), genBefore)
		} else {
			noteAccount(oauthAt, acctOut, genBefore)
		}
	}
	return st
}

// fetchAccount asks the daemon at addr for the account; false when it could not say.
func fetchAccount(ctx context.Context, addr string) (oauthState, bool) {
	var env envelope[integrationInfo]
	if err := daemonJSONContext(ctx, "GET", addr, "/api/integration/"+oauthIntegrationID, nil, &env); err != nil {
		return oauthState{}, false
	}
	if env.Data.ID == "" {
		// Right after startup the integration is not registered yet and data:null comes
		// back. Settling on "not connected" here would briefly show a logged-in user as
		// disconnected (the same startup race as the start side — see waitOAuthMethod).
		return oauthState{}, false
	}
	st := oauthState{known: true}
	for _, c := range env.Data.Connections {
		// An env-sourced entry (OPENCODE_API_KEY) is the API-key scheme's display, not a
		// Console connection.
		if c.Type == "credential" {
			st.connected = true
			st.label = c.Label
			st.id = c.ID
			break
		}
	}
	return st, true
}

// oauthReadyTimeout bounds the wait for the plugin-registered device method: long enough that
// a click right after startup still makes it, short enough not to keep waiting for a method
// that is not coming. It is a var, like oauthReadyPoll, so tests do not wait real time.
var (
	oauthReadyTimeout = 20 * time.Second
	oauthReadyPoll    = 300 * time.Millisecond
)

// deviceMethodReady reports whether the daemon is already publishing the device method.
func deviceMethodReady(addr string) bool {
	var env envelope[integrationInfo]
	if err := daemonJSON("GET", addr, "/api/integration/"+oauthIntegrationID, nil, &env); err != nil {
		return false
	}
	for _, m := range env.Data.Methods {
		if m.Type == "oauth" && m.ID == oauthMethodID {
			return true
		}
	}
	return false
}

// waitOAuthMethod blocks until the device method shows up (plugin load finished).
func waitOAuthMethod(addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if deviceMethodReady(addr) {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("opencode serve の初期化が終わらず、アカウントのログインを開始できませんでした（少し待って再試行してください） / " +
				"opencode serve did not finish initialising, so the account login could not start (wait a moment and retry)")
		}
		time.Sleep(oauthReadyPoll)
	}
}

// --- handlers ---------------------------------------------------------------

// HandleOAuthStart begins the Console device flow and returns the verification URL
// with a flow_id the Console polls. POST /connections/opencode/oauth/start.
func HandleOAuthStart(w http.ResponseWriter, r *http.Request) {
	if ref := agents.CredentialEntryRefusal(routes.RouteOpencodeAccount); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	if !Available() {
		httpx.WriteErr(w, http.StatusConflict, "opencode_unsupported", "opencode not found (the image may predate it)")
		return
	}
	addr, err := oauthDaemon()
	if err != nil {
		// Reached when managed opencode is turned off. Interactive CLI login
		// (`opencode auth login`) remains available from a terminal session.
		httpx.WriteErr(w, http.StatusServiceUnavailable, "serve_unavailable", "could not start opencode serve: "+err.Error())
		return
	}
	// health alone is not enough: the probe passes from the moment of startup, but
	// the device method is registered by an opencode plugin whose load finishes later.
	// Measured (a click 85ms after startup): hit inside that window the daemon returns 500
	// `OAuth method not found: opencode/device`. Wait until the method is visible.
	if err := waitOAuthMethod(addr, oauthReadyTimeout); err != nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "serve_not_ready", err.Error())
		return
	}
	var env envelope[attemptInfo]
	body := map[string]any{"methodID": oauthMethodID, "inputs": map[string]string{}}
	if err := daemonJSON("POST", addr, "/api/integration/"+oauthIntegrationID+"/connect/oauth", body, &env); err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "oauth_start_failed", err.Error())
		return
	}
	at := env.Data
	if at.AttemptID == "" || at.URL == "" {
		httpx.WriteErr(w, http.StatusBadGateway, "no_url", "opencode did not return an auth URL")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"flow_id":      at.AttemptID,
		"url":          at.URL,
		"user_code":    userCode(at.URL, at.Instructions),
		"instructions": at.Instructions,
		"mode":         at.Mode,
		"expires":      at.Time.Expires,
	})
}

// userCodeRe is the fallback source: opencode phrases the instruction as
// "Enter code: ABCD-EFGH" (measured). The URL side is a standard OAuth device-flow parameter
// and survives a change of wording, so it is consulted first.
var userCodeRe = regexp.MustCompile(`\b([A-Z0-9]{4,8}-[A-Z0-9]{4,8})\b`)

// userCode extracts the device code to show as its own step. Empty when there is none — the
// Console then falls back to displaying just "open the link", which works because the URL
// itself carries the code.
func userCode(rawURL, instructions string) string {
	if u, err := url.Parse(rawURL); err == nil {
		for _, k := range []string{"user_code", "userCode", "code"} {
			if v := u.Query().Get(k); v != "" {
				return v
			}
		}
	}
	return userCodeRe.FindString(instructions)
}

type oauthPollReq struct {
	FlowID string `json:"flow_id"`
}

// HandleOAuthPoll reports whether the browser approval has completed. The device flow runs
// with mode="auto" (opencode polls for the token itself), so this side only has to look at
// the attempt's status. POST /connections/opencode/oauth/poll.
func HandleOAuthPoll(w http.ResponseWriter, r *http.Request) {
	var req oauthPollReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.FlowID == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "flow_id is required")
		return
	}
	oauthTouch() // mid-flow, keep the zero-demand watcher from folding the daemon up
	addr, up := oauthProbe()
	if !up {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "serve_unavailable", "opencode serve stopped")
		return
	}
	var env envelope[attemptStatus]
	if err := attemptCall("GET", addr, req.FlowID, &env); err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "oauth_poll_failed", err.Error())
		return
	}
	st := env.Data
	out := map[string]any{"status": st.Status, "connected": st.Status == "complete"}
	// stored is true once per attempt: re-asking about a finished attempt says connected again.
	out["stored"] = st.Status == "complete" && oauthFirstComplete(req.FlowID)
	if st.Message != "" {
		out["message"] = st.Message
	}
	if st.Status == "complete" {
		// The daemon-side catalogue is already updated through the event subscription
		// (docs/log/54). Only this side's 60-second cache is stale, so drop it — the
		// launch modal and MCP list_models must see the new model set at once.
		InvalidateModels()
		invalidateOAuthStatus()
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// HandleOAuthCancel aborts an in-flight attempt so a half-finished flow doesn't sit
// in the daemon until it expires. POST /connections/opencode/oauth/cancel.
func HandleOAuthCancel(w http.ResponseWriter, r *http.Request) {
	var req oauthPollReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if addr, up := oauthProbe(); up && req.FlowID != "" {
		_ = attemptCall[struct{}]("DELETE", addr, req.FlowID, nil)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"cancelled": true})
}

// HandleOAuthDisconnect removes the stored Console credential. The API key (env injection) is
// a separate route and is not removed by this operation. DELETE /connections/opencode/oauth.
//
// The target is `DELETE /api/credential/{credentialID}`, whose id comes from the
// integration's connections[]. v1's `DELETE /auth/{providerID}` does not remove it — that
// route rewrites auth.json, while a v2 credential lives in SQLite (measured: `opencode auth
// list` reports zero entries while connections still holds a credential). Calling
// /auth/opencode indeed left the connection visible to a fresh process.
func HandleOAuthDisconnect(w http.ResponseWriter, r *http.Request) {
	switch err := oauthDisconnect(); {
	case errors.Is(err, errServeUnavailable):
		httpx.WriteErr(w, http.StatusServiceUnavailable, "serve_unavailable",
			"cannot disconnect because opencode serve would not start: "+errors.Unwrap(err).Error())
	case err != nil:
		httpx.WriteErr(w, http.StatusBadGateway, "oauth_disconnect_failed", err.Error())
	default:
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "opencode"})
	}
}

// errServeUnavailable marks an account disconnect that could not start opencode serve.
var errServeUnavailable = errors.New("opencode serve unavailable")

// oauthDisconnect removes the Console credential, for the handler and for RemoveCredential. An
// error marked errServeUnavailable (wrapping the start's error) means serve would not start; any
// other is the daemon's refusal.
func oauthDisconnect() error {
	// Fetch with a start rather than a probe: serve auto-stops at zero demand, so otherwise
	// "a user not running managed sessions cannot disconnect" would be the normal case.
	addr, err := oauthDaemon()
	if err != nil {
		return serveUnavailable{err}
	}
	id, err := credentialID(addr)
	if err != nil {
		return err
	}
	if id == "" {
		// Already disconnected: treat it as an idempotent success, so a double click
		// caused by a stale display does no harm.
		invalidateOAuthStatus()
		return nil
	}
	return deleteCredential(addr, id)
}

// deleteCredential deletes the Console credential with this id, and drops what cached it.
func deleteCredential(addr, id string) error {
	if err := daemonJSON[struct{}]("DELETE", addr, "/api/credential/"+url.PathEscape(id), nil, nil); err != nil {
		return err
	}
	invalidateOAuthStatus()
	InvalidateModels()
	return nil
}

// serveUnavailable is errServeUnavailable carrying the start's error, which Unwrap returns.
type serveUnavailable struct{ err error }

func (e serveUnavailable) Error() string        { return errServeUnavailable.Error() + ": " + e.err.Error() }
func (e serveUnavailable) Unwrap() error        { return e.err }
func (e serveUnavailable) Is(target error) bool { return target == errServeUnavailable }

// credentialID returns the id of the Console-account credential, or "" when there is
// none. env connections (OPENCODE_API_KEY) are a separate route and are left alone.
func credentialID(addr string) (string, error) {
	var env envelope[integrationInfo]
	if err := daemonJSON("GET", addr, "/api/integration/"+oauthIntegrationID, nil, &env); err != nil {
		return "", err
	}
	for _, c := range env.Data.Connections {
		if c.Type == "credential" {
			return c.ID, nil
		}
	}
	return "", nil
}

var (
	oauthCompletedMu sync.Mutex
	oauthCompleted   = map[string]bool{}
)

// oauthFirstComplete reports true the first time it sees attemptID, and false after. The set is
// dropped when it grows past a bound: attempts are minutes long and a few per sign-in.
func oauthFirstComplete(attemptID string) bool {
	oauthCompletedMu.Lock()
	defer oauthCompletedMu.Unlock()
	if oauthCompleted[attemptID] {
		return false
	}
	if len(oauthCompleted) >= 256 {
		oauthCompleted = map[string]bool{}
	}
	oauthCompleted[attemptID] = true
	return true
}

// oauthReading is oauthCached with the instant the view was read, for evidence that must say how
// old its account observation is. at is zero when the view is not current. It starts no refresh.
func oauthReading() (st oauthState, at time.Time) { return currentAccount(oauthStatusTTL) }
