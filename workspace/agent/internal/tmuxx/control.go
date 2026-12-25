package tmuxx

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ControlSink receives what one browser terminal has to show. All calls come from one
// goroutine, in order.
type ControlSink interface {
	// Output is pane output for the terminal emulator.
	Output(b []byte) error
	// Size is the pane's real size. want is the size this client last asked for: the two
	// differ while another client decides the window's size.
	Size(cols, rows, wantCols, wantRows uint16) error
}

// controlWindow is how many output bytes may be on their way to the emulator without an Ack.
// Without it a pane that prints faster than the browser parses overruns xterm.js's write
// buffer, which then throws output away.
const controlWindow = 1 << 20

// controlStall is how long a full window holds the pane back. tmux stops reading a pane while its
// control client does not read, which blocks the program itself. A short wait slows a burst to the
// emulator's speed; past it the emulator is taken for gone (a sleeping laptop keeps its socket),
// output is dropped, and the screen is sent afresh once it catches up.
const controlStall = 3 * time.Second

// controlPauseAfter is how many seconds this client may lag before tmux drops its backlog and
// reports %pause; Run then sends the screen afresh. Without it tmux buffers the whole backlog
// and ends a client that is five minutes behind.
const controlPauseAfter = 5

// controlInputChunk bounds the bytes one send-keys line carries.
const controlInputChunk = 1024

// ControlClient is a tmux control-mode client (tmux -C) attached to one session. tmux sends it
// the pane's own bytes instead of a redrawn screen, so the terminal emulator that receives them
// keeps real scrollback and owns selection. An ordinary attach cannot give that: tmux repaints
// the visible screen and skips lines that scrolled by (measured: 415 of 500 lines lost).
//
// The emulator must not answer terminal queries: tmux parses the same bytes and answers them.
type ControlClient struct {
	sink   ControlSink
	target string // exact session target
	pane   string
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    io.ReadCloser

	// mu keeps a command line and its pending entry in the same order as tmux's replies,
	// and guards the sizes.
	mu       sync.Mutex
	pending  []*controlGroup
	want     controlSize
	window   controlSize
	seeding  bool // output is dropped until the screen capture that contains it arrives
	pastes   int
	bracket  bool // initial bracketed-paste state (see SetBracketedPaste)
	titleBuf titleFilter

	// credit guards what is on its way to the sink. It is never held while taking mu.
	credit  sync.Mutex
	changed *sync.Cond
	unacked int
	behind  bool // output is dropped until the emulator has caught up (see controlStall)
	queue   []func() error
	ended   bool // no more output; the writer finishes the queue
	closed  bool
}

type controlSize struct{ cols, rows uint16 }

// controlGroup is one command line: tmux answers each of its commands with its own block, and
// drops the rest of the line after a failed one.
type controlGroup struct {
	left    int
	replies [][]byte
	done    func(replies [][]byte, failed bool) error
}

// StartControl attaches a control client to the session. pane is the pane whose output is
// relayed. env is the client's environment.
func StartControl(target, pane string, env []string, sink ControlSink) (*ControlClient, error) {
	// -N: never start a server for a session that has just ended. -u: without it a client in a
	// non-UTF-8 locale gets every wide character replaced.
	c := &ControlClient{sink: sink, target: target, pane: pane, cmd: Cmd("-N", "-u", "-C", "attach-session", "-t", target)}
	c.changed = sync.NewCond(&c.credit)
	c.cmd.Env = env
	var err error
	if c.in, err = c.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	if c.out, err = c.cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	c.seeding = true
	if err := c.cmd.Start(); err != nil {
		return nil, err
	}
	return c, nil
}

// SetBracketedPaste gives the pane's bracketed-paste state for the first screen. tmux 3.5a has no
// format for it. Call it before Begin.
func (c *ControlClient) SetBracketedPaste(on bool) { c.bracket = on }

