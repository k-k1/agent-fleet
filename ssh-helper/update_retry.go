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
	"syscall"
	"time"
)

// What `update` retries mirrors the installers (install/install.sh, install/install.ps1), so the
// failure an installer survives does not end an update:
//
//   - a transport failure (reset, timeout, no route, a body that dies mid-transfer) and an answer
//     of 408, 429 or 5xx are tried again, up to updateAttempts in all, waiting base, 2*base and
//     3*base in between (base is AF_SSH_HELPER_RETRY_DELAY seconds, default 2);
//   - every other status, a certificate the platform does not trust, a refused redirect, a
//     failure to write the file and every failed size, SHA-256 or signature check are final.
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
	case connectionClosed(e.cause):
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
	if code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500 {
		return &netFailure{status: code}
	}
	return fmt.Errorf("%s answered %d", who, code)
}

// classifyTransport decides whether an error from the client, or from reading a body, is the
// network's. ctx is the caller's: an attempt that ran out of its own time is a timeout and is
// retried, one the caller cancelled is not.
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
	return &netFailure{cause: err}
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
)

// plainCause is a transport error's text without the local and remote address that Go puts in it
// ("read tcp 10.0.0.2:51234->140.82.0.1:443: wsarecv: ..."): the operation and what the system
// said are kept. The patterns catch an address that sits anywhere else in the text.
func plainCause(err error) string {
	text := err.Error()
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Err != nil {
		inner := oe.Err
		var de *net.DNSError
		if errors.As(inner, &de) {
			inner = errors.New(dnsReason(de))
		}
		text = oe.Op + ": " + inner.Error()
	} else {
		var de *net.DNSError
		if errors.As(err, &de) {
			text = dnsReason(de)
		}
	}
	return ipv6Port.ReplaceAllString(ipv4Port.ReplaceAllString(text, "<address>"), "<address>")
}

// dnsReason is a DNS failure without the resolver's address, which DNSError.Error puts in.
func dnsReason(de *net.DNSError) string {
	if de.Name == "" {
		return "lookup: " + de.Err
	}
	return "lookup " + de.Name + ": " + de.Err
}
