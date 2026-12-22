package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeServer implements the Control Plane's side of ADR 0152 for the helper's routes. It verifies
// signatures with its own copy of the wire format, written out literally: a helper that changes a
// purpose string or a field order fails here instead of agreeing with itself.
type fakeServer struct {
	deviceName string // the name the exchange answers with; empty = "test-box"
	t          *testing.T
	srv        *httptest.Server
	origin     string

	mu         sync.Mutex
	skew       time.Duration // server clock minus real time
	devices    map[string]ed25519.PublicKey
	revoked    map[string]bool
	codes      map[string]ed25519.PublicKey
	nonces     map[string]bool
	reqs       []seenRequest
	tooOld     bool
	latest     string
	hostSt     string     // "trusted", "held", "never"
	hostLabel  *[2]string // when set, the membership and tenant every host-key answer names, whatever the device
	hostKey    string
	stream     func(*websocket.Conn)
	logoutSt   int    // 0 = normal, else forced status
	onLogout   func() // runs while a logout request is being served
	logoutBody string // when set, logout answers 200 with this body instead
	streamSt   int    // 0 = normal, else a forced refusal status with code streamCode
	streamCode string

	unverified int                   // GET /ssh/hostkey answers 503 host_key_unverified this many times first; -1 = always
	retryAfter string                // the Retry-After it sends with that answer; "" = "5"
	hostFail   int                   // when set, GET /ssh/hostkey answers this status with "unavailable"
	hostHook   func(r *http.Request) // runs on each verified GET /ssh/hostkey, before it answers

	// Tenants (ADR 0152 addendum 2026-12-22). With labelled set the server names the tenant of a
	// device in the exchange answer and in the host-key answers, and honours tenant_slug on the
	// login page; otherwise it is an older server that does none of that.
	labelled      bool
	tenants       map[string]string // slug -> membership id
	defaultTenant string            // what the browser picks when the page names no tenant
	codeTenant    map[string]string // code -> slug
	devTenant     map[string]string // device id -> slug
	tenantKeys    map[string]string // slug -> that Workspace's host key (default hostKey)
	pages         []url.Values      // the query of every login page the "browser" opened
	streamed      []string          // the device of every stream request that was accepted
}

// withTenants turns on the labelled server with the given slug -> membership id pairs; the first
// slug is what a page without tenant_slug gets.
func (f *fakeServer) withTenants(slugs ...string) *fakeServer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labelled = true
	f.tenants = map[string]string{}
	f.tenantKeys = map[string]string{}
	for i, s := range slugs {
		f.tenants[s] = "mem_" + s + "_" + randHex(4)
		if i == 0 {
			f.defaultTenant = s
		}
	}
	return f
}

// deviceOf says which tenant a device belongs to.
func (f *fakeServer) deviceOf(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.devTenant[id]
}

// srvFail makes every GET /ssh/hostkey answer with status and the code "unavailable".
func (f *fakeServer) srvFail(status int) {
	f.mu.Lock()
	f.hostFail = status
	f.mu.Unlock()
}

type seenRequest struct {
	method, path, helper, nonce string
	expires                     int64
}

