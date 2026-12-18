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
	"strings"
	"time"
	"unicode"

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

// writeWait bounds one write: a peer that stops reading must not leave ssh waiting for ever.
var writeWait = 30 * time.Second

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
			defer resp.Body.Close()
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return fmt.Errorf("the server refused the connection: %s %s", resp.Status, printable(body))
		}
		return err
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)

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
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), deadline)
				_ = conn.NetConn().SetReadDeadline(deadline)
				return
			}
		}
	}()
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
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
				return nil
			}
			return fmt.Errorf("connection lost: %w", err)
		}
		if mt != websocket.BinaryMessage {
			continue // only binary frames are the SSH stream
		}
		if _, err := stdout.Write(data); err != nil {
			return err
		}
	}
}

// printable makes a server's text safe to show on a terminal: control characters, C1 ones and
// escape sequences included, become '?'.
func printable(b []byte) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return '?'
		}
		return r
	}, string(b))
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
