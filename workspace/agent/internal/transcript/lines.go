package transcript

import (
	"bufio"
	"bytes"
	"io"
)

// maxLogLine is the longest CLI log line a LineScanner returns, its line ending not counted.
const maxLogLine = 8 << 20

// LineScanner reads a CLI's JSONL log a line at a time. A bufio.Scanner ends the whole scan at the
// first line past its buffer, so every later turn silently disappears; this one returns such a line
// as empty, without holding it in memory, and carries on. The empty line still counts, which keeps
// the callers' line numbers (the turns' Idx) where they are.
type LineScanner struct {
	br   *bufio.Reader
	max  int
	buf  []byte
	line []byte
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
	s.buf, s.line = s.buf[:0], nil
	read, long := false, false
	for {
		part, err := s.br.ReadSlice('\n')
		read = read || len(part) > 0
		if !long {
			s.buf = append(s.buf, part...)
			long = len(trimEOL(s.buf)) > s.max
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
		if !long {
			s.line = trimEOL(s.buf)
		}
		return true
	}
}

// Bytes is the line Scan read, without its line ending; empty for a line past the limit. It is
// valid until the next Scan.
func (s *LineScanner) Bytes() []byte { return s.line }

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
