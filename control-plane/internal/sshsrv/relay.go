package sshsrv

// The SSH relay (ADR 0152): a registered device opens one WebSocket per SSH connection, signed by
// its key, and the Control Plane carries the bytes to the Workspace's Agent, which runs one
// `sshd -i` for it. This file is the route, the admission around the store's decision, the
// registry of open streams and the loop that carries them; what it leans on (the incarnation, the
// signature the Agent checks, the identity) is in admission.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/control-plane/internal/ratelimit"
	"github.com/k-k1/agent-fleet/control-plane/internal/sshhold"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	sshStreamPath = "/ssh/stream"

	sshDeviceRevokedCode  = "device_revoked"
	sshDeviceRevokedClose = 4403
	sshCloseWriteWait     = 100 * time.Millisecond

	// sshConnectPrefix separates the stream request's signature from the sign-in's, and from any
	// other thing the device key signs.
	sshConnectPrefix = "af-ssh-connect/v1\n"

	// A request is good for at most sshRequestTTL from its own expiry, and the clock of the device
	// may be sshRequestSkew off.
	sshRequestTTL  = 30 * time.Second
	sshRequestSkew = 30 * time.Second

	// A stream is looked at again every sshReauthEvery, and ends sshReauthDeadline after the start
	// of the last look that let it go on.
	sshReauthEvery    = 20 * time.Second
	sshReauthDeadline = 60 * time.Second
	sshReauthTimeout  = 5 * time.Second
	sshAuditTimeout   = 3 * time.Second

	// Keepalive on the device's side: the Agent keeps its own on the other.
	sshPingEvery = 20 * time.Second
	sshPongWait  = 60 * time.Second
	sshWriteWait = 10 * time.Second
	sshReadLimit = 1 << 20

	sshStreamsPerDevice = 8
	sshLeaseDefault     = 8 * time.Hour
)

var sshNonceRE = regexp.MustCompile(`^[A-Za-z0-9_-]{22,64}$`)

// sshConnectMessage is what the device signs: this purpose, this deployment, the route, the
// device, the nonce and the expiry.
func sshConnectMessage(origin, device, nonce string, expires int64) []byte {
	return sshSignedMessage(sshConnectPrefix, origin, "GET "+sshStreamPath, device, nonce, expires)
}

// sshStreamRegistry is this replica's open streams, so a revocation it handles itself ends them
// at once. The zero value is ready to use. Other replicas' streams end by their own re-check.
type sshStreamRegistry struct {
	mu sync.Mutex
	m  map[string]sshStreamEntry
}

type sshStreamEntry struct {
	device, membership, workspace, tenant string
	cancel                                context.CancelCauseFunc
	// hold is the stream's hold on idle stop, so a renewal or release this replica handles reaches
	// it at once. nil in an entry that holds nothing.
	hold *sshhold.Hold
}

// addIfRoom files the stream unless its device already has max. The count and the filing are one
// step, so concurrent requests for the last place cannot all pass, and a stream still being handed
// to the Agent takes its place from the start.
func (r *sshStreamRegistry) addIfRoom(id string, e sshStreamEntry, max int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, o := range r.m {
		if o.device == e.device {
			n++
		}
	}
	if n >= max {
		return false
	}
	if r.m == nil {
		r.m = map[string]sshStreamEntry{}
	}
	r.m[id] = e
	return true
}

func (r *sshStreamRegistry) remove(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, id)
}

func (r *sshStreamRegistry) countDevice(device string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.m {
		if e.device == device {
			n++
		}
	}
	return n
}

// closeWhere ends every stream the predicate picks and reports how many.
func (r *sshStreamRegistry) closeWhere(pick func(sshStreamEntry) bool, cause error) int {
	r.mu.Lock()
	var cancels []context.CancelCauseFunc
	for _, e := range r.m {
		if pick(e) {
			cancels = append(cancels, e.cancel)
		}
	}
	r.mu.Unlock()
	for _, c := range cancels {
		c(cause)
	}
	return len(cancels)
}

