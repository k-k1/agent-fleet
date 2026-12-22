package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// helperReq is a request a device signs for one of the helper's routes.
type helperReq struct {
	signedHeaders
	sign func(origin, device, nonce string, expires int64) []byte
}

func (r *relayEnv) logoutReq() helperReq {
	return helperReq{r.signed(), sshLogoutMessage}
}

func (r *relayEnv) trustReq() helperReq {
	return helperReq{r.signed(), sshTrustMessage}
}

func (q helperReq) header() http.Header {
	h := http.Header{}
	h.Set("X-AF-SSH-Device", q.device)
	h.Set("X-AF-SSH-Nonce", q.nonce)
	h.Set("X-AF-SSH-Expires", strconv.FormatInt(q.expires, 10))
	h.Set("X-AF-SSH-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(q.key, q.sign(q.origin, q.device, q.nonce, q.expires))))
	return h
}

// call sends a request straight to the route table. ip is the address the trusted ingress observed.
func (r *relayEnv) call(method, target string, h http.Header, ip string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, testBase+target, nil)
	for k, v := range h {
		req.Header[k] = v
	}
	if ip != "" {
		req = req.WithContext(context.WithValue(req.Context(), clientIPKey{}, clientIPInfo{IP: netip.MustParseAddr(ip), OK: true}))
	}
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

func (r *relayEnv) logout(h http.Header) *httptest.ResponseRecorder {
	return r.call(http.MethodPost, sshLogoutPath, h, "")
}

func (r *relayEnv) hostKey(h http.Header) *httptest.ResponseRecorder {
	return r.call(http.MethodGet, sshHostKeyPath, h, "")
}

func helperErrCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var b struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	return b.Error
}

func (r *relayEnv) deviceRow(t *testing.T) store.SSHDevice {
	t.Helper()
	d, ok, err := r.mgr.store.GetSSHDevice(context.Background(), r.device)
	if err != nil || !ok {
		t.Fatalf("device: %v %v", ok, err)
	}
	return d
}

func (r *relayEnv) recordHostKey(t *testing.T, key string) {
	t.Helper()
	if _, err := r.mgr.store.RecordSSHHostKey(context.Background(), r.ws.ID, "inc-1", key, r.clock.Unix()); err != nil {
		t.Fatal(err)
	}
}

