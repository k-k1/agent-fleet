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

func TestLineScannerRecordsALostFieldOnce(t *testing.T) {
	long := `"content":"` + strings.Repeat("x", 8<<10) + `"`
	s := &LineScanner{br: bufio.NewReader(strings.NewReader("{" + long + "," + long + "}\n")), max: 1 << 10}
	if !s.Scan() || !s.Lost("content") || len(s.env.lost) != 1 {
		t.Fatalf("lost = %q", s.env.lost)
	}
}

// What an over-long line costs is bounded by the limit, not by the line.
func TestLineScannerDoesNotHoldLongLines(t *testing.T) {
	const max = 1 << 10
	s := &LineScanner{br: bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 4<<20)+"\nok\n"), 256), max: max}
	for s.Scan() {
	}
	if got := cap(s.buf) + cap(s.env.out) + cap(s.env.key) + cap(s.env.tok); got > 8*max+4*maxEnvelopeToken {
		t.Errorf("buffer grew to %d bytes for a limit of %d", got, max)
	}
}
