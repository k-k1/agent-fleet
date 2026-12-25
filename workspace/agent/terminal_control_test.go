package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// dialControl starts a session running script and attaches to it as the Console does.
func dialControl(t *testing.T, name, script string) *websocket.Conn {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	t.Setenv("AF_TMUX_SOCKET", "af-test-control-"+strconv.Itoa(os.Getpid()))
	t.Setenv("AF_TERMINAL_HISTORY_DIR", t.TempDir())
	if out, err := tmuxx.Cmd("new-session", "-d", "-s", session.TmuxName(name), script).CombinedOutput(); err != nil {
		t.Skipf("tmux new-session: %v %s", err, out)
	}
	t.Cleanup(func() { _ = tmuxx.Cmd("kill-server").Run() })
	srv := httptest.NewServer(http.HandlerFunc(handlePTY))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"?tty=control&session="+name, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	return conn
}

func TestHandlePTY_ControlAttach(t *testing.T) {
	const name = "af-test-control"
	conn := dialControl(t, name, `sh -c 'echo hello; read x; echo "got:$x"; read y; echo "pasted:$y"; read z'`)
	send := func(v any) {
		t.Helper()
		if err := conn.WriteJSON(v); err != nil {
			t.Fatal(err)
		}
	}
	mt, data, err := conn.ReadMessage()
	if err != nil || mt != websocket.TextMessage || string(data) != string(controlMsg) {
		t.Fatalf("first frame = %d %q %v, want the control marker", mt, data, err)
	}
	send(map[string]any{"type": "resize", "cols": 70, "rows": 20})
	send(map[string]any{"type": "ping"})

	var out string
	pong, sized := false, false
	readUntil := func(what string, ok func() bool) {
		t.Helper()
		for !ok() {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("waiting for %s: %v (output %q)", what, err, out)
			}
			if mt == websocket.BinaryMessage {
				out += string(data)
				continue
			}
			var m struct {
				Type                           string
				Cols, Rows, WantCols, WantRows int
			}
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatalf("frame %q: %v", data, err)
			}
			pong = pong || m.Type == "pong"
			sized = sized || m.Type == "size" && m.Cols == 70 && m.Rows == 20 && m.WantCols == 70 && m.WantRows == 20
		}
	}
	readUntil("the first screen", func() bool { return pong && sized && strings.Contains(out, "hello") })
	send(map[string]any{"type": "input", "data": "abc\r"})
	readUntil("the typed line", func() bool { return strings.Contains(out, "got:abc") })
	send(map[string]any{"type": "paste", "data": "xyz\r"})
	readUntil("the pasted line", func() bool { return strings.Contains(out, "pasted:xyz") })

	if err := tmuxx.Cmd("kill-session", "-t", session.ExactTarget(session.TmuxName(name))).Run(); err != nil {
		t.Fatal(err)
	}
	if ce := readCloseReason(t, conn); ce.Code != websocket.CloseNormalClosure || ce.Text != ptyCloseSessionStopped {
		t.Fatalf("close = %d %q, want %d %q", ce.Code, ce.Text, websocket.CloseNormalClosure, ptyCloseSessionStopped)
	}
}

// A Console that never reports a size must still get the screen.
func TestHandlePTY_ControlAttachWithoutASize(t *testing.T) {
	conn := dialControl(t, "af-test-control-nosize", "sh -c 'echo hello; sleep 60'")
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if mt == websocket.BinaryMessage && strings.Contains(string(data), "hello") {
			return
		}
	}
}

func TestHistoryBracketedPaste(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AF_TERMINAL_HISTORY_DIR", dir)
	for _, tc := range []struct {
		name, history string
		want          bool
	}{
		{"on", "a\x1b[?2004l\x1b[?2004hb", true},
		{"off", "\x1b[?2004h$ \x1b[?2004lrunning", false},
		{"never", "plain", false},
		{"none", "", false},
		{"trimmed", strings.Repeat("x", int(terminalHistoryMaxBytes)), true},
	} {
		if err := os.WriteFile(filepath.Join(dir, "s"+tc.name+".ansi"), []byte(tc.history), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := historyBracketedPaste("s" + tc.name); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
