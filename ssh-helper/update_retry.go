package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// What `update` retries mirrors the installers (install/install.sh, install/install.ps1), so the
// failure an installer survives does not end an update:
//
//   - a transport failure (reset, timeout, no route, a body that dies mid-transfer) and an answer
//     of 408, 429 or 500 to 599 are tried again, up to updateAttempts in all, waiting base, 2*base and
//     3*base in between (base is AF_SSH_HELPER_RETRY_DELAY seconds, default 2);
//   - every other status, a certificate the platform does not trust, a refused or malformed
//     redirect, a body that does not decode, a failure to write the file and every failed size,
//     SHA-256 or signature check are final.
//
// Only the network is retried, never what the bytes turn out to be: a wrong answer would be wrong
// again, and trying until one looks right is how a verification gets worn down.
const updateAttempts = 4

// errInterrupted ends an update that was cancelled (Ctrl-C) while it was fetching or waiting.
var errInterrupted = errors.New("interrupted")

// updateRetryDelay is the wait before the first retry. The installers accept a plain number of at
// most three digits and fall back to the default for anything else; so does this.
func updateRetryDelay() time.Duration {
	n := 2
	if v := os.Getenv("AF_SSH_HELPER_RETRY_DELAY"); v != "" && len(v) <= 3 {
		if k, err := strconv.ParseUint(v, 10, 16); err == nil {
			n = int(k)
		}
	}
	return time.Duration(n) * time.Second
}

// netFailure is one failed attempt that another attempt may fix. Once the attempts are used up
// it is the error the member sees, so its text is what has to be plain.
type netFailure struct {
	cause    error // the transport error; nil when the host answered
	status   int   // the HTTP status when the host answered with a retryable one
	attempts int   // set when the attempts are used up
}

func (e *netFailure) Unwrap() error { return e.cause }

// what says in plain words what went wrong. It never carries an address.
func (e *netFailure) what() string {
	switch {
	case e.status != 0:
		return fmt.Sprintf("the release host answered %d", e.status)
	case isTimeout(e.cause):
		return "the release host did not answer in time"
	case connectionClosed(e.cause) || isHTTP2Reset(e.cause) || isTrailerCut(e.cause):
		return "the release host closed the connection"
	}
	return "the connection to the release host failed"
}

// Error is the first line a member reads: what happened, how often it was tried, and that trying
// again usually helps. The second line keeps the transport error for whoever has to diagnose it,
// with the addresses taken out.
func (e *netFailure) Error() string {
	msg := fmt.Sprintf("%s (%d attempts); running update again usually works", e.what(), max(e.attempts, 1))
	if e.cause != nil {
		msg += "\n  details: " + plainCause(e.cause)
	}
	return msg
}

// statusFailure turns a non-200 answer into an error: retryable for 408, 429 and 5xx, final for
// the rest, with the wording `update` has always used for those.
func statusFailure(who string, code int) error {
	if code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || (code >= 500 && code <= 599) {
		return &netFailure{status: code}
	}
	return fmt.Errorf("%s answered %d", who, code)
}

// classifyTransport decides whether an error from the client, or from reading a body, is the
// network's. ctx is the caller's: an attempt that ran out of its own time is a timeout and is
// retried, one the caller cancelled is not. The test is for what the error is (see
// isTransportError), never for what it is not: an error nobody foresaw, such as a redirect the
// client cannot parse or a body that does not decode, would be asked for again and again, and
// the same answer is no better the fourth time.
func classifyTransport(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return errInterrupted
	}
	var verify *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var host x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.Is(err, errRefusedRedirect) || errors.As(err, &verify) || errors.As(err, &unknown) ||
		errors.As(err, &host) || errors.As(err, &invalid) {
		return err
	}
	if isTransportError(err) {
		return &netFailure{cause: err}
	}
	return finalFailure(err)
}

// isTransportError is true for the failures that mean the connection, not the answer: the stream
// ended early, a reset or an abort, a timeout, a failed dial or lookup, an HTTP/2 stream or
// connection the server cut (see isHTTP2Reset), a chunked body cut before its end (isTrailerCut).
func isTransportError(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || connectionClosed(err) || isTimeout(err) ||
		errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var op *net.OpError
	var dns *net.DNSError
	if errors.As(err, &op) || errors.As(err, &dns) {
		return true
	}
	return isHTTP2Reset(err) || isTrailerCut(err)
}

// errTrailerCut is net/http's text for a chunked body whose last chunk arrived but whose closing
// blank line did not: the connection ended inside the body's own framing. net/http returns it as
// an untyped, unexported error (transfer.go, errTrailerEOF; observed on Go 1.27.5), so the text
// is all there is to match, and only this exact text: the other errors of the chunked reader
// ("malformed chunked encoding", an invalid chunk length, "suspiciously long trailer") say the
// bytes are wrong, not that the connection broke, and stay final. A cut anywhere else in a
// chunked body is a plain io.ErrUnexpectedEOF and needs no help.
const errTrailerCut = "http: unexpected EOF reading trailer"

func isTrailerCut(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if err.Error() == errTrailerCut {
			return true
		}
	}
	return false
}

