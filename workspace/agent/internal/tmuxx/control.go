package tmuxx

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// ControlSink receives what one browser terminal has to show. All calls come from one
// goroutine, in order.
type ControlSink interface {
	// Output is pane output for the terminal emulator.
	Output(b []byte) error
	// Size is the pane's real size, which another client may decide. It is called before the
	// output that was laid out for it.
	Size(cols, rows uint16) error
	// Pane follows the first screen of another pane. Input made before the emulator has shown that
	// screen was meant for the pane before it: Input and Paste take the number back.
	Pane(gen int) error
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

// controlTail bounds the discarded output kept for a session that ends before its next screen.
const controlTail = 256 << 10

// controlFrame bounds one Output call, so that a long scrollback is counted against the window
// piece by piece.
const controlFrame = 64 << 10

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
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    io.ReadCloser

	// mu keeps a command line and its pending entry in the same order as tmux's replies,
	// and guards the sizes.
	mu       sync.Mutex
	pane     string // the session's active pane; only Run's reader changes it
	gen      int    // counts the changes of pane
	fg, bg   string
	pending  []*controlGroup
	want     controlSize
	window   controlSize
	seeding  bool // output is dropped until the screen capture that contains it arrives
	pastes   int
	titleBuf titleFilter

	// Only Run's reader uses these.
	modes   modeTracker
	tracked bool // modes is that of the pane now; otherwise the next screen asks history
	history func(pane string) []byte
	final   func() []byte
	record  bool   // the pane is the recorded one
	recent  []byte // the end of the output received since tracked was set
	shown   int    // the gen last announced with sink.Pane
	tail    []byte // discarded output since the last screen; while there is some, nothing passes
	tailCut bool   // tail does not follow on from what was sent

	// credit guards what is on its way to the sink. mu may be held while taking it, never the reverse.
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
	c.tailCut = true
	if err := c.cmd.Start(); err != nil {
		return nil, err
	}
	return c, nil
}

// SetHistory gives access to the recorded output. read returns that of a pane, nil if the pane is
// not recorded; the modes that a capture lacks come from it. final returns the whole record once the
// session has ended; tmux drops what it had not yet sent to a control client then. Call it before Run.
func (c *ControlClient) SetHistory(read func(pane string) []byte, final func() []byte) {
	c.history, c.final = read, final
}

// TrimOutput finds where recorded output can be cut: the first place from at on that is not inside an
// escape sequence, and whether bracketed paste is on there.
func TrimOutput(output []byte, at int) (start int, bracketedPaste bool) {
	var m modeTracker
	m.feed(output[:at])
	for at < len(output) && len(m.seq) > 0 {
		m.feed(output[at : at+1])
		at++
	}
	return at, m.bracket
}

// recordedOption marks the pane whose output the session's recorder gets. #{pane_pipe} alone does
// not tell: anybody can open a pipe on another pane.
const recordedOption = "@af_recorded"

// RecordPane pipes the pane's output into command.
func RecordPane(pane, command string) error {
	return Cmd("set-option", "-p", "-t", pane, recordedOption, "1", ";", "pipe-pane", "-o", "-t", pane, command).Run()
}

// PaneRecorded reports whether RecordPane's pipe is open on the pane.
func PaneRecorded(pane string) bool {
	out, err := Output("display-message", "-p", "-t", pane, "#{"+recordedOption+"}#{pane_pipe}")
	return err == nil && strings.TrimSpace(string(out)) == "11"
}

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
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seedLocked()
}

