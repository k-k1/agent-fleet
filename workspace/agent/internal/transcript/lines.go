package transcript

import (
	"bufio"
	"bytes"
	"io"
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
	return &LineScanner{br: bufio.NewReaderSize(r, 64<<10), max: maxLogLine}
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
// object of that line's short top-level strings, numbers and literals only, and empty when the line
// is not a whole object. It is valid until the next Scan.
func (s *LineScanner) Bytes() []byte { return s.line }

// Skipped reports that the line was past the limit, so Bytes is its envelope: a field that is not
// there may have been lost rather than never written.
func (s *LineScanner) Skipped() bool { return s.long }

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

// Bounds of what an envelope keeps: a longer key or value is left out, as are the fields after the
// object is full.
const (
	maxEnvelopeToken = 256
	maxEnvelope      = 4 << 10
)

// envelope reduces a JSON object, fed to it a piece at a time, to its short top-level scalar fields. It
// follows the nesting and the strings, so a key of the same name inside a payload is not taken and
// the fields' order does not matter.
type envelope struct {
	out    []byte // the object being rebuilt
	key    []byte // the top-level key whose value is being read
	tok    []byte // the key or scalar being read at the top level
	depth  int
	inStr  bool
	esc    bool
	value  bool // past the top level's ':'
	closed bool // the top-level object ended
}

func (e *envelope) reset() {
	*e = envelope{out: append(e.out[:0], '{'), key: e.key[:0], tok: e.tok[:0]}
}

func (e *envelope) write(p []byte) {
	for _, c := range p {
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
		switch c {
		case '"':
			e.inStr = true
			e.keep(c)
		case '{', '[':
			e.depth++
		case '}', ']':
			if e.depth == 1 {
				e.field()
				e.closed = true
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
		case ' ', '\t', '\r', '\n':
		default:
			e.keep(c)
		}
	}
}

// keep adds c to the top level's token, one byte past the bound so that field sees it overran.
func (e *envelope) keep(c byte) {
	if e.depth == 1 && len(e.tok) <= maxEnvelopeToken {
		e.tok = append(e.tok, c)
	}
}

// field ends a top-level field. A value that is an object or an array left no token.
func (e *envelope) field() {
	if e.value && len(e.tok) > 0 && len(e.tok) <= maxEnvelopeToken && len(e.key) <= maxEnvelopeToken &&
		len(e.out)+len(e.key)+len(e.tok) < maxEnvelope {
		if len(e.out) > 1 {
			e.out = append(e.out, ',')
		}
		e.out = append(append(append(e.out, e.key...), ':'), e.tok...)
	}
	e.tok, e.value = e.tok[:0], false
}

// object is the rebuilt object, nil when the input's never ended: a torn row is no record.
func (e *envelope) object() []byte {
	if !e.closed {
		return nil
	}
	return append(e.out, '}')
}