// Begin sizes the window for this client and asks for the first screen. cols or rows 0 keeps the
// window as it is.
func (c *ControlClient) Begin(cols, rows uint16) error {
	if err := c.send(1, fmt.Sprintf("refresh-client -f pause-after=%d", controlPauseAfter), nil); err != nil {
		return err
	}
	if cols > 0 && rows > 0 {
		c.mu.Lock()
		c.want = controlSize{cols, rows}
		c.mu.Unlock()
		if err := c.send(1, fmt.Sprintf("refresh-client -C %dx%d", cols, rows), nil); err != nil {
			return err
		}
	}
	return c.seed()
}

// send writes one command line made of n commands.
func (c *ControlClient) send(n int, line string, done func([][]byte, bool) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sendLocked(n, line, done)
}

func (c *ControlClient) sendLocked(n int, line string, done func([][]byte, bool) error) error {
	c.pending = append(c.pending, &controlGroup{left: n, done: done})
	_, err := io.WriteString(c.in, line+"\n")
	return err
}

// controlStateFormat lists the pane state a capture does not carry; paneState parses it.
const controlStateFormat = "#{alternate_on} #{cursor_x} #{cursor_y} #{alternate_saved_x} #{alternate_saved_y} " +
	"#{history_size} #{scroll_region_upper} #{scroll_region_lower} #{cursor_flag} #{keypad_cursor_flag} " +
	"#{keypad_flag} #{wrap_flag} #{origin_flag} #{insert_flag} #{mouse_standard_flag} #{mouse_button_flag} " +
	"#{mouse_all_flag} #{mouse_utf8_flag} #{mouse_sgr_flag}"

const controlSizeFormat = "#{window_width} #{window_height} #{pane_width} #{pane_height}"

// seed asks for the whole screen, scrollback included. The commands share one line, so tmux runs
// them without reading the pane in between: output reported before the reply is already in the
// capture, output after it is not.
func (c *ControlClient) seed() error {
	p := c.pane
	line := strings.Join([]string{
		"copy-mode -q -t " + p, // keys would go to copy mode, which this client does not show
		"display-message -p -t " + p + ` "` + controlSizeFormat + `"`,
		"display-message -p -t " + p + ` "` + controlStateFormat + `"`,
		"capture-pane -p -e -J -t " + p + " -S - -E -1",
		"capture-pane -p -e -J -q -a -t " + p,
		"capture-pane -p -e -J -t " + p,
	}, " ; ")
	return c.send(6, line, func(r [][]byte, failed bool) error {
		if failed {
			return errors.New("tmux could not capture the pane")
		}
		if err := c.reportSize(r[1]); err != nil {
			return err
		}
		c.mu.Lock()
		c.seeding = false
		bracket := c.bracket
		c.titleBuf = titleFilter{}
		c.mu.Unlock()
		return c.relay(renderScreen(parsePaneState(r[2]), r[3], r[4], r[5], bracket))
	})
}

func (c *ControlClient) reportSize(reply []byte) error {
	var w, h, pw, ph uint16
	if _, err := fmt.Sscan(string(reply), &w, &h, &pw, &ph); err != nil {
		return nil // the pane is going away; %exit follows
	}
	c.mu.Lock()
	c.window = controlSize{w, h}
	want := c.want
	c.mu.Unlock()
	if want.cols == 0 {
		want = controlSize{pw, ph}
	}
	c.enqueue(0, func() error { return c.sink.Size(pw, ph, want.cols, want.rows) })
	return nil
}

func (c *ControlClient) askSizeLocked() error {
	return c.sendLocked(1, "display-message -p -t "+c.pane+` "`+controlSizeFormat+`"`,
		func(r [][]byte, failed bool) error {
			if failed {
				return nil
			}
			return c.reportSize(r[0])
		})
}

// Resize sets the size of this client. The window follows it only while this client is the one
// tmux saw used last (window-size latest).
func (c *ControlClient) Resize(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.want = controlSize{cols, rows}
	if err := c.sendLocked(1, fmt.Sprintf("refresh-client -C %dx%d", cols, rows), nil); err != nil {
		return err
	}
	return c.askSizeLocked()
}

