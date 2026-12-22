package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	dialTimeout = 20 * time.Second
	// These values are part of the Control Plane's /ssh/stream protocol.
	deviceRevokedClose = 4403
	deviceRevokedCode  = "device_revoked"
	// closeGrace bounds the wait for the server's close after ssh has closed our stdin.
	closeGrace = 5 * time.Second
	chunk      = 32 << 10
)

// writeWait bounds one write: a peer that stops reading must not leave ssh waiting for ever.
var writeWait = 30 * time.Second

var errDeviceRevoked = errors.New("device revoked")

func (a *app) deviceRevokedError(d device) error {
	return a.signInAgain(exitRefused, "this device was revoked.", "", d, "--local")
}

// notUsedError is why a stored device is not used, with the command that fixes it when there is one.
func (a *app) notUsedError(v *view) error {
	err := failf(exitNotReady, "this device is not used: %s", visible(v.problem))
	if v.fix == nil {
		return err
	}
	return a.then(err, "To fix it, run:", v.fix...)
}

// cmdConnect is the OpenSSH ProxyCommand. It never writes known_hosts: a connection that could
// change it could be talked into trusting a different host. The one thing it may write is the
// device key file, once, to convert a key made by helper 0.1.0 (see store.upgradeKey), because ssh
// reads that file right after this command has connected. It never asks anything: stdin is the SSH
// stream, so the device is named by the block (--tenant and --membership, both local lookup keys
// that are not sent), or is the address's primary by its claim when the block names neither.
func (a *app) cmdConnect(ctx context.Context, args []string) error {
	var tenant, membership string
	pos, err := parseFlags(args, nil, map[string]*string{"tenant": &tenant, "membership": &membership})
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return a.usageError("connect <origin> [--tenant <slug> --membership <id>]")
	}
	origin, err := normalizeOrigin(pos[0])
	if err != nil {
		return failf(exitUsage, "%v", err)
	}
	if membership != "" && !membershipRE.MatchString(membership) || tenant != "" && !slugRE.MatchString(tenant) {
		return failf(exitUsage, "the tenant or membership in the ssh config is not in a form this helper accepts")
	}
	d, key, err := a.connectDevice(origin, tenant, membership)
	if err != nil {
		return err
	}
	if _, has, err := a.store.pinned(d.Alias); err != nil {
		return failf(exitNotReady, "cannot read the helper's known_hosts: %v", err)
	} else if !has {
		return a.failThen(exitNotReady, "no host key is pinned for "+origin+".", "Pin it, then connect again:", deviceArgs("trust", d)...)
	}
	conn, err := a.dialStream(ctx, d, key)
	if err != nil {
		return err
	}
	defer conn.Close()
	// relay can block in a write to stdout that OpenSSH is not reading, which no deadline reaches;
	// the supervisor ends the command on a signal anyway, and the process exits with it.
	done := make(chan error, 1)
	go func() { done <- relay(ctx, conn, a.stdin, a.stdout) }()
	select {
	case err := <-done:
		if errors.Is(err, errDeviceRevoked) {
			return a.deviceRevokedError(d)
		}
		if err != nil {
			return failf(exitFailed, "%v", err)
		}
		return nil
	case <-ctx.Done():
		_ = conn.Close()
		return failf(exitFailed, "interrupted")
	}
}

