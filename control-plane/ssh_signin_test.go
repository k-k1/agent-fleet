package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const sshTestCallback = "http://127.0.0.1:53682/callback"

type sshEnv struct {
	t      *testing.T
	mgr    *manager
	api    *sshSigninAPI
	mux    *http.ServeMux
	ident  store.Identity
	tenant store.Tenant
	mem    store.Membership
	clock  time.Time
}

func newSSHEnv(t *testing.T, served, optIn bool) *sshEnv {
	t.Helper()
	ctx := context.Background()
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tn, err := st.EnsureDefaultTenant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ident, err := st.UpsertIdentity(ctx, "", "dev-user", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
	if err != nil {
		t.Fatal(err)
	}
	if optIn {
		if err := st.SetTenantSSH(ctx, tn.ID, true, ident.ID, 1); err != nil {
			t.Fatal(err)
		}
	}
	mgr := &manager{
		rts: map[string]cachedRT{}, store: st, authMode: "dev", devUser: "dev-user", emailHeader: "X-Forwarded-Email",
		provisionMode: "auto", defaultTenantID: tn.ID, conns: newConnRegistry(), tenantLogin: newTenantLoginCache(st),
		publicBaseURL: testBase,
	}
	e := &sshEnv{t: t, mgr: mgr, ident: ident, tenant: tn, mem: mem, clock: time.Now()}
	e.api = newSSHSigninAPIWith(config{mgr: mgr, publicBaseURL: testBase, brand: newBrandResolver(brandConfig{}, nil)}, sshSigninSwitches{on: served})
	e.api.now = func() time.Time { return e.clock }
	e.mux = http.NewServeMux()
	e.api.mount(e.mux)
	return e
}

type sshKey struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
	line string
}

func newSSHKey(t *testing.T) sshKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var blob []byte
	for _, part := range [][]byte{[]byte("ssh-ed25519"), pub} {
		blob = binary.BigEndian.AppendUint32(blob, uint32(len(part)))
		blob = append(blob, part...)
	}
	return sshKey{pub, priv, "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)}
}

func (e *sshEnv) request(method, target, body string, hdr map[string]string, ip string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, testBase+target, strings.NewReader(body))
	if body != "" && hdr["Content-Type"] == "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if ip != "" {
		req = req.WithContext(context.WithValue(req.Context(), clientIPKey{}, clientIPInfo{IP: netip.MustParseAddr(ip), OK: true}))
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func sshLoginQuery(k sshKey, mod func(url.Values)) string {
	q := url.Values{"pubkey": {k.line}, "state": {"0123456789abcdef0123"}, "callback": {sshTestCallback},
		"name": {"laptop"}, "os": {"windows"}, "version": {"1.0"}}
	if mod != nil {
		mod(q)
	}
	return sshLoginPath + "?" + q.Encode()
}

var (
	sshTicketRE     = regexp.MustCompile(`name="ticket" value="([^"]+)"`)
	sshMembershipRE = regexp.MustCompile(`name="membership" value="([^"]+)"`)
)

var sameSite = map[string]string{"Origin": testBase, "Sec-Fetch-Site": "same-origin"}

// approve opens the page and presses Allow, returning the redirect's code.
func (e *sshEnv) approve(k sshKey) (code string, rec *httptest.ResponseRecorder) {
	e.t.Helper()
	page := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "")
	if page.Code != http.StatusOK {
		e.t.Fatalf("page: %d %s", page.Code, page.Body)
	}
	ticket, mem := sshTicketRE.FindStringSubmatch(page.Body.String()), sshMembershipRE.FindStringSubmatch(page.Body.String())
	if ticket == nil || mem == nil {
		e.t.Fatalf("no ticket on the page: %s", page.Body)
	}
	rec = e.request(http.MethodPost, sshLoginAllow, url.Values{"ticket": {ticket[1]}, "membership": {mem[1]}}.Encode(), sameSite, "")
	if rec.Code != http.StatusFound {
		return "", rec
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		e.t.Fatal(err)
	}
	if loc.Scheme+"://"+loc.Host+loc.Path != sshTestCallback || loc.Query().Get("state") != "0123456789abcdef0123" {
		e.t.Fatalf("redirected to %q", loc)
	}
	return loc.Query().Get("code"), rec
}

