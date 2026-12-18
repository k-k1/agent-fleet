package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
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
	failLogout, failRevoke error
	getDevice              *atomic.Int32
}

func (s helperStore) LogoutSSHDevice(ctx context.Context, d, n string, e int64, c func() int64) (bool, error) {
	if s.failLogout != nil {
		return false, s.failLogout
	}
	return s.Store.LogoutSSHDevice(ctx, d, n, e, c)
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
	cancel := func() {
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
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"state":"held"}` {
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
	registerSSHDeviceRoutes(r.mux, config{mgr: r.mgr}, func() time.Time { return r.clock })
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
	c := r.open(t)
	if rec := r.console(http.MethodDelete, sshDevicesPath+"/"+r.device); rec.Code != http.StatusNoContent {
		t.Fatalf("own device: %d %s", rec.Code, rec.Body)
	}
	if r.deviceRow(t).RevokedAt == 0 || r.auditCount(t, "ssh.device.revoke") != 1 {
		t.Error("the device was not revoked and audited")
	}
	if !ends(c, 2*time.Second) {
		t.Error("a stream outlived the revocation")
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
