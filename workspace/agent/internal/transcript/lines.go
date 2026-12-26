package transcript

import (
	"bufio"
	"bytes"
	"io"
	"slices"
)

// maxLogLine is the longest CLI log line a LineScanner returns whole, its line ending not counted.
const maxLogLine = 8 << 20

// LineScanner reads a CLI's JSONL log a line at a time. A bufio.Scanner ends the whole scan at the
// first line past its buffer, so every later turn silently disappears; this one reduces such a line
// to its envelope, without holding it in memory, and carries on. Dropping the line altogether is not
// enough: a record that bounds a turn, takes a place in an ordering or replaces an earlier copy of
// itself must still be there, and the callers' line numbers (the turns' Idx) must not move.
type LineScanner struct {
	br   *bufio.Reader
	max  int
	buf  []byte
	line []byte
	env  envelope
	long bool
	err  error
}

// NewLineScanner returns a LineScanner over r.
func NewLineScanner(r io.Reader) *LineScanner {
	return NewLineScannerLimit(r, maxLogLine)
}

// NewLineScannerLimit is NewLineScanner for a caller that needs longer lines whole.
func NewLineScannerLimit(r io.Reader, max int) *LineScanner {
	return &LineScanner{br: bufio.NewReaderSize(r, 64<<10), max: max}
}

// Scan reads the next line. It answers false at the end of r; a final line without a newline is
// still returned.
func (s *LineScanner) Scan() bool {
	if s.err != nil {
		return false
	}
	s.buf, s.line, s.long = s.buf[:0], nil, false
	read := false
	for {
		part, err := s.br.ReadSlice('\n')
		read = read || len(part) > 0
		if s.long {
			s.env.write(part)
		} else {
			s.buf = append(s.buf, part...)
			if s.long = len(trimEOL(s.buf)) > s.max; s.long {
				s.env.reset()
				s.env.write(s.buf)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			s.err = err
			if !read {
				return false
			}
		}
		if s.long {
			s.line = s.env.object()
		} else {
			s.line = trimEOL(s.buf)
		}
		return true
	}
}

// Bytes is the line Scan read, without its line ending. For a line past the limit it is a JSON
// object of the envelope fields only (envelopeKeys, those with a short scalar value), and empty when
// the line is not one whole, valid object. It is valid until the next Scan.
func (s *LineScanner) Bytes() []byte { return s.line }

// Long reports that the line was past the limit, so Bytes is at most its envelope.
func (s *LineScanner) Long() bool { return s.long }

// Lost reports that the line was past the limit and that its top-level field was too long for the
// envelope: the field missing from Bytes was written, not absent.
func (s *LineScanner) Lost(field string) bool {
	return s.long && slices.ContainsFunc(s.env.fields, func(f envelopeField) bool {
		return f.lost && f.key == `"`+field+`"`
	})
}

// Err is the read error that ended the scan, nil at the end of the input.
func (s *LineScanner) Err() error {
	if s.err == io.EOF {
		return nil
	}
	return s.err
}

func trimEOL(b []byte) []byte {
	return bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))
}

// envelopeKeys are the fields, quotes included, by which the parsers of these logs place a record:
// what it is, where it goes and, when short enough, what it says. Keeping these alone means no other
// field can crowd one of them out.
var envelopeKeys = map[string]bool{
	`"type"`: true, `"role"`: true, `"kind"`: true, `"source"`: true, `"step_index"`: true, `"content"`: true,
}

// maxEnvelopeToken is the longest value an envelope keeps; a longer one is lost.
const maxEnvelopeToken = 4 << 10