func (e *sshEnv) exchange(k sshKey, code string, mutate func(*sshExchangeRequest)) *httptest.ResponseRecorder {
	req := sshExchangeRequest{Code: code, PublicKey: k.line,
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(k.priv, sshExchangeMessage(code, testBase)))}
	if mutate != nil {
		mutate(&req)
	}
	body, _ := json.Marshal(req)
	return e.request(http.MethodPost, sshLoginExchange, string(body), map[string]string{"Content-Type": "application/json"}, "")
}

func TestSSHSigninIsA404WhileNotServed(t *testing.T) {
	e := newSSHEnv(t, false, true)
	k := newSSHKey(t)
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
		for _, p := range []string{sshLoginPath, sshLoginAllow, sshLoginExchange} {
			if rec := e.request(m, p, "", nil, ""); rec.Code != http.StatusNotFound {
				t.Errorf("%s %s with sign-in off: %d, want 404", m, p, rec.Code)
			}
		}
	}
	if rec := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("the page with sign-in off: %d", rec.Code)
	}
	if e.mgr.sshSigninServed.Load() {
		t.Error("the manager says it serves SSH sign-in")
	}
}

// A signed-out visitor is not sent to the login page for a page that does not exist.
func TestSSHSigninOffIsA404BehindTheAuthGate(t *testing.T) {
	cfg := oauthTestConfig(t)
	cfg.mgr.publicBaseURL = testBase
	cfg.mgr.store = brandTestStore(t)
	api := newSSHSigninAPIWith(cfg, sshSigninSwitches{on: false})
	mux := http.NewServeMux()
	api.mount(mux)
	for _, p := range []string{sshLoginPath, sshLoginAllow} {
		req := httptest.NewRequest(http.MethodGet, testBase+p, nil)
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		cfg.authGate(mux).ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("signed-out %s with sign-in off: %d, want 404", p, rec.Code)
		}
	}
	// Switched on, a signed-out visitor meets the login.
	newSSHSigninAPIWith(cfg, sshSigninSwitches{on: true})
	req := httptest.NewRequest(http.MethodGet, testBase+sshLoginPath, nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	cfg.authGate(mux).ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("signed-out page with sign-in on: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestSSHSigninNeedsHTTPS(t *testing.T) {
	e := newSSHEnv(t, true, true)
	e.mgr.publicBaseURL = "http://af.example.com"
	api := newSSHSigninAPIWith(config{mgr: e.mgr, brand: newBrandResolver(brandConfig{}, nil)}, sshSigninSwitches{on: true})
	if api.served {
		t.Error("served over plain http")
	}
}

func TestParseSSHRequest(t *testing.T) {
	k := newSSHKey(t)
	other := newSSHKey(t)
	cases := map[string]struct {
		mod  func(url.Values)
		want bool
	}{
		"valid":                 {nil, true},
		"another loopback port": {func(q url.Values) { q.Set("callback", "http://127.0.0.1:49999/callback") }, true},
		"key with a comment":    {func(q url.Values) { q.Set("pubkey", k.line+" me@host") }, false},
		"key with options":      {func(q url.Values) { q.Set("pubkey", `command="x" `+k.line) }, false},
		"two keys":              {func(q url.Values) { q.Set("pubkey", k.line+"\n"+other.line) }, false},
		"rsa":                   {func(q url.Values) { q.Set("pubkey", "ssh-rsa AAAAB3NzaC1yc2E=") }, false},
		"short state":           {func(q url.Values) { q.Set("state", "short") }, false},
		"state with symbols":    {func(q url.Values) { q.Set("state", "0123456789abcdef012&") }, false},
		"localhost":             {func(q url.Values) { q.Set("callback", "http://localhost:53682/callback") }, false},
		"https callback":        {func(q url.Values) { q.Set("callback", "https://127.0.0.1:53682/callback") }, false},
		"other host":            {func(q url.Values) { q.Set("callback", "http://127.0.0.2:53682/callback") }, false},
		"another path":          {func(q url.Values) { q.Set("callback", "http://127.0.0.1:53682/other") }, false},
		"query on callback":     {func(q url.Values) { q.Set("callback", sshTestCallback+"?x=1") }, false},
		"userinfo":              {func(q url.Values) { q.Set("callback", "http://a@127.0.0.1:53682/callback") }, false},
		"privileged port":       {func(q url.Values) { q.Set("callback", "http://127.0.0.1:80/callback") }, false},
		"port too high":         {func(q url.Values) { q.Set("callback", "http://127.0.0.1:99999/callback") }, false},
		"leading zero port":     {func(q url.Values) { q.Set("callback", "http://127.0.0.1:05368/callback") }, false},
		"no callback":           {func(q url.Values) { q.Del("callback") }, false},
		"repeated parameter":    {func(q url.Values) { q.Add("state", "fedcba9876543210fedc") }, false},
	}
	for name, c := range cases {
		q := url.Values{"pubkey": {k.line}, "state": {"0123456789abcdef0123"}, "callback": {sshTestCallback}}
		if c.mod != nil {
			c.mod(q)
		}
		if _, ok := parseSSHRequest(q); ok != c.want {
			t.Errorf("%s: accepted=%v, want %v", name, ok, c.want)
		}
	}
	// Labels are bounded and stripped of control characters.
	q := url.Values{"pubkey": {k.line}, "state": {"0123456789abcdef0123"}, "callback": {sshTestCallback},
		"name": {"a\x1b[31m" + strings.Repeat("x", 200)}}
	req, ok := parseSSHRequest(q)
	if !ok || strings.ContainsRune(req.name, 0x1b) || len([]rune(req.name)) != sshMaxFieldRunes {
		t.Errorf("name = %q", req.name)
	}
}

func TestSSHSigninRegistersADevice(t *testing.T) {
	e := newSSHEnv(t, true, true)
	k := newSSHKey(t)
	page := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "")
	if page.Code != http.StatusOK {
		t.Fatalf("page: %d %s", page.Code, page.Body)
	}
	body := page.Body.String()
	for _, want := range []string{"SHA256:", "laptop", "dev-user", "127.0.0.1:53682"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for h, want := range map[string]string{"X-Frame-Options": "DENY", "Cache-Control": "no-store"} {
		if got := page.Header().Get(h); !strings.Contains(got, want) {
			t.Errorf("%s = %q", h, got)
		}
	}
	if csp := page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP = %q", csp)
	}

	code, rec := e.approve(k)
	if code == "" {
		t.Fatalf("no code: %d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("the redirect's headers: %v", rec.Header())
	}
	ex := e.exchange(k, code, nil)
	if ex.Code != http.StatusOK {
		t.Fatalf("exchange: %d %s", ex.Code, ex.Body)
	}
	var out sshExchangeResponse
	if err := json.Unmarshal(ex.Body.Bytes(), &out); err != nil || out.DeviceID == "" || !strings.HasPrefix(out.Fingerprint, "SHA256:") {
		t.Fatalf("response %s: %v", ex.Body, err)
	}
	d, ok, err := e.mgr.store.GetLiveSSHDevice(context.Background(), out.DeviceID, e.clock.Unix()+1)
	if err != nil || !ok || d.PublicKey != k.line || d.Name != "laptop" || d.MembershipID != e.mem.ID {
		t.Fatalf("device = %+v ok=%v err=%v", d, ok, err)
	}
	if want := e.clock.Add(sshDeviceIdle).Unix(); d.IdleExpiresAt != want {
		t.Errorf("idle deadline = %d, want %d", d.IdleExpiresAt, want)
	}
}

func TestSSHSigninRefusesWhatItShould(t *testing.T) {
	k := newSSHKey(t)
	t.Run("tenant not opted in", func(t *testing.T) {
		e := newSSHEnv(t, true, false)
		if rec := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, ""); rec.Code != http.StatusForbidden {
			t.Errorf("page: %d", rec.Code)
		}
		var n int
		if err := e.mgr.store.(*store.SQL).DB().QueryRow(`SELECT COUNT(*) FROM ssh_approval`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%d approval rows (%v)", n, err)
		}
	})
	t.Run("a bad request", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		if rec := e.request(http.MethodGet, sshLoginQuery(k, func(q url.Values) { q.Set("callback", "http://evil.example/callback") }), "", nil, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("page: %d", rec.Code)
		}
	})
	t.Run("a cross-site Allow", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		page := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "")
		ticket, mem := sshTicketRE.FindStringSubmatch(page.Body.String())[1], sshMembershipRE.FindStringSubmatch(page.Body.String())[1]
		form := url.Values{"ticket": {ticket}, "membership": {mem}}.Encode()
		for _, hdr := range []map[string]string{
			{"Origin": "https://evil.example"},
			{"Sec-Fetch-Site": "cross-site"},
		} {
			if rec := e.request(http.MethodPost, sshLoginAllow, form, hdr, ""); rec.Code != http.StatusForbidden {
				t.Errorf("%v: %d, want 403", hdr, rec.Code)
			}
		}
		// The ticket was not spent by the refused attempts.
		if rec := e.request(http.MethodPost, sshLoginAllow, form, sameSite, ""); rec.Code != http.StatusFound {
			t.Errorf("the owner's Allow after them: %d", rec.Code)
		}
		// And it works once.
		if rec := e.request(http.MethodPost, sshLoginAllow, form, sameSite, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("a second Allow with the same ticket: %d, want 400", rec.Code)
		}
	})
	t.Run("an unknown ticket or membership", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		page := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "")
		ticket, mem := sshTicketRE.FindStringSubmatch(page.Body.String())[1], sshMembershipRE.FindStringSubmatch(page.Body.String())[1]
		for _, form := range []url.Values{
			{"ticket": {"nope"}, "membership": {mem}},
			{"ticket": {ticket}, "membership": {"not-mine"}},
			{"ticket": {ticket}},
			{"membership": {mem}},
		} {
			if rec := e.request(http.MethodPost, sshLoginAllow, form.Encode(), sameSite, ""); rec.Code == http.StatusFound {
				t.Errorf("%v was accepted", form)
			}
		}
	})
	t.Run("cancel", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		page := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "")
		ticket, mem := sshTicketRE.FindStringSubmatch(page.Body.String())[1], sshMembershipRE.FindStringSubmatch(page.Body.String())[1]
		rec := e.request(http.MethodPost, sshLoginAllow, url.Values{"ticket": {ticket}, "membership": {mem}, "action": {"cancel"}}.Encode(), sameSite, "")
		if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" {
			t.Errorf("cancel: %d %q", rec.Code, rec.Header().Get("Location"))
		}
	})
	t.Run("too many pages", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		var last int
		for i := 0; i <= sshPagesPerHour; i++ {
			last = e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "").Code
		}
		if last != http.StatusTooManyRequests {
			t.Errorf("page %d: %d, want 429", sshPagesPerHour+1, last)
		}
	})
}

