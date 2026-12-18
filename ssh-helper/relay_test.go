package main

import (
	"bytes"
	"context"
	"io"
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

// relayTo dials url without signing (the relay is tested apart from the sign-in) and relays.
func relayTo(t *testing.T, url string, stdin io.Reader, stdout io.Writer) error {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)
	return relay(context.Background(), conn, stdin, stdout)
}

func closeWith(c *websocket.Conn, code int) {
	_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""))
	// Wait for the peer's answer so the close frame is not cut off by the TCP teardown.
	_, _, _ = c.ReadMessage()
}

func TestRelaysBothWays(t *testing.T) {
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
	var out bytes.Buffer
	if err := relayTo(t, url, stdin, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "got:SSH-2.0-test\r\n" {
		t.Fatalf("stdout=%q", &out)
	}
}

func TestRelayEndsWhenStdinCloses(t *testing.T) {
	url := wsServer(t, func(c *websocket.Conn) {
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	})
	if err := relayTo(t, url, strings.NewReader("bye"), io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestRelayReportsAnAbnormalEnd(t *testing.T) {
	url := wsServer(t, func(c *websocket.Conn) { closeWith(c, websocket.CloseInternalServerErr) })
	stdin, feed := io.Pipe()
	defer feed.Close()
	if err := relayTo(t, url, stdin, io.Discard); err == nil || !strings.Contains(err.Error(), "connection lost") {
		t.Fatalf("err=%v", err)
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
	go func() { done <- relayTo(t, "ws"+strings.TrimPrefix(ts.URL, "http"), endless{}, io.Discard) }()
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
	if err := relayTo(t, "ws"+strings.TrimPrefix(ts.URL, "http"), strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "SSH-2.0\r\n" {
		t.Fatalf("stdout = %q", out.String())
	}
}