func (r *sshStreamRegistry) closeDevice(id string) int {
	return r.closeWhere(func(e sshStreamEntry) bool { return e.device == id }, store.ErrSSHDeviceRevoked)
}

// closeTenant is for the opt-out; like closeDevice it is called by the entry that commits the
// change, after the commit.
func (r *sshStreamRegistry) closeTenant(id string) int {
	return r.closeWhere(func(e sshStreamEntry) bool { return e.tenant == id }, nil)
}

func (r *sshStreamRegistry) closeWorkspace(id string) int {
	return r.closeWhere(func(e sshStreamEntry) bool { return e.workspace == id }, nil)
}

// followWorkspace gives this replica's streams of a Workspace the lease a member just moved. Other
// replicas' streams read it at their next re-check.
func (r *sshStreamRegistry) followWorkspace(id string, end time.Time) {
	r.mu.Lock()
	var holds []*sshhold.Hold
	for _, e := range r.m {
		if e.workspace == id && e.hold != nil {
			holds = append(holds, e.hold)
		}
	}
	r.mu.Unlock()
	now := time.Now()
	for _, h := range holds {
		h.Follow(end, now)
	}
}

type sshRelayAPI struct {
	mgr      *Service
	now      func() time.Time
	origin   string
	served   bool
	leaseTTL time.Duration
	sources  *ratelimit.Limiter
	devices  *ratelimit.Limiter
	// helperSources and helperDevices are the budgets of the helper's logout and host-key routes,
	// apart from the stream's.
	helperSources, helperDevices *ratelimit.Limiter
	// helper is the deployment's version policy for the helper; the zero value is none.
	helper   sshHelperPolicy
	upgrader websocket.Upgrader
	dialer   websocket.Dialer
	// reauthEvery and deadline are the re-check's schedule; tests shorten them.
	reauthEvery, deadline time.Duration
}

func newSSHRelayAPI(m *Service, origin string, served bool, now func() time.Time) *sshRelayAPI {
	return &sshRelayAPI{
		mgr: m, now: now, origin: origin, served: served, leaseTTL: sshLeaseDefault,
		sources:       ratelimit.New(sshExchangesPerHour, time.Hour, 10000),
		devices:       ratelimit.New(600, time.Hour, 10000),
		helperSources: ratelimit.New(sshHelperPerSourceHour, time.Hour, 10000),
		helperDevices: ratelimit.New(sshHelperPerDeviceHour, time.Hour, 10000),
		// The bytes are SSH's own, already encrypted: compressing them is only cost. The origin is
		// not checked because nothing here rides on a cookie: a browser cannot set the signed
		// headers on a WebSocket, so a page that opens this URL is refused for want of a signature.
		upgrader:    websocket.Upgrader{ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10, CheckOrigin: func(*http.Request) bool { return true }},
		dialer:      websocket.Dialer{HandshakeTimeout: 10 * time.Second, NetDialContext: m.cp.DialAgent, ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10},
		reauthEvery: sshReauthEvery, deadline: sshReauthDeadline,
	}
}

func (a *sshRelayAPI) mount(mux *http.ServeMux) {
	// None of these carries a session: the device's signature is its authentication.
	a.mgr.cp.ExemptFromAuth(sshStreamPath, sshLogoutPath, sshHostKeyPath)
	for path, route := range map[string]struct {
		method string
		h      http.HandlerFunc
	}{
		sshStreamPath:  {http.MethodGet, a.stream},
		sshLogoutPath:  {http.MethodPost, a.logout},
		sshHostKeyPath: {http.MethodGet, a.hostKey},
	} {
		route := route
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if !a.served {
				http.NotFound(w, r)
				return
			}
			a.mgr.cp.WarnForwardedWithoutHops(r)
			if r.Method != route.method {
				w.Header().Set("Allow", route.method)
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			route.h(w, r)
		})
	}
}