var (
	fakeNonceRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{22,64}$`)
	fakeHelperRE = regexp.MustCompile(`^af-ssh-helper/\S+ \([a-z0-9]+/[a-z0-9]+\)$`)
)

func newFake(t *testing.T, useTLS bool) *fakeServer {
	t.Helper()
	f := &fakeServer{t: t, devices: map[string]ed25519.PublicKey{}, revoked: map[string]bool{}, codes: map[string]ed25519.PublicKey{},
		nonces: map[string]bool{}, hostSt: "trusted", hostKey: testHostKey(t),
		codeTenant: map[string]string{}, devTenant: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/ssh/login/exchange", f.exchange)
	mux.HandleFunc("/ssh/stream", f.streamRoute)
	mux.HandleFunc("/ssh/logout", f.logout)
	mux.HandleFunc("/ssh/hostkey", f.hostkey)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, seenRequest{method: r.Method, path: r.URL.Path, helper: r.Header.Get("X-AF-SSH-Helper"),
			nonce: r.Header.Get("X-AF-SSH-Nonce")})
		tooOld, latest := f.tooOld, f.latest
		f.mu.Unlock()
		if latest != "" {
			w.Header().Set("X-AF-SSH-Helper-Latest", latest)
		}
		if !fakeHelperRE.MatchString(r.Header.Get("X-AF-SSH-Helper")) {
			t.Errorf("request to %s without a well-formed X-AF-SSH-Helper header: %q", r.URL.Path, r.Header.Get("X-AF-SSH-Helper"))
		}
		if tooOld {
			w.Header().Set("X-AF-Server-Time", strconv.FormatInt(f.serverNow().Unix(), 10))
			writeJSON(w, http.StatusUpgradeRequired, map[string]string{"error": "helper_too_old", "min": "9.0.0", "latest": "9.1.0"})
			return
		}
		mux.ServeHTTP(w, r)
	})
	if useTLS {
		f.srv = httptest.NewTLSServer(h)
	} else {
		f.srv = httptest.NewServer(h)
	}
	t.Cleanup(f.srv.Close)
	f.origin = strings.Replace(f.srv.URL, "localhost", "127.0.0.1", 1)
	return f
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeServer) serverNow() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return time.Now().Add(f.skew)
}

func (f *fakeServer) setSkew(d time.Duration) { f.mu.Lock(); f.skew = d; f.mu.Unlock() }

func (f *fakeServer) requests(path string) []seenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []seenRequest
	for _, r := range f.reqs {
		if path == "" || r.path == path {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeServer) isRevoked(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.revoked[id]
}

// tlsConfig trusts this server's certificate.
func (f *fakeServer) tlsConfig() *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	return &tls.Config{RootCAs: pool}
}

// signedMessage is the wire format of ADR 0152, written out again on purpose.
func signedMessage(purpose, origin, method, path, device, nonce string, expires int64) []byte {
	return []byte(purpose + "\n" + origin + "\n" + method + " " + path + "\n" + device + "\n" + nonce + "\n" + strconv.FormatInt(expires, 10))
}

// verify checks a per-request signature the way the Control Plane does. It writes the refusal
// itself and returns the device id on success.
func (f *fakeServer) verify(w http.ResponseWriter, r *http.Request, purpose, method, path string) (string, bool) {
	refuse := func(status int, code string) (string, bool) {
		w.Header().Set("X-AF-Server-Time", strconv.FormatInt(f.serverNow().Unix(), 10))
		writeJSON(w, status, map[string]string{"error": code})
		return "", false
	}
	if r.Method != method {
		return refuse(http.StatusMethodNotAllowed, "method")
	}
	dev, nonce := r.Header.Get("X-AF-SSH-Device"), r.Header.Get("X-AF-SSH-Nonce")
	exp, err := strconv.ParseInt(r.Header.Get("X-AF-SSH-Expires"), 10, 64)
	sig, serr := base64.StdEncoding.DecodeString(r.Header.Get("X-AF-SSH-Signature"))
	if dev == "" || !fakeNonceRE.MatchString(nonce) || err != nil || serr != nil || len(sig) != ed25519.SignatureSize {
		return refuse(http.StatusUnauthorized, "invalid_request")
	}
	now := f.serverNow().Unix()
	if exp <= now || exp > now+60 {
		return refuse(http.StatusUnauthorized, "invalid_request")
	}
	f.mu.Lock()
	pub, known := f.devices[dev]
	f.mu.Unlock()
	if !known || !ed25519.Verify(pub, signedMessage(purpose, f.origin, method, path, dev, nonce, exp), sig) {
		return refuse(http.StatusUnauthorized, "invalid_request")
	}
	f.mu.Lock()
	replay := f.nonces[dev+"/"+nonce]
	f.nonces[dev+"/"+nonce] = true
	f.reqs[len(f.reqs)-1].expires = exp
	f.mu.Unlock()
	if replay {
		return refuse(http.StatusUnauthorized, "invalid_request")
	}
	return dev, true
}

// approve plays the member pressing Allow: it vets the page's query like the real page does,
// registers the key under a fresh code and returns the callback URL the browser is sent to.
func (f *fakeServer) approve(t *testing.T, page string) (callback, state, code string) {
	t.Helper()
	u, err := url.Parse(page)
	if err != nil || u.Path != "/ssh/login" {
		t.Fatalf("login page %q", page)
	}
	q := u.Query()
	pub, ok := parseTestPubkey(q.Get("pubkey"))
	if !ok {
		t.Fatalf("pubkey %q is not an ed25519 line", q.Get("pubkey"))
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`).MatchString(q.Get("state")) {
		t.Fatalf("state %q", q.Get("state"))
	}
	if !regexp.MustCompile(`^http://127\.0\.0\.1:[1-9][0-9]{3,4}/callback$`).MatchString(q.Get("callback")) {
		t.Fatalf("callback %q", q.Get("callback"))
	}
	if q.Get("name") == "" || q.Get("os") == "" || q.Get("version") == "" {
		t.Fatalf("name/os/version missing in %v", q)
	}
	code = "afssh_code_" + randHex(16)
	f.mu.Lock()
	f.codes[code] = pub
	f.pages = append(f.pages, q)
	if f.labelled {
		slug := q.Get("tenant_slug")
		if slug == "" {
			slug = f.defaultTenant
		}
		if _, ok := f.tenants[slug]; !ok {
			f.mu.Unlock()
			t.Fatalf("the page asks for tenant %q, which the fake server does not have", slug)
		}
		f.codeTenant[code] = slug
	}
	f.mu.Unlock()
	return q.Get("callback"), q.Get("state"), code
}