func (c *ControlClient) seedLocked() error {
	p, gen := c.pane, c.gen
	line := strings.Join([]string{
		"display-message -p -t " + p + ` "` + controlSizeFormat + `"`,
		"display-message -p -t " + p + ` "` + controlStateFormat + `"`,
		"capture-pane -p -e -J -t " + p + " -S - -E -1",
		"capture-pane -p -e -J -q -a -t " + p,
		"capture-pane -p -e -J -t " + p,
		"capture-pane -p -e -N -t " + p + ` -S "#{cursor_y}" -E "#{cursor_y}"`,
	}, " ; ")
	return c.sendLocked(6, line, func(r [][]byte, failed bool) error {
		c.mu.Lock()
		moved := c.pane != p
		if !moved && !failed {
			c.seeding = false
			c.titleBuf = titleFilter{}
		}
		c.mu.Unlock()
		if moved {
			return nil // the seed of the pane that is active now follows
		}
		if failed {
			return errors.New("tmux could not capture the pane")
		}
		c.reportSize(r[0])
		if !c.tracked {
			c.modes = modeTracker{}
			var h []byte
			if c.history != nil {
				h = c.history(p)
			}
			c.modes.feed(h)
			c.modes.feed(c.tail) // what the record may not have yet
			c.record, c.recent = h != nil, bytes.Clone(c.tail)
			c.tracked = true
		}
		c.tail, c.tailCut = nil, false
		var w, h, pw int
		_, _ = fmt.Sscan(string(r[0]), &w, &h, &pw)
		if err := c.relay(renderScreen(parsePaneState(r[1]), pw, r[2], r[3], r[4], r[5], c.modes)); err != nil {
			return err
		}
		if gen != c.shown && len(c.tail) == 0 {
			c.shown = gen
			c.enqueue(0, func() error { return c.sink.Pane(gen) })
		}
		return nil
	})
}

func (c *ControlClient) reportSize(reply []byte) {
	var w, h, pw, ph uint16
	if _, err := fmt.Sscan(string(reply), &w, &h, &pw, &ph); err != nil {
		return // the pane is going away; %exit or a pane change follows
	}
	c.setSize(controlSize{w, h}, controlSize{pw, ph})
}

func (c *ControlClient) setSize(window, pane controlSize) {
	c.mu.Lock()
	c.window = window
	c.mu.Unlock()
	c.enqueue(0, func() error { return c.sink.Size(pane.cols, pane.rows) })
}

// controlLayoutCell matches a layout's first cell, the window, and each pane's cell, which ends
// in the pane's number.
var controlLayoutCell = regexp.MustCompile(`(\d+)x(\d+),\d+,\d+(?:,(\d+)\b)?`)

// layoutChanged reads "<window> <layout> <visible layout> <flags>". The sizes come from the notice
// itself: asking tmux would answer after the output that was already laid out for them.
func (c *ControlClient) layoutChanged(rest []byte) {
	f := strings.Fields(string(rest))
	if len(f) < 3 {
		return
	}
	c.mu.Lock()
	id := strings.TrimPrefix(c.pane, "%")
	c.mu.Unlock()
	size := func(m []string) controlSize {
		w, _ := strconv.ParseUint(m[1], 10, 16)
		h, _ := strconv.ParseUint(m[2], 10, 16)
		return controlSize{uint16(w), uint16(h)}
	}
	cells := controlLayoutCell.FindAllStringSubmatch(f[2], -1)
	for _, m := range cells {
		if m[3] == id {
			c.setSize(size(cells[0]), size(m))
			return
		}
	}
}

// followPane moves to the session's active pane after another client split, closed or changed it.
func (c *ControlClient) followPane() error {
	return c.send(1, `display-message -p "#{pane_id}"`, func(r [][]byte, failed bool) error {
		id := string(bytes.TrimSpace(r[0]))
		c.mu.Lock()
		defer c.mu.Unlock()
		if failed || id == "" || id == c.pane {
			return nil
		}
		c.pane = id
		c.seeding = true
		c.gen++
		c.tracked = false
		c.tail, c.tailCut = nil, true
		if err := c.continueLocked(); err != nil {
			return err
		}
		if err := c.colorsLocked(); err != nil {
			return err
		}
		return c.seedLocked()
	})
}

// continueLocked lifts tmux's pause of the pane, if there is one.
func (c *ControlClient) continueLocked() error {
	return c.sendLocked(1, "refresh-client -A "+quoteControl([]byte(c.pane+":continue")), nil)
}