// claimLocked makes the window follow this client if another one decides its size. Keys sent with
// send-keys do not count as use of a control client, so tmux would never switch by itself.
func (c *ControlClient) claimLocked() error {
	if c.want.cols == 0 || c.window == c.want || c.window.cols == 0 {
		return nil
	}
	c.window = c.want // one claim is enough; the size reply corrects it
	if err := c.sendLocked(2, fmt.Sprintf("switch-client -t %s ; refresh-client -C %dx%d",
		c.target, c.want.cols, c.want.rows), nil); err != nil {
		return err
	}
	return c.askSizeLocked()
}

// Input types raw bytes into the pane.
func (c *ControlClient) Input(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.claimLocked(); err != nil {
		return err
	}
	for len(b) > 0 {
		n := min(len(b), controlInputChunk)
		var sb strings.Builder
		sb.WriteString("send-keys -t " + c.pane + " -H")
		for _, x := range b[:n] {
			fmt.Fprintf(&sb, " %02x", x)
		}
		if err := c.sendLocked(1, sb.String(), nil); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// Paste pastes text. tmux adds the bracketed-paste markers when the pane's program asked for
// them, which the emulator cannot know after a reattach.
func (c *ControlClient) Paste(text []byte) error {
	if len(text) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.claimLocked(); err != nil {
		return err
	}
	c.pastes++
	name := fmt.Sprintf("af-paste-%d-%d", c.cmd.Process.Pid, c.pastes)
	// -r: the text arrives with its line ends already chosen.
	return c.sendLocked(2, "set-buffer -b "+name+" -- "+quoteControl(text)+
		" ; paste-buffer -p -r -d -b "+name+" -t "+c.pane, nil)
}

// Colors reports the emulator's default colours, which tmux uses to answer OSC 10 / 11 queries.
// Values other than rgb:… are ignored.
func (c *ControlClient) Colors(fg, bg string) error {
	for code, v := range map[string]string{"10": fg, "11": bg} {
		if !validControlColor(v) {
			continue
		}
		if err := c.send(1, "refresh-client -r "+
			quoteControl([]byte(c.pane+":\x1b]"+code+";"+v+"\x1b\\")), nil); err != nil {
			return err
		}
	}
	return nil
}

func validControlColor(v string) bool {
	rest, ok := strings.CutPrefix(v, "rgb:")
	return ok && len(rest) <= 14 && strings.Trim(rest, "0123456789abcdefABCDEF/") == "" && strings.Count(rest, "/") == 2
}

// quoteControl quotes b as one tmux command argument. Every byte that is not a plain letter or
// digit is an octal escape, so no byte of b can end the argument or the line. NUL cannot be part
// of an argument and is dropped.
func quoteControl(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b)*2 + 2)
	sb.WriteByte('"')
	for _, x := range b {
		switch {
		case x == 0:
		case x == ' ' || x >= '0' && x <= '9' || x >= 'A' && x <= 'Z' || x >= 'a' && x <= 'z':
			sb.WriteByte(x)
		default:
			fmt.Fprintf(&sb, `\%03o`, x)
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// Ack reports n output bytes the emulator has parsed.
func (c *ControlClient) Ack(n int) {
	if n <= 0 {
		return
	}
	c.credit.Lock()
	c.unacked = max(0, c.unacked-n)
	caughtUp := c.behind && c.unacked < controlWindow/2
	c.credit.Unlock()
	c.changed.Broadcast()
	if !caughtUp {
		return
	}
	// seeding first: output that arrives from here on is in the capture.
	c.mu.Lock()
	c.seeding = true
	c.mu.Unlock()
	c.credit.Lock()
	c.behind = false
	c.credit.Unlock()
	_ = c.seed() // fails only when the client has ended, which Run reports
}

// relay queues b for the emulator. A full window waits for controlStall at most.
func (c *ControlClient) relay(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	c.credit.Lock()
	defer c.credit.Unlock()
	if c.unacked >= controlWindow && !c.behind && !c.closed {
		expired := false
		t := time.AfterFunc(controlStall, func() {
			c.credit.Lock()
			expired = true
			c.credit.Unlock()
			c.changed.Broadcast()
		})
		for c.unacked >= controlWindow && !c.closed && !expired {
			c.changed.Wait()
		}
		t.Stop()
		c.behind = c.unacked >= controlWindow
	}
	if c.closed {
		return io.ErrClosedPipe
	}
	if !c.behind {
		c.enqueueLocked(len(b), func() error { return c.sink.Output(b) })
	}
	return nil
}

func (c *ControlClient) enqueue(n int, write func() error) {
	c.credit.Lock()
	defer c.credit.Unlock()
	c.enqueueLocked(n, write)
}

func (c *ControlClient) enqueueLocked(n int, write func() error) {
	c.unacked += n
	c.queue = append(c.queue, write)
	c.changed.Broadcast()
}

// write hands the queue to the sink. It is apart from Run's reader because a sink can block on a
// dead connection, and the reader must not (see controlStall).
func (c *ControlClient) write() error {
	for {
		c.credit.Lock()
		for len(c.queue) == 0 && !c.ended && !c.closed {
			c.changed.Wait()
		}
		if c.closed || len(c.queue) == 0 {
			c.credit.Unlock()
			return nil
		}
		next := c.queue[0]
		c.queue = c.queue[1:]
		c.credit.Unlock()
		if err := next(); err != nil {
			return err
		}
	}
}

// Close ends the client; the session keeps running.
func (c *ControlClient) Close() {
	c.credit.Lock()
	c.closed = true
	c.credit.Unlock()
	c.changed.Broadcast()
	_ = c.in.Close()
	_ = c.cmd.Process.Kill()
}

// Run relays the pane until the session ends, the client is closed or the sink fails. It reaps
// the tmux client before it returns.
func (c *ControlClient) Run() error {
	written := make(chan error, 1)
	go func() {
		err := c.write()
		if err != nil {
			c.Close()
		}
		written <- err
	}()
	err := c.read(bufio.NewReaderSize(c.out, 64<<10))
	c.credit.Lock()
	c.ended = true
	c.credit.Unlock()
	c.changed.Broadcast()
	if werr := <-written; werr != nil {
		err = werr
	}
	c.Close()
	_ = c.cmd.Wait()
	return err
}

func (c *ControlClient) read(r *bufio.Reader) error {
	var batch []byte
	flush := func() error {
		b := batch
		batch = nil
		return c.relay(b)
	}
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			_ = flush()
			if err == io.EOF {
				return nil
			}
			return err
		}
		line = line[:len(line)-1]
		if pane, data, ok := parseControlOutput(line); ok {
			if pane != c.pane {
				continue
			}
			c.mu.Lock()
			if !c.seeding {
				batch = c.titleBuf.filter(batch, unescapeControl(data))
			}
			c.mu.Unlock()
			// Join what tmux has already written into one frame.
			if r.Buffered() > 0 && len(batch) < 32<<10 {
				continue
			}
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		if err := flush(); err != nil {
			return err
		}
		switch word, rest, _ := bytes.Cut(line, []byte(" ")); string(word) {
		case "%begin":
			if err := c.readReply(r, rest); err != nil {
				return err
			}
		case "%layout-change":
			c.mu.Lock()
			err := c.askSizeLocked()
			c.mu.Unlock()
			if err != nil {
				return err
			}
		case "%pause":
			if string(rest) != c.pane {
				continue
			}
			c.mu.Lock()
			c.seeding = true
			err := c.sendLocked(1, "refresh-client -A "+quoteControl([]byte(c.pane+":continue")), nil)
			c.mu.Unlock()
			if err == nil {
				err = c.seed()
			}
			if err != nil {
				return err
			}
		case "%exit":
			return nil
		}
	}
}

// readReply reads one command's reply up to its %end or %error. guard is "<time> <number> <flags>";
// flags is 1 for a command this client sent.
func (c *ControlClient) readReply(r *bufio.Reader, guard []byte) error {
	guard = bytes.Clone(guard)
	var body []byte
	failed := false
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return nil // the client ended mid-reply; the caller sees EOF next
		}
		if rest, ok := bytes.CutPrefix(line, []byte("%end ")); ok && bytes.Equal(bytes.TrimSpace(rest), guard) {
			break
		}
		if rest, ok := bytes.CutPrefix(line, []byte("%error ")); ok && bytes.Equal(bytes.TrimSpace(rest), guard) {
			failed = true
			break
		}
		body = append(body, line...)
	}
	if !bytes.HasSuffix(guard, []byte(" 1")) {
		return nil
	}
	c.mu.Lock()
	if len(c.pending) == 0 {
		c.mu.Unlock()
		return nil
	}
	g := c.pending[0]
	g.replies = append(g.replies, body)
	g.left--
	finished := failed || g.left == 0
	if finished {
		c.pending = c.pending[1:]
	}
	c.mu.Unlock()
	if finished && g.done != nil {
		return g.done(g.replies, failed)
	}
	return nil
}

