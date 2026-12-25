package tmuxx

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type fakeSink struct {
	mu    sync.Mutex
	out   []byte
	sizes []string
	log   strings.Builder // output and sizes in the order they came
	frame int             // the longest Output call
}

func (s *fakeSink) Output(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out = append(s.out, b...)
	s.log.Write(b)
	s.frame = max(s.frame, len(b))
	return nil
}

func (s *fakeSink) Size(c, r uint16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sizes = append(s.sizes, fmt.Sprintf("%dx%d", c, r))
	fmt.Fprintf(&s.log, "<size %dx%d>", c, r)
	return nil
}

func (s *fakeSink) Pane(gen int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(&s.log, "<pane %d>", gen)
	return nil
}

func (s *fakeSink) events() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.log.String()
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
	if err := c.Input(0, []byte("k\x03é")); err != nil {
		t.Fatal(err)
	}
	if err := c.Paste(0, []byte(paste)); err != nil {
		t.Fatal(err)
	}
	want := "k\x03é" + paste
	pad := strings.Repeat(".", 60-len(want))
	if err := c.Input(0, []byte(pad)); err != nil {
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
	if err := c.Paste(0, []byte("hi")); err != nil {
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
	waitFor(t, "the first size", func() bool { return big.lastSize() == "100x30" })
	b := startControl(t, pane, small, 50, 15)
	waitFor(t, "the second size", func() bool { return small.lastSize() == "50x15" })
	waitFor(t, "the first client to learn it", func() bool { return big.lastSize() == "50x15" })
	if err := a.Input(0, []byte("x")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first client to take the size back", func() bool { return big.lastSize() == "100x30" })
	waitFor(t, "the second client to learn it", func() bool { return small.lastSize() == "100x30" })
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
	if err := c.Input(0, []byte("\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the window to fill", func() bool { return len(sink.text()) > controlWindow-controlFrame })
	waitFor(t, "the program to finish without an ack", func() bool { _, err := os.Stat(filepath.Join(dir, "late")); return err == nil })
	waitFor(t, "the stall", func() bool {
		c.credit.Lock()
		defer c.credit.Unlock()
		return c.behind
	})
	if n := len(sink.text()); n > controlWindow {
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
	_ = c.Input(0, []byte("\r"))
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
		80, []byte("\x1b[44mold\n"), nil, []byte("\x1b[1m\x1b[31mone\ntwo\x1b[0m\n"), nil, modeTracker{})
	want := "\x18\x1bc\x1b)0\x1b[44mold\x1b[m\r\n\x1b[1m\x1b[31mone\x1b[m\r\n\x1b[1m\x1b[31mtwo\x1b[0m\x1b[m\x0f\x1b[1;2r\x1b[2;3H"
	if string(got) != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if bytes.Contains(renderScreen(paneState{}, 80, []byte("visible row\n"), nil, nil, nil, modeTracker{}), []byte("visible row")) {
		t.Fatal("an empty history was drawn: tmux answers it with the first visible row")
	}
}

// tmux changes colours without a reset, so a line end that repeated every sequence seen would make
// a coloured scrollback grow with the square of its length.
func TestSGRPenKeepsOneEntryPerAttribute(t *testing.T) {
	var pen sgrPen
	for i := range 1000 {
		pen = pen.after(fmt.Appendf(nil, "\x1b[1m\x1b[%dmx\x1b[38;5;%dm\x1b[48;2;1;2;%dmy\x1b[4:3;58:5:7m", 31+i%7, i%256, i%256))
	}
	got := ""
	for _, a := range pen {
		got += a.code + " "
	}
	if got != "1 38;5;231 48;2;1;2;231 4:3 58:5:7 " {
		t.Fatalf("pen = %q", got)
	}
	if pen = pen.after([]byte("\x1b[0;7m")); len(pen) != 1 || pen[0].code != "7" {
		t.Fatalf("after a reset: %v", pen)
	}
}

func TestControlSendsAColouredScrollbackInFrames(t *testing.T) {
	pane, _ := controlSession(t, `i=0; while [ $i -lt 4000 ]; do i=$((i+1)); printf '\033[3%dmline-%d-0123456789012345678901234567890\n' $((i%7+1)) $i; done; echo DONE; sleep 60`)
	waitFor(t, "the output", func() bool { return paneFormat(t, "#{history_size}") > "3900" })
	sink := &fakeSink{}
	startControl(t, pane, sink, 80, 24)
	waitFor(t, "the last line", func() bool { return strings.Contains(sink.text(), "DONE") })
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.out) > 400_000 || sink.frame > controlFrame {
		t.Fatalf("%d bytes in frames up to %d", len(sink.out), sink.frame)
	}
}

// A program redraws at once when another client changes the size, so the size has to come first.
func TestControlSizePrecedesTheRedraw(t *testing.T) {
	pane, _ := controlSession(t, `trap 'echo "redraw:$(stty size):"' WINCH; echo ready; while :; do sleep 0.05; done`)
	sink, other := &fakeSink{}, &fakeSink{}
	startControl(t, pane, sink, 80, 24)
	waitFor(t, "the prompt", func() bool { return strings.Contains(sink.text(), "ready") })
	c := startControl(t, pane, other, 80, 24)
	for i := range uint16(10) {
		cols, rows := 60-i, 20-i
		if err := c.Resize(cols, rows); err != nil {
			t.Fatal(err)
		}
		mark := fmt.Sprintf("redraw:%d %d:", rows, cols)
		waitFor(t, mark, func() bool { return strings.Contains(sink.text(), mark) })
		sink.mu.Lock()
		before, _, _ := strings.Cut(sink.log.String(), mark)
		sink.mu.Unlock()
		if last := before[strings.LastIndex(before, "<size "):]; !strings.HasPrefix(last, fmt.Sprintf("<size %dx%d>", cols, rows)) {
			t.Fatalf("%s came after %.20q", mark, last)
		}
	}
}

func TestControlKeepsSizeAndOutputInOrder(t *testing.T) {
	sink := &fakeSink{}
	c := &ControlClient{sink: sink, pane: "%0", in: nopCloser{io.Discard}}
	c.changed = sync.NewCond(&c.credit)
	stream := "%output %0 old\n%layout-change @0 f95d,20x8,0,0,0 f95d,20x8,0,0,0 *\n%output %0 new\n"
	if err := c.read(bufio.NewReader(strings.NewReader(stream))); err != nil {
		t.Fatal(err)
	}
	c.ended = true
	if err := c.write(); err != nil || sink.log.String() != "old<size 20x8>new" {
		t.Fatalf("%v %q", err, sink.log.String())
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func TestLayoutChangedReadsTheActivePane(t *testing.T) {
	for _, tc := range []struct{ pane, layout, want string }{
		{"%0", "ecdd,10x5,0,0,0", "10x5"},
		{"%12", "a616,80x24,0,0{40x24,0,0,1,39x24,41,0[39x12,41,0,2,39x11,41,13,12]}", "39x11"},
		{"%3", "a616,80x24,0,0{40x24,0,0,1,39x24,41,0,2}", ""},
	} {
		sink := &fakeSink{}
		c := &ControlClient{sink: sink, pane: tc.pane}
		c.changed = sync.NewCond(&c.credit)
		c.layoutChanged([]byte("@0 " + tc.layout + " " + tc.layout + " *"))
		c.ended = true
		if err := c.write(); err != nil || sink.lastSize() != tc.want {
			t.Errorf("%s in %s: %q %v, want %q", tc.pane, tc.layout, sink.lastSize(), err, tc.want)
		}
	}
}

func TestModeTracker(t *testing.T) {
	for _, tc := range []struct {
		in, pen string
		on      bool
	}{
		{"text", "", false},
		{"\x1b[?2004h$ ", "", true},
		{"\x1b[?2004h\x1b[?25;02004l", "", false},
		{"\x1b[?2004h\x1b[?20\n04l", "", false},
		{"\x1b[?2004h\x1b[?2004\x18l", "", true},
		{"\x1b[?2004h\x1b[31m\x1bc", "", false},
		{"\x1b[?2004h\x1b[2004l\x1b[?12004l\x1b[?200", "", true},
		{"\x1b[1;31mred\x1b[22m\x1b[1m", "31 22 1 ", false},
		{"\x1b[31m\x1b7\x1b[0;44m\x1b8", "31 ", false},
		{"\x1b[31m\x1b[?1049h\x1b[m\x1b[7m\x1b[?1049l", "31 ", false},
	} {
		for size := 1; size <= len(tc.in); size++ {
			var m modeTracker
			for i := 0; i < len(tc.in); i += size {
				m.feed([]byte(tc.in[i:min(i+size, len(tc.in))]))
			}
			pen := ""
			for _, a := range m.pen {
				pen += a.code + " "
			}
			if m.bracket != tc.on || pen != tc.pen {
				t.Fatalf("%q in chunks of %d: on %v, pen %q", tc.in, size, m.bracket, pen)
			}
		}
	}
}

// A fresh screen must carry the mode the program has now. An old "on" would let a paste through
// without the question.
func TestControlFreshScreenHasTheCurrentPasteMode(t *testing.T) {
	pane, _ := controlSession(t, `echo ready; read x; printf '\033[?2004loff\n'; read x`)
	waitFor(t, "the prompt", func() bool { return paneFormat(t, "#{cursor_y}") == "1" })
	sink := &fakeSink{}
	c, err := StartControl("="+controlTestSession, pane, os.Environ(), sink)
	if err != nil {
		t.Fatal(err)
	}
	c.SetHistory(func(string) []byte { return []byte("\x1b[?2004h\x1b[1;35m") }, nil)
	done := make(chan struct{})
	go func() { defer close(done); _ = c.Run() }()
	defer func() { c.Close(); <-done }()
	_ = c.Begin(80, 24)
	waitFor(t, "the first screen", func() bool { return strings.Contains(sink.text(), "\x1b[1m\x1b[35m\x1b[?2004h") })
	_ = c.Input(0, []byte("\r"))
	waitFor(t, "the switch", func() bool { return strings.Contains(sink.text(), "off") })
	_ = c.seed()
	waitFor(t, "the fresh screen", func() bool { return strings.Count(sink.text(), "\x1bc") == 2 })
	if out := sink.text(); strings.Contains(out[strings.LastIndex(out, "\x1bc"):], "2004h") {
		t.Fatal("the fresh screen turned bracketed paste on again")
	}
}

// A full row leaves the cursor past the last column, and the next character wraps. Only writing
// the row again brings an emulator there.
func TestControlRestoresAPendingWrap(t *testing.T) {
	pane, _ := controlSession(t, `stty size >/dev/null; printf 'x\r\n%080d' 7; sleep 60`)
	waitFor(t, "the row", func() bool { return paneFormat(t, "#{cursor_x}") == "80" })
	sink := &fakeSink{}
	startControl(t, pane, sink, 80, 24)
	waitFor(t, "the first screen", func() bool { return sink.text() != "" })
	if want := "\x1b[2;1H" + fmt.Sprintf("%080d", 7) + "\x1b[m\x0f"; !strings.HasSuffix(sink.text(), want) {
		t.Fatalf("screen ends with %q", sink.text()[max(0, len(sink.text())-120):])
	}
}

// Another client may split the window, close a pane or be reading in copy mode.
func TestControlFollowsTheActivePane(t *testing.T) {
	pane, dir := controlSession(t, "echo first-pane; read x; echo typed:$x; sleep 60")
	if err := Cmd("copy-mode", "-t", pane).Run(); err != nil {
		t.Fatal(err)
	}
	sink := &fakeSink{}
	c := startControl(t, pane, sink, 80, 24)
	waitFor(t, "the first pane", func() bool { return strings.Contains(sink.text(), "first-pane") })
	if got := paneFormat(t, "#{pane_in_mode}"); got != "1" {
		t.Fatal("attaching ended the other client's copy mode")
	}
	if err := Cmd("split-window", "-h", "-t", controlTestSession, "echo second-pane; read x; echo $x >"+dir+"/second").Run(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second pane", func() bool {
		return strings.Contains(sink.events(), "<pane 1>") && strings.Contains(sink.text(), "second-pane") && sink.lastSize() != "80x24"
	})
	if out, _, _ := strings.Cut(sink.events(), "<pane 1>"); strings.Count(out, "\x1bc") != 2 {
		t.Fatalf("the pane was announced before its screen: %q", out)
	}
	_ = c.Input(0, []byte("old ")) // typed before the browser showed the second pane
	_ = c.Paste(0, []byte("old "))
	_ = c.Input(1, []byte("two\r")) // ends the second pane
	waitFor(t, "the second pane's input", func() bool { b, _ := os.ReadFile(dir + "/second"); return string(b) == "two\n" })
	waitFor(t, "the first pane again", func() bool {
		out := sink.text()
		return strings.Contains(out[strings.LastIndex(out, "\x1bc"):], "first-pane") && sink.lastSize() == "80x24"
	})
	waitFor(t, "its number", func() bool { return strings.Contains(sink.events(), "<pane 2>") })
	_ = c.Input(2, []byte("one\r"))
	waitFor(t, "the first pane's input", func() bool { return strings.Contains(sink.text(), "typed:one") })
}

// Attributes set before the attach colour what is written after it.
func TestControlRestoresTheAttributesInUse(t *testing.T) {
	pane, _ := controlSession(t, `printf '\033[1;31mred'; read x; printf 'still'; sleep 60`)
	waitFor(t, "the text", func() bool { return paneFormat(t, "#{cursor_x}") == "3" })
	sink := &fakeSink{}
	c, err := StartControl("="+controlTestSession, pane, os.Environ(), sink)
	if err != nil {
		t.Fatal(err)
	}
	c.SetHistory(func(string) []byte { return []byte("\x1b[1;31mred") }, nil)
	done := make(chan struct{})
	go func() { defer close(done); _ = c.Run() }()
	defer func() { c.Close(); <-done }()
	_ = c.Begin(80, 24)
	waitFor(t, "the first screen", func() bool { return strings.HasSuffix(sink.text(), "\x1b[1m\x1b[31m") })
}

// A session may end before the browser has caught up. What was held back then follows, also when an
// acknowledgement asked for a fresh screen that can no longer come.
func TestControlSendsTheEndOfTheOutput(t *testing.T) {
	for _, ackLate := range []bool{false, true} {
		t.Run(fmt.Sprintf("ack %v", ackLate), func(t *testing.T) {
			sink := &fakeSink{}
			c := &ControlClient{sink: sink, pane: "%0", in: nopCloser{io.Discard}}
			c.changed = sync.NewCond(&c.credit)
			c.unacked, c.behind = controlWindow, true
			c.discard([]byte("dropped "))
			if ackLate {
				c.Ack(controlWindow)
			}
			if err := c.relay([]byte("batched ")); err != nil { // read before the acknowledgement
				t.Fatal(err)
			}
			if err := c.read(bufio.NewReader(strings.NewReader("%output %0 LAST-ERROR\n%exit\n"))); err != nil {
				t.Fatal(err)
			}
			c.finish()
			c.ended = true
			if err := c.write(); err != nil || sink.text() != "dropped batched LAST-ERROR" {
				t.Fatalf("%v %q", err, sink.text())
			}
		})
	}
	c := &ControlClient{}
	c.discard([]byte(strings.Repeat("0123456789\n", controlTail/4)))
	if !c.tailCut || len(c.tail) > 2*controlTail || !strings.HasPrefix(string(c.tail), "0123456789\n") {
		t.Fatalf("cut %v, %d bytes, %.20q", c.tailCut, len(c.tail), c.tail)
	}
	c = &ControlClient{}
	c.discard([]byte("x" + strings.Repeat("進", controlTail) + "END"))
	if !strings.HasSuffix(string(c.tail), "進END") || !utf8.Valid(c.tail) || len(c.tail) > controlTail {
		t.Fatalf("one long line: %d bytes, %.20q", len(c.tail), c.tail)
	}
}

func TestCompleteFromTheRecord(t *testing.T) {
	long := strings.Repeat("some output ", 40)
	for _, tc := range []struct{ name, record, recent, tail, want string }{
		{"the rest", "a" + long + "b" + long + "end", "b" + long, "", "end"},
		{"after held output", long + "held end", long + "held", "held", "held end"},
		{"all received", "a" + long, long, "", ""},
		{"too little to find the place", "before one two", " one", "", "\x18\x1bcbefore one two"},
		{"nothing received", "before LAST", "", "", "\x18\x1bcbefore LAST"},
		{"a record that lags", "before", " one", "one", "one"},
		{"no record", "", " one", "one", "one"},
	} {
		sink := &fakeSink{}
		c := &ControlClient{sink: sink, tracked: true, record: true, recent: []byte(tc.recent), tail: []byte(tc.tail)}
		c.changed = sync.NewCond(&c.credit)
		c.final = func() []byte { return []byte(tc.record) }
		c.finish()
		c.ended = true
		if _ = c.write(); sink.text() != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, sink.text(), tc.want)
		}
	}
}

func TestTrimOutputCutsBetweenSequences(t *testing.T) {
	out := []byte("\x1b[?2004habc\x1b[?2004ldef")
	for at := range out {
		start, on := TrimOutput(out, at)
		if start < at || on != (start >= 8 && start < 19) {
			t.Errorf("at %d: %d %v", at, start, on)
		}
		if start > 11 && start < 19 || start > 0 && start < 8 {
			t.Errorf("at %d: cut inside a sequence, %d", at, start)
		}
	}
}

func TestOnlyTheRecordersPaneIsRecorded(t *testing.T) {
	pane, _ := controlSession(t, "sleep 60")
	if err := RecordPane(pane, "cat >/dev/null"); err != nil {
		t.Fatal(err)
	}
	if err := Cmd("split-window", "-t", pane, "sleep 60").Run(); err != nil {
		t.Fatal(err)
	}
	other := SessionPaneID(controlTestSession)
	if err := Cmd("pipe-pane", "-t", other, "cat >/dev/null").Run(); err != nil {
		t.Fatal(err)
	}
	if other == pane || !PaneRecorded(pane) || PaneRecorded(other) {
		t.Fatalf("%s recorded %v, %s recorded %v", pane, PaneRecorded(pane), other, PaneRecorded(other))
	}
}

// Leaving the alternate screen brings back the attributes that the normal screen was written with.
func TestRenderScreenKeepsTheNormalScreensAttributes(t *testing.T) {
	var m modeTracker
	m.feed([]byte("\x1b[31m\x1b[?1049h\x1b[34m"))
	got := string(renderScreen(paneState{alt: true, cursor: true, wrap: true}, 80, nil, []byte("n\n"), []byte("v\n"), nil, m))
	if !strings.Contains(got, "\x1b[31m\x1b[?1049h\x1b[m\x1b[2J\x1b[Hv") || !strings.HasSuffix(got, "\x1b[34m") {
		t.Fatalf("%q", got)
	}
}
