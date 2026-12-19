package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fault answers one request instead of the release server's normal handler.
type fault func(w http.ResponseWriter, req *http.Request)

// chaos sits in front of a releaseServer and hands each path's requests their faults in order;
// once a path's list is used up the real handler answers. It also counts every request, so a test
// can say "tried exactly once".
type chaos struct {
	mu     sync.Mutex
	faults map[string][]fault
	hits   map[string]int
}

const (
	pathManifest = "/manifest.json"
	pathSig      = "/manifest.json.sig"
	pathBinary   = "/bin"
)

// withChaos wraps r's handler. Keep-alive is off so that every request is a new connection and
// the client's own retry of a request on a reused connection cannot eat a fault.
func withChaos(r *releaseServer, faults map[string][]fault) *chaos {
	c := &chaos{faults: faults, hits: map[string]int{}}
	if c.faults == nil {
		c.faults = map[string][]fault{}
	}
	inner := r.srv.Config.Handler
	r.srv.Config.SetKeepAlivesEnabled(false)
	r.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c.mu.Lock()
		c.hits[req.URL.Path]++
		var f fault
		if q := c.faults[req.URL.Path]; len(q) > 0 {
			f, c.faults[req.URL.Path] = q[0], q[1:]
		}
		c.mu.Unlock()
		if f != nil {
			f(w, req)
			return
		}
		inner.ServeHTTP(w, req)
	})
	return c
}

func (c *chaos) count(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits[path]
}

func times(n int, f fault) []fault {
	out := make([]fault, n)
	for i := range out {
		out[i] = f
	}
	return out
}

// resetConn closes the connection without a word, the way the release host did.
func resetConn() fault {
	return func(w http.ResponseWriter, req *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}
}

func answerWith(code int) fault {
	return func(w http.ResponseWriter, req *http.Request) { http.Error(w, "no", code) }
}

// cutBody promises size bytes, sends half and drops the connection.
func cutBody(body []byte) fault {
	return func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body[:len(body)/2])
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}
}

func hang() fault {
	return func(w http.ResponseWriter, req *http.Request) { <-req.Context().Done() }
}

// retryApp is an update app whose waits are recorded, not slept.
func retryApp(t *testing.T, r *releaseServer) (*app, string, *[]time.Duration) {
	t.Helper()
	t.Setenv("AF_SSH_HELPER_RETRY_DELAY", "")
	a, exe := updateApp(t, r)
	return a, exe, noWait(t, a)
}

func updateTemps(exe string) []string {
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".af-ssh-helper-update-*"))
	return left
}

// finalError is the error the command ended with: stderr from the last line that starts with the
// program name, to its end.
func finalError(stderr string) string {
	i := strings.LastIndex(stderr, "af-ssh-helper: ")
	if i < 0 {
		return ""
	}
	return stderr[i:]
}

var anAddress = regexp.MustCompile(`\d+\.\d+\.\d+\.\d+|\[[0-9a-f:]*:[0-9a-f:]*\]|:\d{4,5}\b`)

func TestUpdateRetriesAConnectionTheHostClosed(t *testing.T) {
	for _, path := range []string{pathManifest, pathSig, pathBinary} {
		for n := 1; n <= 3; n++ {
			t.Run(fmt.Sprintf("%s/%d", path, n), func(t *testing.T) {
				r := newReleaseServer(t, "1.2.0", []byte("new binary"))
				c := withChaos(r, map[string][]fault{path: times(n, resetConn())})
				a, exe, waits := retryApp(t, r)
				if rc := a.runArgs("update"); rc != 0 {
					t.Fatalf("rc=%d stderr=%s", rc, a.errText())
				}
				if got := readFile(t, exe); got != "new binary" {
					t.Fatalf("binary = %q", got)
				}
				if got := c.count(path); got != n+1 {
					t.Errorf("%s was requested %d times, want %d", path, got, n+1)
				}
				want := []time.Duration{2 * time.Second, 4 * time.Second, 6 * time.Second}[:n]
				if fmt.Sprint(*waits) != fmt.Sprint(want) {
					t.Errorf("waits = %v, want %v", *waits, want)
				}
				if left := updateTemps(exe); len(left) != 0 {
					t.Errorf("temporary files left: %v", left)
				}
			})
		}
	}
}