// http2Reset matches the texts of the HTTP/2 errors that mean "the server dropped this stream or
// connection": the peer reset the stream with INTERNAL_ERROR, CANCEL or REFUSED_STREAM, or sent a
// GOAWAY with one of those codes or NO_ERROR (a graceful shutdown), or the client connection was
// lost. Go's HTTP/2 client keeps its error types to itself, so the text is all there is; it is
// anchored, and a protocol violation (PROTOCOL_ERROR, a malformed header and the like) is not
// matched, because asking again would get the same answer.
var http2Reset = regexp.MustCompile(`^(?:` +
	`stream error: stream ID \d+; (?:INTERNAL_ERROR|CANCEL|REFUSED_STREAM); received from peer` +
	`|connection error: (?:INTERNAL_ERROR|CANCEL|REFUSED_STREAM)` +
	`|http2: server sent GOAWAY and closed the connection; LastStreamID=\d+, ErrCode=(?:NO_ERROR|INTERNAL_ERROR|CANCEL|REFUSED_STREAM)(?:, debug=.*)?` +
	`|http2: Transport received GOAWAY from server ErrCode:(?:NO_ERROR|INTERNAL_ERROR|CANCEL|REFUSED_STREAM)` +
	`|http2: (?:client connection lost|Transport received Server's graceful shutdown GOAWAY|client conn is closed|client conn not usable|client conn could not be established)` +
	`)$`)

func isHTTP2Reset(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if http2Reset.MatchString(err.Error()) {
			return true
		}
	}
	return false
}

var urlText = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://\S*`)

// finalFailure is the error for a failure that is not the network's. Its text is cleaned of
// addresses first: Go puts the redirect target into the error for a Location header it cannot
// parse, and a CDN's target carries a signed query that must not reach a terminal or a log.
func finalFailure(err error) error {
	msg := dropPeerText(err.Error())
	if strings.Contains(msg, "Location header") {
		return errors.New("the update server sent a redirect that cannot be followed")
	}
	return errors.New(urlText.ReplaceAllString(msg, "<address>"))
}

// withRetry runs one attempt after another until it succeeds, fails for good, or the attempts are
// used up. Each attempt brings its own timeout; the wait between them ends at once when ctx does.
func (a *app) withRetry(ctx context.Context, attempt func() error) error {
	base := updateRetryDelay()
	for n := 1; ; n++ {
		err := attempt()
		var nf *netFailure
		if err == nil || !errors.As(err, &nf) {
			return err
		}
		nf.attempts = n
		if n >= updateAttempts {
			return err
		}
		wait := base * time.Duration(n)
		fmt.Fprintf(a.stderr, "  %s; trying again in %ds\n", nf.what(), int(wait/time.Second))
		if a.pause(ctx, wait) != nil {
			return errInterrupted
		}
	}
}

// readFailure marks an error that came from reading the response body, as opposed to writing the
// file it is copied into: only the first is the network's.
type readFailure struct{ err error }

func (e *readFailure) Error() string { return e.err.Error() }
func (e *readFailure) Unwrap() error { return e.err }

// readTagged tags every read error except the end of the stream.
type readTagged struct{ r io.Reader }

func (t readTagged) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && err != io.EOF {
		err = &readFailure{err}
	}
	return n, err
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// connectionClosed is true for a connection the other side ended: end of stream before the
// answer, a reset or an abort. The Windows codes are matched by number because the syscall
// package there does not map them onto its own ECONNRESET.
func connectionClosed(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch uintptr(errno) {
		case 10053, 10054: // WSAECONNABORTED, WSAECONNRESET
			return true
		}
	}
	return false
}

var (
	ipv4Port = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`)
	ipv6Port = regexp.MustCompile(`\[[^\]\s]*:[^\]\s]*\](?::\d+)?`)
	ipv6Bare = regexp.MustCompile(`(?:[0-9A-Fa-f]{0,4}:){2,7}[0-9A-Fa-f]{0,4}`)
	hostPort = regexp.MustCompile(`\b[A-Za-z0-9][A-Za-z0-9.-]*:\d{2,5}\b`)
)

// plainCause is a transport error's text without any address: what was being done and what the
// system said, nothing about where. Go's errors carry the local and the remote address
// ("read tcp 10.0.0.2:51234->140.82.0.1:443: wsarecv: ..."), a lookup carries the name asked for
// and the resolver's address, and a redirect carries its target. The known types are taken
// apart and only their operation and reason are kept; whatever text is left is cleaned of IPv4
// and IPv6 addresses, of host:port pairs, of a GOAWAY's debug text and of control characters.
func plainCause(err error) string {
	return scrubAddresses(causeText(err))
}

func causeText(err error) string {
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Op + ": " + causeText(op.Err)
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return "lookup: " + dns.Err
	}
	var sys *os.SyscallError
	if errors.As(err, &sys) {
		return sys.Syscall + ": " + sys.Err.Error()
	}
	return err.Error()
}

// goAwayDebug is the free text a server may put into a GOAWAY frame; it is the peer's to write.
var goAwayDebug = regexp.MustCompile(`, debug=.*$`)

// dropPeerText removes what the peer wrote itself, whether the error is retried or final: a
// GOAWAY's debug text, and every control character, so that the text stays one plain line.
func dropPeerText(text string) string {
	text = goAwayDebug.ReplaceAllString(text, "")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, text)
}

// scrubAddresses removes the peer's own text and then every address form.
func scrubAddresses(text string) string {
	text = dropPeerText(text)
	for _, re := range []*regexp.Regexp{ipv6Port, ipv4Port, ipv6Bare, hostPort} {
		text = re.ReplaceAllString(text, "<address>")
	}
	return text
}
