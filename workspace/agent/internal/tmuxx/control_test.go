package tmuxx

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeSink struct {
	mu    sync.Mutex
	out   []byte
	sizes []string
}

func (s *fakeSink) Output(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out = append(s.out, b...)
	return nil
}

func (s *fakeSink) Size(c, r, wc, wr uint16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sizes = append(s.sizes, fmt.Sprintf("%dx%d want %dx%d", c, r, wc, wr))
	return nil
}

func (s *fakeSink) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.out)
}

func (s *fakeSink) lastSize() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sizes) == 0 {
		return ""
	}
	return s.sizes[len(s.sizes)-1]
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

const controlTestSession = "ctl"

// controlSession starts an 80x24 session running script in sh and returns its pane.
func controlSession(t *testing.T, script string) (pane, dir string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	t.Setenv("AF_TMUX_SOCKET", fmt.Sprintf("af-ctl-%d-%d", os.Getpid(), time.Now().UnixNano()))
	dir = t.TempDir()
	file := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Cmd("kill-server").Run() })
	conf := filepath.Join(dir, "tmux.conf")
	if err := os.WriteFile(conf, []byte("set -g status off\nset -g history-limit 5000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := Cmd("-f", conf, "new-session", "-d", "-x", "80", "-y", "24", "-s", controlTestSession,
		"cd "+dir+"; exec sh "+file).CombinedOutput(); err != nil {
		t.Skipf("tmux new-session: %v %s", err, out)
	}
	return SessionPaneID(controlTestSession), dir
}

func startControl(t *testing.T, pane string, sink *fakeSink, cols, rows uint16) *ControlClient {
	t.Helper()
	c, err := StartControl("="+controlTestSession, pane, append(os.Environ(), "TERM=xterm-256color"), sink)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = c.Run() }()
	t.Cleanup(func() { c.Close(); <-done })
	if err := c.Begin(cols, rows); err != nil {
		t.Fatal(err)
	}
	return c
}