func TestUpdateSaysWhatHappenedWhenTheHostKeepsClosingTheConnection(t *testing.T) {
	for _, path := range []string{pathManifest, pathSig, pathBinary} {
		t.Run(path, func(t *testing.T) {
			r := newReleaseServer(t, "1.2.0", []byte("new binary"))
			c := withChaos(r, map[string][]fault{path: times(4, resetConn())})
			a, exe, _ := retryApp(t, r)
			if rc := a.runArgs("update"); rc != exitNetwork {
				t.Fatalf("rc=%d, want %d (stderr=%s)", rc, exitNetwork, a.errText())
			}
			if got := c.count(path); got != 4 {
				t.Errorf("%s was requested %d times, want 4", path, got)
			}
			msg := finalError(a.errText())
			first, rest, _ := strings.Cut(msg, "\n")
			for _, want := range []string{"the release host closed the connection", "4 attempts", "running update again usually works"} {
				if !strings.Contains(first, want) {
					t.Errorf("first line lacks %q: %q", want, first)
				}
			}
			if !strings.HasPrefix(rest, "  details: ") {
				t.Errorf("no details line after the first: %q", rest)
			}
			if a := anAddress.FindString(a.errText()); a != "" {
				t.Errorf("an address (%q) is in the output:\n%s", a, msg)
			}
			if _, port, _ := net.SplitHostPort(r.srv.Listener.Addr().String()); strings.Contains(a.errText(), port) {
				t.Errorf("the server's port %s is in the output", port)
			}
			if readFile(t, exe) != "old binary" || len(updateTemps(exe)) != 0 {
				t.Error("the binary changed or a temporary file was left")
			}
		})
	}
}

func TestUpdateRetriesAnAnswerThatMeansTryLater(t *testing.T) {
	for _, code := range []int{408, 429, 500, 502, 503, 504} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			r := newReleaseServer(t, "1.2.0", []byte("new binary"))
			c := withChaos(r, map[string][]fault{
				pathManifest: times(1, answerWith(code)),
				pathSig:      times(2, answerWith(code)),
				pathBinary:   times(3, answerWith(code)),
			})
			a, exe, _ := retryApp(t, r)
			if rc := a.runArgs("update"); rc != 0 || readFile(t, exe) != "new binary" {
				t.Fatalf("rc=%d stderr=%s", rc, a.errText())
			}
			if c.count(pathManifest) != 2 || c.count(pathSig) != 3 || c.count(pathBinary) != 4 {
				t.Errorf("requests: manifest=%d sig=%d bin=%d", c.count(pathManifest), c.count(pathSig), c.count(pathBinary))
			}
		})
	}
}

func TestUpdateGivesUpOnAnAnswerThatKeepsMeaningTryLater(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	c := withChaos(r, map[string][]fault{pathBinary: times(4, answerWith(503))})
	a, exe, _ := retryApp(t, r)
	if rc := a.runArgs("update"); rc != exitNetwork {
		t.Fatalf("rc=%d, want %d", rc, exitNetwork)
	}
	msg := finalError(a.errText())
	if !strings.Contains(msg, "the release host answered 503 (4 attempts); running update again usually works") || strings.Contains(msg, "details:") {
		t.Errorf("message = %q", msg)
	}
	if c.count(pathBinary) != 4 || readFile(t, exe) != "old binary" || len(updateTemps(exe)) != 0 {
		t.Errorf("bin requests=%d, binary or temp files changed", c.count(pathBinary))
	}
}

func TestUpdateDoesNotRetryAnAnswerThatWillNotChange(t *testing.T) {
	for _, code := range []int{400, 401, 403, 404, 410} {
		for _, path := range []string{pathManifest, pathSig, pathBinary} {
			t.Run(fmt.Sprintf("%d%s", code, path), func(t *testing.T) {
				r := newReleaseServer(t, "1.2.0", []byte("new binary"))
				c := withChaos(r, map[string][]fault{path: times(1, answerWith(code))})
				a, exe, waits := retryApp(t, r)
				rc := a.runArgs("update")
				wantRC := exitNetwork
				if path == pathBinary {
					wantRC = exitFailed
				}
				if rc != wantRC {
					t.Fatalf("rc=%d, want %d (stderr=%s)", rc, wantRC, a.errText())
				}
				if c.count(path) != 1 || len(*waits) != 0 {
					t.Errorf("%s: %d requests, %d waits; want one request and no wait", path, c.count(path), len(*waits))
				}
				want := fmt.Sprintf("answered %d", code)
				if !strings.Contains(a.errText(), want) || strings.Contains(a.errText(), "usually works") {
					t.Errorf("stderr = %q", a.errText())
				}
				if readFile(t, exe) != "old binary" {
					t.Error("the binary changed")
				}
			})
		}
	}
}