func (r *relayEnv) nonceRows(t *testing.T, nonce string) int {
	t.Helper()
	var n int
	if err := r.base.DB().QueryRow(`SELECT COUNT(*) FROM ssh_nonce WHERE nonce=?`, nonce).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (r *relayEnv) auditCount(t *testing.T, action string) int {
	t.Helper()
	rows, err := r.mgr.store.ListAuditByTenant(context.Background(), r.tenant.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range rows {
		if a.Action == action {
			n++
		}
	}
	return n
}

// helperStore lets a test fail or watch the writes of the helper's routes.
type helperStore struct {
	store.Store
	failLogout, failRevoke, failRead error
	getDevice                        *atomic.Int32
}

func (s helperStore) LogoutSSHDevice(ctx context.Context, d, n string, e int64, c func() int64) (bool, error) {
	if s.failLogout != nil {
		return false, s.failLogout
	}
	return s.Store.LogoutSSHDevice(ctx, d, n, e, c)
}

func (s helperStore) ReadSSHHostKey(ctx context.Context, d, n string, e int64, c func() int64, check store.SSHRuleCheck) (store.SSHHostKeyRead, error) {
	if s.failRead != nil {
		return store.SSHHostKeyRead{}, s.failRead
	}
	return s.Store.ReadSSHHostKey(ctx, d, n, e, c, check)
}

func (s helperStore) RevokeSSHDeviceOf(ctx context.Context, id, mem, actor, reason string, now int64) (bool, error) {
	if s.failRevoke != nil {
		return false, s.failRevoke
	}
	return s.Store.RevokeSSHDeviceOf(ctx, id, mem, actor, reason, now)
}

func (s helperStore) GetSSHDevice(ctx context.Context, id string) (store.SSHDevice, bool, error) {
	if s.getDevice != nil {
		s.getDevice.Add(1)
	}
	return s.Store.GetSSHDevice(ctx, id)
}

// streamProbe files a stream of the device whose cancel notes what the database said at that moment.
type streamProbe struct {
	mu       sync.Mutex
	closed   bool
	revoked  bool // the device was revoked in the database when the stream was closed
	observed bool
}

func (r *relayEnv) probe(t *testing.T, id string) *streamProbe {
	t.Helper()
	p := &streamProbe{}
	inner := r.mgr.store
	cancel := func(error) {
		d, _, _ := inner.GetSSHDevice(context.Background(), id)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.closed, p.revoked, p.observed = true, d.RevokedAt != 0, true
	}
	if !r.mgr.sshStreams.addIfRoom("probe-"+id, sshStreamEntry{device: id, membership: r.ws.MembershipID, workspace: r.ws.ID, tenant: r.tenant.ID, cancel: cancel}, 99) {
		t.Fatal("probe not filed")
	}
	return p
}

func (p *streamProbe) state() (closed, revokedWhenClosed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed, p.revoked
}

// --- version policy ---------------------------------------------------------------

func TestSSHHelperVersionParsing(t *testing.T) {
	for h, want := range map[string]bool{
		"af-ssh-helper/1.2.3 (linux/amd64)":          true,
		"af-ssh-helper/0.10.0-rc.1 (windows/arm64)":  true,
		"af-ssh-helper/1.2.3+build.5 (darwin/arm64)": true,
		"":                                   false,
		"af-ssh-helper/1.2 (linux/amd64)":    false,
		"af-ssh-helper/01.2.3 (linux/amd64)": false,
		"af-ssh-helper/1.2.3":                false,
		"curl/8.0 (linux/amd64)":             false,
		"af-ssh-helper/1.2.3 (linux/amd64) extra":                  false,
		"af-ssh-helper/1.2.3 (Linux/amd64)":                        false,
		"af-ssh-helper/" + strings.Repeat("9", 40) + ".0.0 (a/b)":  false,
		"af-ssh-helper/1.2.3 (" + strings.Repeat("a", 200) + "/b)": false,
	} {
		if _, ok := parseSSHHelperVersion(h); ok != want {
			t.Errorf("parse %q = %v, want %v", h, ok, want)
		}
	}
}

func TestSSHSemverPrecedence(t *testing.T) {
	order := []string{"0.9.0", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0", "10.0.0"}
	for i, a := range order {
		for j, b := range order {
			av, aok := parseSSHSemver(a)
			bv, bok := parseSSHSemver(b)
			if !aok || !bok {
				t.Fatalf("%s %s unparsable", a, b)
			}
			if got := av.less(bv); got != (i < j) {
				t.Errorf("%s < %s = %v, want %v", a, b, got, i < j)
			}
		}
	}
	a, _ := parseSSHSemver("1.0.0+a")
	b, _ := parseSSHSemver("1.0.0+b")
	if a.less(b) || b.less(a) {
		t.Error("build metadata changes precedence")
	}
}

func TestSSHHelperPolicyIgnoresWhatIsNotAVersion(t *testing.T) {
	p := newSSHHelperPolicy("not-a-version", "also bad")
	if p.hasMin || p.hasLatest || p.tooOld("") {
		t.Errorf("a bad setting took effect: %+v", p)
	}
	p = newSSHHelperPolicy(" 1.2.0 ", "")
	if !p.hasMin || p.min != "1.2.0" {
		t.Errorf("a padded minimum: %+v", p)
	}
}

func TestSSHHelperPolicyTooOld(t *testing.T) {
	min := newSSHHelperPolicy("1.2.0", "")
	none := newSSHHelperPolicy("", "9.9.9")
	for _, c := range []struct {
		h      string
		policy sshHelperPolicy
		want   bool
	}{
		{"af-ssh-helper/1.1.9 (linux/amd64)", min, true},
		{"af-ssh-helper/1.2.0-rc.1 (linux/amd64)", min, true},
		{"af-ssh-helper/1.2.0 (linux/amd64)", min, false},
		{"af-ssh-helper/2.0.0 (linux/amd64)", min, false},
		{"", min, true},
		{"garbage", min, true},
		{"", none, false},
		{"garbage", none, false},
		{"af-ssh-helper/0.0.1 (linux/amd64)", none, false},
	} {
		if got := c.policy.tooOld(c.h); got != c.want {
			t.Errorf("tooOld(%q) with min %q = %v, want %v", c.h, c.policy.min, got, c.want)
		}
	}
}

const (
	oldHelper = "af-ssh-helper/1.1.0 (linux/amd64)"
	newHelper = "af-ssh-helper/1.2.0 (linux/amd64)"
)

// The version is judged ahead of everything else, on every helper route: a request an old helper
// signed correctly is refused with 426 before the device is read, a nonce is spent or anything is
// revoked or opened.
func TestSSHHelperRoutesRefuseAnOldHelperBeforeAnyWork(t *testing.T) {
	for _, route := range []string{"logout", "hostkey", "stream"} {
		for _, missing := range []bool{false, true} {
			r := newRelayEnv(t)
			r.recordHostKey(t, newSSHKey(t).line)
			r.relay.helper = newSSHHelperPolicy("1.2.0", "1.3.0")
			reads := &atomic.Int32{}
			r.mgr.store = helperStore{Store: r.mgr.store, getDevice: reads}
			var q helperReq
			var h http.Header
			switch route {
			case "logout":
				q = r.logoutReq()
			default:
				q = r.trustReq()
			}
			if route == "stream" {
				h = r.signed().header()
			} else {
				h = q.header()
			}
			if !missing {
				h.Set(sshHelperHeader, oldHelper)
			}
			var status int
			var hdr http.Header
			var body string
			switch route {
			case "logout":
				rec := r.logout(h)
				status, hdr, body = rec.Code, rec.Header(), rec.Body.String()
			case "hostkey":
				rec := r.hostKey(h)
				status, hdr, body = rec.Code, rec.Header(), rec.Body.String()
			default:
				_, resp, err := r.dial(h)
				if err == nil || resp == nil {
					t.Fatalf("%s: %v", route, err)
				}
				status, hdr = resp.StatusCode, resp.Header
				buf := new(strings.Builder)
				_, _ = bufCopy(buf, resp.Body)
				body = buf.String()
			}
			name := route + map[bool]string{true: " without the header", false: " from 1.1.0"}[missing]
			if status != http.StatusUpgradeRequired {
				t.Errorf("%s: %d, want 426", name, status)
			}
			var wire sshHelperTooOldWire
			if err := json.Unmarshal([]byte(body), &wire); err != nil || wire.Error != "helper_too_old" || wire.Min != "1.2.0" || wire.Latest != "1.3.0" {
				t.Errorf("%s: body %q", name, body)
			}
			if hdr.Get(sshHelperLatestHeader) != "1.3.0" {
				t.Errorf("%s: no latest header: %v", name, hdr)
			}
			if hdr.Get("X-AF-Server-Time") == "" {
				t.Errorf("%s: no server time", name)
			}
			if reads.Load() != 0 {
				t.Errorf("%s: the device was read for a request that was refused on its version", name)
			}
			if r.deviceRow(t).RevokedAt != 0 || r.nonceRows(t, h.Get("X-AF-SSH-Nonce")) != 0 || r.agent.dials.Load() != 0 {
				t.Errorf("%s: work was done before the refusal", name)
			}
		}
	}
}

func bufCopy(dst *strings.Builder, src interface{ Read([]byte) (int, error) }) (int64, error) {
	buf := make([]byte, 512)
	var n int64
	for {
		k, err := src.Read(buf)
		dst.Write(buf[:k])
		n += int64(k)
		if err != nil {
			return n, nil
		}
	}
}

func TestSSHHelperVersionAdmitsWhatThePolicyAllows(t *testing.T) {
	// A missing or unparsable header is an old helper only where a minimum is set.
	r := newRelayEnv(t)
	r.recordHostKey(t, newSSHKey(t).line)
	if rec := r.hostKey(r.trustReq().header()); rec.Code != http.StatusOK {
		t.Fatalf("no policy, no header: %d %s", rec.Code, rec.Body)
	}
	r.relay.helper = newSSHHelperPolicy("", "1.3.0")
	rec := r.hostKey(r.trustReq().header())
	if rec.Code != http.StatusOK || rec.Header().Get(sshHelperLatestHeader) != "1.3.0" {
		t.Fatalf("only a latest version: %d %v", rec.Code, rec.Header())
	}
	r.relay.helper = newSSHHelperPolicy("1.2.0", "1.3.0")
	h := r.trustReq().header()
	h.Set(sshHelperHeader, newHelper)
	if rec := r.hostKey(h); rec.Code != http.StatusOK {
		t.Fatalf("a helper at the minimum: %d %s", rec.Code, rec.Body)
	}
	// With nothing set the header is not announced.
	r.relay.helper = sshHelperPolicy{}
	if rec := r.hostKey(r.trustReq().header()); rec.Header().Get(sshHelperLatestHeader) != "" {
		t.Errorf("a latest header with none configured: %v", rec.Header())
	}
}

// Every answer of a helper route carries the latest version, whoever asked.
func TestSSHHelperLatestRidesOnEveryAnswer(t *testing.T) {
	r := newRelayEnv(t)
	r.relay.helper = newSSHHelperPolicy("", "1.3.0")
	bad := r.trustReq()
	bad.key = newSSHKey(t).priv
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"a wrong signature": r.hostKey(bad.header()),
		"no headers":        r.hostKey(http.Header{}),
		"a logout":          r.logout(r.logoutReq().header()),
	} {
		if rec.Header().Get(sshHelperLatestHeader) != "1.3.0" {
			t.Errorf("%s: %v", name, rec.Header())
		}
	}
}

func TestSSHSigninAppliesTheVersionPolicy(t *testing.T) {
	e := newSSHEnv(t, true, true)
	e.api.helper = newSSHHelperPolicy("1.2.0", "1.3.0")
	k := newSSHKey(t)
	approvals := func() int {
		var n int
		if err := e.mgr.store.(*store.SQL).DB().QueryRow(`SELECT COUNT(*) FROM ssh_approval`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for name, ver := range map[string]string{"an old version": "1.1.0", "a label that is no version": "laptop-1", "none": ""} {
		rec := e.request(http.MethodGet, sshLoginQuery(k, func(q url.Values) {
			if ver == "" {
				delete(q, "version")
			} else {
				q["version"] = []string{ver}
			}
		}), "", nil, "")
		if rec.Code != http.StatusUpgradeRequired {
			t.Errorf("the page for %s: %d, want 426", name, rec.Code)
		}
		if rec.Header().Get(sshHelperLatestHeader) != "1.3.0" {
			t.Errorf("the page for %s: no latest header", name)
		}
	}
	if approvals() != 0 {
		t.Error("a ticket was written for a helper that is too old")
	}
	for name, ver := range map[string]string{"a bare version": "1.2.0", "the header form": newHelper} {
		rec := e.request(http.MethodGet, sshLoginQuery(k, func(q url.Values) { q["version"] = []string{ver} }), "", nil, "")
		if rec.Code != http.StatusOK {
			t.Errorf("the page for %s: %d, want 200", name, rec.Code)
		}
	}

	// The exchange: 426 before the code is read, and the code is still good afterwards.
	e.api.helper = sshHelperPolicy{}
	code, rec := e.approve(k)
	if code == "" {
		t.Fatalf("approve: %d", rec.Code)
	}
	e.api.helper = newSSHHelperPolicy("1.2.0", "1.3.0")
	body, _ := json.Marshal(sshExchangeRequest{Code: code, PublicKey: k.line,
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(k.priv, sshExchangeMessage(code, testBase)))})
	post := func(h map[string]string) *httptest.ResponseRecorder {
		h["Content-Type"] = "application/json"
		return e.request(http.MethodPost, sshLoginExchange, string(body), h, "")
	}
	if rec := post(map[string]string{sshHelperHeader: oldHelper}); rec.Code != http.StatusUpgradeRequired || !strings.Contains(rec.Body.String(), "helper_too_old") {
		t.Errorf("the exchange from an old helper: %d %s", rec.Code, rec.Body)
	}
	if rec := post(map[string]string{}); rec.Code != http.StatusUpgradeRequired {
		t.Errorf("the exchange with no header: %d", rec.Code)
	}
	if rec := post(map[string]string{sshHelperHeader: newHelper}); rec.Code != http.StatusOK {
		t.Errorf("the exchange after a refusal on version: %d %s", rec.Code, rec.Body)
	}
}

// --- POST /ssh/logout --------------------------------------------------------------

func TestSSHLogoutRevokesTheCallingDevice(t *testing.T) {
	r := newRelayEnv(t)
	c := r.open(t)
	echoes(t, c, "x")
	q := r.logoutReq()
	rec := r.logout(q.header())
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"revoked":true}` {
		t.Fatalf("logout: %d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("X-AF-Server-Time") == "" {
		t.Error("the answer carries no server time")
	}
	if r.deviceRow(t).RevokedAt == 0 {
		t.Error("the device is not revoked")
	}
	if r.auditCount(t, "ssh.device.revoke") != 1 {
		t.Error("the revocation was not audited once")
	}
	if !ends(c, 2*time.Second) {
		t.Fatal("a stream of the device outlived its logout")
	}
	// Repeating it with a fresh nonce is safe; the same request again is a replay.
	if rec := r.logout(r.logoutReq().header()); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"revoked":true}` {
		t.Errorf("a second logout: %d %s", rec.Code, rec.Body)
	}
	if rec := r.logout(q.header()); rec.Code != http.StatusUnauthorized || helperErrCode(t, rec) != "invalid_request" {
		t.Errorf("a replay: %d %s", rec.Code, rec.Body)
	}
	if r.auditCount(t, "ssh.device.revoke") != 1 {
		t.Error("a repeated logout audited another revocation")
	}
	// And the device is dead for the stream.
	if _, resp, err := r.dial(r.signed().header()); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a stream after logout: %v %v", err, resp)
	}
}

// What the helper cannot tell apart on the wire: status, body and headers.
func TestSSHLogoutAndHostKeyAnswerAnUnknownDeviceAndAWrongSignatureAlike(t *testing.T) {
	for _, route := range []string{"logout", "hostkey"} {
		r := newRelayEnv(t)
		call := func(q helperReq) *httptest.ResponseRecorder {
			if route == "logout" {
				return r.logout(q.header())
			}
			return r.hostKey(q.header())
		}
		mk := func() helperReq {
			if route == "logout" {
				return r.logoutReq()
			}
			return r.trustReq()
		}
		unknown := mk()
		unknown.device = "dv-nope"
		wrongKey := mk()
		wrongKey.key = newSSHKey(t).priv
		other := mk()
		other.sign = func(o, d, n string, e int64) []byte { return sshConnectMessage(o, d, n, e) } // the stream's purpose
		if route == "hostkey" {
			other.sign = sshLogoutMessage
		}
		damaged := mk()
		want := call(unknown)
		if want.Code != http.StatusUnauthorized || helperErrCode(t, want) != "invalid_request" {
			t.Fatalf("%s: unknown device: %d %s", route, want.Code, want.Body)
		}
		for name, q := range map[string]helperReq{"a wrong key": wrongKey, "another purpose": other} {
			got := call(q)
			if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
				t.Errorf("%s: %s answered %d %q %v, the unknown device %d %q %v", route, name, got.Code, got.Body, got.Header(), want.Code, want.Body, want.Header())
			}
		}
		h := damaged.header()
		h.Set("X-AF-SSH-Signature", "AAAA")
		if got := call2(r, route, h); got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
			t.Errorf("%s: a damaged signature answered %d %q %v", route, got.Code, got.Body, got.Header())
		}
		// None of those spent the nonce or revoked anything: the same request, signed right, works.
		for name, q := range map[string]helperReq{"an unknown device": unknown, "a wrong key": wrongKey, "another purpose": other} {
			if r.nonceRows(t, q.nonce) != 0 {
				t.Errorf("%s: %s spent its nonce", route, name)
			}
		}
		if r.deviceRow(t).RevokedAt != 0 {
			t.Errorf("%s: a refused request revoked the device", route)
		}
		good := mk()
		if route == "hostkey" {
			r.recordHostKey(t, newSSHKey(t).line)
		}
		if got := call(good); got.Code != http.StatusOK {
			t.Errorf("%s: the good request after the refusals: %d %s", route, got.Code, got.Body)
		}
	}
}