func (c *ControlClient) askSizeLocked() error {
	pane := c.pane
	return c.sendLocked(1, "display-message -p -t "+pane+` "`+controlSizeFormat+`"`,
		func(r [][]byte, failed bool) error {
			c.mu.Lock()
			moved := c.pane != pane
			c.mu.Unlock()
			if !failed && !moved {
				c.reportSize(r[0])
			}
			return nil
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

// Input types raw bytes into the pane. gen is the last number sink.Pane gave, 0 before the first.
func (c *ControlClient) Input(gen int, b []byte) error {
	if len(b) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return nil
	}
	if err := c.claimLocked(); err != nil {
		return err
	}
	for len(b) > 0 {
		n := min(len(b), controlInputChunk)
		var sb strings.Builder
		// Another client may have left the pane in copy mode, which would take the keys.
		sb.WriteString("copy-mode -q -t " + c.pane + " ; send-keys -t " + c.pane + " -H")
		for _, x := range b[:n] {
			fmt.Fprintf(&sb, " %02x", x)
		}
		if err := c.sendLocked(2, sb.String(), nil); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// Paste pastes text. tmux adds the bracketed-paste markers when the pane's program asked for
// them, which the emulator cannot know after a reattach.
func (c *ControlClient) Paste(gen int, text []byte) error {
	if len(text) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return nil
	}
	if err := c.claimLocked(); err != nil {
		return err
	}
	c.pastes++
	name := fmt.Sprintf("af-paste-%d-%d", c.cmd.Process.Pid, c.pastes)
	// -r: the text arrives with its line ends already chosen.
	return c.sendLocked(3, "copy-mode -q -t "+c.pane+" ; set-buffer -b "+name+" -- "+quoteControl(text)+
		" ; paste-buffer -p -r -d -b "+name+" -t "+c.pane, nil)
}

// Colors reports the emulator's default colours, which tmux uses to answer OSC 10 / 11 queries.
// Values other than rgb:… are ignored.
func (c *ControlClient) Colors(fg, bg string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fg, c.bg = fg, bg
	return c.colorsLocked()
}

func (c *ControlClient) colorsLocked() error {
	for code, v := range map[string]string{"10": c.fg, "11": c.bg} {
		if !validControlColor(v) {
			continue
		}
		if err := c.sendLocked(1, "refresh-client -r "+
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
	defer c.mu.Unlock()
	c.seeding = true
	c.credit.Lock()
	c.behind = false
	c.credit.Unlock()
	_ = c.seedLocked() // fails only when the client has ended, which Run reports
}

// relay queues b for the emulator in frames.
func (c *ControlClient) relay(b []byte) error {
	for frame := range slices.Chunk(b, controlFrame) {
		if err := c.relayFrame(frame); err != nil {
			return err
		}
	}
	return nil
}

// relayFrame waits for room in the window, for controlStall at most, and discards b without it.
func (c *ControlClient) relayFrame(b []byte) error {
	c.credit.Lock()
	defer c.credit.Unlock()
	full := func() bool { return c.unacked+len(b) > controlWindow }
	if len(c.tail) == 0 && full() && !c.behind && !c.closed {
		expired := false
		t := time.AfterFunc(controlStall, func() {
			c.credit.Lock()
			expired = true
			c.credit.Unlock()
			c.changed.Broadcast()
		})
		for full() && !c.closed && !expired {
			c.changed.Wait()
		}
		t.Stop()
		c.behind = full()
	}
	if c.closed {
		return io.ErrClosedPipe
	}
	if c.behind || len(c.tail) > 0 {
		c.discard(b)
		return nil
	}
	c.enqueueLocked(len(b), func() error { return c.sink.Output(b) })
	return nil
}

// discard keeps the end of the output that does not reach the emulator.
func (c *ControlClient) discard(b []byte) {
	c.tail = append(c.tail, b...)
	if len(c.tail) > 2*controlTail {
		rest := lastBytes(c.tail, controlTail)
		if _, lines, ok := bytes.Cut(rest, []byte("\n")); ok && len(lines) > 0 {
			rest = lines
		} else { // one long line: only keep a character whole
			for len(rest) > 0 && !utf8.RuneStart(rest[0]) {
				rest = rest[1:]
			}
		}
		c.tail, c.tailCut = bytes.Clone(rest), true
	}
}

// finish sends what has not reached the emulator: the session has ended, so no screen follows to
// replace it. It is bounded, so it does not wait for the window.
func (c *ControlClient) finish() {
	c.credit.Lock()
	closed := c.closed
	c.credit.Unlock()
	if closed {
		return
	}
	if c.final != nil && (c.record || !c.tracked && c.shown == 0) {
		c.complete(c.final())
	}
	if len(c.tail) == 0 {
		return
	}
	if c.tailCut {
		c.tail = append([]byte("\x18\x1bc"), c.tail...)
	}
	for b := range slices.Chunk(c.tail, controlFrame) {
		c.enqueue(len(b), func() error { return c.sink.Output(b) })
	}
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

// complete adds what record, the whole output of the pane, has after the output received.
func (c *ControlClient) complete(record []byte) {
	key := lastBytes(c.recent, controlOverlap)
	at := bytes.LastIndex(record, key)
	if at < 0 || len(record) == 0 {
		return // the record lacks what was received: keep that
	}
	if c.tracked && len(key) == controlOverlap {
		c.discard(c.titleBuf.filter(nil, record[at+len(key):]))
		return
	}
	// Too little was received to tell the place, so the record replaces what is on show.
	c.tail, c.tailCut = nil, true
	c.discard(new(titleFilter).filter(nil, record))
}

// controlOverlap is how many bytes identify a place in the record.
const controlOverlap = 256

func lastBytes(b []byte, n int) []byte { return b[max(0, len(b)-n):] }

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
	if err == nil {
		c.finish()
	}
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
			c.mu.Lock()
			if pane == c.pane {
				data = unescapeControl(data)
				c.modes.feed(data) // also what is dropped: the next screen needs it
				if c.recent = append(c.recent, data...); len(c.recent) > 64<<10 {
					c.recent = bytes.Clone(lastBytes(c.recent, 2*controlOverlap))
				}
				if c.seeding {
					c.discard(c.titleBuf.filter(nil, data))
				} else {
					batch = c.titleBuf.filter(batch, data)
				}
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
			c.layoutChanged(rest)
		case "%window-pane-changed", "%session-window-changed", "%session-changed":
			if err := c.followPane(); err != nil {
				return err
			}
		case "%pause":
			c.mu.Lock()
			if string(rest) != c.pane {
				c.mu.Unlock()
				continue
			}
			c.seeding = true
			c.tracked = false // tmux dropped output
			c.tailCut = true
			err := c.continueLocked()
			if err == nil {
				err = c.seedLocked()
			}
			c.mu.Unlock()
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

// modeTracker follows what a capture does not tell about the program's output: its bracketed-paste
// mode and the attributes it writes with.
type modeTracker struct {
	bracket                bool
	pen, savedPen, normPen sgrPen
	seq                    []byte // an escape sequence still open
}

func (m *modeTracker) feed(b []byte) {
	for _, x := range b {
		switch {
		case x == 0x1b:
			m.seq = append(m.seq[:0], x)
		case len(m.seq) == 0:
		case x == 0x18 || x == 0x1a:
			m.seq = m.seq[:0]
		case x < 0x20: // acts at once and leaves the sequence open
		case len(m.seq) == 1:
			m.seq = append(m.seq, x)
			switch x {
			case '[':
				continue
			case 'c': // RIS
				*m = modeTracker{}
			case '7':
				m.savedPen = slices.Clone(m.pen)
			case '8':
				m.pen = slices.Clone(m.savedPen)
			}
			m.seq = m.seq[:0]
		case x >= 0x40 && x <= 0x7e:
			m.csi(string(m.seq[2:]), x)
			m.seq = m.seq[:0]
		case len(m.seq) >= 64:
			m.seq = m.seq[:0]
		default:
			m.seq = append(m.seq, x)
		}
	}
}

func (m *modeTracker) csi(params string, final byte) {
	switch {
	case final == 'm' && strings.Trim(params, "0123456789;:") == "":
		m.pen = m.pen.apply(params)
	case final == 's' && params == "":
		m.savedPen = slices.Clone(m.pen)
	case final == 'u' && params == "":
		m.pen = slices.Clone(m.savedPen)
	case (final == 'h' || final == 'l') && strings.HasPrefix(params, "?"):
		for _, p := range strings.Split(params[1:], ";") {
			switch n, _ := strconv.Atoi(p); n { // a number: tmux takes leading zeros
			case 2004:
				m.bracket = final == 'h'
			case 47, 1047, 1049:
				if final == 'h' {
					m.normPen = slices.Clone(m.pen)
				} else {
					m.pen = slices.Clone(m.normPen)
				}
			}
		}
	}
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
// meaningful while the alternate one is shown. cursorRow is the row the cursor is in.
func renderScreen(s paneState, width int, history, normal, visible, cursorRow []byte, m modeTracker) []byte {
	var b bytes.Buffer
	// CAN ends a sequence the previous stream left open; RIS resets screen, modes and scrollback.
	// G1 is the line-drawing set that a capture switches to with SO.
	b.WriteString("\x18\x1bc\x1b)0")
	var pen sgrPen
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
		pen = nil
	}
	if s.alt {
		rows(normal)
		b.WriteString("\x1b[m\x0f")
		pen = nil
		move(s.savedX, s.savedY)
		// The switch saves the attributes for the way back, and clears with the current colours.
		m.normPen.write(&b)
		b.WriteString("\x1b[?1049h\x1b[m\x1b[2J\x1b[H")
	}
	rows(visible)
	b.WriteString("\x1b[m\x0f")
	// The margins and origin mode move the cursor, so the cursor comes after them.
	if s.bottom > s.top {
		fmt.Fprintf(&b, "\x1b[%d;%dr", s.top+1, s.bottom+1)
	}
	y := s.y
	if s.origin {
		b.WriteString("\x1b[?6h")
		y -= s.top
	}
	if width > 0 && s.x >= width {
		// The row is full and the next character wraps. No cursor position says that; writing the
		// row again does.
		move(0, y)
		b.Write(bytes.TrimSuffix(cursorRow, []byte("\n")))
		b.WriteString("\x1b[m\x0f")
	} else {
		move(s.x, y)
	}
	m.pen.write(&b)
	for _, mode := range []struct {
		on  bool
		seq string
	}{
		{!s.cursor, "\x1b[?25l"}, {s.appCursor, "\x1b[?1h"}, {s.appKeypad, "\x1b="},
		{!s.wrap, "\x1b[?7l"}, {s.insert, "\x1b[4h"},
		{s.mouse, "\x1b[?1000h"}, {s.mouseBtn, "\x1b[?1002h"}, {s.mouseAll, "\x1b[?1003h"},
		{s.mouseUTF8, "\x1b[?1005h"}, {s.mouseSGR, "\x1b[?1006h"}, {m.bracket, "\x1b[?2004h"},
	} {
		if mode.on {
			b.WriteString(mode.seq)
		}
	}
	return b.Bytes()
}

// writeCapturedRows writes capture-pane -e rows separated by CR LF, with no line end after the
// last one. The emulator fills a row that scrolls in with the current background, so the colours
// are reset around every line end and set again after it. It returns the colours in force.
func writeCapturedRows(b *bytes.Buffer, capture []byte, pen sgrPen) sgrPen {
	for i, row := range bytes.Split(bytes.TrimSuffix(capture, []byte("\n")), []byte("\n")) {
		if i > 0 {
			if len(pen) > 0 {
				b.WriteString("\x1b[m\r\n")
				pen.write(b)
			} else {
				b.WriteString("\r\n")
			}
		}
		b.Write(row)
		pen = pen.after(row)
	}
	return pen
}

// sgrPen is the graphic attributes in force, one entry per attribute: tmux changes a colour
// without a reset, so a list of every sequence seen would grow with the scrollback.
type sgrPen []struct{ kind, code string }

func (p sgrPen) write(b *bytes.Buffer) {
	for _, a := range p {
		b.WriteString("\x1b[" + a.code + "m")
	}
}

// after returns the attributes in force after row.
func (p sgrPen) after(row []byte) sgrPen {
	m := modeTracker{pen: p}
	m.feed(row)
	return m.pen
}

// apply returns the attributes in force after an SGR sequence. The latest one goes last: "22" turns
// off a "1" before it, not one after it.
func (p sgrPen) apply(params string) sgrPen {
	for f := strings.Split(params, ";"); len(f) > 0; {
		kind, used := sgrKind(f)
		code := strings.Join(f[:used], ";")
		f = f[used:]
		if kind == "0" {
			p = nil
			continue
		}
		p = slices.DeleteFunc(p, func(a struct{ kind, code string }) bool { return a.kind == kind })
		p = append(p, struct{ kind, code string }{kind, code})
	}
	return p
}

// sgrKind names the attribute that the first parameter sets and how many parameters it takes.
func sgrKind(f []string) (kind string, used int) {
	head, _, colons := strings.Cut(f[0], ":")
	n, _ := strconv.Atoi(head) // an empty parameter is 0
	switch {
	case n == 38 || n == 48 || n == 58:
		used = 1
		if !colons && len(f) > 1 {
			used = min(len(f), map[string]int{"5": 3, "2": 5}[f[1]])
		}
		return strconv.Itoa(n), max(1, used)
	case n >= 30 && n <= 39 || n >= 90 && n <= 97:
		return "38", 1
	case n >= 40 && n <= 49 || n >= 100 && n <= 107:
		return "48", 1
	case n == 59:
		return "58", 1
	}
	return strconv.Itoa(n), 1
}