// A body that dies halfway is the network's doing and is tried again from byte zero; what is
// installed is a whole file that passed the checks.
func TestUpdateRestartsADownloadThatDiedHalfway(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	c := withChaos(r, map[string][]fault{pathBinary: times(2, cutBody(r.binary))})
	a, exe, _ := retryApp(t, r)
	if rc := a.runArgs("update"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.errText())
	}
	if readFile(t, exe) != "new binary" || c.count(pathBinary) != 3 || len(updateTemps(exe)) != 0 {
		t.Fatalf("binary=%q requests=%d leftovers=%v", readFile(t, exe), c.count(pathBinary), updateTemps(exe))
	}
}

func TestUpdateLeavesNoTemporaryFileWhenEveryAttemptDiesHalfway(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	c := withChaos(r, map[string][]fault{pathBinary: times(4, cutBody(r.binary))})
	a, exe, _ := retryApp(t, r)
	if rc := a.runArgs("update"); rc != exitNetwork {
		t.Fatalf("rc=%d stderr=%s", rc, a.errText())
	}
	if c.count(pathBinary) != 4 || readFile(t, exe) != "old binary" {
		t.Errorf("requests=%d binary=%q", c.count(pathBinary), readFile(t, exe))
	}
	entries, _ := os.ReadDir(filepath.Dir(exe))
	for _, e := range entries {
		if e.Name() != filepath.Base(exe) {
			t.Errorf("%s was left next to the program", e.Name())
		}
	}
	if !strings.Contains(finalError(a.errText()), "the release host closed the connection") {
		t.Errorf("stderr = %q", a.errText())
	}
}

// What the bytes turn out to be is never retried: a second try would be asked the same thing.
func TestUpdateDoesNotRetryAFailedVerification(t *testing.T) {
	huge := func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		chunk := make([]byte, 64<<10)
		for i := 0; i < maxManifestBytes/len(chunk)+2; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}
	cases := []struct {
		name   string
		setup  func(r *releaseServer) map[string][]fault
		counts map[string]int // requests per path
		want   string
	}{
		{"bad signature", func(r *releaseServer) map[string][]fault { r.sigOverride = "!!!"; return nil },
			map[string]int{pathManifest: 1, pathSig: 1, pathBinary: 0}, "signature is malformed"},
		{"signature of another key", func(r *releaseServer) map[string][]fault {
			_, other, _ := ed25519.GenerateKey(strings.NewReader(strings.Repeat("k", 64)))
			r.sigOverride = base64.StdEncoding.EncodeToString(ed25519.Sign(other, append([]byte(fixturePrefix), r.manifestBytes()...)))
			return nil
		}, map[string]int{pathManifest: 1, pathSig: 1, pathBinary: 0}, "does not verify"},
		{"checksum mismatch", func(r *releaseServer) map[string][]fault { r.serveBinary = []byte("evil binar"); return nil },
			map[string]int{pathManifest: 1, pathSig: 1, pathBinary: 1}, "checksum does not match"},
		{"too short", func(r *releaseServer) map[string][]fault { r.serveBinary = []byte("new"); return nil },
			map[string]int{pathManifest: 1, pathSig: 1, pathBinary: 1}, "the download is 3 bytes"},
		{"too long", func(r *releaseServer) map[string][]fault { r.serveBinary = []byte("new binary and more"); return nil },
			map[string]int{pathManifest: 1, pathSig: 1, pathBinary: 1}, "larger than the manifest says"},
		{"manifest over the cap", func(r *releaseServer) map[string][]fault { return map[string][]fault{pathManifest: {huge}} },
			map[string]int{pathManifest: 1, pathSig: 0, pathBinary: 0}, "too large"},
		{"signature over the cap", func(r *releaseServer) map[string][]fault {
			return map[string][]fault{pathSig: {func(w http.ResponseWriter, req *http.Request) { _, _ = w.Write(make([]byte, maxSigBytes+1)) }}}
		}, map[string]int{pathManifest: 1, pathSig: 1, pathBinary: 0}, "too large"},
		{"not newer", func(r *releaseServer) map[string][]fault { r.version = "0.9.0"; return nil },
			map[string]int{pathManifest: 1, pathSig: 1, pathBinary: 0}, ""},
		{"no build for this platform", func(r *releaseServer) map[string][]fault {
			r.mutateManifest = func(m *releaseManifest) { m.Files = m.Files[1:] }
			return nil
		}, map[string]int{pathManifest: 1, pathSig: 1, pathBinary: 0}, "no build for"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newReleaseServer(t, "1.2.0", []byte("new binary"))
			faults := tc.setup(r)
			c := withChaos(r, faults)
			a, exe, waits := retryApp(t, r)
			rc := a.runArgs("update")
			if tc.name != "not newer" && rc == 0 {
				t.Fatalf("accepted (stderr=%s)", a.errText())
			}
			for path, want := range tc.counts {
				if got := c.count(path); got != want {
					t.Errorf("%s was requested %d times, want %d", path, got, want)
				}
			}
			if len(*waits) != 0 {
				t.Errorf("waited %v before trying again", *waits)
			}
			if !strings.Contains(a.errText(), tc.want) {
				t.Errorf("stderr = %q, want %q", a.errText(), tc.want)
			}
			if strings.Contains(a.errText(), "usually works") || readFile(t, exe) != "old binary" || len(updateTemps(exe)) != 0 {
				t.Error("it was treated as a network failure, or left something behind")
			}
		})
	}
}