// parseControlOutput splits "%output %0 data" and "%extended-output %0 age … : data".
func parseControlOutput(line []byte) (pane string, data []byte, ok bool) {
	if rest, found := bytes.CutPrefix(line, []byte("%output ")); found {
		p, d, _ := bytes.Cut(rest, []byte(" "))
		return string(p), d, true
	}
	if rest, found := bytes.CutPrefix(line, []byte("%extended-output ")); found {
		head, d, sep := bytes.Cut(rest, []byte(" : "))
		p, _, _ := bytes.Cut(head, []byte(" "))
		return string(p), d, sep
	}
	return "", nil, false
}

// unescapeControl undoes tmux's \ooo escapes. It writes into b.
func unescapeControl(b []byte) []byte {
	out := b[:0]
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' && i+3 < len(b) {
			if n, err := strconv.ParseUint(string(b[i+1:i+4]), 8, 8); err == nil {
				out = append(out, byte(n))
				i += 3
				continue
			}
		}
		out = append(out, b[i])
	}
	return out
}

// titleFilter drops screen's title sequence, ESC k text ESC \, from a stream. tmux consumes it;
// xterm.js does not know it and would print the text.
type titleFilter struct {
	esc     bool // the last byte was an ESC not yet passed on
	inTitle bool
}

