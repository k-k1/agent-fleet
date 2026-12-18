package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"

	"github.com/gorilla/websocket"
)

// The hidden commands `ws <url>` and `tcp <host:port>` are a test path: they neither sign in nor
// sign a request. workspace/agent/internal/sshx (the real-sshd tests) and
// scripts/workspace-ssh-reference use them as an ssh ProxyCommand against a server that needs no
// credential. They are not in the usage text, and the `config` block never names them; a member's
// ProxyCommand is `connect`.

// checkTestURL refuses cleartext to another host: wss is always allowed, ws only to this machine.
func checkTestURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	switch u.Scheme {
	case "wss":
		return nil
	case "ws":
		if ip := net.ParseIP(u.Hostname()); u.Hostname() == "localhost" || ip != nil && ip.IsLoopback() {
			return nil
		}
		return errors.New("ws:// is only allowed to this machine; use wss://")
	}
	return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
}

func (a *app) cmdTestWS(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return failf(exitUsage, "%s", usage)
	}
	if err := checkTestURL(args[0]); err != nil {
		return failf(exitFailed, "%v", err)
	}
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = dialTimeout
	conn, resp, err := dialer.DialContext(ctx, args[0], nil)
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			return failf(exitFailed, "the server refused the connection: %s", resp.Status)
		}
		return failf(exitFailed, "%v", err)
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)
	if err := relay(ctx, conn, a.stdin, a.stdout); err != nil {
		return failf(exitFailed, "%v", err)
	}
	return nil
}

func (a *app) cmdTestTCP(_ context.Context, args []string) error {
	if len(args) != 1 {
		return failf(exitUsage, "%s", usage)
	}
	conn, err := net.DialTimeout("tcp", args[0], dialTimeout)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	defer conn.Close()
	go func() {
		_, _ = io.Copy(conn, a.stdin)
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}()
	if _, err := io.Copy(a.stdout, conn); err != nil {
		return failf(exitFailed, "%v", err)
	}
	return nil
}