func TestUpdateDoesNotRetryAnUntrustedCertificate(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe, waits := retryApp(t, r)
	a.updateClient = &http.Client{Transport: &http.Transport{}} // the system's roots, not the test CA
	rc := a.runArgs("update")
	if rc != exitNetwork || len(*waits) != 0 || strings.Contains(a.errText(), "usually works") {
		t.Fatalf("rc=%d waits=%v stderr=%s", rc, *waits, a.errText())
	}
	if !strings.Contains(a.errText(), "certificate") || readFile(t, exe) != "old binary" {
		t.Errorf("stderr = %q", a.errText())
	}
}

func TestUpdateDoesNotRetryARedirectAwayFromHTTPS(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	c := withChaos(r, map[string][]fault{pathManifest: {func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "http://example.invalid/manifest.json", http.StatusFound)
	}}})
	a, exe, waits := retryApp(t, r)
	client := r.srv.Client()
	client.CheckRedirect = (&app{}).updateHTTP().CheckRedirect // the policy `update` uses itself
	a.updateClient = client
	rc := a.runArgs("update")
	if rc != exitNetwork || c.count(pathManifest) != 1 || len(*waits) != 0 || !strings.Contains(a.errText(), "refusing a redirect") {
		t.Fatalf("rc=%d requests=%d waits=%v stderr=%s", rc, c.count(pathManifest), *waits, a.errText())
	}
	if readFile(t, exe) != "old binary" {
		t.Error("the binary changed")
	}
}

// Each attempt has its own time limit: one that hangs is a timeout and the next one runs.
func TestUpdateGivesEveryAttemptItsOwnTimeLimit(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	c := withChaos(r, map[string][]fault{pathManifest: times(2, hang())})
	a, _, _ := retryApp(t, r)
	data, err := a.fetchLimited(context.Background(), r.srv.URL+pathManifest, maxManifestBytes, 150*time.Millisecond)
	if err != nil || len(data) == 0 || c.count(pathManifest) != 3 {
		t.Fatalf("err=%v bytes=%d requests=%d", err, len(data), c.count(pathManifest))
	}

	c = withChaos(r, map[string][]fault{pathManifest: times(4, hang())})
	_, err = a.fetchLimited(context.Background(), r.srv.URL+pathManifest, maxManifestBytes, 150*time.Millisecond)
	var nf *netFailure
	if !errors.As(err, &nf) || !strings.Contains(err.Error(), "the release host did not answer in time (4 attempts)") {
		t.Fatalf("err = %v", err)
	}
	if c.count(pathManifest) != 4 {
		t.Errorf("requests = %d, want 4", c.count(pathManifest))
	}
}

// syncBuffer lets a test read what a running command has written so far.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func runUntil(t *testing.T, a *app, ctx context.Context) <-chan int {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- a.run(ctx, []string{"update"}) }()
	return done
}

func awaitReturn(t *testing.T, done <-chan int, what string) int {
	t.Helper()
	select {
	case rc := <-done:
		return rc
	case <-time.After(10 * time.Second):
		t.Fatalf("update did not stop after %s", what)
		return 0
	}
}