// The network rule is read for this decision, fails closed, and exempts nobody.
func TestSSHSigninAppliesTheTenantNetworkRule(t *testing.T) {
	k := newSSHKey(t)
	ctx := context.Background()
	for name, c := range map[string]struct {
		cidrs string
		ip    string
		want  int
	}{
		"no rule":            {"", "203.0.113.9", http.StatusOK},
		"inside the rule":    {"203.0.113.0/24", "203.0.113.9", http.StatusOK},
		"outside the rule":   {"198.51.100.0/24", "203.0.113.9", http.StatusForbidden},
		"address unknown":    {"198.51.100.0/24", "", http.StatusForbidden},
		"a rule that breaks": {"not a cidr", "203.0.113.9", http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSHEnv(t, true, true)
			if err := e.mgr.store.SetTenantAllowedCIDRs(ctx, e.tenant.ID, c.cidrs); err != nil {
				t.Skipf("the store refuses the rule: %v", err) // an unparsable one cannot be stored: nothing to test
			}
			if rec := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, c.ip); rec.Code != c.want {
				t.Errorf("page: %d, want %d", rec.Code, c.want)
			}
		})
	}
	// The rule is read when it is needed: no cache keeps a lifted or added rule from taking effect.
	e := newSSHEnv(t, true, true)
	if rec := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "203.0.113.9"); rec.Code != http.StatusOK {
		t.Fatalf("before the rule: %d", rec.Code)
	}
	if err := e.mgr.store.SetTenantAllowedCIDRs(ctx, e.tenant.ID, "198.51.100.0/24"); err != nil {
		t.Fatal(err)
	}
	if rec := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "203.0.113.9"); rec.Code != http.StatusForbidden {
		t.Errorf("right after the rule was added: %d, want 403", rec.Code)
	}
	// The rule applies to the approval too, not only to the page.
	if err := e.mgr.store.SetTenantAllowedCIDRs(ctx, e.tenant.ID, ""); err != nil {
		t.Fatal(err)
	}
	page := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "203.0.113.9")
	ticket, mem := sshTicketRE.FindStringSubmatch(page.Body.String())[1], sshMembershipRE.FindStringSubmatch(page.Body.String())[1]
	if err := e.mgr.store.SetTenantAllowedCIDRs(ctx, e.tenant.ID, "198.51.100.0/24"); err != nil {
		t.Fatal(err)
	}
	if rec := e.request(http.MethodPost, sshLoginAllow, url.Values{"ticket": {ticket}, "membership": {mem}}.Encode(), sameSite, "203.0.113.9"); rec.Code == http.StatusFound {
		t.Error("Allow from outside the rule was accepted")
	}
}

