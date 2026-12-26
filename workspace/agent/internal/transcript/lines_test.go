package transcript

import (
	"bufio"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func TestLineScanner(t *testing.T) {
	const max = 40
	// The reader's buffer is smaller than max, so lines are assembled from several chunks.
	scan := func(r io.Reader) ([]string, error) {
		s := &LineScanner{br: bufio.NewReaderSize(r, 16), max: max}
		var got []string
		for s.Scan() {
			got = append(got, string(s.Bytes()))
		}
		return got, s.Err()
	}
	full := strings.Repeat("a", max)
	long := strings.Repeat("b", max+1)
	huge := strings.Repeat("c", 10*max)
	for _, tc := range []struct {
		name, in string
		want     []string
	}{
		{"empty input", "", nil},
		{"lines", "one\ntwo\n", []string{"one", "two"}},
		{"crlf and blank", "one\r\n\ntwo", []string{"one", "", "two"}},
		{"at the limit", full + "\nx\n", []string{full, "x"}},
		{"at the limit, crlf", full + "\r\nx\n", []string{full, "x"}},
		{"over the limit", "x\n" + long + "\ny\n" + huge + "\nz\n", []string{"x", "", "y", "", "z"}},
		{"unterminated long last line", "x\n" + huge, []string{"x", ""}},
	} {
		got, err := scan(strings.NewReader(tc.in))
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}

	boom := errors.New("boom")
	got, err := scan(io.MultiReader(strings.NewReader("one\npart"), iotest.ErrReader(boom)))
	if !errors.Is(err, boom) || !slices.Equal(got, []string{"one", "part"}) {
		t.Errorf("read error: got %q, %v", got, err)
	}
}

func TestLineScannerEnvelope(t *testing.T) {
	pad := strings.Repeat("x", 8<<10)
	for _, tc := range []struct {
		name, in, want string
		lost           bool // "content" was too long
	}{
		{"envelope first", `{"step_index": 7, "type":"USER_INPUT", "content":"` + pad + `"}`,
			`{"step_index":7,"type":"USER_INPUT"}`, true},
		{"envelope after the payload", `{"message":{"role":"nested","content":["` + pad + `"]},"role":"user"}`,
			`{"role":"user"}`, false},
		{"same name inside the payload", `{"tool_calls":[{"args":{"step_index":99,"content":"` + pad + `"}}],"type":"P","content":""}`,
			`{"type":"P","content":""}`, false},
		{"structure inside strings", `{"content":"\\\"},{\\","type":"a \"b\": {","more":"` + pad + `"}`,
			`{"content":"\\\"},{\\","type":"a \"b\": {"}`, false},
		{"many other fields first", `{` + strings.Repeat(`"other":"`+strings.Repeat("o", 100)+`",`, 500) + `"role":"user"}`,
			`{"role":"user"}`, false},
		{"torn", `{"type":"a","content":"` + pad, "", true},
		{"bytes after the object", `{"type":"a","x":"` + pad + `"}}`, "", false},
		{"closed by a bracket", `{"type":"a","x":{"y":"` + pad + `"}]`, "", false},
		{"bytes before the object", `x{"type":"a","x":"` + pad + `"}`, "", false},
		{"not an object", `["` + pad + `"]`, "", false},
		{"damaged inside a discarded string", `{"type":"a","x":"` + pad + `\q"}`, "", false},
		{"damaged inside a discarded value", `{"type":"a","x":["` + pad + `",]}`, "", false},
		{"long then short", `{"content":"` + pad + `","content":"s"}`, `{"content":"s"}`, false},
		{"short then long", `{"content":"s","type":"a","content":"` + pad + `"}`, `{"type":"a"}`, true},
		{"a repeated key keeps its last value", `{"type":"a","role":"r","type":"b","x":"` + pad + `"}`, `{"type":"b","role":"r"}`, false},
		{"replaced by an object", `{"content":"s","content":{},"x":"` + pad + `"}`, `{}`, false},
		{"null leaves the value", `{"content":"s","content":null,"x":"` + pad + `"}`, `{"content":"s"}`, false},
		{"null leaves the loss", `{"content":"` + pad + `","content":null}`, `{}`, true},
	} {
		s := &LineScanner{br: bufio.NewReaderSize(strings.NewReader("a\n"+tc.in+"\nb\n"), 16), max: 1 << 10}
		var got []string
		var lost []bool
		for s.Scan() {
			got = append(got, string(s.Bytes()))
			lost = append(lost, s.Lost("content"))
		}
		if want := []string{"a", tc.want, "b"}; !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, want)
		}
		if tc.name != "torn" && !slices.Equal(lost, []bool{false, tc.lost, false}) {
			t.Errorf("%s: lost %v, want %v", tc.name, lost, tc.lost)
		}
	}
}

// A line reduced to its envelope leaves nothing behind for the next long one.
func TestLineScannerForgetsTheLineBefore(t *testing.T) {
	pad := strings.Repeat("x", 8<<10)
	in := `{"type":"a","content":"` + pad + `"}` + "\n" + `{"torn":[{"x":"` + pad + "\n" + `{"role":"u","x":"` + pad + `"}` + "\n"
	s := &LineScanner{br: bufio.NewReader(strings.NewReader(in)), max: 1 << 10}
	var got []string
	var lost []bool
	for s.Scan() {
		got = append(got, string(s.Bytes()))
		lost = append(lost, s.Lost("content"))
	}
	if want := []string{`{"type":"a"}`, "", `{"role":"u"}`}; !slices.Equal(got, want) || !slices.Equal(lost, []bool{true, false, false}) {
		t.Fatalf("got %q, lost %v", got, lost)
	}
}

// What an over-long line costs is bounded by the limit, not by the line.
func TestLineScannerDoesNotHoldLongLines(t *testing.T) {
	const max = 1 << 10
	s := &LineScanner{br: bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 4<<20)+"\nok\n"), 256), max: max}
	for s.Scan() {
	}
	got := cap(s.buf) + cap(s.env.out) + cap(s.env.key) + cap(s.env.tok) + cap(s.env.check.open)
	for _, f := range s.env.fields {
		got += cap(f.val)
	}
	if got > 8*max+4*maxEnvelopeToken {
		t.Errorf("buffer grew to %d bytes for a limit of %d", got, max)
	}
}

// Neither a key written over and over nor endless nesting grows the envelope.
func TestLineScannerBoundsTheEnvelope(t *testing.T) {
	for name, line := range map[string]string{
		"repeated keys": "{" + strings.Repeat(`"content":"`+strings.Repeat("o", 1000)+`","type":"a",`, 2000) + `"role":"u"}`,
		"nesting":       strings.Repeat("[", 4<<20),
	} {
		s := &LineScanner{br: bufio.NewReader(strings.NewReader(line + "\n")), max: 1 << 10}
		if !s.Scan() {
			t.Fatalf("%s: no line", name)
		}
		got := cap(s.env.out) + cap(s.env.key) + cap(s.env.tok) + cap(s.env.check.open)
		for _, f := range s.env.fields {
			got += cap(f.val)
		}
		if got > 16*maxEnvelopeToken {
			t.Errorf("%s: the envelope grew to %d bytes", name, got)
		}
	}
}