func (f *titleFilter) filter(dst, b []byte) []byte {
	for _, x := range b {
		switch {
		case f.inTitle:
			// ST, or CAN / SUB, which abort any sequence.
			if f.esc && x == '\\' || x == 0x18 || x == 0x1a {
				f.inTitle = false
			}
			f.esc = f.inTitle && x == 0x1b
		case f.esc && x == 'k':
			f.esc, f.inTitle = false, true
		case f.esc && x == 0x1b:
			dst = append(dst, 0x1b)
		case f.esc:
			f.esc = false
			dst = append(dst, 0x1b, x)
		case x == 0x1b:
			f.esc = true
		default:
			dst = append(dst, x)
		}
	}
	return dst
}

type paneState struct {
	alt                  bool
	x, y, savedX, savedY int
	history              int
	top, bottom          int
	cursor, appCursor    bool
	appKeypad, wrap      bool
	origin, insert       bool
	mouse, mouseBtn      bool
	mouseAll, mouseUTF8  bool
	mouseSGR             bool
}

func parsePaneState(b []byte) paneState {
	// An unset saved cursor prints as 4294967295, which is out of range for a row or column.
	var v [19]int
	for i, f := range strings.Fields(string(b)) {
		if i < len(v) {
			v[i], _ = strconv.Atoi(f)
		}
	}
	on := func(i int) bool { return v[i] == 1 }
	return paneState{
		alt: on(0), x: v[1], y: v[2], savedX: v[3], savedY: v[4], history: v[5], top: v[6], bottom: v[7],
		cursor: on(8), appCursor: on(9), appKeypad: on(10), wrap: on(11), origin: on(12), insert: on(13),
		mouse: on(14), mouseBtn: on(15), mouseAll: on(16), mouseUTF8: on(17), mouseSGR: on(18),
	}
}