func (a *sshRelayAPI) refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-AF-Server-Time", strconv.FormatInt(a.now().Unix(), 10))
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":%q}`+"\n", code)
}

// refuseTenant is refuse for the one error body that carries the signing device's membership and
// tenant: the authenticated 409 workspace_never_started of the host-key lookup.
func (a *sshRelayAPI) refuseTenant(w http.ResponseWriter, status int, code, membership, tenant string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-AF-Server-Time", strconv.FormatInt(a.now().Unix(), 10))
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error        string `json:"error"`
		MembershipID string `json:"membership_id"`
		Tenant       string `json:"tenant"`
	}{code, membership, tenant})
}

func (a *sshRelayAPI) audit(ctx context.Context, tenantID, actor, action, target, detail string) {
	// Detached from the request so that a cancelled stream still leaves its record, and bounded
	// so that a database that does not answer holds nobody for long.
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sshAuditTimeout)
	defer cancel()
	err := a.mgr.cp.Store().InsertAudit(actx, store.AuditLog{ID: store.NewID(), TenantID: tenantID, ActorKind: "user",
		ActorID: actor, Action: action, Target: target, Detail: detail, At: store.NowTS()})
	if err != nil {
		log.Printf("ssh relay: audit %s: %v", action, err)
	}
}

