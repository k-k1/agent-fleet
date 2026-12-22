package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Exit codes. ssh shows a ProxyCommand's stderr and says the connection closed; the code is for
// scripts and for telling the causes apart in a log.
const (
	exitOK       = 0
	exitFailed   = 1 // anything not listed below
	exitUsage    = 2
	exitNotReady = 3 // not signed in, nothing pinned, or the key cannot be trusted
	exitRefused  = 4 // the server answered and said no
	exitTooOld   = 5 // the helper is older than the server accepts
	exitNetwork  = 6 // the server could not be reached
)

// exitError carries the code a command wants to end with and the one line to print.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func failf(code int, format string, args ...any) error {
	return &exitError{code: code, msg: fmt.Sprintf(format, args...)}
}

// app is everything a command needs from its surroundings, so tests can replace each piece.
type app struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	store          *store
	client         *http.Client // never follows a redirect: a signature must stay on the origin
	tlsConfig      *tls.Config
	now            func() time.Time
	goos, goarch   string
	version        string
	exe            string // absolute path of this binary
	openBrowser    func(url string) error
	getenv         func(string) string // nil = os.Getenv; tests set the environment the helper sees
	hostname       func() string
	interactive    bool
	loginTimeout   time.Duration
	args           []string                                         // the command line of this run, for the commands suggested
	lookPath       func(name string) (string, error)                // nil = exec.LookPath
	hostKeyWait    time.Duration                                    // budget for host_key_unverified; zero = default
	sleep          func(ctx context.Context, d time.Duration) error // replaces the real wait in tests
	sshConfigPath  func() (string, error)

	// update channel (see update.go)
	releaseKey   string
	updateURL    string
	builtURL     string // the channel address compiled in, before AF_SSH_HELPER_UPDATE_URL
	updateClient *http.Client

	// afterFetch runs between fetching a new device's host key and writing the pin; tests use it to
	// change the store at that point.
	afterFetch func()
	// afterSelect runs between choosing a device and reading the store under the locks for the
	// first time; tests use it to change the store there.
	afterSelect func()
	// beforeConfigWrite runs under the locks, after config's final check and before it replaces the
	// ssh config; tests use it to try to change the store there.
	beforeConfigWrite func()

	// state of one run
	startInfo os.FileInfo // this program's file as it was when the process began

	clockOffset time.Duration // server time minus ours, once a refusal has told us
	latest      string        // X-AF-SSH-Helper-Latest from the last answer
}

func newApp(stdin io.Reader, stdout, stderr io.Writer) (*app, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("cannot find the per-user configuration directory: %w", err)
	}
	exe, _ := os.Executable()
	if exe != "" {
		if abs, err := absResolved(exe); err == nil {
			exe = abs
		}
	}
	interactive := false
	if f, ok := stdin.(*os.File); ok {
		if fi, err := f.Stat(); err == nil {
			interactive = fi.Mode()&os.ModeCharDevice != 0
		}
	}
	var startInfo os.FileInfo
	if exe != "" {
		startInfo, _ = os.Stat(exe)
	}
	a := &app{
		startInfo: startInfo,
		stdin:     stdin, stdout: stdout, stderr: stderr,
		store:  &store{root: dirJoin(dir, "af-ssh-helper")},
		client: newHTTPClient(nil), now: time.Now,
		goos: runtime.GOOS, goarch: runtime.GOARCH, version: version,
		exe: exe, openBrowser: openBrowser, hostname: osHostname, interactive: interactive,
		loginTimeout: 5 * time.Minute, sshConfigPath: defaultSSHConfigPath,
		releaseKey: releaseKey, updateURL: updateURL, builtURL: updateURL,
	}
	if u := os.Getenv("AF_SSH_HELPER_UPDATE_URL"); u != "" {
		a.updateURL = u
	}
	a.store.warn = func(m string) { fmt.Fprintln(a.stderr, "af-ssh-helper: "+m) }
	return a, nil
}

// requestTimeout bounds every call to the Control Plane that is not the relay itself.
const requestTimeout = 30 * time.Second

