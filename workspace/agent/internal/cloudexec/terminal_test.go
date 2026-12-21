package cloudexec

import (
	"bytes"
	"net/url"
	"strings"
	"testing"
)

// What the Workspace's own sshd -i puts in a login's environment, measured: a session with no
// terminal still gets SSH_CONNECTION and SSH_CLIENT; only a session with one gets SSH_TTY.
func TestSSHLogin(t *testing.T) {
	for name, tc := range map[string]struct {
		env  []string
		want bool
	}{
		"command, no terminal":   {[]string{"SSH_CONNECTION=UNKNOWN 65535 UNKNOWN 65535", "SSH_CLIENT=UNKNOWN 65535 65535"}, true},
		"login shell with a tty": {[]string{"SSH_CONNECTION=UNKNOWN 65535 UNKNOWN 65535", "SSH_TTY=/dev/pts/5"}, true},
		"only SSH_TTY":           {[]string{"SSH_TTY=/dev/pts/5"}, true},
		"only SSH_CLIENT":        {[]string{"SSH_CLIENT=192.0.2.1 50000 22"}, true},
		"console shell":          {[]string{"PATH=/bin", "TERM=xterm-256color"}, false},
		"empty values":           {[]string{"SSH_CONNECTION=", "SSH_CLIENT=", "SSH_TTY="}, false},
		"unrelated SSH_ names":   {[]string{"SSH_AUTH_SOCK=/tmp/agent", "SSH_ASKPASS=/bin/x"}, false},
		"none":                   {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := SSHLogin(tc.env); got != tc.want {
				t.Fatalf("SSHLogin(%v) = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

func TestHyperlinkTerm(t *testing.T) {
	for term, want := range map[string]bool{
		"xterm-256color": true, "xterm-kitty": true, "xterm-ghostty": true, "tmux-256color": true,
		"alacritty": true, "wezterm": true, "foot": true, "vte-256color": true,
		"screen": false, "screen-256color": false, "linux": false, "dumb": false, "vt100": false, "": false,
	} {
		if got := HyperlinkTerm([]string{"TERM=" + term}); got != want {
			t.Errorf("TERM=%q: %v, want %v", term, got, want)
		}
	}
	if HyperlinkTerm([]string{"PATH=/bin"}) {
		t.Error("no TERM at all was taken for a hyperlink terminal")
	}
}

// awsHost is the allow list the tests link with.
func awsHost(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return strings.HasSuffix(host, ".amazonaws.com") || strings.HasSuffix(host, ".awsapps.com")
}

const (
	osc8Open  = "\x1b]8;;"
	osc8Close = "\x1b]8;;\x1b\\"
)

func link(url string) string { return osc8Open + url + "\x1b\\" + url + osc8Close }

// `aws sso login --use-device-code --no-browser` prints each URL on a line of its own: those
// become links whose visible text is the plain URL, and every other byte passes through.
func TestLinkURLs(t *testing.T) {
	const dev = "https://device.sso.ap-northeast-1.amazonaws.com/"
	const fill = "https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH"
	long := "https://example.com/" + strings.Repeat("a", maxLinkLen)
	for name, tc := range map[string]struct{ in, want string }{
		"the login output": {
			"Browser will not be automatically opened.\nPlease visit the following URL:\n\n" + dev + "\n\nThen enter the code:\n\nABCD-EFGH\n\n" +
				"Alternatively, you may visit the following URL which will autofill the code upon loading:\n" + fill + "\n",
			"Browser will not be automatically opened.\nPlease visit the following URL:\n\n" + link(dev) + "\n\nThen enter the code:\n\nABCD-EFGH\n\n" +
				"Alternatively, you may visit the following URL which will autofill the code upon loading:\n" + link(fill) + "\n",
		},
		"CRLF":                   {dev + "\r\n", link(dev) + "\r\n"},
		"indented":               {"  " + dev + "\n", "  " + link(dev) + "\n"},
		"unfinished last line":   {"x\n" + dev, "x\n" + link(dev)},
		"a URL inside prose":     {"visit " + dev + " now\n", "visit " + dev + " now\n"},
		"http is not a link":     {"http://example.com/\n", "http://example.com/\n"},
		"an escape in the line":  {"https://example.com/\x1b]0;x\n", "https://example.com/\x1b]0;x\n"},
		"too long":               {long + "\n", long + "\n"},
		"a host not on the list": {"https://example.com/device\n", "https://example.com/device\n"},
		"user info":              {"https://device.sso.us-east-1.amazonaws.com@evil.example/\n", "https://device.sso.us-east-1.amazonaws.com@evil.example/\n"},
		"a port":                 {"https://device.sso.us-east-1.amazonaws.com:8443/\n", "https://device.sso.us-east-1.amazonaws.com:8443/\n"},
		"host in other case":     {"https://DEVICE.SSO.us-east-1.AMAZONAWS.COM/\n", link("https://DEVICE.SSO.us-east-1.AMAZONAWS.COM/") + "\n"},
		"plain text":             {"ABCD-EFGH\n", "ABCD-EFGH\n"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			w := LinkURLs(&out, awsHost)
			if _, err := w.Write([]byte(tc.in)); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if out.String() != tc.want {
				t.Fatalf("got  %q\nwant %q", out.String(), tc.want)
			}
		})
	}
}

// A URL arriving in pieces is held back to its newline, not split into two half links.
func TestLinkURLsAcrossWrites(t *testing.T) {
	const dev = "https://device.sso.ap-northeast-1.amazonaws.com/"
	var out bytes.Buffer
	w := LinkURLs(&out, awsHost)
	for _, piece := range []string{"Please visit:\nhttps://device.sso.ap-nor", "theast-1.amazonaws.com/", "\nnext\n"} {
		w.Write([]byte(piece))
	}
	w.Close()
	if want := "Please visit:\n" + link(dev) + "\nnext\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

// Each way a URL could end or reorder the OSC 8 control string, or read as one URL and link to
// another, is refused on its own: the line then comes out as the plain text it was.
func TestLinkURLsRefusesEachUnsafeByte(t *testing.T) {
	const base = "https://device.sso.us-east-1.amazonaws.com/"
	for name, tail := range map[string]string{
		"ESC":                    "\x1b]0;x",
		"BEL":                    "\a",
		"C1 ST as a raw byte":    "\x9c",
		"C1 ST as U+009C":        "\u009c",
		"invalid UTF-8":          "\xff",
		"zero-width space":       "\u200b",
		"right-to-left override": "\u202e",
		"left-to-right isolate":  "\u2066",
		"non-ASCII letter":       "\u00e9",
		"DEL":                    "\x7f",
		"NUL":                    "\x00",
		"a space inside":         " x",
	} {
		t.Run(name, func(t *testing.T) {
			in := base + "a" + tail + "b\n"
			var out bytes.Buffer
			w := LinkURLs(&out, awsHost)
			w.Write([]byte(in))
			w.Close()
			if out.String() != in {
				t.Fatalf("got %q, want the line unchanged %q", out.String(), in)
			}
			if strings.Contains(out.String(), osc8Open) {
				t.Fatalf("an OSC 8 was written: %q", out.String())
			}
		})
	}
}