// Ctrl-C during the wait before a retry ends the update at once, not after the wait.
func TestUpdateStopsWaitingWhenCancelled(t *testing.T) {
	t.Setenv("AF_SSH_HELPER_RETRY_DELAY", "300")
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	c := withChaos(r, map[string][]fault{pathManifest: times(4, resetConn())})
	a, exe := updateApp(t, r)
	errOut := &syncBuffer{}
	a.stderr = errOut
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runUntil(t, a, ctx)
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(errOut.String(), "trying again in 300s") {
		if time.Now().After(deadline) {
			t.Fatalf("it never reached the wait: %q", errOut.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	cancel()
	rc := awaitReturn(t, done, "cancel")
	if time.Since(start) > 5*time.Second {
		t.Errorf("stopping took %v", time.Since(start))
	}
	if rc != exitNetwork || !strings.Contains(errOut.String(), "interrupted") || c.count(pathManifest) != 1 {
		t.Errorf("rc=%d requests=%d stderr=%q", rc, c.count(pathManifest), errOut.String())
	}
	if strings.Contains(errOut.String(), "usually works") || readFile(t, exe) != "old binary" {
		t.Error("an interrupt was reported as a network failure, or the binary changed")
	}
}

// Ctrl-C while a request is in flight does not start another attempt.
func TestUpdateStopsWhenCancelledDuringARequest(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	arrived := make(chan struct{})
	var once sync.Once
	c := withChaos(r, map[string][]fault{pathManifest: times(4, func(w http.ResponseWriter, req *http.Request) {
		once.Do(func() { close(arrived) })
		<-req.Context().Done()
	})})
	a, _, waits := retryApp(t, r)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runUntil(t, a, ctx)
	<-arrived
	cancel()
	rc := awaitReturn(t, done, "cancel")
	if rc != exitNetwork || c.count(pathManifest) != 1 || len(*waits) != 0 || strings.Contains(a.errText(), "usually works") {
		t.Errorf("rc=%d requests=%d waits=%v", rc, c.count(pathManifest), *waits)
	}
}

func TestUpdateRetryDelaySetting(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"": 2 * time.Second, "0": 0, "1": time.Second, "08": 8 * time.Second, "300": 300 * time.Second,
		"1000": 2 * time.Second, "abc": 2 * time.Second, "-1": 2 * time.Second, "1.5": 2 * time.Second, " 3": 2 * time.Second,
	} {
		t.Setenv("AF_SSH_HELPER_RETRY_DELAY", in)
		if got := updateRetryDelay(); got != want {
			t.Errorf("AF_SSH_HELPER_RETRY_DELAY=%q: %v, want %v", in, got, want)
		}
	}
}

// Go's transport errors carry both addresses; the text a member reads carries neither, but still
// says what the system reported.
func TestPlainCauseDropsAddresses(t *testing.T) {
	local := &net.TCPAddr{IP: net.ParseIP("192.168.1.20"), Port: 51234}
	remote := &net.TCPAddr{IP: net.ParseIP("140.82.121.4"), Port: 443}
	v6 := &net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 443}
	cases := map[string]struct {
		err  error
		want string
	}{
		"windows reset": {&net.OpError{Op: "read", Net: "tcp", Source: local, Addr: remote,
			Err: os.NewSyscallError("wsarecv", syscall.Errno(10054))}, "read: wsarecv: "},
		"ipv6 dial": {&net.OpError{Op: "dial", Net: "tcp", Addr: v6, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "dial: connect: "},
		"dns": {&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "example.invalid", Server: "10.0.0.53:53"}},
			"dial: lookup: no such host"},
		"bare ipv6 and host:port": {errors.New("tried 2001:db8::1 then mirror.corp.example:8443, then ::1"), "tried <address> then <address>, then <address>"},
		"lookup keeps no name":    {&net.DNSError{Err: "no such host", Name: "mirror.corp.example", Server: "10.0.0.53:53"}, "lookup: no such host"},
		"address in plain text":   {errors.New("proxy 10.1.2.3:8080 said no, then [2001:db8::1]:443 did"), "proxy <address> said no, then <address> did"},
		"end of stream":           {errors.New("EOF"), "EOF"},
	}
	for name, tc := range cases {
		got := plainCause(tc.err)
		if !strings.HasPrefix(got, tc.want) && got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
		if a := anAddress.FindString(got); a != "" {
			t.Errorf("%s: an address (%q) is left in %q", name, a, got)
		}
	}
}