// renderScreen builds the bytes that bring a terminal emulator of the pane's size to the pane's
// state: scrollback, both screens, cursor and modes. normal is the saved normal screen and only
// meaningful while the alternate one is shown.
func renderScreen(s paneState, history, normal, visible []byte, bracket bool) []byte {
	var b bytes.Buffer
	// CAN ends a sequence the previous stream left open; RIS resets screen, modes and scrollback.
	// G1 is the line-drawing set that a capture switches to with SO.
	b.WriteString("\x18\x1bc\x1b)0")
	pen := ""
	rows := func(c []byte) { pen = writeCapturedRows(&b, c, pen) }
	move := func(x, y int) {
		if x >= 0 && y >= 0 && x < 1<<16 && y < 1<<16 {
			fmt.Fprintf(&b, "\x1b[%d;%dH", y+1, x+1)
		}
	}
	// With no history tmux clamps "-E -1" to the first visible row.
	if s.history > 0 {
		rows(history)
		b.WriteString("\x1b[m\r\n")
		pen = ""
	}
	if s.alt {
		rows(normal)
		b.WriteString("\x1b[m\x0f")
		pen = ""
		move(s.savedX, s.savedY)
		b.WriteString("\x1b[?1049h\x1b[H")
	}
	rows(visible)
	b.WriteString("\x1b[m\x0f")
	// The margins and origin mode move the cursor, so the cursor comes after them.
	if s.bottom > s.top {
		fmt.Fprintf(&b, "\x1b[%d;%dr", s.top+1, s.bottom+1)
	}
	if s.origin {
		b.WriteString("\x1b[?6h")
		move(s.x, s.y-s.top)
	} else {
		move(s.x, s.y)
	}
	for _, m := range []struct {
		on  bool
		seq string
	}{
		{!s.cursor, "\x1b[?25l"}, {s.appCursor, "\x1b[?1h"}, {s.appKeypad, "\x1b="},
		{!s.wrap, "\x1b[?7l"}, {s.insert, "\x1b[4h"},
		{s.mouse, "\x1b[?1000h"}, {s.mouseBtn, "\x1b[?1002h"}, {s.mouseAll, "\x1b[?1003h"},
		{s.mouseUTF8, "\x1b[?1005h"}, {s.mouseSGR, "\x1b[?1006h"}, {bracket, "\x1b[?2004h"},
	} {
		if m.on {
			b.WriteString(m.seq)
		}
	}
	return b.Bytes()
}

// writeCapturedRows writes capture-pane -e rows separated by CR LF, with no line end after the
// last one. The emulator fills a row that scrolls in with the current background, so the colours
// are reset around every line end and set again after it. It returns the colours in force.
func writeCapturedRows(b *bytes.Buffer, capture []byte, pen string) string {
	for i, row := range bytes.Split(bytes.TrimSuffix(capture, []byte("\n")), []byte("\n")) {
		if i > 0 {
			if pen != "" {
				b.WriteString("\x1b[m\r\n" + pen)
			} else {
				b.WriteString("\r\n")
			}
		}
		b.Write(row)
		pen = penAfter(row, pen)
	}
	return pen
}

// penAfter returns the SGR sequences in force after row, given those in force before it.
func penAfter(row []byte, pen string) string {
	for {
		i := bytes.Index(row, []byte("\x1b["))
		if i < 0 {
			return pen
		}
		row = row[i+2:]
		n := 0
		for n < len(row) && (row[n] >= '0' && row[n] <= '9' || row[n] == ';' || row[n] == ':') {
			n++
		}
		if n == len(row) || row[n] != 'm' {
			continue
		}
		p := string(row[:n])
		seq := "\x1b[" + p + "m"
		switch {
		case p == "" || p == "0":
			pen = ""
		case strings.HasPrefix(p, "0;"):
			pen = seq
		default:
			pen += seq
		}
		row = row[n+1:]
	}
}
