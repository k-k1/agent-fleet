// Command af-ssh-helper is the OpenSSH ProxyCommand for Agent Fleet Workspaces (ADR 0152): it
// relays the SSH byte stream between stdin/stdout and the Workspace.
//
// Stdout carries SSH protocol bytes only. Every diagnostic goes to stderr, and some clients
// merge stderr into the transport, so nothing is written there on a successful run.
package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"time"

	"github.com/gorilla/websocket"
)

const usage = `usage:
  af-ssh-helper ws <url>          relay over a WebSocket (wss, or ws to this machine)
  af-ssh-helper tcp <host:port>   relay over TCP, for testing against a forwarded port
`

const (
	dialTimeout = 20 * time.Second
	// closeGrace bounds the wait for the server's close after ssh has closed our stdin.
	closeGrace = 5 * time.Second
	chunk      = 32 << 10
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "ws":
		err = relayWS(args[1], stdin, stdout)
	case "tcp":
		err = relayTCP(args[1], stdin, stdout)
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "af-ssh-helper:", err)
		return 1
	}
	return 0
}

// checkURL refuses cleartext to another host: SSH protects its own stream, but the request that
// opens it will carry the caller's credential.
func checkURL(raw string) error {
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

func relayWS(raw string, stdin io.Reader, stdout io.Writer) error {
	if err := checkURL(raw); err != nil {
		return err
	}
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = dialTimeout
	conn, resp, err := dialer.Dial(raw, nil)
	if err != nil {
		if resp != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return fmt.Errorf("the server refused the connection: %s %s", resp.Status, body)
		}
		return err
	}
	defer conn.Close()

	// The only writer of data frames; control frames (pongs, close) are safe beside it.
	go func() {
		buf := make([]byte, chunk)
		for {
			n, err := stdin.Read(buf)
			if n > 0 && conn.WriteMessage(websocket.BinaryMessage, buf[:n]) != nil {
				return
			}
			if err != nil {
				deadline := time.Now().Add(closeGrace)
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), deadline)
				_ = conn.NetConn().SetReadDeadline(deadline)
				return
			}
		}
	}()
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			var timeout net.Error
			if websocket.IsCloseError(err, websocket.CloseNormalClosure) || errors.As(err, &timeout) && timeout.Timeout() {
				return nil
			}
			return fmt.Errorf("connection lost: %w", err)
		}
		if _, err := stdout.Write(data); err != nil {
			return err
		}
	}
}

func relayTCP(addr string, stdin io.Reader, stdout io.Writer) error {
	conn, err := net.DialTimeout("tcp", addr, dialTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	go func() {
		_, _ = io.Copy(conn, stdin)
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}()
	_, err = io.Copy(stdout, conn)
	return err
}
