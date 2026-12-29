package claude

import (
	"bytes"
	"testing"
)

type countingReader struct {
	*bytes.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.n += int64(n)
	return n, err
}

// The polled callers ask for the end of a transcript every few seconds. Reading all of it for that
// kept the Agent busy: measured 70 MB and 160 ms a call on a 70 MB log.
func TestLastLineReadsOnlyAsFarAsTheMatch(t *testing.T) {
	filler := append(bytes.Repeat([]byte("x"), 1023), '\n')
	const total = 32 << 20
	isMatch := func(l []byte) bool { return bytes.HasPrefix(l, []byte("match")) }
	for _, c := range []struct {
		name    string
		back    int // bytes of filler after the matching line; -1 for no match
		maxRead int64
	}{
		{"in the tail", 4 << 10, transcriptTailWindow},
		{"a little beyond the first window", transcriptTailWindow + 8<<10, 5 * transcriptTailWindow},
		{"at the start", total - 1<<10, 2 * total},
		{"nowhere", -1, 2 * total},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bytes.Repeat(filler, total/len(filler))
			if c.back >= 0 {
				copy(b[len(b)-c.back-len(filler):], "match")
			}
			r := &countingReader{Reader: bytes.NewReader(b)}
			line, found := lastLineIn(r, int64(len(b)), isMatch)
			if found != (c.back >= 0) || found && !isMatch(line) {
				t.Fatalf("found = %v, line %.10q", found, line)
			}
			if r.n > c.maxRead {
				t.Errorf("read %d bytes, want at most %d", r.n, c.maxRead)
			}
		})
	}
}