func (f *fakeServer) exchange(w http.ResponseWriter, r *http.Request) {
	var req struct{ Code, PublicKey, Signature string }
	body, _ := io.ReadAll(r.Body)
	dec := json.NewDecoder(bytes.NewReader(body))
	var raw map[string]string
	if err := dec.Decode(&raw); err != nil || len(raw) != 3 {
		writeJSON(w, 400, map[string]string{"error": "invalid_request"})
		return
	}
	req.Code, req.PublicKey, req.Signature = raw["code"], raw["public_key"], raw["signature"]
	pub, ok := parseTestPubkey(req.PublicKey)
	sig, err := base64.StdEncoding.DecodeString(req.Signature)
	if !ok || err != nil || !ed25519.Verify(pub, []byte("af-ssh-signin/v1\n"+req.Code+"\n"+f.origin), sig) {
		writeJSON(w, 400, map[string]string{"error": "invalid_request"})
		return
	}
	f.mu.Lock()
	approved, found := f.codes[req.Code]
	delete(f.codes, req.Code)
	if !found || !bytes.Equal(approved, pub) {
		f.mu.Unlock()
		writeJSON(w, 400, map[string]string{"error": "invalid_code"})
		return
	}
	id := "dev_" + randHex(8)
	f.devices[id] = pub
	slug := f.codeTenant[req.Code]
	if f.labelled {
		f.devTenant[id] = slug
	}
	membership := f.tenants[slug]
	labelled := f.labelled
	f.mu.Unlock()
	blob := sshKeyBlobTest(pub)
	name := "test-box"
	if f.deviceName != "" {
		name = f.deviceName
	}
	ans := map[string]string{"device_id": id, "name": name, "fingerprint": fingerprintOf(blob)}
	if labelled {
		ans["membership_id"], ans["tenant"] = membership, slug
	}
	writeJSON(w, 200, ans)
}

func (f *fakeServer) logout(w http.ResponseWriter, r *http.Request) {
	dev, ok := f.verify(w, r, "af-ssh-logout/v1", http.MethodPost, "/ssh/logout")
	if !ok {
		return
	}
	if f.onLogout != nil {
		f.onLogout()
	}
	f.mu.Lock()
	forced, body := f.logoutSt, f.logoutBody
	if forced == 0 && body == "" {
		f.revoked[dev] = true
	}
	f.mu.Unlock()
	if body != "" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
		return
	}
	if forced != 0 {
		writeJSON(w, forced, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(w, 200, map[string]bool{"revoked": true})
}

func (f *fakeServer) hostkey(w http.ResponseWriter, r *http.Request) {
	dev, ok := f.verify(w, r, "af-ssh-trust/v1", http.MethodGet, "/ssh/hostkey")
	if !ok {
		return
	}
	f.mu.Lock()
	st, key := f.hostSt, f.hostKey
	var lab map[string]string
	if f.labelled {
		slug := f.devTenant[dev]
		lab = map[string]string{"membership_id": f.tenants[slug], "tenant": slug}
		if k, has := f.tenantKeys[slug]; has {
			key = k
		}
	}
	if f.labelled && f.hostLabel != nil {
		lab = map[string]string{"membership_id": f.hostLabel[0], "tenant": f.hostLabel[1]}
	}
	unverified, ra, fail, hook := f.unverified, f.retryAfter, f.hostFail, f.hostHook
	if f.unverified > 0 {
		f.unverified--
	}
	f.mu.Unlock()
	if hook != nil {
		hook(r)
	}
	if fail != 0 {
		writeJSON(w, fail, map[string]string{"error": "unavailable"})
		return
	}
	if unverified != 0 {
		if ra == "" {
			ra = "5"
		}
		w.Header().Set("Retry-After", ra)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "host_key_unverified"})
		return
	}
	with := func(m map[string]string) map[string]string {
		for k, v := range lab {
			m[k] = v
		}
		return m
	}
	switch st {
	case "trusted":
		writeJSON(w, 200, with(map[string]string{"state": "trusted", "host_key": key}))
	case "held":
		writeJSON(w, 200, with(map[string]string{"state": "held"}))
	default:
		writeJSON(w, 409, with(map[string]string{"error": "workspace_never_started"}))
	}
}

