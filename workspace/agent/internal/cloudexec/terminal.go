package cloudexec

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"sync"
)

// SSHLogin reports whether env is that of a process started from an sshd login: sshd sets
// SSH_CONNECTION and SSH_CLIENT for every session it starts, with or without a terminal, and
// SSH_TTY only for a session that has one (measured against the Workspace's own `sshd -i`
// with the generated sshd_config, OpenSSH 10.0p2; the values read UNKNOWN there because
// stdin is not a socket, so only "set and not empty" means anything). It is a hint about where
// the member is sitting, not a fact: any process can set these variables, so nothing but a
// choice between two ways of logging in may rest on it.
func SSHLogin(env []string) bool {
	return EnvHas(env, "SSH_CONNECTION") || EnvHas(env, "SSH_CLIENT") || EnvHas(env, "SSH_TTY")
}

// hyperlinkTerms are the TERM prefixes of terminals that draw OSC 8 hyperlinks (or, as tmux
// does, pass them on only when the terminal outside draws them). TERM is the only thing sshd
// hands a session about the member's terminal, and a terminal that does not know OSC 8 swallows
// it silently, so a false positive costs nothing; the Linux console, screen and dumb terminals
// are the ones that could print it, and are left out.
var hyperlinkTerms = []string{"xterm", "tmux", "alacritty", "foot", "wezterm", "ghostty", "kitty", "contour", "iterm", "vte", "rio"}

// HyperlinkTerm reports whether TERM in env suggests a terminal that understands OSC 8.
func HyperlinkTerm(env []string) bool {
	term := EnvValue(env, "TERM")
	for _, p := range hyperlinkTerms {
		if strings.HasPrefix(term, p) {
			return true
		}
	}
	return false
}

// urlLine matches a line that holds one https URL and nothing else but blanks, which is how
// `aws sso login --use-device-code --no-browser` prints both its verification URL and the one
// that fills in the code. Control characters are excluded, so the URL cannot carry an
// escape sequence of its own into the OSC 8 it is wrapped in.
var urlLine = regexp.MustCompile(`^([ \t]*)(https://[^\s\x00-\x1f\x7f]+)([ \t\r]*)$`)

// maxLinkLen is the longest URL that is made a link: terminals differ on how much of an OSC 8
// target they keep (2083 bytes is the usual ceiling), and a cut target is a link to nowhere.
const maxLinkLen = 2000

// linkWriter wraps the URL lines of what is written in OSC 8 hyperlinks.
type linkWriter struct {
	mu  sync.Mutex
	w   io.Writer
	buf []byte
}

// LinkURLs returns a writer that passes everything to w unchanged, except that a line that
// is a single https URL is wrapped in an OSC 8 hyperlink whose visible text is the URL itself:
// the plain URL is always there to read, copy and compare, and a terminal that draws links
// makes it clickable even where the line wraps. Output is held back to the end of its line;
// Close writes what is left.
func LinkURLs(w io.Writer) io.WriteCloser { return &linkWriter{w: w} }

func (l *linkWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		line := l.buf[:i+1]
		if _, err := l.w.Write(linkLine(line)); err != nil {
			return 0, err
		}
		l.buf = l.buf[i+1:]
	}
}

func (l *linkWriter) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rest := l.buf
	l.buf = nil
	if len(rest) == 0 {
		return nil
	}
	_, err := l.w.Write(linkLine(rest))
	return err
}

// linkLine returns line with its URL wrapped, or line itself when it is not just a URL.
func linkLine(line []byte) []byte {
	body := bytes.TrimSuffix(line, []byte("\n"))
	m := urlLine.FindSubmatch(body)
	if m == nil || len(m[2]) > maxLinkLen {
		return line
	}
	var out bytes.Buffer
	out.Write(m[1])
	out.WriteString("\x1b]8;;")
	out.Write(m[2])
	out.WriteString("\x1b\\")
	out.Write(m[2])
	out.WriteString("\x1b]8;;\x1b\\")
	out.Write(m[3])
	out.Write(line[len(body):])
	return out.Bytes()
}