// dialStream upgrades a signed GET /ssh/stream. A refusal that shows our clock is off is retried
// once, with the expiry measured on the server's clock and a fresh nonce.
func (a *app) dialStream(ctx context.Context, d device, key ed25519.PrivateKey) (*websocket.Conn, error) {
	if err := checkOrigin(d.Origin); err != nil {
		return nil, failf(exitNotReady, "refusing to send a signed request: %v", err)
	}
	dialer := websocket.Dialer{
		HandshakeTimeout:  dialTimeout,
		Proxy:             http.ProxyFromEnvironment,
		TLSClientConfig:   a.tlsConfig,
		EnableCompression: false,
	}
	for attempt := 0; ; attempt++ {
		h, err := signHeaders(key, purposeConnect, d.Origin, http.MethodGet, "/ssh/stream", d.DeviceID, a.now(), a.clockOffset)
		if err != nil {
			return nil, err
		}
		h.Set("X-AF-SSH-Helper", a.helperHeader())
		conn, resp, err := dialer.DialContext(ctx, streamURL(d.Origin), h)
		if err == nil {
			conn.SetReadLimit(1 << 20)
			return conn, nil
		}
		if resp == nil {
			return nil, failf(exitNetwork, "cannot reach %s: %v", d.Origin, stripURL(err))
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		if oerr := a.observe(resp.StatusCode, resp.Header, body); oerr != nil {
			var old *tooOldError
			if errors.As(oerr, &old) {
				return nil, failf(exitTooOld, "%v", oerr)
			}
			return nil, oerr
		}
		res := &apiResult{status: resp.StatusCode, body: body, header: resp.Header}
		if res.status == http.StatusUnauthorized && res.code() == deviceRevokedCode {
			return nil, a.deviceRevokedError(d)
		}
		if off, ok := a.clockFix(resp.StatusCode, resp.Header); ok && attempt == 0 {
			a.clockOffset = off
			continue
		}
		switch {
		case res.status == http.StatusConflict:
			return nil, failf(exitRefused, "the Workspace is not running; start it in the Console and try again")
		case res.code() == "host_key_changed":
			return nil, failf(exitRefused, "the Workspace's host key changed and is held; an administrator has to approve it in the Console")
		}
		return nil, a.deviceRefusal("connect", res, d)
	}
}

// idleTimeout is how long the relay waits for any frame, a ping or pong included, before it calls
// the path dead. The Control Plane pings every 20 s, and so does the relay.
var (
	idleTimeout = 90 * time.Second
	pingEvery   = 20 * time.Second
)

// relay carries binary frames both ways between the WebSocket and stdin/stdout until either ends,
// the context is cancelled (Ctrl-C, SIGTERM) or the path goes silent. It returns as soon as the
// socket side ends; a goroutine still blocked reading stdin is left behind, and goes with the
// process, since stdin cannot be interrupted portably.
func relay(ctx context.Context, conn *websocket.Conn, stdin io.Reader, stdout io.Writer) error {
	var closing atomic.Bool // set once stdin ended: the read deadline is then the close grace
	refresh := func() {
		if !closing.Load() {
			_ = conn.SetReadDeadline(time.Now().Add(idleTimeout))
		}
	}
	refresh()
	ping := conn.PingHandler()
	conn.SetPingHandler(func(m string) error { refresh(); return ping(m) })
	conn.SetPongHandler(func(string) error { refresh(); return nil })

	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				_ = conn.Close() // wakes the reader
				return
			case <-t.C:
				_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeWait))
			}
		}
	}()

	// The only writer of data frames; control frames (pongs, close) are safe beside it.
	sendErr := make(chan error, 1)
	go func() {
		buf := make([]byte, chunk)
		for {
			n, err := stdin.Read(buf)
			if n > 0 {
				_ = conn.SetWriteDeadline(time.Now().Add(writeWait))
				if werr := conn.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
					// ErrCloseSent is the server's close being answered, which the reader reports.
					if !errors.Is(werr, websocket.ErrCloseSent) {
						sendErr <- werr
						_ = conn.NetConn().Close() // wakes the reader
					}
					return
				}
			}
			if err != nil {
				deadline := time.Now().Add(closeGrace)
				closing.Store(true)
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), deadline)
				_ = conn.NetConn().SetReadDeadline(deadline)
				return
			}
		}
	}()
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return errors.New("interrupted")
			}
			if e, ok := err.(*websocket.CloseError); ok && e.Code == deviceRevokedClose && e.Text == deviceRevokedCode {
				return errDeviceRevoked
			}
			if websocket.IsCloseError(err, websocket.CloseNormalClosure) {
				return nil
			}
			select {
			case werr := <-sendErr:
				return fmt.Errorf("sending to the server: %w", werr)
			default:
			}
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				if closing.Load() {
					return nil // stdin ended and the server did not answer the close in time
				}
				return errors.New("connection lost: nothing received from the server for too long")
			}
			return fmt.Errorf("connection lost: %w", err)
		}
		refresh()
		if mt != websocket.BinaryMessage {
			continue // only binary frames are the SSH stream
		}
		if _, err := stdout.Write(data); err != nil {
			return err
		}
	}
}

// connectDevice finds the device a ProxyCommand signs as, and loads its key. Before anything is
// signed the device must be the one the block names and must be consistent with the store (the
// claim, its owner line, its slot); any mismatch is exit 3.
func (a *app) connectDevice(origin, tenant, membership string) (device, ed25519.PrivateKey, error) {
	set := a.store.inspectOrigin(origin)
	var v *view
	switch {
	case membership != "":
		v = set.byMembership(membership)
		if v != nil && tenant != "" && v.rec.Slot != tenant && v.rec.Tenant != tenant {
			return device{}, nil, a.failThen(exitNotReady, "the ssh config names tenant "+tenant+" for this device, but this computer knows it as "+v.rec.Slot+".",
				"Rewrite the ssh config block:", "config", origin, "--tenant", v.rec.Slot, "--write")
		}
	case tenant != "":
		v = set.bySlug(tenant)
	default:
		if p := set.primary(); p != nil && p.state != stEmpty {
			v = p
		}
	}
	if v == nil || !v.hasRecord() && v.recErr == nil {
		return device{}, nil, a.notSignedIn(origin, tenant)
	}
	if v.recErr != nil {
		return device{}, nil, failf(exitNotReady, "%v", v.recErr)
	}
	if !v.usable {
		return device{}, nil, a.notUsedError(v)
	}
	key, err := a.store.loadKey(v.rec)
	if err != nil {
		return device{}, nil, failf(exitNotReady, "refusing to use the device key: %v", err)
	}
	return v.rec, key, nil
}