func call2(r *relayEnv, route string, h http.Header) *httptest.ResponseRecorder {
	if route == "logout" {
		return r.logout(h)
	}
	return r.hostKey(h)
}

func TestSSHHelperRoutesRefuseBadRequestsBeforeSpendingAnything(t *testing.T) {
	for _, route := range []string{"logout", "hostkey"} {
		r := newRelayEnv(t)
		r.recordHostKey(t, newSSHKey(t).line)
		mk := func() helperReq {
			if route == "logout" {
				return r.logoutReq()
			}
			return r.trustReq()
		}
		for name, mut := range map[string]func(q *helperReq){
			"an origin of another deployment": func(q *helperReq) { q.origin = "https://elsewhere.example" },
			"an expired request":              func(q *helperReq) { q.expires = r.clock.Add(-time.Second).Unix() },
			"a request good for too long":     func(q *helperReq) { q.expires = r.clock.Add(5 * time.Minute).Unix() },
			"a short nonce":                   func(q *helperReq) { q.nonce = "short" },
		} {
			q := mk()
			mut(&q)
			rec := call2(r, route, q.header())
			if rec.Code != http.StatusUnauthorized || helperErrCode(t, rec) != "invalid_request" {
				t.Errorf("%s / %s: %d %s", route, name, rec.Code, rec.Body)
			}
			if rec.Header().Get("X-AF-Server-Time") == "" {
				t.Errorf("%s / %s: no server time", route, name)
			}
			if r.nonceRows(t, q.nonce) != 0 {
				t.Errorf("%s / %s: a nonce was spent", route, name)
			}
		}
		if rec := call2(r, route, http.Header{}); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: no headers: %d", route, rec.Code)
		}
		if r.deviceRow(t).RevokedAt != 0 {
			t.Errorf("%s: a refused request revoked the device", route)
		}
	}
}