func TestSSHExchangeNeedsTheApprovedKeyToSign(t *testing.T) {
	k, thief := newSSHKey(t), newSSHKey(t)
	e := newSSHEnv(t, true, true)
	code, _ := e.approve(k)
	other, otherRec := e.approve(newSSHKey(t))
	if code == "" || other == "" {
		t.Fatalf("no codes: %d", otherRec.Code)
	}
	bad := func(name string, mutate func(*sshExchangeRequest)) {
		t.Helper()
		if rec := e.exchange(k, code, mutate); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", name, rec.Code, rec.Body)
		}
	}
	bad("a signature by another key", func(r *sshExchangeRequest) {
		r.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(thief.priv, sshExchangeMessage(code, testBase)))
	})
	bad("a signature for another deployment", func(r *sshExchangeRequest) {
		r.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(k.priv, sshExchangeMessage(code, "https://other.example")))
	})
	bad("a signature without the purpose", func(r *sshExchangeRequest) {
		r.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(k.priv, []byte(code+"\n"+testBase)))
	})
	bad("a signature for another code", func(r *sshExchangeRequest) {
		r.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(k.priv, sshExchangeMessage(other, testBase)))
	})
	bad("no signature", func(r *sshExchangeRequest) { r.Signature = "" })
	bad("a short signature", func(r *sshExchangeRequest) { r.Signature = base64.StdEncoding.EncodeToString([]byte("x")) })
	bad("a key that is not ed25519", func(r *sshExchangeRequest) { r.PublicKey = "ssh-rsa AAAA" })
	bad("no code", func(r *sshExchangeRequest) { r.Code = "" })
	// The thief signs their own key for the victim's code: the signature is good, the key is not
	// the approved one, and the code is spent for it.
	if rec := e.exchange(thief, code, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("another key with a valid signature: %d", rec.Code)
	}
	if rec := e.exchange(k, code, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("the code after a wrong key was tried: %d, want it spent", rec.Code)
	}
	// An unknown field or a body that is not JSON.
	for _, body := range []string{`{"code":"x","extra":1}`, `not json`, strings.Repeat("a", sshMaxExchangeBytes+1)} {
		if rec := e.request(http.MethodPost, sshLoginExchange, body, map[string]string{"Content-Type": "application/json"}, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("body %.20q: %d", body, rec.Code)
		}
	}
}

