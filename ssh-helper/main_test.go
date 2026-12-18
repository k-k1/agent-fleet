package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// wsServer upgrades and hands the connection to serve.
func wsServer(t *testing.T, serve func(*websocket.Conn)) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		serve(conn)
	}))
	t.Cleanup(ts.Close)
	return "ws" + strings.TrimPrefix(ts.URL, "http")
}

func closeWith(c *websocket.Conn, code int) {
	_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""))
	// Wait for the peer's answer so the close frame is not cut off by the TCP teardown.
	_, _, _ = c.ReadMessage()
}

func TestWSRelaysBothWays(t *testing.T) {
	url := wsServer(t, func(c *websocket.Conn) {
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		_ = c.WriteMessage(websocket.BinaryMessage, append([]byte("got:"), data...))
		closeWith(c, websocket.CloseNormalClosure)
	})
	// stdin stays open, as ssh leaves it until the session ends.
	stdin, feed := io.Pipe()
	defer feed.Close()
	go func() { _, _ = feed.Write([]byte("SSH-2.0-test\r\n")) }()
	var out, errOut bytes.Buffer
	if rc := run([]string{"ws", url}, stdin, &out, &errOut); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, &errOut)
	}
	if out.String() != "got:SSH-2.0-test\r\n" || errOut.Len() != 0 {
		t.Fatalf("stdout=%q stderr=%q", &out, &errOut)
	}
}

func TestWSEndsWhenStdinCloses(t *testing.T) {
	url := wsServer(t, func(c *websocket.Conn) {
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	})
	var out, errOut bytes.Buffer
	if rc := run([]string{"ws", url}, strings.NewReader("bye"), &out, &errOut); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, &errOut)
	}
}

func TestWSReportsAnAbnormalEnd(t *testing.T) {
	url := wsServer(t, func(c *websocket.Conn) { closeWith(c, websocket.CloseInternalServerErr) })
	stdin, feed := io.Pipe()
	defer feed.Close()
	var out, errOut bytes.Buffer
	if rc := run([]string{"ws", url}, stdin, &out, &errOut); rc != 1 || !strings.Contains(errOut.String(), "connection lost") {
		t.Fatalf("rc=%d stderr=%q", rc, &errOut)
	}
}

func TestWSReportsARefusal(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "ssh_disabled", http.StatusNotFound)
	}))
	t.Cleanup(ts.Close)
	var out, errOut bytes.Buffer
	rc := run([]string{"ws", "ws" + strings.TrimPrefix(ts.URL, "http")}, strings.NewReader(""), &out, &errOut)
	if rc != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), "404") || !strings.Contains(errOut.String(), "ssh_disabled") {
		t.Fatalf("rc=%d stdout=%q stderr=%q", rc, &out, &errOut)
	}
}

func TestCleartextIsOnlyForThisMachine(t *testing.T) {
	for _, ok := range []string{"wss://af.example.com/x", "ws://127.0.0.1:1/x", "ws://[::1]:1/x", "ws://localhost/x"} {
		if err := checkURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"ws://af.example.com/x", "ws://10.0.0.1/x", "ws://127.0.0.1.example.com/x", "https://af.example.com/x"} {
		if checkURL(bad) == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

func TestTCPRelaysAndHalfCloses(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		// Answers only after EOF, so it needs the write side to be closed on its own.
		data, _ := io.ReadAll(c)
		_, _ = c.Write(append([]byte("got:"), data...))
	}()
	var out, errOut bytes.Buffer
	if rc := run([]string{"tcp", l.Addr().String()}, strings.NewReader("hello"), &out, &errOut); rc != 0 || out.String() != "got:hello" {
		t.Fatalf("rc=%d stdout=%q stderr=%q", rc, &out, &errOut)
	}
}

func TestBadArgumentsPrintUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"ws"}, {"udp", "x"}} {
		var out, errOut bytes.Buffer
		if rc := run(args, strings.NewReader(""), &out, &errOut); rc != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "usage:") {
			t.Errorf("%v: rc=%d stdout=%q stderr=%q", args, rc, &out, &errOut)
		}
	}
}

// A server that keeps the connection open but stops reading must not hang ssh for ever.
func TestAStalledServerEndsTheRelay(t *testing.T) {
	old := writeWait
	writeWait = 300 * time.Millisecond
	t.Cleanup(func() { writeWait = old })
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		<-release
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { close(release) })

	done := make(chan error, 1)
	go func() {
		done <- relayWS("ws"+strings.TrimPrefix(ts.URL, "http"), endless{}, io.Discard)
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "sending to the server") {
			t.Fatalf("err = %v, want the failed send", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the relay hung on a server that does not read")
	}
}

type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }

func TestServerTextIsMadePrintable(t *testing.T) {
	if got := printable([]byte("a\x1b[31mred\x00\nok\x7f\u009b\u009d")); got != "a?[31mred?\nok???" {
		t.Fatalf("got %q", got)
	}
}

// Text frames are not the SSH stream, and must not reach stdout.
func TestTextFramesAreNotRelayed(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte("not ssh"))
		_ = conn.WriteMessage(websocket.BinaryMessage, []byte("SSH-2.0\r\n"))
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
		time.Sleep(100 * time.Millisecond)
		_ = conn.Close()
	}))
	t.Cleanup(ts.Close)
	var out bytes.Buffer
	if err := relayWS("ws"+strings.TrimPrefix(ts.URL, "http"), strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "SSH-2.0\r\n" {
		t.Fatalf("stdout = %q", out.String())
	}
}