func (f *fakeServer) streamRoute(w http.ResponseWriter, r *http.Request) {
	dev, ok := f.verify(w, r, "af-ssh-connect/v1", http.MethodGet, "/ssh/stream")
	if !ok {
		return
	}
	f.mu.Lock()
	revoked, serve, forced, forcedCode := f.revoked[dev], f.stream, f.streamSt, f.streamCode
	f.streamed = append(f.streamed, dev)
	f.mu.Unlock()
	if forced != 0 {
		w.Header().Set("X-AF-Server-Time", strconv.FormatInt(f.serverNow().Unix(), 10))
		writeJSON(w, forced, map[string]string{"error": forcedCode})
		return
	}
	if revoked {
		w.Header().Set("X-AF-Server-Time", strconv.FormatInt(f.serverNow().Unix(), 10))
		writeJSON(w, 401, map[string]string{"error": "device_revoked"})
		return
	}
	if r.Header.Get("Sec-WebSocket-Extensions") != "" {
		f.t.Errorf("the helper asked for a WebSocket extension (compression): %q", r.Header.Get("Sec-WebSocket-Extensions"))
	}
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	if serve == nil {
		serve = func(c *websocket.Conn) {
			for {
				mt, data, err := c.ReadMessage()
				if err != nil {
					return
				}
				_ = c.WriteMessage(mt, append([]byte("echo:"), data...))
			}
		}
	}
	serve(conn)
}

// --- helpers -------------------------------------------------------------------

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return strings.ToLower(base64.RawURLEncoding.EncodeToString(b))
}

func sshKeyBlobTest(pub ed25519.PublicKey) []byte {
	b := binary.BigEndian.AppendUint32(nil, 11)
	b = append(b, "ssh-ed25519"...)
	b = binary.BigEndian.AppendUint32(b, 32)
	return append(b, pub...)
}

func parseTestPubkey(line string) (ed25519.PublicKey, bool) {
	enc, ok := strings.CutPrefix(line, "ssh-ed25519 ")
	if !ok {
		return nil, false
	}
	blob, err := base64.StdEncoding.Strict().DecodeString(enc)
	if err != nil || len(blob) != 4+11+4+32 {
		return nil, false
	}
	return ed25519.PublicKey(blob[19:]), true
}

// testHostKey makes an ed25519 host key line.
func testHostKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(sshKeyBlobTest(pub))
}

// testApp builds an app over a temporary config directory, talking to a fake server.
func testApp(t *testing.T, f *fakeServer) (*app, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	var out, errOut bytes.Buffer
	exe := filepath.Join(dir, "bin", "af-ssh-helper")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &app{
		stdin: strings.NewReader(""), stdout: &out, stderr: &errOut,
		store: &store{root: filepath.Join(dir, "cfg")}, client: newHTTPClient(nil), now: time.Now,
		goos: "linux", goarch: "amd64", version: "1.0.0", exe: exe,
		hostname: func() string { return "test-box" }, loginTimeout: 10 * time.Second,
		// The member whose PATH finds this program: suggestions use the bare name.
		lookPath: func(string) (string, error) { return exe, nil },
		// A developer running the tests over ssh must not turn on the remote-shell hint.
		getenv:        func(string) string { return "" },
		sshConfigPath: func() (string, error) { return filepath.Join(dir, "home", ".ssh", "config"), nil },
	}
	if f != nil {
		if strings.HasPrefix(f.origin, "https://") {
			a.client = newHTTPClient(f.tlsConfig())
			a.tlsConfig = f.tlsConfig()
		}
		a.openBrowser = func(page string) error { return browserApproves(t, f, page, nil) }
	}
	return a, &out, &errOut
}

// browserApproves plays the browser: it approves the page, then follows the redirect to the
// helper's loopback callback. tweak may change the callback URL first.
func browserApproves(t *testing.T, f *fakeServer, page string, tweak func(cb, state, code string)) error {
	cb, state, code := f.approve(t, page)
	if tweak != nil {
		tweak(cb, state, code)
		return nil
	}
	resp, err := http.Get(cb + "?" + url.Values{"code": {code}, "state": {state}}.Encode())
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (a *app) runArgs(args ...string) int {
	return a.run(context.Background(), args)
}

// signedIn logs in through the fake and returns the origin.
func loginOK(t *testing.T, a *app, f *fakeServer) device {
	t.Helper()
	if rc := a.runArgs("login", f.origin); rc != 0 {
		t.Fatalf("login rc=%d stderr=%s stdout=%s", rc, a.stderr, a.stdout)
	}
	d, err := a.store.loadDevice(f.origin)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// snapshot is every file under dir with its mode and contents, to prove a command wrote nothing.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if fi.IsDir() {
			out[p] = "dir"
			return nil
		}
		b, _ := os.ReadFile(p)
		out[p] = fi.Mode().String() + string(b)
		return nil
	})
	return out
}

func newTestKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv, sshPublicLine(pub)
}

// newRedirector is a server that answers every request with a redirect to target.
func newRedirector(t *testing.T, target string) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target, http.StatusFound)
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// out returns the stdout buffer of a test app.
func (a *app) out() *bytes.Buffer { return a.stdout.(*bytes.Buffer) }

// oneLine undoes the wrapping of prose, for asserting on a sentence.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