func TestSSHExchangeCodeWorksOnceAndAReplayRevokes(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	code, _ := e.approve(k)
	ex := e.exchange(k, code, nil)
	if ex.Code != http.StatusOK {
		t.Fatalf("first exchange: %d %s", ex.Code, ex.Body)
	}
	var out sshExchangeResponse
	_ = json.Unmarshal(ex.Body.Bytes(), &out)
	if rec := e.exchange(k, code, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("replay: %d", rec.Code)
	}
	if _, ok, _ := e.mgr.store.GetLiveSSHDevice(context.Background(), out.DeviceID, e.clock.Unix()+1); ok {
		t.Error("a replayed code left its device live")
	}
}

func TestSSHExchangeCodeExpires(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	code, _ := e.approve(k)
	e.clock = e.clock.Add(sshCodeTTL + time.Second)
	if rec := e.exchange(k, code, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("an expired code: %d", rec.Code)
	}
}

func TestSSHExchangeAfterTheTenantTurnsOffOrTheMemberLeaves(t *testing.T) {
	ctx := context.Background()
	k := newSSHKey(t)
	for name, off := range map[string]func(*sshEnv){
		"tenant opt-out": func(e *sshEnv) {
			if err := e.mgr.store.SetTenantSSH(ctx, e.tenant.ID, false, e.ident.ID, 1); err != nil {
				e.t.Fatal(err)
			}
		},
		"member deactivated": func(e *sshEnv) {
			if err := e.mgr.store.SetMembershipStatus(ctx, e.mem.ID, "inactive"); err != nil {
				e.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSHEnv(t, true, true)
			code, _ := e.approve(k)
			off(e)
			if rec := e.exchange(k, code, nil); rec.Code == http.StatusOK {
				t.Errorf("the exchange registered a device after the %s", name)
			}
		})
	}
}

func TestSSHExchangeIsRateLimited(t *testing.T) {
	e := newSSHEnv(t, true, true)
	k := newSSHKey(t)
	var last int
	for i := 0; i <= sshExchangesPerHour; i++ {
		last = e.exchange(k, "afssh_code_"+strings.Repeat("a", 10), nil).Code
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("exchange %d: %d, want 429", sshExchangesPerHour+1, last)
	}
}

var _ = bytes.NewReader
