package transcript

import (
	"bufio"
	"bytes"
	"io"
	"regexp"
)

// maxLogLine is the longest CLI log line a LineScanner returns, its line ending not counted.
const maxLogLine = 8 << 20

// skippedHead is how much of a longer line is kept: enough for the envelope the CLIs write first.
const skippedHead = 512

// LineScanner reads a CLI's JSONL log a line at a time. A bufio.Scanner ends the whole scan at the
// first line past its buffer, so every later turn silently disappears; this one returns such a line
// as empty, without holding it in memory, and carries on. The empty line still counts, which keeps
// the callers' line numbers (the turns' Idx) where they are. A record that bounds a turn or takes a
// place in an ordering must not vanish with its text: Skipped has its start.
type LineScanner struct {
	br   *bufio.Reader
	max  int
	buf  []byte
	line []byte
	head []byte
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
	s.buf, s.line = s.buf[:0], nil
	read, long := false, false
	s.long = false
	for {
		part, err := s.br.ReadSlice('\n')
		read = read || len(part) > 0
		if !long {
			s.buf = append(s.buf, part...)
			if long = len(trimEOL(s.buf)) > s.max; long {
				s.head = append(s.head[:0], s.buf[:min(len(s.buf), skippedHead)]...)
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
		if s.long = long; !long {
			s.line = trimEOL(s.buf)
		}
		return true
	}
}

// Bytes is the line Scan read, without its line ending; empty for a line past the limit. It is
// valid until the next Scan.
func (s *LineScanner) Bytes() []byte { return s.line }

// Skipped is the start of the line Scan has just returned empty for being past the limit, nil after
// any other line. It is valid until the next Scan.
func (s *LineScanner) Skipped() []byte {
	if !s.long {
		return nil
	}
	return s.head
}

// HeadField is the first value of key in the start of a JSON record, a string without its quotes or
// a number; "" when it is not there. A nested key of the same name matches too, so it is for records
// whose envelope comes first.
func HeadField(head []byte, key string) string {
	re := regexp.MustCompile(`"` + regexp.QuoteMeta(key) + `"\s*:\s*(?:"([^"\\]*)"|([0-9]+))`)
	m := re.FindSubmatch(head)
	if m == nil {
		return ""
	}
	return string(m[1]) + string(m[2])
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