// stream admits one connection and carries it.
func (a *sshRelayAPI) stream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m := a.mgr
	// Every answer below, the Agent's refusal and the upgrader's included, carries the time the
	// helper corrects its clock by.
	seen, begun := a.now(), time.Now() // one reading of both clocks: the signature's deadline is measured from here
	// Version policy, budgets, headers, window, device and signature: nothing is spent or written
	// until these hold, and an unknown device and a wrong signature answer alike.
	dev, req, ok := a.signed(w, r, sshSignedSpec{sshConnectPrefix, "GET " + sshStreamPath, a.sources, a.devices}, seen, begun)
	if !ok {
		return
	}
	nonce, expires := req.nonce, req.expires
	now := seen

	// The Workspace is looked up, never created or started, before admission, so the stream can be
	// filed under it first: a stop or revocation that commits after admission finds this stream and
	// ends it, including while it is still being handed to the Agent.
	// Like the device read, it ends with the signed request's expiry, so a database that does not
	// answer costs a handler no longer than the signature lives.
	deadline := sshRequestDeadline(begun, seen, expires)
	wctx, wcancel := context.WithDeadline(ctx, deadline)
	ws, ok, err := m.cp.Store().GetWorkspaceByMembership(wctx, dev.MembershipID)
	wcancel()
	if err != nil {
		log.Printf("ssh relay: read workspace: %v", err)
		a.refuse(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	if !ok {
		a.refuse(w, http.StatusConflict, "workspace_not_running")
		return
	}
	streamID := store.NewID()
	// A removed member's connections end with the sweep that already exists for them.
	mctx, untrackMember := m.cp.TrackMember(ctx, dev.MembershipID)
	defer untrackMember()
	sctx, cancel := context.WithCancelCause(mctx)
	defer cancel(nil)
	hold := a.newSSHHold(sctx, ws.ID)
	defer hold.Close()
	if !m.sshStreams.addIfRoom(streamID, sshStreamEntry{device: dev.ID, membership: dev.MembershipID, workspace: ws.ID, tenant: dev.TenantID, cancel: cancel, hold: hold}, sshStreamsPerDevice) {
		a.refuse(w, http.StatusTooManyRequests, "too_many_streams")
		return
	}
	defer m.sshStreams.remove(streamID)

	ip := a.mgr.cp.ClientIP(ctx)
	check := ruleCheck("", ip)
	// The stream's own deadline, from admission's start by the monotonic clock: the first 60 s
	// of the re-check run from here, not from the end of a slow hand-off.
	admitted := begun
	// Admission is bounded by the signed request's own expiry, measured from the reading above to
	// the fraction of a second (the lookups before this point do not shorten or lengthen it), and
	// it ends with a stop or revocation. The store judges the expiry again once it holds its locks.
	actx, acancel := context.WithDeadline(sctx, deadline)
	adm, err := m.cp.Store().AdmitSSHStream(actx, dev.ID, nonce, expires, func() int64 { return a.now().Unix() }, int64(a.leaseTTL/time.Second),
		int64(sshDeviceIdle/time.Second), addrOf(ip, r), check)
	acancel()
	switch {
	case err == nil:
	case errors.Is(err, store.ErrSSHDeviceRevoked), errors.Is(context.Cause(sctx), store.ErrSSHDeviceRevoked):
		a.refuse(w, http.StatusUnauthorized, sshDeviceRevokedCode)
		return
	case errors.Is(err, store.ErrSSHReplay), errors.Is(err, store.ErrSSHDeviceGone):
		a.refuse(w, http.StatusUnauthorized, "invalid_request")
		return
	case errors.Is(err, store.ErrSSHDisabled), errors.Is(err, store.ErrMembershipInactive), errors.Is(err, store.ErrSSHRuleRefused):
		a.audit(ctx, dev.TenantID, dev.IdentityID, "ssh.stream.deny", dev.ID, "refused: "+err.Error())
		a.refuse(w, http.StatusForbidden, "forbidden")
		return
	case errors.Is(err, store.ErrSSHNoWorkspace):
		a.refuse(w, http.StatusConflict, "workspace_not_running")
		return
	default:
		log.Printf("ssh relay: admit: %v", err)
		a.refuse(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	if ws.ID != adm.Workspace.WorkspaceID {
		a.refuse(w, http.StatusConflict, "workspace_not_running")
		return
	}
	// The hand-off to the Agent and the presence write run under the same absolute deadline the
	// re-check has from the start of admission: a stream not carried by then is not carried.
	expiry := admitted.Add(a.deadline)
	hctx, hcancel := context.WithDeadline(sctx, expiry)
	defer hcancel()
	rt := m.cp.Runtime(ws)
	if st := rt.State(hctx); st != "running" {
		a.refuse(w, http.StatusConflict, "workspace_not_running")
		return
	}
	// Who the Agent is: its boot id for the signature, its incarnation against the one issued, and
	// the host key it presents, which is trusted the first time and held when it changes.
	id, err := m.fetchSSHIdentity(hctx, rt)
	if err != nil {
		log.Printf("ssh relay: identity (ws=%s): %v", ws.ID, err)
		a.refuse(w, http.StatusServiceUnavailable, "workspace_unavailable")
		return
	}
	if id.Incarnation != adm.Workspace.Incarnation {
		log.Printf("ssh relay: ws=%s: the Agent reports another incarnation than the one issued", ws.ID)
		a.refuse(w, http.StatusServiceUnavailable, "workspace_unavailable")
		return
	}
	switch state, err := m.cp.Store().RecordSSHHostKey(hctx, ws.ID, adm.Workspace.Incarnation, id.HostKey, now.Unix()); {
	case errors.Is(err, store.ErrSSHStaleIncarnation):
		a.refuse(w, http.StatusConflict, "workspace_not_running")
		return
	case err != nil:
		log.Printf("ssh relay: host key (ws=%s): %v", ws.ID, err)
		a.refuse(w, http.StatusServiceUnavailable, "unavailable")
		return
	case state == store.SSHHostKeyHeld:
		a.audit(ctx, dev.TenantID, dev.IdentityID, "ssh.stream.deny", dev.ID, "host key changed: held until approved")
		a.refuse(w, http.StatusServiceUnavailable, "host_key_changed")
		return
	}
	hdr, err := m.sshStreamHeader(ws, dev.ID, dev.PublicKey, adm.Workspace.Incarnation, id.BootID, streamID, now)
	if err != nil {
		log.Printf("ssh relay: sign (ws=%s): %v", ws.ID, err)
		a.refuse(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	base, err := url.Parse(rt.Endpoint())
	if err != nil {
		a.refuse(w, http.StatusBadGateway, "workspace_unavailable")
		return
	}
	agentHdr := http.Header{sshStreamHeaderName: []string{hdr}}
	if rt.Token() != "" {
		agentHdr.Set("Authorization", "Bearer "+rt.Token())
	}
	down, agentResp, err := a.dialer.DialContext(hctx, (&url.URL{Scheme: "ws", Host: base.Host, Path: "/ws/ssh"}).String(), agentHdr)
	if err != nil {
		m.cp.WriteAgentHandshakeError(w, agentResp, "cannot reach the workspace's SSH endpoint")
		return
	}
	defer down.Close()
	// A socket the dial returned is not closed by the cancelling of the context it was dialled
	// under, so the end of the hand-off (its deadline, a stop, or the handler returning) closes it.
	// It is handed over to carry, which closes both ends on its own, once the upgrade has gone through.
	stopWatch := context.AfterFunc(hctx, func() { _ = down.Close() })
	defer stopWatch()

	// The hold on idle stop: bounded by the incarnation's lease, which keepalives do not move and
	// only the member does (the re-check brings a renewal or a release to an open stream). A
	// lease that has run out holds nothing, and registers no presence at all: a client that
	// reconnects after it would otherwise restart the ordinary idle clock each time. The lease's
	// end is an absolute instant, and what is left of it is worked out once the registration has
	// returned, since the write can take as long as the database likes. The presence itself is
	// bounded by the same instant, so a write or a release that is stuck past it holds nothing.
	var registered func()
	leaseEnd := time.Unix(adm.LeaseUntil, 0)
	if time.Until(leaseEnd) > 0 {
		// The registration waits on a lock that no context reaches, so it runs beside the handler:
		// when the hand-off ends first the handler lets go of the Agent socket and its place, and
		// the registration, if it ever returns, is undone by the goroutine that made it.
		type held struct {
			hold func()
			err  error
		}
		got := make(chan held, 1)
		go func() {
			h, err := m.cp.TrackConnectionUntil(hctx, ws.ID, leaseEnd)
			got <- held{h, err}
		}()
		select {
		case res := <-got:
			if res.err != nil {
				writeAPIErr(w, m.cp.ActivityError(res.err))
				return
			}
			registered = res.hold
		case <-hctx.Done():
			go func() {
				if res := <-got; res.hold != nil {
					res.hold()
				}
			}()
			a.refuse(w, http.StatusServiceUnavailable, "workspace_unavailable")
			return
		}
	}
	hold.Start(registered, leaseEnd, admitted, func() { a.noteSSHHold(sctx, ws.ID, adm.Workspace.Incarnation) })
	if sctx.Err() != nil || !time.Now().Before(expiry) {
		// A stop or revocation came meanwhile, or the hand-off ran past the deadline.
		if errors.Is(context.Cause(sctx), store.ErrSSHDeviceRevoked) {
			a.refuse(w, http.StatusUnauthorized, sshDeviceRevokedCode)
		} else {
			a.refuse(w, http.StatusServiceUnavailable, "workspace_unavailable")
		}
		return
	}

	// The upgrader writes only the header it is given, not w.Header(), so the 101 carries the latest
	// helper version only if it is passed here.
	var upHdr http.Header
	if a.helper.hasLatest {
		upHdr = http.Header{sshHelperLatestHeader: []string{a.helper.latest}}
	}
	up, err := a.upgrader.Upgrade(w, r, upHdr)
	if err != nil {
		return // the upgrader has answered
	}
	defer up.Close()
	stopWatch() // carry owns both sockets from here
	// The record of the opening is written beside the stream: watching for a stop must not wait on
	// the database, and the closing record waits for this one so that they stay in order.
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		a.audit(ctx, dev.TenantID, dev.IdentityID, "ssh.stream.open", dev.ID, "workspace "+ws.ID+" from "+addrOf(ip, r))
	}()
	reason := a.carry(sctx, cancel, up, down, dev.ID, adm.Workspace.Incarnation, ip, admitted, hold)
	// What the stream held goes before anything that can wait on the database.
	m.sshStreams.remove(streamID)
	hold.Close()
	<-opened
	a.audit(ctx, dev.TenantID, dev.IdentityID, "ssh.stream.close", dev.ID,
		fmt.Sprintf("workspace %s after %s: %s", ws.ID, time.Since(admitted).Round(time.Second), reason))
}

// newSSHHold is the hold of a stream admitted to a Workspace's incarnation. ctx is the stream's.
func (a *sshRelayAPI) newSSHHold(ctx context.Context, workspaceID string) *sshhold.Hold {
	return sshhold.New(func(end time.Time) (func(), error) {
		return a.mgr.cp.TrackConnectionUntil(ctx, workspaceID, end)
	})
}

// noteSSHHold is the hold's note: good for as long as a stream may go without a re-check, so the
// record of a stream that ended lapses within that time.
func (a *sshRelayAPI) noteSSHHold(ctx context.Context, workspaceID, incarnation string) {
	nctx, cancel := context.WithTimeout(ctx, sshReauthTimeout)
	defer cancel()
	if err := a.mgr.cp.Store().NoteSSHHold(nctx, workspaceID, incarnation, a.now().Add(a.deadline).Unix()); err != nil && ctx.Err() == nil {
		sshLogAsync("ssh relay: note the hold (ws=%s): %v", workspaceID, err)
	}
}

// sshStreamHeaderName is the Agent's header for the Control Plane's signature on a stream.
const sshStreamHeaderName = "X-AF-SSH-Stream"

func addrOf(ip ClientIP, r *http.Request) string {
	if ip.OK {
		return ip.IP.String()
	}
	return "unknown"
}

// carry moves the bytes both ways until one end or the re-check ends the stream, and says why.
// admitted is the monotonic start of admission: the re-check's first deadline runs from it. Each
// re-check that lets the stream go on also brings hold to the lease as it stands.
func (a *sshRelayAPI) carry(ctx context.Context, cancel context.CancelCauseFunc, up, down *websocket.Conn, deviceID, incarnation string, ip ClientIP, admitted time.Time, hold *sshhold.Hold) string {
	defer up.Close()
	defer func() {
		_ = down.Close()
		if errors.Is(context.Cause(ctx), store.ErrSSHDeviceRevoked) {
			// Close the Agent socket before trying the device, which may be blocked on a write.
			_ = up.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(sshDeviceRevokedClose, sshDeviceRevokedCode), time.Now().Add(sshCloseWriteWait))
		}
	}()
	up.SetReadLimit(sshReadLimit)
	down.SetReadLimit(sshReadLimit)
	end := func(why string) {
		cancel(errors.New(why))
	}
	var upMu, downMu sync.Mutex
	write := func(c *websocket.Conn, mu *sync.Mutex, mt int, data []byte) error {
		mu.Lock()
		defer mu.Unlock()
		_ = c.SetWriteDeadline(time.Now().Add(sshWriteWait))
		return c.WriteMessage(mt, data)
	}
	// Both ends keep a read deadline that a message or a ping/pong from the peer moves.
	for _, c := range []*websocket.Conn{up, down} {
		c := c
		_ = c.SetReadDeadline(time.Now().Add(sshPongWait))
		c.SetPongHandler(func(string) error { return c.SetReadDeadline(time.Now().Add(sshPongWait)) })
	}
	down.SetPingHandler(func(data string) error {
		_ = down.SetReadDeadline(time.Now().Add(sshPongWait))
		return down.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(sshWriteWait))
	})
	up.SetPingHandler(func(data string) error {
		_ = up.SetReadDeadline(time.Now().Add(sshPongWait))
		return up.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(sshWriteWait))
	})
	pump := func(from *websocket.Conn, to *websocket.Conn, toMu *sync.Mutex, name string) {
		for {
			mt, data, err := from.ReadMessage()
			if err != nil {
				end(name + " closed")
				return
			}
			_ = from.SetReadDeadline(time.Now().Add(sshPongWait))
			if mt != websocket.BinaryMessage {
				continue // only binary frames are the SSH stream
			}
			if err := write(to, toMu, websocket.BinaryMessage, data); err != nil {
				end("write to " + name + " peer failed")
				return
			}
		}
	}
	if !time.Now().Before(admitted.Add(a.deadline)) || ctx.Err() != nil {
		end("not carried in time")
		return "not carried in time"
	}
	go pump(up, down, &downMu, "device")
	go pump(down, up, &upMu, "workspace")
	// Keepalive towards the device: control frames with a short deadline of their own.
	go func() {
		ping := time.NewTicker(sshPingEvery)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ping.C:
				if err := up.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
					end("ping failed")
					return
				}
			}
		}
	}()
	// The supervisor writes to no socket and waits on nothing but its own channels: the re-check
	// runs apart from it, and the deadline is an absolute instant on the monotonic clock. A read
	// that never answers extends nothing; a result that arrives at or after the deadline is
	// dropped, whichever of the timer and the result the scheduler picks first.
	go func() {
		type look struct {
			lease int64
			err   error
			began time.Time
		}
		recheck := time.NewTicker(a.reauthEvery)
		defer recheck.Stop()
		looks := make(chan look, 1)
		inflight := false
		expiry := admitted.Add(a.deadline)
		dl := time.NewTimer(time.Until(expiry))
		defer dl.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-dl.C:
				end("not re-authorised in time")
				return
			case <-recheck.C:
				if inflight {
					continue
				}
				inflight = true
				go func(began time.Time) {
					rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), sshReauthTimeout)
					defer rcancel()
					lease, err := a.mgr.cp.Store().ReauthorizeSSHStream(rctx, deviceID, incarnation, a.now().Unix(), ruleCheck("", ip))
					looks <- look{lease, err, began}
				}(time.Now())
			case l := <-looks:
				inflight = false
				if !time.Now().Before(expiry) {
					end("not re-authorised in time")
					return
				}
				switch {
				case l.err == nil:
					if !dl.Stop() {
						select {
						case <-dl.C:
						default:
						}
					}
					expiry = l.began.Add(a.deadline)
					dl.Reset(time.Until(expiry))
					hold.Follow(time.Unix(l.lease, 0), l.began)
				case errors.Is(l.err, store.ErrSSHDeviceRevoked):
					cancel(store.ErrSSHDeviceRevoked)
					return
				case errors.Is(l.err, store.ErrSSHDeviceGone), errors.Is(l.err, store.ErrSSHRuleRefused),
					errors.Is(l.err, store.ErrSSHDisabled), errors.Is(l.err, store.ErrMembershipInactive):
					end("no longer authorised")
					return
				default:
					// Off this goroutine: a log sink that blocks must not hold up the deadline.
					sshLogAsync("ssh relay: re-check (device=%s): %v", deviceID, l.err)
				}
			}
		}
	}()
	<-ctx.Done()
	cause := context.Cause(ctx)
	if cause == context.Canceled {
		return "ended"
	}
	return cause.Error()
}

// sshLogSlots bounds the goroutines waiting on a log sink that has stopped.
var sshLogSlots = make(chan struct{}, 4)

// sshLogAsync logs without making the caller wait on the sink, and drops the line when a few
// writers are already waiting: a stuck sink must not collect a goroutine per failure.
func sshLogAsync(format string, args ...any) {
	select {
	case sshLogSlots <- struct{}{}:
		go func() {
			defer func() { <-sshLogSlots }()
			log.Printf(format, args...)
		}()
	default:
	}
}
