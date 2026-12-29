package writegate

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestChunkedAPIWrite(t *testing.T) {
	p := Policy{
		Exempt:     func(string) bool { return false },
		SameOrigin: func(*http.Request) bool { return false },
	}
	for _, tc := range []struct {
		name, body, media, origin string
		want                      int
	}{
		{"empty", "", "", "", 200},
		{"one byte", "x", "", "", 415},
		{"untyped json", "{}", "", "", 415},
		{"plain text", "x", "text/plain", "", 415},
		{"json", "{}", "application/json", "", 200},
		{"cross origin", "", "", "https://other.test", 403},
		{"read error", "", "", "", 415},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const head = "POST /api/sessions/test/start HTTP/1.1\r\nHost: console.test\r\nTransfer-Encoding: chunked\r\n\r\n"
			chunks := "0\r\n\r\n"
			if tc.body != "" {
				chunks = fmt.Sprintf("%x\r\n%s\r\n", len(tc.body), tc.body) + chunks
			}
			if tc.name == "read error" {
				chunks = "1\r\n"
			}
			r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(head + chunks)))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Body.Close()
			if r.ContentLength != -1 {
				t.Fatalf("ContentLength = %d, want -1", r.ContentLength)
			}
			if tc.media != "" {
				r.Header.Set("Content-Type", tc.media)
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			got := 200
			if rej := p.Check(r); rej != nil {
				got = rej.Status
			}
			if got != tc.want {
				t.Fatalf("got %d want %d", got, tc.want)
			}
			if tc.name == "empty" && (r.Body != http.NoBody || r.ContentLength != 0 || r.TransferEncoding != nil) {
				t.Fatalf("empty request after check: Body = %T, ContentLength = %d, TransferEncoding = %#v", r.Body, r.ContentLength, r.TransferEncoding)
			}
			if got == 200 {
				b, err := io.ReadAll(r.Body)
				if err != nil || string(b) != tc.body {
					t.Fatal("body changed")
				}
			}
		})
	}
}