// Leaving is always allowed: neither the tenant's switch, the membership nor the network rule
// stands between a device and its own logout.
func TestSSHLogoutIsNotRefusedForTenantMemberOrNetwork(t *testing.T) {
	for name, undo := range map[string]func(r *relayEnv){
		"the tenant opted out":                     func(r *relayEnv) { r.setRule("ssh_enabled", "0") },
		"the member was removed":                   func(r *relayEnv) { r.setMembershipStatus("inactive") },
		"a network rule that refuses this address": func(r *relayEnv) { r.setRule("allowed_cidrs", "198.51.100.0/24") },
	} {
		r := newRelayEnv(t)
		undo(r)
		if rec := r.logout(r.logoutReq().header()); rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if r.deviceRow(t).RevokedAt == 0 {
			t.Errorf("%s: the device was not revoked", name)
		}
	}
	// A tenant switched off through the store has revoked the devices already: still a 200.
	r := newRelayEnv(t)
	if err := r.mgr.store.SetTenantSSH(context.Background(), r.tenant.ID, false, r.ident.ID, r.clock.Unix()); err != nil {
		t.Fatal(err)
	}
	if rec := r.logout(r.logoutReq().header()); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"revoked":true}` {
		t.Errorf("after the tenant's opt-out revoked it: %d %s", rec.Code, rec.Body)
	}
}

func (r *relayEnv) setMembershipStatus(status string) {
	r.t.Helper()
	if _, err := r.base.DB().Exec(`UPDATE membership SET status=? WHERE id=?`, status, r.mem.ID); err != nil {
		r.t.Fatal(err)
	}
}

// The streams are closed after the revocation has committed: never before, and never when the
// write failed.
func TestSSHLogoutClosesStreamsOnlyAfterTheCommit(t *testing.T) {
	r := newRelayEnv(t)
	p := r.probe(t, r.device)
	if rec := r.logout(r.logoutReq().header()); rec.Code != http.StatusOK {
		t.Fatalf("logout: %d %s", rec.Code, rec.Body)
	}
	closed, revoked := p.state()
	if !closed {
		t.Fatal("the stream was not closed")
	}
	if !revoked {
		t.Error("the stream was closed before the revocation was visible in the database")
	}

	f := newRelayEnv(t)
	probe := f.probe(t, f.device)
	f.mgr.store = helperStore{Store: f.mgr.store, failLogout: errors.New("database down")}
	if rec := f.logout(f.logoutReq().header()); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("logout with a failing write: %d, want 503", rec.Code)
	}
	if closed, _ := probe.state(); closed {
		t.Error("a stream was closed although the write failed")
	}
}

func TestSSHLogoutIsA404WhileNotServedAndA405ForOtherMethods(t *testing.T) {
	r := newRelayEnv(t)
	for _, route := range []struct{ method, path string }{{http.MethodPost, sshLogoutPath}, {http.MethodGet, sshHostKeyPath}} {
		if rec := r.call(http.MethodPut, route.path, nil, ""); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != route.method {
			t.Errorf("PUT %s: %d %v", route.path, rec.Code, rec.Header())
		}
		if rec := r.call(map[string]string{http.MethodPost: http.MethodGet, http.MethodGet: http.MethodPost}[route.method], route.path, nil, ""); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("the other method on %s: %d", route.path, rec.Code)
		}
	}
	r.relay.served = false
	h := r.logoutReq().header()
	for _, route := range []struct{ method, path string }{{http.MethodPost, sshLogoutPath}, {http.MethodGet, sshHostKeyPath}, {http.MethodPut, sshLogoutPath}} {
		rec := r.call(route.method, route.path, h, "")
		if rec.Code != http.StatusNotFound || rec.Header().Get("X-AF-Server-Time") != "" {
			t.Errorf("%s %s while not served: %d %v", route.method, route.path, rec.Code, rec.Header())
		}
	}
	if r.deviceRow(t).RevokedAt != 0 {
		t.Error("a deployment that serves no SSH revoked a device")
	}
}

func TestSSHHelperRoutesAreBudgeted(t *testing.T) {
	for _, what := range []string{"source", "device"} {
		r := newRelayEnv(t)
		r.recordHostKey(t, r.agent.hostKey)
		if what == "source" {
			r.relay.helperSources = newRateLimiter(3, time.Hour, 100)
		} else {
			r.relay.helperDevices = newRateLimiter(3, time.Hour, 100)
		}
		for i := 0; i < 3; i++ {
			if rec := r.hostKey(r.trustReq().header()); rec.Code != http.StatusOK {
				t.Fatalf("%s: request %d: %d", what, i, rec.Code)
			}
		}
		q := r.trustReq()
		rec := r.hostKey(q.header())
		if rec.Code != http.StatusTooManyRequests || helperErrCode(t, rec) != "rate_limited" {
			t.Fatalf("%s: past the budget: %d %s", what, rec.Code, rec.Body)
		}
		if r.nonceRows(t, q.nonce) != 0 {
			t.Errorf("%s: a limited request spent its nonce", what)
		}
		// The stream's own budget is another one.
		if what == "source" {
			r.open(t)
		}
	}
}

// --- GET /ssh/hostkey ---------------------------------------------------------------

func TestSSHHostKeyAnswersTrustedHeldAndNeverStarted(t *testing.T) {
	r := newRelayEnv(t)
	// No key yet: 409, nothing spent, nothing started.
	q := r.trustReq()
	rec := r.hostKey(q.header())
	if rec.Code != http.StatusConflict || helperErrCode(t, rec) != "workspace_never_started" {
		t.Fatalf("never started: %d %s", rec.Code, rec.Body)
	}
	if r.nonceRows(t, q.nonce) != 0 {
		t.Error("a 409 spent the nonce")
	}
	key := newSSHKey(t).line
	r.recordHostKey(t, key)
	// The same request now answers: it was not turned into a replay.
	rec = r.hostKey(q.header())
	var got sshHostKeyWire
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.State != "trusted" || got.HostKey != key {
		t.Fatalf("trusted: %d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("X-AF-Server-Time") == "" {
		t.Error("no server time")
	}
	// It needs no running Workspace and starts nothing.
	if err := r.mgr.store.CloseSSHIncarnation(context.Background(), r.ws.ID); err != nil {
		t.Fatal(err)
	}
	if rec := r.hostKey(r.trustReq().header()); rec.Code != http.StatusOK {
		t.Errorf("a stopped Workspace: %d %s", rec.Code, rec.Body)
	}
	if r.agent.dials.Load() != 0 {
		t.Error("the Agent was reached")
	}
	// A replay of the answered request.
	if rec := r.hostKey(q.header()); rec.Code != http.StatusUnauthorized || helperErrCode(t, rec) != "invalid_request" {
		t.Errorf("a replay: %d %s", rec.Code, rec.Body)
	}
	// A changed key is held: no key in the answer, whichever it is.
	other := newSSHKey(t).line
	if err := r.mgr.store.BeginSSHIncarnation(context.Background(), r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-2", r.clock.Unix()); err != nil {
		t.Fatal(err)
	}
	if st, err := r.mgr.store.RecordSSHHostKey(context.Background(), r.ws.ID, "inc-2", other, r.clock.Unix()); err != nil || st != store.SSHHostKeyHeld {
		t.Fatalf("%v %v", st, err)
	}
	rec = r.hostKey(r.trustReq().header())
	var heldAnswer sshHostKeyWire
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &heldAnswer) != nil || heldAnswer.State != "held" || heldAnswer.HostKey != "" {
		t.Errorf("held: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "ssh-ed25519") {
		t.Error("a held answer carries a key")
	}
}

func TestSSHHostKeyRefusesWhatAdmissionRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		undo   func(r *relayEnv)
		status int
		code   string
		ip     string
	}{
		"the device is revoked": {func(r *relayEnv) {
			if _, err := r.mgr.store.RevokeSSHDeviceOf(context.Background(), r.device, r.mem.ID, r.ident.ID, "lost", r.clock.Unix()); err != nil {
				t.Fatal(err)
			}
		}, 401, "invalid_request", ""},
		"the tenant switched SSH off":      {func(r *relayEnv) { r.setRule("ssh_enabled", "0") }, 403, "forbidden", ""},
		"the member was removed":           {func(r *relayEnv) { r.setMembershipStatus("inactive") }, 403, "forbidden", ""},
		"a network the rule refuses":       {func(r *relayEnv) { r.setRule("allowed_cidrs", "198.51.100.0/24") }, 403, "forbidden", "203.0.113.5"},
		"an address that is not known":     {func(r *relayEnv) { r.setRule("allowed_cidrs", "198.51.100.0/24") }, 403, "forbidden", ""},
		"the device ran past its idle end": {func(r *relayEnv) { r.clock = r.clock.Add(sshDeviceIdle + time.Hour) }, 401, "invalid_request", ""},
	} {
		r := newRelayEnv(t)
		r.recordHostKey(t, newSSHKey(t).line)
		c.undo(r)
		q := r.trustReq() // signed on the clock as the case left it
		rec := r.call(http.MethodGet, sshHostKeyPath, q.header(), c.ip)
		if rec.Code != c.status || helperErrCode(t, rec) != c.code {
			t.Errorf("%s: %d %s, want %d %s", name, rec.Code, rec.Body, c.status, c.code)
		}
		if strings.Contains(rec.Body.String(), "ssh-ed25519") {
			t.Errorf("%s: the answer carries a key", name)
		}
		if r.nonceRows(t, q.nonce) != 0 {
			t.Errorf("%s: a refusal spent the nonce", name)
		}
		if c.status == 403 && r.auditCount(t, "ssh.hostkey.deny") != 1 {
			t.Errorf("%s: the refusal was not audited", name)
		}
	}
	// The same request is answered once the rule lets this address in: the rule is read from the
	// database, per request, and the address is the one the ingress observed.
	r := newRelayEnv(t)
	r.recordHostKey(t, newSSHKey(t).line)
	r.setRule("allowed_cidrs", "198.51.100.0/24")
	if rec := r.call(http.MethodGet, sshHostKeyPath, r.trustReq().header(), "198.51.100.9"); rec.Code != http.StatusOK {
		t.Errorf("an address the rule allows: %d %s", rec.Code, rec.Body)
	}
}

// --- the Console's devices ----------------------------------------------------------

func (r *relayEnv) withDevices() {
	registerSSHDeviceRoutes(r.mux, config{mgr: r.mgr}, func() time.Time { return r.clock }, "")
}

// foreignDevice is a live device of another member of the same tenant.
func (r *relayEnv) foreignDevice(t *testing.T) (id, publicKey string) {
	t.Helper()
	ctx := context.Background()
	ident, err := r.mgr.store.UpsertIdentity(ctx, "", "other-user", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := r.mgr.store.EnsureMembership(ctx, ident.ID, r.tenant.ID, "member")
	if err != nil {
		t.Fatal(err)
	}
	k := newSSHKey(t)
	id = "dv-other"
	now := r.clock.Unix()
	if _, err := r.base.DB().Exec(
		`INSERT INTO ssh_device(id, membership_id, tenant_id, identity_id, name, os, helper_version, public_key, fingerprint, created_at, idle_expires_at, abs_expires_at)
		 VALUES(?, ?, ?, ?, 'their laptop', 'linux', '1', ?, 'SHA256:other', ?, ?, ?)`,
		id, mem.ID, r.tenant.ID, ident.ID, k.line, now, now+3600, now+7200); err != nil {
		t.Fatal(err)
	}
	return id, k.line
}

func (r *relayEnv) console(method, target string) *httptest.ResponseRecorder {
	return r.call(method, target, nil, "")
}

func TestSSHDevicesListsTheMembersOwnDevicesOnly(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	otherID, otherKey := r.foreignDevice(t)
	rec := r.console(http.MethodGet, sshDevicesPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	var got sshDevicesWire
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Devices) != 1 || got.Devices[0].ID != r.device {
		t.Fatalf("devices = %+v, want only %s", got.Devices, r.device)
	}
	d := got.Devices[0]
	dev := r.deviceRow(t)
	if d.Name != dev.Name || d.Fingerprint != dev.Fingerprint || d.CreatedAt != dev.CreatedAt || d.IdleExpiresAt != dev.IdleExpiresAt ||
		d.AbsExpiresAt != dev.AbsExpiresAt || d.Revoked || d.OS != dev.OS || d.HelperVersion != dev.HelperVersion {
		t.Errorf("wire = %+v, device = %+v", d, dev)
	}
	if body := rec.Body.String(); strings.Contains(body, otherID) || strings.Contains(body, otherKey) || strings.Contains(body, r.key.line) || strings.Contains(body, dev.CodeHash) {
		t.Errorf("the list leaks another device or key material: %s", body)
	}
	// A revoked device stays in the list, marked.
	if rec := r.console(http.MethodDelete, sshDevicesPath+"/"+r.device); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	rec = r.console(http.MethodGet, sshDevicesPath)
	got = sshDevicesWire{}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if len(got.Devices) != 1 || !got.Devices[0].Revoked {
		t.Errorf("after the revocation: %s", rec.Body)
	}
}

func TestSSHDevicesRevokeIsScopedToTheMember(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	otherID, _ := r.foreignDevice(t)
	gone := r.console(http.MethodDelete, sshDevicesPath+"/dv-nothing")
	theirs := r.console(http.MethodDelete, sshDevicesPath+"/"+otherID)
	if gone.Code != http.StatusNotFound || theirs.Code != http.StatusNotFound || gone.Body.String() != theirs.Body.String() {
		t.Fatalf("a device of another member: %d %q, one that does not exist: %d %q; want the same 404", theirs.Code, theirs.Body, gone.Code, gone.Body)
	}
	if d, _, _ := r.mgr.store.GetSSHDevice(context.Background(), otherID); d.RevokedAt != 0 {
		t.Error("another member's device was revoked")
	}
	if r.auditCount(t, "ssh.device.revoke") != 0 {
		t.Error("a refused revocation was audited as one")
	}
	// Their own: 204, audited, and the streams on this replica end. A repeat is not an error.
	r.relay.reauthEvery = time.Hour
	c := r.open(t)
	echoes(t, c, "before revocation")
	if rec := r.console(http.MethodDelete, sshDevicesPath+"/"+r.device); rec.Code != http.StatusNoContent {
		t.Fatalf("own device: %d %s", rec.Code, rec.Body)
	}
	if r.deviceRow(t).RevokedAt == 0 || r.auditCount(t, "ssh.device.revoke") != 1 {
		t.Error("the device was not revoked and audited")
	}
	checkSSHRevokedClose(t, c, 2*time.Second)

	for _, valid := range []bool{true, false} {
		s := r.signed()
		want := `{"error":"device_revoked"}`
		if !valid {
			s.key = newSSHKey(t).priv
			want = `{"error":"invalid_request"}`
		}
		_, resp, err := r.dial(s.header())
		if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("connect after revocation (valid signature %v): %v %v", valid, resp, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || strings.TrimSpace(string(body)) != want {
			t.Errorf("connect after revocation (valid signature %v): %q %v, want %s", valid, body, err, want)
		}
	}
	if rec := r.console(http.MethodDelete, sshDevicesPath+"/"+r.device); rec.Code != http.StatusNoContent {
		t.Errorf("revoking twice: %d", rec.Code)
	}
	if r.auditCount(t, "ssh.device.revoke") != 1 {
		t.Error("the repeat audited another revocation")
	}
}

func TestSSHDevicesCloseStreamsOnlyAfterTheCommit(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	p := r.probe(t, r.device)
	if rec := r.console(http.MethodDelete, sshDevicesPath+"/"+r.device); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d", rec.Code)
	}
	if closed, revoked := p.state(); !closed || !revoked {
		t.Errorf("closed=%v, revoked when closed=%v: the stream must close after the commit", closed, revoked)
	}

	f := newRelayEnv(t)
	f.withDevices()
	probe := f.probe(t, f.device)
	f.mgr.store = helperStore{Store: f.mgr.store, failRevoke: errors.New("database down")}
	if rec := f.console(http.MethodDelete, sshDevicesPath+"/"+f.device); rec.Code != http.StatusInternalServerError {
		t.Errorf("a failing write: %d, want 500", rec.Code)
	}
	if closed, _ := probe.state(); closed {
		t.Error("a stream was closed although the write failed")
	}
}

// Another member's device is a 404 even where the stream registry holds a stream of it.
func TestSSHDevicesLeaveAnotherMembersStreamsAlone(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	otherID, _ := r.foreignDevice(t)
	p := r.probe(t, otherID)
	if rec := r.console(http.MethodDelete, sshDevicesPath+"/"+otherID); rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
	if closed, _ := p.state(); closed {
		t.Error("a refused revocation closed another member's stream")
	}
}

func TestSSHDevicesAreA404WhileNotServedAndKeepTheWriteGateOtherwise(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	chain := r.mgr.sshSigninGate(browserWriteGate(r.mux))
	do := func(method, target string, h map[string]string) int {
		req := httptest.NewRequest(method, testBase+target, nil)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		chain.ServeHTTP(rec, req)
		return rec.Code
	}
	cross := map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}
	if got := do(http.MethodDelete, sshDevicesPath+"/"+r.device, cross); got != http.StatusForbidden {
		t.Errorf("a cross-origin DELETE: %d, want 403 from the write gate", got)
	}
	if r.deviceRow(t).RevokedAt != 0 {
		t.Error("a cross-origin DELETE revoked the device")
	}
	r.mgr.sshSigninServed.Store(false)
	for _, h := range []map[string]string{nil, cross} {
		for _, c := range []struct{ method, target string }{{http.MethodGet, sshDevicesPath}, {http.MethodDelete, sshDevicesPath + "/" + r.device}} {
			if got := do(c.method, c.target, h); got != http.StatusNotFound {
				t.Errorf("%s %s while not served: %d, want 404", c.method, c.target, got)
			}
		}
	}
	// The handlers answer 404 on their own too, without the gate in front of them.
	for _, c := range []struct{ method, target string }{{http.MethodGet, sshDevicesPath}, {http.MethodDelete, sshDevicesPath + "/" + r.device}} {
		if rec := r.console(c.method, c.target); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s while not served, without the gate: %d, want 404", c.method, c.target, rec.Code)
		}
	}
	if r.deviceRow(t).RevokedAt != 0 {
		t.Error("a deployment that serves no SSH revoked a device")
	}
}

// --- review round 1 -----------------------------------------------------------------

func fastHostKeyAfterStart(t *testing.T) {
	t.Helper()
	every, budget := sshHostKeyAfterStartEvery, sshHostKeyAfterStartBudget
	sshHostKeyAfterStartEvery, sshHostKeyAfterStartBudget = 10*time.Millisecond, 5*time.Second
	t.Cleanup(func() { sshHostKeyAfterStartEvery, sshHostKeyAfterStartBudget = every, budget })
}

// agentRT is a runtime whose Agent is the fake one.
type agentRT struct {
	*recordedHomeRuntime
	endpoint string
}

func (a *agentRT) Endpoint() string { return a.endpoint }
func (a *agentRT) Token() string    { return "tok" }

// A start records the host key of the Agent it started, so `trust` can pin it before any stream
// exists: the lookup is only a read, and the helper refuses to connect with nothing pinned.
func TestStartRecordsTheHostKeyOfItsAgent(t *testing.T) {
	fastHostKeyAfterStart(t)
	ctx := context.Background()
	st, ws, mgr := reaperLifecycleFixture(t)
	mgr.sshSigninServed.Store(true)
	key := newSSHKey(t).line
	agent := newFakeSSHAgent(t, "", key)
	rt := &agentRT{recordedHomeRuntime: newRecordedHomeRuntime("stopped"), endpoint: agent.srv.URL}
	close(rt.gate)
	var envs [][]string
	mgr.rtFactory = captureFactory{rt: rt, envs: &envs}
	mv := store.MembershipView{MembershipID: ws.MembershipID, TenantID: ws.TenantID}
	if aerr := newWorkspaceAPI(mgr, false).ensureWorkspaceStarted(ctx, &resolved{rt: rt, ws: ws, mv: mv}); aerr != nil {
		t.Fatalf("start: %+v", aerr)
	}
	in := incarnationIn(envs)
	if len(in) == 0 {
		t.Fatal("no incarnation was issued")
	}
	// The Agent comes up with the incarnation it was handed.
	agent.set(in[len(in)-1], key)
	waitSSH(t, "the host key to be recorded", func() bool {
		w, _, _ := st.GetSSHWorkspace(ctx, ws.ID)
		return w.HostKey == key
	})
}

// An Agent that answers for another incarnation (an old task behind the same endpoint during a
// move) is asked again, not given up on: the key of the current one is recorded once it answers,
// and nothing of the old one is. The loop ends when the record leaves the incarnation.
func TestHostKeyAfterStartWaitsOutAnOldAgentAndStopsWhenReplaced(t *testing.T) {
	fastHostKeyAfterStart(t)
	r := newRelayEnv(t)
	ctx := context.Background()
	key := r.agent.hostKey
	r.agent.set("inc-old", newSSHKey(t).line)
	rt := stubRuntime{endpoint: r.agent.srv.URL, token: "tok"}
	done := make(chan struct{})
	go func() { r.mgr.recordSSHHostKeyAfterStart(storeWorkspace(r), rt, "inc-1"); close(done) }()
	time.Sleep(150 * time.Millisecond) // many beats against the old Agent
	if w, _, _ := r.mgr.store.GetSSHWorkspace(ctx, r.ws.ID); w.HostKey != "" {
		t.Fatalf("a key of another incarnation was recorded: %q", w.HostKey)
	}
	select {
	case <-done:
		t.Fatal("the loop gave up on the first answer of an old Agent")
	default:
	}
	r.agent.set("inc-1", key)
	waitSSH(t, "the current Agent's key", func() bool {
		w, _, _ := r.mgr.store.GetSSHWorkspace(ctx, r.ws.ID)
		return w.HostKey == key
	})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the loop did not end once a key was on record")
	}
	// A loop for an incarnation the record has left ends without an answer from anyone.
	r2 := newRelayEnv(t) // no key on record yet
	r2.agent.set("inc-0", newSSHKey(t).line)
	rt2 := stubRuntime{endpoint: r2.agent.srv.URL, token: "tok"}
	done2 := make(chan struct{})
	go func() { r2.mgr.recordSSHHostKeyAfterStart(storeWorkspace(r2), rt2, "inc-0"); close(done2) }()
	select {
	case <-done2:
	case <-time.After(3 * time.Second):
		t.Fatal("a loop for an incarnation that is not on record kept running")
	}
	if w, _, _ := r2.mgr.store.GetSSHWorkspace(ctx, r2.ws.ID); w.HostKey != "" {
		t.Errorf("a key was recorded for an incarnation that is not on record: %q", w.HostKey)
	}
	r.mgr.recordSSHHostKeyAfterStart(storeWorkspace(r), rt, "") // nothing to record for
}

// The sweep takes a running Workspace whose open incarnation has no key on record (a restart of
// the Control Plane cut the start's loop short) back to the same loop, and leaves the others be.
func TestSweepRestartsAFirstPinThatWasCutShort(t *testing.T) {
	fastHostKeyAfterStart(t)
	r := newRelayEnv(t)
	ctx := context.Background()
	r.mgr.rtFactory = stubFactory{rt: stubRuntime{endpoint: r.agent.srv.URL, token: "tok"}}
	r.mgr.sshSigninServed.Store(false)
	r.mgr.sweepSSHHostKeys(ctx)
	time.Sleep(100 * time.Millisecond)
	if w, _, _ := r.mgr.store.GetSSHWorkspace(ctx, r.ws.ID); w.HostKey != "" {
		t.Fatal("recorded while SSH is not served")
	}
	r.mgr.sshSigninServed.Store(true)
	r.mgr.sweepSSHHostKeys(ctx)
	waitSSH(t, "the sweep to record the key", func() bool {
		w, _, _ := r.mgr.store.GetSSHWorkspace(ctx, r.ws.ID)
		return w.HostKey == r.agent.hostKey
	})
	// With a key on record the sweep starts nothing.
	n := r.agent.identityReads.Load()
	r.mgr.sweepSSHHostKeys(ctx)
	time.Sleep(100 * time.Millisecond)
	if r.agent.identityReads.Load() != n {
		t.Error("the sweep asked the Agent although a key was on record")
	}
}

func storeWorkspace(r *relayEnv) store.Workspace { return r.ws }

// The whole path of a first pin: the Workspace starts, its key is recorded, and the helper's
// lookup returns it without any stream having been opened.
func TestHostKeyIsReachableByTrustAfterAStartWithoutAStream(t *testing.T) {
	fastHostKeyAfterStart(t)
	r := newRelayEnv(t)
	q := r.trustReq()
	if rec := r.hostKey(q.header()); rec.Code != http.StatusConflict {
		t.Fatalf("before the start has recorded anything: %d", rec.Code)
	}
	r.mgr.recordSSHHostKeyAfterStart(storeWorkspace(r), stubRuntime{endpoint: r.agent.srv.URL, token: "tok"}, "inc-1")
	rec := r.hostKey(q.header())
	var got sshHostKeyWire
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.State != "trusted" || got.HostKey != r.agent.hostKey {
		t.Fatalf("after the start: %d %s", rec.Code, rec.Body)
	}
	if r.agent.dials.Load() != 0 {
		t.Error("a stream was opened")
	}
}

// An unknown device is put through the same key parse and signature check as a known one.
func TestSSHSignedRoutesVerifyForUnknownDevicesToo(t *testing.T) {
	var calls atomic.Int32
	orig := sshVerify
	sshVerify = func(p ed25519.PublicKey, m, s []byte) bool { calls.Add(1); return orig(p, m, s) }
	t.Cleanup(func() { sshVerify = orig })
	if _, _, _, ok := parseSSHEd25519(sshDummyKeyLine); !ok {
		t.Fatal("the stand-in key is not a key the parser accepts, so it would not cost what a real one does")
	}
	for _, route := range []string{"logout", "hostkey"} {
		r := newRelayEnv(t)
		mk := func() helperReq {
			if route == "logout" {
				return r.logoutReq()
			}
			return r.trustReq()
		}
		calls.Store(0)
		unknown := mk()
		unknown.device = "dv-nope"
		if rec := call2(r, route, unknown.header()); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", route, rec.Code)
		}
		if calls.Load() != 1 {
			t.Errorf("%s: an unknown device reached the signature check %d times, want 1", route, calls.Load())
		}
		wrong := mk()
		wrong.key = newSSHKey(t).priv
		call2(r, route, wrong.header())
		if calls.Load() != 2 {
			t.Errorf("%s: a known device with a wrong signature: %d checks in all, want 2", route, calls.Load())
		}
		// Signed with the stand-in key itself, the unknown device still does not pass.
		dummy := mk()
		dummy.device = "dv-nope"
		dummy.key = ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
		// The store must not be reached for it: were it, this write would fail with a 503.
		inner := r.mgr.store
		r.mgr.store = helperStore{Store: inner, failLogout: errors.New("reached the store"), failRead: errors.New("reached the store")}
		if rec := call2(r, route, dummy.header()); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: a request signed with the stand-in key for an unknown device: %d", route, rec.Code)
		}
		r.mgr.store = inner
	}
}

func TestSSHDevicesAreA404BehindTheAuthGateWhileNotServed(t *testing.T) {
	cfg := oauthTestConfig(t)
	cfg.mgr.publicBaseURL = testBase
	cfg.mgr.store = brandTestStore(t)
	newSSHSigninAPIWith(cfg, sshSigninSwitches{on: false})
	mux := http.NewServeMux()
	registerSSHDeviceRoutes(mux, cfg, time.Now, "")
	chain := cfg.authGate(cfg.mgr.sshSigninGate(browserWriteGate(mux))) // the order main.go builds
	for _, c := range []struct{ method, target string }{{http.MethodGet, sshDevicesPath}, {http.MethodDelete, sshDevicesPath + "/dv-1"},
		{http.MethodGet, sshWorkspacePath}, {http.MethodPost, sshWorkspaceHoldPath}, {http.MethodDelete, sshWorkspaceHoldPath}, {http.MethodPost, sshWorkspaceHostKeyPath}} {
		for _, hdr := range []map[string]string{{"Accept": "text/html"}, {}, {"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}} {
			req := httptest.NewRequest(c.method, testBase+c.target, nil)
			for k, v := range hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			chain.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Errorf("signed-out %s %s %v with SSH off: %d, want 404", c.method, c.target, hdr, rec.Code)
			}
		}
	}
	// Served, a signed-out caller meets the login like any other API route.
	newSSHSigninAPIWith(cfg, sshSigninSwitches{on: true})
	rec := httptest.NewRecorder()
	chain.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testBase+sshDevicesPath, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("signed-out list with SSH on: %d, want 401", rec.Code)
	}
}

// countingSettings counts the reads of the branding setting.
type countingSettings struct {
	store.Store
	reads atomic.Int32
}

func (c *countingSettings) GetSetting(ctx context.Context, key string) (string, error) {
	c.reads.Add(1)
	return c.Store.GetSetting(ctx, key)
}

// An old helper's link is refused by the auth gate ahead of the login, without the database; a
// current helper goes on to the login as before.
func TestSSHLoginRefusesAnOldHelperAheadOfTheLogin(t *testing.T) {
	cfg := oauthTestConfig(t)
	cfg.mgr.publicBaseURL = testBase
	cs := &countingSettings{Store: brandTestStore(t)}
	cfg.mgr.store = cs
	cfg.brand = newBrandResolver(brandConfig{}, cs) // nothing cached
	policy := newSSHHelperPolicy("1.2.0", "1.3.0")
	api := newSSHSigninAPIWith(cfg, sshSigninSwitches{on: true, helper: policy})
	mux := http.NewServeMux()
	api.mount(mux)
	chain := cfg.authGate(cfg.mgr.sshSigninGate(browserWriteGate(mux)))
	k := newSSHKey(t)
	get := func(ver string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testBase+sshLoginQuery(k, func(q url.Values) { q.Set("version", ver) }), nil)
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		chain.ServeHTTP(rec, req)
		return rec
	}
	for _, ver := range []string{"1.1.0", "af-ssh-helper/1.1.0 (linux/amd64)", "junk", ""} {
		rec := get(ver)
		if rec.Code != http.StatusUpgradeRequired {
			t.Errorf("signed out, version %q: %d, want 426 ahead of the login", ver, rec.Code)
		}
		if rec.Header().Get(sshHelperLatestHeader) != "1.3.0" {
			t.Errorf("version %q: no latest header", ver)
		}
	}
	if cs.reads.Load() != 0 {
		t.Errorf("the refusal read the database %d times", cs.reads.Load())
	}
	if rec := get("1.2.0"); rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("a current helper signed out: %d %q, want the login", rec.Code, rec.Header().Get("Location"))
	}
	// Every answer of the served page carries the latest version: the redirect and the API 401 too.
	if got := get("1.2.0").Header().Get(sshHelperLatestHeader); got != "1.3.0" {
		t.Errorf("the login redirect carries latest %q, want 1.3.0", got)
	}
	apiReq := httptest.NewRequest(http.MethodGet, testBase+sshLoginQuery(k, func(q url.Values) { q.Set("version", "1.2.0") }), nil)
	apiRec := httptest.NewRecorder()
	chain.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusUnauthorized || apiRec.Header().Get(sshHelperLatestHeader) != "1.3.0" {
		t.Errorf("signed-out API request: %d latest %q, want 401 with 1.3.0", apiRec.Code, apiRec.Header().Get(sshHelperLatestHeader))
	}
	// Without the auth gate (dev and proxy modes) the page itself refuses, also without a lookup.
	e := newSSHEnv(t, true, true)
	e.api.helper = policy
	cs2 := &countingSettings{Store: e.mgr.store}
	e.api.brand = newBrandResolver(brandConfig{}, cs2)
	if rec := e.request(http.MethodGet, sshLoginQuery(k, func(q url.Values) { q.Set("version", "1.1.0") }), "", nil, ""); rec.Code != http.StatusUpgradeRequired || cs2.reads.Load() != 0 {
		t.Errorf("the page for an old helper: %d after %d reads", rec.Code, cs2.reads.Load())
	}
}

// A helper version the first page accepted is accepted on the chooser's next page too, however long.
func TestSSHChooserKeepsTheHelperVersionItAccepted(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	e.api.helper = newSSHHelperPolicy("1.2.0", "")
	e.addTenant()
	long := "af-ssh-helper/1.2.0+" + strings.Repeat("b", 60) + " (windows/amd64)" // over the 64-rune label
	query := sshLoginQuery(k, func(q url.Values) { q.Set("version", long) })
	first := e.request(http.MethodGet, query, "", nil, "")
	if first.Code != http.StatusOK {
		t.Fatalf("the chooser: %d", first.Code)
	}
	hrefs := regexp.MustCompile(`href="([^"]*tenant=[^"]*)"`).FindAllStringSubmatch(first.Body.String(), -1)
	if len(hrefs) == 0 {
		t.Fatal("no tenant links")
	}
	chosen := e.request(http.MethodGet, html.UnescapeString(hrefs[0][1]), "", nil, "")
	if chosen.Code != http.StatusOK || !sshTicketRE.MatchString(chosen.Body.String()) {
		t.Errorf("following a tenant link: %d, want the ticket page, not a 426", chosen.Code)
	}
}

// The 101 of a stream that works carries the latest version too.
func TestSSHStreamUpgradeCarriesTheLatestVersion(t *testing.T) {
	r := newRelayEnv(t)
	r.relay.helper = newSSHHelperPolicy("", "1.3.0")
	c, resp, err := r.dial(r.signed().header())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	if got := resp.Header.Get(sshHelperLatestHeader); got != "1.3.0" {
		t.Errorf("the 101 carries %q, want 1.3.0", got)
	}
	r.relay.helper = sshHelperPolicy{}
	c2, resp2, err := r.dial(r.signed().header())
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if resp2.Header.Get(sshHelperLatestHeader) != "" {
		t.Error("a latest header with none configured")
	}
}

func TestSSHDevicesAnswersAreNotCacheable(t *testing.T) {
	r := newRelayEnv(t)
	r.withDevices()
	for _, c := range []struct{ method, target string }{{http.MethodGet, sshDevicesPath}, {http.MethodDelete, sshDevicesPath + "/" + r.device}, {http.MethodDelete, sshDevicesPath + "/nope"}} {
		if got := r.console(c.method, c.target).Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s %s: Cache-Control %q, want no-store", c.method, c.target, got)
		}
	}
}

// The signed messages, written out line by line as the ADR gives them. The tests above sign with
// the same functions as the server, so they could not tell a swapped line from the right one.
func TestSignedMessagesMatchTheADRByteForByte(t *testing.T) {
	const o, d, n, e = "https://af.example", "dv-1", "nonce-22-characters-abc", int64(1700000042)
	for _, c := range []struct {
		name string
		got  []byte
		want string
	}{
		{"stream", sshConnectMessage(o, d, n, e), "af-ssh-connect/v1\nhttps://af.example\nGET /ssh/stream\ndv-1\nnonce-22-characters-abc\n1700000042"},
		{"logout", sshLogoutMessage(o, d, n, e), "af-ssh-logout/v1\nhttps://af.example\nPOST /ssh/logout\ndv-1\nnonce-22-characters-abc\n1700000042"},
		{"trust", sshTrustMessage(o, d, n, e), "af-ssh-trust/v1\nhttps://af.example\nGET /ssh/hostkey\ndv-1\nnonce-22-characters-abc\n1700000042"},
	} {
		if string(c.got) != c.want {
			t.Errorf("%s: %q, want %q", c.name, c.got, c.want)
		}
	}
}

// A signature made over the literal message is accepted by the server on each route, and one made
// with two lines swapped or the route left out is not.
func TestServerAcceptsOnlyTheLiteralSignedMessage(t *testing.T) {
	r := newRelayEnv(t)
	r.recordHostKey(t, r.agent.hostKey)
	type routeSpec struct{ name, prefix, line, method, target string }
	check := func(route routeSpec) {
		sign := func(msg string, nonce string, exp int64) http.Header {
			h := http.Header{}
			h.Set("X-AF-SSH-Device", r.device)
			h.Set("X-AF-SSH-Nonce", nonce)
			h.Set("X-AF-SSH-Expires", strconv.FormatInt(exp, 10))
			h.Set("X-AF-SSH-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(r.key.priv, []byte(msg))))
			return h
		}
		exp := r.clock.Add(20 * time.Second).Unix()
		msg := func(nonce string, exp int64, swap bool, line string) string {
			e := strconv.FormatInt(exp, 10)
			if swap {
				return route.prefix + "\n" + r.api.origin + "\n" + line + "\n" + r.device + "\n" + e + "\n" + nonce
			}
			return route.prefix + "\n" + r.api.origin + "\n" + line + "\n" + r.device + "\n" + nonce + "\n" + e
		}
		// The accepted one last: a logout revokes the device it names.
		for _, c := range []struct {
			name string
			swap bool
			line string
			want int
		}{
			{"swapped lines", true, route.line, http.StatusUnauthorized},
			{"no method/path", false, "", http.StatusUnauthorized},
			{"literal", false, route.line, http.StatusOK},
		} {
			nonce := freshRelayNonce()
			rec := r.call(route.method, route.target, sign(msg(nonce, exp, c.swap, c.line), nonce, exp), "")
			if rec.Code != c.want {
				t.Errorf("%s / %s: %d, want %d", route.name, c.name, rec.Code, c.want)
			}
		}
	}
	check(routeSpec{"hostkey", "af-ssh-trust/v1", "GET /ssh/hostkey", http.MethodGet, sshHostKeyPath})
	// The stream, over a real handshake.
	nonce := freshRelayNonce()
	exp := r.clock.Add(20 * time.Second).Unix()
	good := "af-ssh-connect/v1\n" + r.api.origin + "\nGET /ssh/stream\n" + r.device + "\n" + nonce + "\n" + strconv.FormatInt(exp, 10)
	h := http.Header{}
	h.Set("X-AF-SSH-Device", r.device)
	h.Set("X-AF-SSH-Nonce", nonce)
	h.Set("X-AF-SSH-Expires", strconv.FormatInt(exp, 10))
	h.Set("X-AF-SSH-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(r.key.priv, []byte(good))))
	c, _, err := r.dial(h)
	if err != nil {
		t.Fatalf("the literal stream message was refused: %v", err)
	}
	c.Close()
	check(routeSpec{"logout", "af-ssh-logout/v1", "POST /ssh/logout", http.MethodPost, sshLogoutPath}) // revokes the device: last
}

// The recovery loop is what runs the sweep, with no sampler or reaper involved.
func TestRecoveryLoopRecordsAMissingHostKey(t *testing.T) {
	fastHostKeyAfterStart(t)
	every := sshHostKeyRecoveryEvery
	sshHostKeyRecoveryEvery = 10 * time.Millisecond
	t.Cleanup(func() { sshHostKeyRecoveryEvery = every })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, mgr, _, _, ws := usageHourFixture(t)
	key := newSSHKey(t).line
	agent := newFakeSSHAgent(t, "inc-9", key)
	mgr.rtFactory = stubFactory{rt: stubRuntime{endpoint: agent.srv.URL, token: "tok"}}
	mgr.sshSigninServed.Store(true)
	if err := mgr.store.BeginSSHIncarnation(ctx, ws.ID, ws.MembershipID, ws.TenantID, "inc-9", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	go mgr.runSSHHostKeyRecovery(ctx)
	waitSSH(t, "the recovery loop to record the key", func() bool {
		w, _, _ := mgr.store.GetSSHWorkspace(ctx, ws.ID)
		return w.HostKey == key
	})
}

// A start carries the previous key over, and /ssh/hostkey does not hand it out as the current one
// until the Agent of this incarnation has been asked: a lookup made while the check is pending is
// refused (503, nonce not spent), also while an old Agent answers first, and the very same request
// works afterwards. A stopped Workspace keeps answering with the key it has.
func TestHostKeyIsNotHandedOutBeforeTheNewStartIsChecked(t *testing.T) {
	fastHostKeyAfterStart(t)
	r := newRelayEnv(t)
	ctx := context.Background()
	keyA := r.agent.hostKey
	keyB := newSSHKey(t).line
	r.recordHostKey(t, keyA) // the earlier start
	if err := r.mgr.store.BeginSSHIncarnation(ctx, r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-2", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	q := r.trustReq()
	h := q.header()
	refused := func(when string) {
		t.Helper()
		rec := r.hostKey(h)
		if rec.Code != http.StatusServiceUnavailable || helperErrCode(t, rec) != "host_key_unverified" || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("%s: %d %s, want 503 host_key_unverified with Retry-After", when, rec.Code, rec.Body)
		}
	}
	refused("right after the start")
	// An old Agent (the previous incarnation) answers first: still not verified.
	r.agent.set("inc-1", keyA)
	rt := stubRuntime{endpoint: r.agent.srv.URL, token: "tok"}
	done := make(chan struct{})
	go func() { r.mgr.recordSSHHostKeyAfterStart(storeWorkspace(r), rt, "inc-2"); close(done) }()
	time.Sleep(100 * time.Millisecond)
	refused("while the old Agent answers")
	r.agent.set("inc-2", keyB)
	<-done
	rec := r.hostKey(h) // the same request: the refusals spent nothing
	var got sshHostKeyWire
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.State != "held" || got.HostKey != "" {
		t.Fatalf("after the check: %d %s, want held with no key", rec.Code, rec.Body)
	}
	// Stopped: the key on record is answered as before, however the last start went.
	if err := r.mgr.store.BeginSSHIncarnation(ctx, r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-3", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if err := r.mgr.store.CloseSSHIncarnation(ctx, r.ws.ID); err != nil {
		t.Fatal(err)
	}
	if rec := r.hostKey(r.trustReq().header()); rec.Code != http.StatusOK {
		t.Errorf("a stopped Workspace: %d %s, want its recorded answer", rec.Code, rec.Body)
	}
	if r.agent.dials.Load() != 0 {
		t.Error("a stream was opened")
	}
}

// The recovery is bounded: loops at once, Workspaces looked at per pass, a doubling wait after a
// failure, and it ends with its parent context.
func TestRecoveryIsBounded(t *testing.T) {
	fastHostKeyAfterStart(t)
	save := [4]any{sshRecoveryMaxLoops, sshRecoveryMaxChecks, sshRecoveryBackoffBase, sshRecoveryBackoffMax}
	t.Cleanup(func() {
		sshRecoveryMaxLoops, sshRecoveryMaxChecks = save[0].(int), save[1].(int)
		sshRecoveryBackoffBase, sshRecoveryBackoffMax = save[2].(time.Duration), save[3].(time.Duration)
	})

	t.Run("backoff doubles up to its cap and a success forgets it", func(t *testing.T) {
		var st sshRecoveryState
		sshRecoveryBackoffBase, sshRecoveryBackoffMax = time.Minute, 5*time.Minute
		now := time.Unix(1000, 0)
		var waits []time.Duration
		for i := 0; i < 5; i++ {
			st.result("k", false, now)
			waits = append(waits, st.backoff["k"].until.Sub(now))
		}
		want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}
		if fmt.Sprint(waits) != fmt.Sprint(want) {
			t.Errorf("waits %v, want %v", waits, want)
		}
		if st.ready("k", now.Add(4*time.Minute)) || !st.ready("k", now.Add(5*time.Minute)) {
			t.Error("ready() does not follow the wait")
		}
		st.result("k", true, now)
		if !st.ready("k", now) {
			t.Error("a success did not clear the wait")
		}
	})

	t.Run("loops at once are capped", func(t *testing.T) {
		var st sshRecoveryState
		sshRecoveryMaxLoops = 2
		if !st.acquire() || !st.acquire() || st.acquire() {
			t.Error("the third loop got in")
		}
		st.release()
		if !st.acquire() {
			t.Error("a released slot is not reusable")
		}
	})

	t.Run("a failed Workspace is not asked again at once, and a pass looks at a few only", func(t *testing.T) {
		r := newRelayEnv(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.mgr.sshSigninServed.Store(true)
		r.mgr.rtFactory = stubFactory{rt: stubRuntime{endpoint: r.agent.srv.URL, token: "tok"}}
		r.agent.set("inc-other", newSSHKey(t).line) // never the incarnation on record: the loop cannot succeed
		sshHostKeyAfterStartBudget = 150 * time.Millisecond
		sshRecoveryBackoffBase, sshRecoveryBackoffMax = time.Hour, time.Hour
		r.mgr.sweepSSHHostKeys(ctx)
		waitSSH(t, "the loop to give up", func() bool { return !r.mgr.sshRecovery.ready(r.ws.ID+"/inc-1", time.Now()) })
		reads := r.agent.identityReads.Load()
		if reads == 0 {
			t.Fatal("the loop never asked the Agent")
		}
		r.mgr.sweepSSHHostKeys(ctx) // inside its wait: nothing is started
		time.Sleep(100 * time.Millisecond)
		if got := r.agent.identityReads.Load(); got != reads {
			t.Errorf("a Workspace inside its wait was asked again: %d -> %d reads", reads, got)
		}
	})

	t.Run("a pass starts nothing past its limits, and its loops end with its context", func(t *testing.T) {
		r := newRelayEnv(t)
		r.mgr.sshSigninServed.Store(true)
		r.mgr.rtFactory = stubFactory{rt: stubRuntime{endpoint: r.agent.srv.URL, token: "tok"}}
		r.agent.set("inc-other", newSSHKey(t).line)
		sshHostKeyAfterStartBudget = time.Minute
		sshRecoveryBackoffBase, sshRecoveryBackoffMax = time.Hour, time.Hour
		for name, set := range map[string]func(){
			"no slot":   func() { sshRecoveryMaxLoops = 0 },
			"no checks": func() { sshRecoveryMaxChecks = 0 },
		} {
			sshRecoveryMaxLoops, sshRecoveryMaxChecks = 4, 16
			set()
			r.mgr.sweepSSHHostKeys(context.Background())
			time.Sleep(60 * time.Millisecond)
			if n := r.agent.identityReads.Load(); n != 0 {
				t.Fatalf("%s: %d Agent reads, want none", name, n)
			}
		}
		sshRecoveryMaxLoops, sshRecoveryMaxChecks = 4, 16
		ctx, cancel := context.WithCancel(context.Background())
		r.mgr.sweepSSHHostKeys(ctx)
		waitSSH(t, "the loop to ask the Agent", func() bool { return r.agent.identityReads.Load() > 0 })
		cancel() // the sweep's context ends the loop, which then counts as a failure
		waitSSH(t, "the loop to end with its parent", func() bool { return !r.mgr.sshRecovery.ready(r.ws.ID+"/inc-1", time.Now()) })
	})

	t.Run("the loops end with the parent context", func(t *testing.T) {
		r := newRelayEnv(t)
		sshHostKeyAfterStartBudget = time.Minute
		r.agent.set("inc-other", newSSHKey(t).line)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan bool, 1)
		go func() {
			done <- r.mgr.sshHostKeyLoop(ctx, storeWorkspace(r), stubRuntime{endpoint: r.agent.srv.URL, token: "tok"}, "inc-1")
		}()
		time.Sleep(50 * time.Millisecond)
		cancel()
		select {
		case ok := <-done:
			if ok {
				t.Error("a cancelled loop reported success")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the loop outlived its parent context")
		}
	})
}

// main.go is one long function that cannot be run in a test, so this reads its source: the
// recovery of a first pin must stay started from there, not from the sampler or the reaper,
// which can be switched off.
func TestMainStartsTheHostKeyRecoveryLoop(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if g, ok := n.(*ast.GoStmt); ok {
			if sel, ok := g.Call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "runSSHHostKeyRecovery" {
				found = true
			}
		}
		return true
	})
	if !found {
		t.Error("main.go no longer starts `go mgr.runSSHHostKeyRecovery(...)`")
	}
}

// --- the install command's channel URL ---------------------------------------------------

// sshChannelCases is the table the Console's test reads too (console/.../sshInstall.test.ts): the
// two checks must agree, because the Console re-checks what this one served.
func sshChannelCases(t *testing.T) (accept, reject []string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/ssh_channel_url_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var c struct{ Accept, Reject []string }
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Accept) < 5 || len(c.Reject) < 30 {
		t.Fatalf("the shared table is nearly empty (%d accepted, %d refused)", len(c.Accept), len(c.Reject))
	}
	return c.Accept, c.Reject
}

func TestSSHChannelURLCases(t *testing.T) {
	accept, reject := sshChannelCases(t)
	reject = append(reject, "https://mirror.example/"+strings.Repeat("a", sshChannelMaxLen), "https://"+strings.Repeat("a", 64)+".example/x")
	for _, in := range accept {
		if got, err := normalizeSSHChannelURL(in); err != nil || got != in {
			t.Errorf("normalize(%q) = %q, %v; want it unchanged", in, got, err)
		}
	}
	for _, in := range reject {
		if got, err := normalizeSSHChannelURL(in); err == nil {
			t.Errorf("normalize(%q) = %q, want an error", in, got)
		}
	}
}

func TestSSHChannelURLNormalizes(t *testing.T) {
	for in, want := range map[string]string{
		"  https://mirror.example/ssh-helper  ": "https://mirror.example/ssh-helper",
		"https://mirror.example/ssh-helper/":    "https://mirror.example/ssh-helper",
		"https://mirror.example/a/b.c_d~e-f///": "https://mirror.example/a/b.c_d~e-f",
		"https://mirror.example/":               "https://mirror.example",
		"https://mirror.example/x\n":            "https://mirror.example/x", // an env file's line end is trimmed
	} {
		if got, err := normalizeSSHChannelURL(in); err != nil || got != want {
			t.Errorf("normalize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestSSHHelperChannelFallsBackAndLogsOnceWithoutTheValue(t *testing.T) {
	var buf strings.Builder
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	for _, c := range []struct{ name, set, want string }{
		{"unset", "", sshHelperDefaultChannel},
		{"spaces only", "   ", sshHelperDefaultChannel},
		{"a mirror", "https://mirror.example/ssh-helper/", "https://mirror.example/ssh-helper"},
	} {
		if got := resolveSSHHelperChannel(c.set); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if buf.Len() != 0 {
		t.Errorf("a usable or unset value logged: %s", buf.String())
	}
	// A bad value, through the route's own constructor, is logged once and the default is served:
	// never the bad value, never an http one. The log carries no part of the value, which may hold
	// credentials or a token.
	r := newRelayEnv(t)
	r.mux = http.NewServeMux()
	const secret = "s3cr3t-token"
	registerSSHDeviceRoutes(r.mux, config{mgr: r.mgr}, time.Now, "https://user:"+secret+"@mirror.example/x?token="+secret)
	if rec := r.console(http.MethodGet, sshHelperInstallPath); !strings.Contains(rec.Body.String(), sshHelperDefaultChannel) || strings.Contains(rec.Body.String(), secret) {
		t.Errorf("a bad value: %s, want the default", rec.Body)
	}
	if n := strings.Count(buf.String(), sshHelperChannelEnv); n != 1 || strings.Contains(buf.String(), secret) || strings.Contains(buf.String(), "mirror.example") ||
		!strings.Contains(buf.String(), "the project's own channel is shown") {
		t.Errorf("log = %q, want one warning that names the setting and not the value", buf.String())
	}
	// The route serves what its constructor resolved, whatever the environment says later.
	t.Setenv(sshHelperChannelEnv, "https://mirror.example/early")
	r.mux = http.NewServeMux()
	registerSSHDeviceRoutes(r.mux, config{mgr: r.mgr}, time.Now, sshSigninSwitchesFromEnv().channel)
	t.Setenv(sshHelperChannelEnv, "https://mirror.example/late")
	if got := r.console(http.MethodGet, sshHelperInstallPath); !strings.Contains(got.Body.String(), "https://mirror.example/early") {
		t.Errorf("the route re-read the environment: %s", got.Body)
	}
}

func TestSSHHelperInstallAnswersTheChannelURL(t *testing.T) {
	for _, c := range []struct{ name, channel, want string }{
		{"the project's own by default", "", sshHelperDefaultChannel},
		{"a mirror", "https://mirror.example/ssh-helper", "https://mirror.example/ssh-helper"},
	} {
		r := newRelayEnv(t)
		r.mux = http.NewServeMux()
		registerSSHDeviceRoutes(r.mux, config{mgr: r.mgr}, time.Now, c.channel)
		rec := r.console(http.MethodGet, sshHelperInstallPath)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got["channel_url"] != c.want {
			t.Errorf("%s: body = %s, want only channel_url %q", c.name, rec.Body, c.want)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: Cache-Control = %q", c.name, cc)
		}
		if rec := r.console(http.MethodPost, sshHelperInstallPath); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: POST = %d, want 405", c.name, rec.Code)
		}
	}
}

func TestSSHHelperInstallIsAPlainText404WhileNotServed(t *testing.T) {
	cfg := oauthTestConfig(t)
	cfg.mgr.publicBaseURL = testBase
	cfg.mgr.store = brandTestStore(t)
	newSSHSigninAPIWith(cfg, sshSigninSwitches{on: false})
	mux := http.NewServeMux()
	registerSSHDeviceRoutes(mux, cfg, time.Now, "")
	chain := cfg.authGate(cfg.mgr.sshSigninGate(browserWriteGate(mux))) // the order main.go builds
	// Plain text, not JSON: the Console tells "not served" from a real fault by that.
	for _, hdr := range []map[string]string{{"Accept": "text/html"}, {}, {"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}} {
		req := httptest.NewRequest(http.MethodGet, testBase+sshHelperInstallPath, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		chain.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") ||
			strings.Contains(rec.Body.String(), "channel_url") {
			t.Errorf("signed-out %v with SSH off: %d %q %q", hdr, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	// Even handed to the route table directly (the gate in front is missing), the route is a 404.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testBase+sshHelperInstallPath, nil))
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "channel_url") {
		t.Errorf("route with SSH off: %d %q", rec.Code, rec.Body)
	}
	// Served, a signed-out caller meets the login like any other API route: no channel for strangers.
	newSSHSigninAPIWith(cfg, sshSigninSwitches{on: true})
	rec = httptest.NewRecorder()
	chain.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testBase+sshHelperInstallPath, nil))
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "channel_url") {
		t.Errorf("signed-out with SSH on: %d %q, want 401", rec.Code, rec.Body)
	}
}

// The answers to a request signed by a live device name its membership and tenant; no other body
// does, and they come from the device's own membership.
func TestSSHHostKeyAnswersNameTheDevicesTenant(t *testing.T) {
	r := newRelayEnv(t)
	check := func(what string, rec *httptest.ResponseRecorder, wantCode int) {
		t.Helper()
		var got struct {
			MembershipID string `json:"membership_id"`
			Tenant       string `json:"tenant"`
		}
		if rec.Code != wantCode || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.MembershipID != r.mem.ID || got.Tenant != r.tenant.Slug {
			t.Errorf("%s: %d %s, want membership %s tenant %s", what, rec.Code, rec.Body, r.mem.ID, r.tenant.Slug)
		}
	}
	check("never started", r.hostKey(r.trustReq().header()), http.StatusConflict)
	r.recordHostKey(t, newSSHKey(t).line)
	check("trusted", r.hostKey(r.trustReq().header()), http.StatusOK)
	if err := r.mgr.store.BeginSSHIncarnation(context.Background(), r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-2", r.clock.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.mgr.store.RecordSSHHostKey(context.Background(), r.ws.ID, "inc-2", newSSHKey(t).line, r.clock.Unix()); err != nil {
		t.Fatal(err)
	}
	check("held", r.hostKey(r.trustReq().header()), http.StatusOK)
	// A request nobody signed names nothing.
	rec := r.hostKey(http.Header{})
	if strings.Contains(rec.Body.String(), "membership_id") || strings.Contains(rec.Body.String(), r.tenant.Slug) {
		t.Errorf("an unsigned request learned the tenant: %s", rec.Body)
	}
	// A device the tenant has switched off for is refused, and the refusal names nothing either.
	r.setRule("ssh_enabled", "0")
	rec = r.hostKey(r.trustReq().header())
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "membership_id") {
		t.Errorf("a refused device: %d %s", rec.Code, rec.Body)
	}
}