func TestNetFailureNamesTheKindOfFailure(t *testing.T) {
	timeout := &net.OpError{Op: "read", Err: context.DeadlineExceeded}
	cases := map[string]struct {
		nf   *netFailure
		want string
	}{
		"eof":            {&netFailure{cause: errors.New("x")}, "the connection to the release host failed"},
		"reset":          {&netFailure{cause: &net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}}, "the release host closed the connection"},
		"windows reset":  {&netFailure{cause: &net.OpError{Op: "read", Err: os.NewSyscallError("wsarecv", syscall.Errno(10054))}}, "the release host closed the connection"},
		"unexpected eof": {&netFailure{cause: fmt.Errorf("body: %w", io.ErrUnexpectedEOF)}, "the release host closed the connection"},
		"timeout":        {&netFailure{cause: timeout}, "the release host did not answer in time"},
		"status":         {&netFailure{status: 502}, "the release host answered 502"},
	}
	for name, tc := range cases {
		if got := tc.nf.what(); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// A redirect the client cannot parse is final, and its target (a CDN's signed address) is never
// printed.
func TestUpdateDoesNotRetryOrShowAMalformedRedirect(t *testing.T) {
	for _, path := range []string{pathManifest, pathSig, pathBinary} {
		t.Run(path, func(t *testing.T) {
			r := newReleaseServer(t, "1.2.0", []byte("new binary"))
			c := withChaos(r, map[string][]fault{path: times(9, func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Location", "https://cdn.example.invalid/%zz/file?sig=SECRET")
				w.WriteHeader(http.StatusFound)
			})})
			a, exe, waits := retryApp(t, r)
			rc := a.runArgs("update")
			wantRC := exitNetwork
			if path == pathBinary {
				wantRC = exitFailed
			}
			out := a.errText()
			if rc != wantRC || c.count(path) != 1 || len(*waits) != 0 {
				t.Fatalf("rc=%d requests=%d waits=%v stderr=%s", rc, c.count(path), *waits, out)
			}
			for _, leak := range []string{"SECRET", "cdn.example", "%zz", "usually works"} {
				if strings.Contains(out, leak) {
					t.Errorf("stderr contains %q: %s", leak, out)
				}
			}
			if !strings.Contains(out, "redirect that cannot be followed") || readFile(t, exe) != "old binary" {
				t.Errorf("stderr = %q", out)
			}
		})
	}
}

func gzipped(t *testing.T, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(body)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// gzipFault answers with body and a Content-Encoding of gzip, and notes what the client asked for.
func gzipFault(body []byte, asked *string) fault {
	return func(w http.ResponseWriter, req *http.Request) {
		*asked = req.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(body)
	}
}

// The client asks for the bytes as they are, so a damaged or cut compressed body is never taken
// for the network's doing: it arrives whole, fails the checks and is final. Go's own decoder would
// have reported a gzip footer cut off inside a complete HTTP body as "unexpected EOF", the same
// as a connection that ended early.
func TestUpdateDoesNotRetryAnAnswerThatCameBackCompressed(t *testing.T) {
	plain := bytes.Repeat([]byte("0123456789"), 100)
	good := gzipped(t, plain)
	badCRC := append([]byte(nil), good...)
	badCRC[len(badCRC)-6] ^= 0xff
	badDeflate := append([]byte(nil), good[:10]...)
	badDeflate = append(badDeflate, bytes.Repeat([]byte{0xff}, 16)...)
	cases := map[string][]byte{
		"header": []byte("not gzip at all"), "checksum": badCRC, "deflate": badDeflate,
		"footer cut, length right": good[:len(good)-4], "whole": good,
	}
	for name, body := range cases {
		for _, path := range []string{pathManifest, pathBinary} {
			t.Run(name+path, func(t *testing.T) {
				r := newReleaseServer(t, "1.2.0", plain)
				var asked string
				c := withChaos(r, map[string][]fault{path: times(9, gzipFault(body, &asked))})
				a, exe, waits := retryApp(t, r)
				rc := a.runArgs("update")
				if rc == 0 || c.count(path) != 1 || len(*waits) != 0 || strings.Contains(a.errText(), "usually works") {
					t.Fatalf("rc=%d requests=%d waits=%v stderr=%s", rc, c.count(path), *waits, a.errText())
				}
				if asked != "identity" {
					t.Errorf("Accept-Encoding = %q, want identity", asked)
				}
				if readFile(t, exe) != "old binary" || len(updateTemps(exe)) != 0 {
					t.Error("the binary changed or a temporary file was left")
				}
			})
		}
	}
}

// A body that stops short of its Content-Length is the network's, whatever Content-Encoding the
// server declared.
func TestUpdateRetriesABodyCutInTransitThatClaimedToBeCompressed(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", bytes.Repeat([]byte("0123456789"), 100))
	cut := func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", fmt.Sprint(len(r.binary)))
		_, _ = w.Write(r.binary[:len(r.binary)-4])
		w.(http.Flusher).Flush()
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
	}
	c := withChaos(r, map[string][]fault{pathBinary: times(2, cut)})
	a, exe, _ := retryApp(t, r)
	if rc := a.runArgs("update"); rc != 0 || readFile(t, exe) != string(r.binary) || c.count(pathBinary) != 3 {
		t.Fatalf("rc=%d requests=%d stderr=%s", rc, c.count(pathBinary), a.errText())
	}
}