func paneFormat(t *testing.T, format string) string {
	t.Helper()
	out, err := Output("display-message", "-p", "-t", controlTestSession, format)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// Every line must arrive exactly once: those printed before the attach through the capture, those
// after it through the stream, and none twice at the seam.
func TestControlRelaysEveryLineOnce(t *testing.T) {
	pane, _ := controlSession(t, "i=0; while [ $i -lt 3000 ]; do i=$((i+1)); echo \"<$i>\"; done; sleep 60")
	sink := &fakeSink{}
	startControl(t, pane, sink, 80, 24)
	waitFor(t, "the last line", func() bool { return strings.Contains(sink.text(), "<3000>") })
	out := sink.text()
	for i := 1; i <= 3000; i++ {
		if n := strings.Count(out, fmt.Sprintf("<%d>", i)); n != 1 {
			t.Fatalf("line %d arrived %d times, want once", i, n)
		}
	}
}

func TestControlInputAndPaste(t *testing.T) {
	pane, dir := controlSession(t, "stty raw -echo; printf 'ready'; dd bs=1 count=60 of=got 2>/dev/null; sleep 60")
	sink := &fakeSink{}
	c := startControl(t, pane, sink, 80, 24)
	waitFor(t, "the prompt", func() bool { return strings.Contains(sink.text(), "ready") })
	paste := "a\"b$HOME;#{x}\\ \r日本'\x1b[A"
	if err := c.Input([]byte("k\x03é")); err != nil {
		t.Fatal(err)
	}
	if err := c.Paste([]byte(paste)); err != nil {
		t.Fatal(err)
	}
	want := "k\x03é" + paste
	pad := strings.Repeat(".", 60-len(want))
	if err := c.Input([]byte(pad)); err != nil {
		t.Fatal(err)
	}
	var got []byte
	waitFor(t, "the bytes", func() bool { got, _ = os.ReadFile(filepath.Join(dir, "got")); return len(got) == 60 })
	if string(got) != want+pad {
		t.Fatalf("pane read %q, want %q", got, want+pad)
	}
	if out, _ := Output("list-buffers"); len(out) != 0 {
		t.Fatalf("paste left a tmux buffer: %s", out)
	}
}

func TestControlPasteIsBracketedWhenThePaneAsksForIt(t *testing.T) {
	pane, dir := controlSession(t, "stty raw -echo; printf '\\033[?2004hready'; dd bs=1 count=14 of=got 2>/dev/null; sleep 60")
	sink := &fakeSink{}
	c := startControl(t, pane, sink, 80, 24)
	waitFor(t, "the prompt", func() bool { return strings.Contains(sink.text(), "ready") })
	if err := c.Paste([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	var got []byte
	waitFor(t, "the bytes", func() bool { got, _ = os.ReadFile(filepath.Join(dir, "got")); return len(got) == 14 })
	if string(got) != "\x1b[200~hi\x1b[201~" {
		t.Fatalf("pane read %q", got)
	}
}

// The window follows the client typed into, and the other one is told.
func TestControlSizeFollowsTheClientInUse(t *testing.T) {
	pane, _ := controlSession(t, "sleep 60")
	big, small := &fakeSink{}, &fakeSink{}
	a := startControl(t, pane, big, 100, 30)
	waitFor(t, "the first size", func() bool { return big.lastSize() == "100x30 want 100x30" })
	b := startControl(t, pane, small, 50, 15)
	waitFor(t, "the second size", func() bool { return small.lastSize() == "50x15 want 50x15" })
	waitFor(t, "the first client to learn it", func() bool { return big.lastSize() == "50x15 want 100x30" })
	if err := a.Input([]byte("x")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first client to take the size back", func() bool { return big.lastSize() == "100x30 want 100x30" })
	waitFor(t, "the second client to learn it", func() bool { return small.lastSize() == "100x30 want 50x15" })
	if got := paneFormat(t, "#{pane_width}x#{pane_height}"); got != "100x30" {
		t.Fatalf("pane is %s, want 100x30", got)
	}
	b.Close()
}

func TestControlRestoresAFullScreenProgram(t *testing.T) {
	pane, _ := controlSession(t, `echo before; printf '\033[?1049h\033[2J\033[3;5HALT\033[?1h\033[?1002h\033[?1006h\033[?25l\033[7;9H'; sleep 60`)
	waitFor(t, "the alternate screen", func() bool { return paneFormat(t, "#{alternate_on} #{cursor_x}") == "1 8" })
	sink := &fakeSink{}
	startControl(t, pane, sink, 80, 24)
	waitFor(t, "the screen", func() bool { return strings.Contains(sink.text(), "\x1b[?1006h") })
	out := sink.text()
	before, alt, ok := strings.Cut(out, "\x1b[?1049h")
	if !ok || !strings.Contains(before, "before") || strings.Contains(before, "ALT") {
		t.Fatalf("normal screen = %q", before)
	}
	for _, want := range []string{"\r\n    ALT", "\x1b[7;9H", "\x1b[?1h", "\x1b[?1002h", "\x1b[?25l"} {
		if !strings.Contains(alt, want) {
			t.Errorf("alternate screen lacks %q in %q", want, alt)
		}
	}
	if strings.Contains(alt, "\x1b[?1003h") {
		t.Error("a mouse mode the program did not ask for was set")
	}
}

// A browser that stops acknowledging must stop the relay, not grow a buffer, and must not stop the
// program in the pane; once it catches up it gets the current screen.
func TestControlHoldsOutputUntilAcked(t *testing.T) {
	pane, dir := controlSession(t, "read x; yes 0123456789012345678901234567890123456789 | head -c 6000000; echo; echo THE-END; : >late; sleep 60")
	sink := &fakeSink{}
	c := startControl(t, pane, sink, 80, 24)
	waitFor(t, "the first screen", func() bool { return sink.text() != "" })
	if err := c.Input([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the window to fill", func() bool { return len(sink.text()) >= controlWindow })
	waitFor(t, "the program to finish without an ack", func() bool { _, err := os.Stat(filepath.Join(dir, "late")); return err == nil })
	waitFor(t, "the stall", func() bool {
		c.credit.Lock()
		defer c.credit.Unlock()
		return c.behind
	})
	if n := len(sink.text()); n > controlWindow+128<<10 {
		t.Fatalf("%d bytes relayed without an ack, window is %d", n, controlWindow)
	}
	acked := 0
	waitFor(t, "a fresh screen with the end of the output", func() bool {
		out := sink.text()
		c.Ack(len(out) - acked)
		acked = len(out)
		first := strings.Index(out, "\x1bc")
		fresh := strings.LastIndex(out, "\x1bc")
		return fresh > first && strings.Contains(out[fresh:], "THE-END")
	})
}

func TestControlEndsWithTheSession(t *testing.T) {
	pane, _ := controlSession(t, "read x")
	sink := &fakeSink{}
	c, err := StartControl("="+controlTestSession, pane, os.Environ(), sink)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Run() }()
	_ = c.Begin(80, 24)
	waitFor(t, "the first screen", func() bool { return sink.text() != "" })
	_ = c.Input([]byte("\r"))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil when the session ends", err)
		}
	case <-time.After(10 * time.Second):
		c.Close()
		t.Fatal("Run did not return after the session ended")
	}
}

func TestTitleFilter(t *testing.T) {
	in := "a\x1bktitle\x1b\\b\x1b[31mc\x1b\x1bkx\x1b\\d\x1bkcut\x18e"
	want := "ab\x1b[31mc\x1bde"
	for size := 1; size <= len(in); size++ {
		var f titleFilter
		var got []byte
		for i := 0; i < len(in); i += size {
			got = f.filter(got, []byte(in[i:min(i+size, len(in))]))
		}
		if string(got) != want {
			t.Fatalf("chunks of %d: %q, want %q", size, got, want)
		}
	}
}

func TestUnescapeControl(t *testing.T) {
	if got := unescapeControl([]byte(`a\033[m\134033 日\015\012\12`)); string(got) != "a\x1b[m\\033 日\r\n\\12" {
		t.Fatalf("got %q", got)
	}
}

func TestQuoteControlLeavesNothingToParse(t *testing.T) {
	got := quoteControl([]byte("a\"; kill-server\n$X\\#\x00\xe6"))
	if got != `"a\042\073 kill\055server\012\044X\134\043\346"` {
		t.Fatalf("got %s", got)
	}
}

// Rows that scroll in take the current background, so a line end must be written without colours
// and the colours set again after it.
func TestRenderScreenKeepsColoursOffLineEnds(t *testing.T) {
	got := renderScreen(paneState{cursor: true, wrap: true, x: 2, y: 1, bottom: 1, history: 1},
		[]byte("\x1b[44mold\n"), nil, []byte("\x1b[1m\x1b[31mone\ntwo\x1b[0m\n"), false)
	want := "\x18\x1bc\x1b)0\x1b[44mold\x1b[m\r\n\x1b[1m\x1b[31mone\x1b[m\r\n\x1b[1m\x1b[31mtwo\x1b[0m\x1b[m\x0f\x1b[1;2r\x1b[2;3H"
	if string(got) != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if bytes.Contains(renderScreen(paneState{}, []byte("visible row\n"), nil, nil, false), []byte("visible row")) {
		t.Fatal("an empty history was drawn: tmux answers it with the first visible row")
	}
}