// newHTTPClient never follows a redirect: the request carries a signature or a code that belongs
// to one origin.
func newHTTPClient(cfg *tls.Config) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = cfg
	return &http.Client{
		Timeout:   requestTimeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// helperHeader is sent on every request to the Control Plane.
func (a *app) helperHeader() string {
	return "af-ssh-helper/" + a.version + " (" + a.goos + "/" + a.goarch + ")"
}

// apiResult is one answer of the Control Plane.
type apiResult struct {
	status int
	body   []byte
	header http.Header
}

// wireError is the JSON the Control Plane answers a refusal with.
type wireError struct {
	Error  string `json:"error"`
	Min    string `json:"min"`
	Latest string `json:"latest"`
}

func (r *apiResult) code() string {
	var w wireError
	if json.Unmarshal(r.body, &w) == nil {
		return w.Error
	}
	return ""
}

// netError marks a failure to get any answer, which is not the same as a refusal.
type netError struct{ err error }

func (e *netError) Error() string { return e.err.Error() }
func (e *netError) Unwrap() error { return e.err }

// tooOldError is the server's 426 helper_too_old.
type tooOldError struct{ min, latest, have, update string } // update is the command that fixes it

func (e *tooOldError) Error() string {
	l := &layout{}
	l.line(fmt.Sprintf("this helper (%s) is older than the server accepts (minimum %s, latest %s).",
		safeVersion(e.have), safeVersion(e.min), safeVersion(e.latest)))
	return l.gap().say("Update it:").alone(e.update).String()
}

func safeVersion(s string) string {
	if s == "" {
		return "?"
	}
	return strings.Map(func(r rune) rune {
		if r > 0x20 && r < 0x7f {
			return r
		}
		return '?'
	}, truncate(s, 40))
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// observe records what a response says about the newest helper and turns a 426 into an error.
func (a *app) observe(status int, h http.Header, body []byte) error {
	if v := h.Get("X-AF-SSH-Helper-Latest"); v != "" {
		a.latest = v
	}
	if status == http.StatusUpgradeRequired {
		var w wireError
		if json.Unmarshal(body, &w) == nil && w.Error == "helper_too_old" {
			return &tooOldError{min: w.Min, latest: w.Latest, have: a.version, update: a.command("update")}
		}
	}
	return nil
}

// notice prints the "a newer helper exists" hint when the server advertised one.
func (a *app) notice() {
	if a.latest != "" && newerThan(a.latest, a.version) {
		a.newerHelper(safeVersion(a.latest)).show(a.stderr)
	}
}

func (a *app) newerHelper(latest string) *layout {
	l := &layout{}
	return l.say("af-ssh-helper %s is available (this is %s). To update:", latest, a.version).alone(a.command("update"))
}

// clockFix reads the server's time from a refusal and returns the correction when ours is off
// enough to matter.
func (a *app) clockFix(status int, h http.Header) (time.Duration, bool) {
	if status != http.StatusUnauthorized {
		return 0, false
	}
	secs, err := strconv.ParseInt(h.Get("X-AF-Server-Time"), 10, 64)
	if err != nil {
		return 0, false
	}
	off := time.Unix(secs, 0).Sub(a.now())
	if off > -2*time.Second && off < 2*time.Second {
		return 0, false
	}
	return off, true
}

// signedCall sends one signed request to the Control Plane (logout, hostkey). A refusal that
// carries the server's time and shows our clock is off is retried once with a corrected expiry
// and a fresh nonce.
func (a *app) signedCall(ctx context.Context, d device, key ed25519.PrivateKey, purpose, method, path string) (*apiResult, error) {
	if err := checkOrigin(d.Origin); err != nil {
		return nil, fmt.Errorf("refusing to send a signed request: %w", err)
	}
	for attempt := 0; ; attempt++ {
		h, err := signHeaders(key, purpose, d.Origin, method, path, d.DeviceID, a.now(), a.clockOffset)
		if err != nil {
			return nil, err
		}
		res, err := a.send(ctx, method, d.Origin+path, h, nil)
		if err != nil {
			return nil, err
		}
		if off, ok := a.clockFix(res.status, res.header); ok && attempt == 0 {
			a.clockOffset = off
			continue
		}
		return res, nil
	}
}

// send performs one request with the helper header and reads a bounded answer. The target must
// be an origin that passed checkOrigin.
func (a *app) send(ctx context.Context, method, target string, extra http.Header, body []byte) (*apiResult, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, err
	}
	for k, v := range extra {
		req.Header[k] = v
	}
	req.Header.Set("X-AF-SSH-Helper", a.helperHeader())
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, &netError{err: stripURL(err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, &netError{err: err}
	}
	if err := a.observe(resp.StatusCode, resp.Header, data); err != nil {
		return nil, err
	}
	return &apiResult{status: resp.StatusCode, body: data, header: resp.Header}, nil
}

// stripURL drops the request URL from a transport error: it can carry a query with the sign-in
// state, and the message adds nothing the member needs.
func stripURL(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) {
		if inner := ue.Unwrap(); inner != nil {
			return inner
		}
	}
	return err
}

// printable makes a server's text safe to show on a terminal: control characters, C1 ones and
// escape sequences included, become '?'.
func printable(b []byte) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return '?'
		}
		return r
	}, string(b))
}

// pickOrigin resolves the origin argument of a command: the one typed, or the only signed-in one.
func (a *app) pickOrigin(arg string) (string, error) {
	if arg != "" {
		o, err := normalizeOrigin(arg)
		if err != nil {
			return "", failf(exitUsage, "%v", err)
		}
		return o, nil
	}
	list, err := a.store.origins()
	if err != nil {
		return "", err
	}
	switch len(list) {
	case 0:
		return "", a.notSignedIn("", "")
	case 1:
		return list[0], nil
	}
	l := (&layout{}).line("signed in to several Agent Fleet addresses; name one.")
	for _, o := range list {
		l.alone(a.command(a.naming(o)...))
	}
	return "", &exitError{code: exitUsage, msg: l.String()}
}