// 5xx means 500 to 599: a status outside that range is not the server's way of saying "later".
func TestUpdateRetriesOnlyStatusesInTheServerErrorRange(t *testing.T) {
	for code, want := range map[int]int{599: 4, 600: 1, 999: 1} {
		r := newReleaseServer(t, "1.2.0", []byte("new binary"))
		c := withChaos(r, map[string][]fault{pathManifest: times(9, func(w http.ResponseWriter, req *http.Request) {
			w.WriteHeader(code)
		})})
		a, _, _ := retryApp(t, r)
		if rc := a.runArgs("update"); rc != exitNetwork || c.count(pathManifest) != want {
			t.Errorf("status %d: rc=%d requests=%d, want %d", code, rc, c.count(pathManifest), want)
		}
	}
}

// h2ReleaseServer is releaseServer behind a TLS server that speaks HTTP/2.
func h2ReleaseServer(t *testing.T, version string, binary []byte) *releaseServer {
	t.Helper()
	r := newReleaseServer(t, version, binary)
	h2 := httptest.NewUnstartedServer(r.srv.Config.Handler)
	h2.EnableHTTP2 = true
	h2.StartTLS()
	t.Cleanup(h2.Close)
	r.srv.Close()
	r.srv = h2
	return r
}

// abortAfterHalf sends half the promised body, then ends the handler abnormally: over HTTP/2 that
// is a RST_STREAM with INTERNAL_ERROR in the middle of the body.
func abortAfterHalf(body []byte) fault {
	return func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body[:len(body)/2])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
}

func TestUpdateRetriesAnHTTP2StreamTheServerCutInTheBody(t *testing.T) {
	for _, path := range []string{pathManifest, pathSig, pathBinary} {
		t.Run(path, func(t *testing.T) {
			r := h2ReleaseServer(t, "1.2.0", []byte("new binary"))
			body := map[string][]byte{pathManifest: r.manifestBytes(), pathSig: make([]byte, 88), pathBinary: r.binary}[path]
			c := withChaos(r, map[string][]fault{path: times(2, abortAfterHalf(body))})
			a, exe, _ := retryApp(t, r)
			if rc := a.runArgs("update"); rc != 0 || readFile(t, exe) != "new binary" || c.count(path) != 3 {
				t.Fatalf("rc=%d requests=%d stderr=%s", rc, c.count(path), a.errText())
			}
			if !strings.Contains(a.errText(), "the release host closed the connection; trying again") {
				t.Errorf("stderr = %q", a.errText())
			}
		})
	}
}

func TestUpdateGivesUpOnAnHTTP2StreamThatKeepsBeingCut(t *testing.T) {
	r := h2ReleaseServer(t, "1.2.0", []byte("new binary"))
	c := withChaos(r, map[string][]fault{pathBinary: times(4, abortAfterHalf(r.binary))})
	a, exe, _ := retryApp(t, r)
	if rc := a.runArgs("update"); rc != exitNetwork || c.count(pathBinary) != 4 || readFile(t, exe) != "old binary" {
		t.Fatalf("rc=%d requests=%d stderr=%s", rc, c.count(pathBinary), a.errText())
	}
	msg := finalError(a.errText())
	first, rest, _ := strings.Cut(msg, "\n")
	if !strings.Contains(first, "the release host closed the connection (4 attempts)") || !strings.HasPrefix(rest, "  details: stream error: stream ID") ||
		!strings.Contains(rest, "INTERNAL_ERROR") {
		t.Errorf("message = %q", msg)
	}
	if len(updateTemps(exe)) != 0 {
		t.Error("a temporary file was left")
	}
}