// envelope reduces a JSON object, fed to it a piece at a time, to its envelopeKeys. It follows the
// nesting and the strings, so a key of the same name inside a payload is not taken and the fields'
// order does not matter. What it discards is still validated: a row a decode would reject is no
// record at any length.
type envelope struct {
	check  jsonCheck
	fields []envelopeField // the envelope keys written, in the order first seen
	out    []byte          // the object being rebuilt
	key    []byte          // the top-level key whose value is being read
	tok    []byte          // the key or scalar being read at the top level
	depth  int
	inStr  bool
	esc    bool
	value  bool // past the top level's ':'
	opened bool // past the first byte that is not a space
	isObj  bool // that byte was '{'
}

// envelopeField is what the last value written under an envelope key left.
type envelopeField struct {
	key  string // quotes included
	val  []byte // empty when the value is not kept
	lost bool   // that value was too long to keep
}

func (e *envelope) reset() {
	*e = envelope{check: e.check, fields: e.fields[:0], out: e.out[:0], key: e.key[:0], tok: e.tok[:0]}
	e.check.reset()
}

func (e *envelope) write(p []byte) {
	for i := 0; i < len(p); i++ {
		// The plain bytes of a discarded string change nothing, and they are most of a long line.
		if e.check.st == jsonString && (e.depth != 1 || len(e.tok) > maxEnvelopeToken) {
			if n := plainRun(p[i:]); n > 0 {
				i += n - 1
				continue
			}
		}
		c := p[i]
		e.check.write(c)
		if e.inStr {
			e.keep(c)
			switch {
			case e.esc:
				e.esc = false
			case c == '\\':
				e.esc = true
			case c == '"':
				e.inStr = false
			}
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		if !e.opened {
			e.opened, e.isObj = true, c == '{'
		}
		switch c {
		case '"':
			e.inStr = true
			e.keep(c)
		case '{', '[':
			e.depth++
		case '}', ']':
			if e.depth == 1 {
				e.field()
			}
			e.depth--
		case ':':
			if e.depth == 1 {
				e.key = append(e.key[:0], e.tok...)
				e.tok, e.value = e.tok[:0], true
			}
		case ',':
			if e.depth == 1 {
				e.field()
			}
		default:
			e.keep(c)
		}
	}
}

// plainRun is how many bytes at the start of p a JSON string takes as they are.
func plainRun(p []byte) int {
	for i, c := range p {
		if c == '"' || c == '\\' || c < 0x20 {
			return i
		}
	}
	return len(p)
}

// keep adds c to the top level's token, one byte past the bound so that field sees it overran.
func (e *envelope) keep(c byte) {
	if e.depth == 1 && len(e.tok) <= maxEnvelopeToken {
		e.tok = append(e.tok, c)
	}
}

// field ends a top-level field. As in a decode of the whole line, the last value written under a
// key is the one that counts, and a null leaves what was there. A value that is an object or an
// array left no token.
func (e *envelope) field() {
	if e.value && envelopeKeys[string(e.key)] && string(e.tok) != "null" {
		f := e.slot()
		f.val, f.lost = f.val[:0], len(e.tok) > maxEnvelopeToken
		if !f.lost {
			f.val = append(f.val, e.tok...)
		}
	}
	e.tok, e.value = e.tok[:0], false
}

// slot is the field kept for the current key, one per envelope key, which bounds the envelope.
func (e *envelope) slot() *envelopeField {
	for i := range e.fields {
		if e.fields[i].key == string(e.key) {
			return &e.fields[i]
		}
	}
	e.fields = append(e.fields, envelopeField{key: string(e.key)})
	return &e.fields[len(e.fields)-1]
}

// object is the rebuilt object, nil when the input was not one whole, valid object: a torn or
// damaged row is no record.
func (e *envelope) object() []byte {
	if !e.isObj || !e.check.done() {
		return nil
	}
	e.out = append(e.out[:0], '{')
	for _, f := range e.fields {
		if len(f.val) == 0 {
			continue
		}
		if len(e.out) > 1 {
			e.out = append(e.out, ',')
		}
		e.out = append(append(append(e.out, f.key...), ':'), f.val...)
	}
	return append(e.out, '}')
}