// naming is this run's command line with sel as the words that name the device, in place of the
// address and selectors that were typed. The other options are kept.
func (a *app) naming(sel ...string) []string {
	if len(a.args) == 0 {
		return sel
	}
	out := append([]string{a.args[0]}, sel...)
	for i := 1; i < len(a.args); i++ {
		arg := a.args[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		name, _, hasVal := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		takesValue := !hasVal && i+1 < len(a.args) && (name == "tenant" || name == "fingerprint" || name == "name" || name == "replace")
		if name != "tenant" && name != "fingerprint" {
			out = append(out, arg)
			if takesValue {
				out = append(out, a.args[i+1])
			}
		}
		if takesValue {
			i++
		}
	}
	return out
}

// notSignedIn is the error for "there is no device": for the address when one was named, and for
// the tenant when one was.
func (a *app) notSignedIn(origin, tenant string) error {
	if origin == "" {
		return a.failThen(exitNotReady, "not signed in.", "Sign in with the address of your Agent Fleet:", "login", "<https://your-agent-fleet>")
	}
	reason, args := "not signed in to "+origin+".", []string{"login", origin}
	if tenant != "" {
		reason = "not signed in to " + origin + " as tenant " + tenant + "."
		args = append(args, "--tenant", tenant)
	}
	return a.failThen(exitNotReady, reason, "Sign in:", args...)
}

// usageError shows how a command is written.
func (a *app) usageError(synopsis string) error {
	word, ok := a.programWord()
	if ok {
		word += " " + synopsis
	}
	l := (&layout{}).line("usage:").alone(word)
	return &exitError{code: exitUsage, msg: l.String()}
}

// signedIn loads the device and its key for an origin.
func (a *app) signedIn(origin string) (device, ed25519.PrivateKey, error) {
	d, err := a.store.loadDevice(origin)
	if errors.Is(err, errNotSignedIn) {
		return device{}, nil, a.notSignedIn(origin, "")
	}
	if err != nil {
		return device{}, nil, failf(exitNotReady, "%v", err)
	}
	key, err := a.store.loadKey(d)
	if err != nil {
		return device{}, nil, failf(exitNotReady, "refusing to use the device key: %v", err)
	}
	return d, key, nil
}

// knownCodes are the wire codes of ADR 0152 that are safe to show. Anything else the server (or a
// proxy that reflects the request) sends is dropped: only the status is shown.
var knownCodes = map[string]bool{
	"invalid_request": true, "forbidden": true, "rate_limited": true, "unavailable": true,
	"too_many_streams": true, "workspace_not_running": true, "workspace_unavailable": true,
	"workspace_never_started": true, "host_key_changed": true, "helper_too_old": true,
	"invalid_code": true, "host_key_unverified": true,
}

// explainRefusal turns a non-success answer into the message a member can act on. It prints the
// HTTP status and a known wire code, never the body.
func explainRefusal(what string, r *apiResult) error {
	switch r.status {
	case http.StatusUnauthorized:
		return failf(exitRefused, "%s: the server does not accept this device (revoked, expired, or the clock is far off).", what)
	case http.StatusForbidden:
		return failf(exitRefused, "%s: not allowed (Workspace SSH is off for your tenant, or your network or sign-in provider is not permitted)", what)
	case http.StatusNotFound:
		return failf(exitRefused, "%s: this Agent Fleet does not serve Workspace SSH", what)
	case http.StatusTooManyRequests:
		return failf(exitRefused, "%s: too many requests; wait a moment and try again", what)
	}
	if c := r.code(); knownCodes[c] {
		return failf(exitRefused, "%s: the server answered %d %s", what, r.status, c)
	}
	return failf(exitRefused, "%s: the server answered %d", what, r.status)
}

// deviceRefusal is explainRefusal for a request a stored device signed, with what to do when the
// server no longer accepts it.
func (a *app) deviceRefusal(what string, r *apiResult, d device) error {
	err := explainRefusal(what, r)
	if r.status != http.StatusUnauthorized {
		return err
	}
	return a.signInAgain(exitCodeOf(err), err.Error(), "If this computer's clock is right:", d, "--local")
}

// signInAgain is an error that removing the device and signing in again fixes.
func (a *app) signInAgain(code int, reason, lead string, d device, logoutFlags ...string) error {
	logout := append([]string{"logout"}, logoutFlags...)
	logout = append(logout, deviceArgs("", d)[1:]...)
	l := (&layout{}).line(reason).gap()
	if lead != "" {
		l.say("%s", lead).gap()
	}
	l.say("1. Remove this device's key from this computer:").alone(a.command(logout...))
	l.say("2. Sign in again:").alone(a.command(deviceArgs("login", d)...))
	return &exitError{code: code, msg: l.String()}
}