// Which HTTP/2 failures are the server dropping a stream, and which are a broken answer.
func TestHTTP2ResetRecognition(t *testing.T) {
	for text, want := range map[string]bool{
		"stream error: stream ID 1; INTERNAL_ERROR; received from peer":                                                   true,
		"stream error: stream ID 3; CANCEL; received from peer":                                                           true,
		"stream error: stream ID 5; REFUSED_STREAM; received from peer":                                                   true,
		"connection error: INTERNAL_ERROR":                                                                                true,
		"http2: server sent GOAWAY and closed the connection; LastStreamID=7, ErrCode=NO_ERROR, debug=\"\"":               true,
		"http2: server sent GOAWAY and closed the connection; LastStreamID=7, ErrCode=INTERNAL_ERROR, debug=\"x\\x01 y\"": true,
		"http2: client connection lost":                                                                                   true,
		"stream error: stream ID 1; PROTOCOL_ERROR; received from peer":                                                   false,
		"stream error: stream ID 1; INTERNAL_ERROR":                                                                       false, // not sent by the peer
		"connection error: PROTOCOL_ERROR":                                                                                false,
		"http2: server sent GOAWAY and closed the connection; LastStreamID=7, ErrCode=PROTOCOL_ERROR, debug=\"\"":         false,
		"http2: response header list larger than advertised limit":                                                        false,
		"http2: invalid header field name":                                                                                false,
	} {
		if got := isHTTP2Reset(errors.New(text)); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

// What the peer wrote into a GOAWAY is its own text: the details line keeps the code and drops it.
func TestPlainCauseDropsWhatThePeerWrote(t *testing.T) {
	err := errors.New("http2: server sent GOAWAY and closed the connection; LastStreamID=7, ErrCode=NO_ERROR, debug=\"\\x1b[31mgo to 10.9.8.7:443\"")
	got := plainCause(err)
	if got != "http2: server sent GOAWAY and closed the connection; LastStreamID=7, ErrCode=NO_ERROR" {
		t.Errorf("got %q", got)
	}
	if got := plainCause(errors.New("odd\x1b[31m text\nnext line")); strings.ContainsAny(got, "\x1b\n") {
		t.Errorf("control characters survive: %q", got)
	}
}

// A GOAWAY that is not retried is still the peer's text: the code stays, its debug text goes, and
// a "Location header" inside it does not make the error look like a redirect.
func TestUpdateFinalErrorsDropWhatThePeerWrote(t *testing.T) {
	for _, text := range []string{
		"http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=PROTOCOL_ERROR, debug=\"diagnostic marker\"",
		"http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=PROTOCOL_ERROR, debug=\"failed to parse Location header\\x1b[31m\"",
	} {
		ctx := context.Background()
		if isHTTP2Reset(errors.New(text)) {
			t.Fatalf("%q was taken for a reset", text)
		}
		err := classifyTransport(ctx, errors.New(text))
		var nf *netFailure
		if errors.As(err, &nf) {
			t.Fatalf("%q was retried", text)
		}
		want := "http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=PROTOCOL_ERROR"
		if err.Error() != want {
			t.Errorf("final text = %q, want %q", err.Error(), want)
		}
	}
}

// rawChunked answers by hand, so that the framing can be wrong in ways net/http's server would
// never produce: head is written after the status line, then the raw chunked bytes, then the
// connection is dropped.
func rawChunked(raw string) fault {
	return func(w http.ResponseWriter, req *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n" + raw))
		conn.Close()
	}
}

// A chunked body whose last chunk arrived but not the closing blank line was cut by the
// connection: net/http reports that without a type, and the update asks again.
func TestUpdateRetriesAChunkedBodyCutBeforeItsFinalBlankLine(t *testing.T) {
	body := "new binary"
	whole := fmt.Sprintf("%x\r\n%s\r\n", len(body), body)
	for _, path := range []string{pathManifest, pathBinary} {
		t.Run(path, func(t *testing.T) {
			r := newReleaseServer(t, "1.2.0", []byte(body))
			served := whole + "0\r\n" // the final "\r\n" never comes
			if path == pathManifest {
				m := string(r.manifestBytes())
				served = fmt.Sprintf("%x\r\n%s\r\n0\r\n", len(m), m)
			}
			c := withChaos(r, map[string][]fault{path: times(1, rawChunked(served))})
			a, exe, _ := retryApp(t, r)
			if rc := a.runArgs("update"); rc != 0 || readFile(t, exe) != body || c.count(path) != 2 {
				t.Fatalf("rc=%d requests=%d stderr=%s", rc, c.count(path), a.errText())
			}
			if !strings.Contains(a.errText(), "the release host closed the connection; trying again") {
				t.Errorf("stderr = %q", a.errText())
			}
		})
	}
}

// The other ways a chunked body can be wrong are about the bytes and are final.
func TestUpdateDoesNotRetryAMalformedChunkedBody(t *testing.T) {
	for name, raw := range map[string]string{
		"bad chunk size":    "zz\r\nnew binary\r\n0\r\n\r\n",
		"missing chunk end": "a\r\nnew binaryXX0\r\n\r\n",
		"trailer too long":  "a\r\nnew binary\r\n0\r\nX-Pad: " + strings.Repeat("a", 1<<16) + "\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := newReleaseServer(t, "1.2.0", []byte("new binary"))
			c := withChaos(r, map[string][]fault{pathBinary: times(9, rawChunked(raw))})
			a, exe, waits := retryApp(t, r)
			if rc := a.runArgs("update"); rc == 0 || c.count(pathBinary) != 1 || len(*waits) != 0 || strings.Contains(a.errText(), "usually works") {
				t.Fatalf("rc=%d requests=%d waits=%v stderr=%s", rc, c.count(pathBinary), *waits, a.errText())
			}
			if readFile(t, exe) != "old binary" || len(updateTemps(exe)) != 0 {
				t.Error("the binary changed or a temporary file was left")
			}
		})
	}
}
