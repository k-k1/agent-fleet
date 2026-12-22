package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/edwards25519"

	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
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
	// provider is the sign-in provider the signed-in member's requests carry.
	provider string
}

func newSSHEnv(t *testing.T, served, optIn bool) *sshEnv {
	t.Helper()
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return newSSHEnvOn(t, st, served, optIn)
}

// newSSHEnvOn is newSSHEnv on a database the caller opened, SQLite or Postgres, and closes.
func newSSHEnvOn(t *testing.T, st *store.SQL, served, optIn bool) *sshEnv {
	t.Helper()
	ctx := context.Background()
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
	if e.provider != "" && !strings.HasPrefix(target, sshLoginExchange) {
		req = req.WithContext(withLoginRef(req.Context(), loginRef{provider: e.provider}))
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

// exchange is exchangeFrom with no known source address.
func (e *sshEnv) exchange(k sshKey, code string, mutate func(*sshExchangeRequest)) *httptest.ResponseRecorder {
	return e.exchangeFrom(k, code, "", mutate)
}

func (e *sshEnv) exchangeFrom(k sshKey, code, ip string, mutate func(*sshExchangeRequest)) *httptest.ResponseRecorder {
	req := sshExchangeRequest{Code: code, PublicKey: k.line,
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(k.priv, sshExchangeMessage(code, testBase)))}
	if mutate != nil {
		mutate(&req)
	}
	body, _ := json.Marshal(req)
	return e.request(http.MethodPost, sshLoginExchange, string(body), map[string]string{"Content-Type": "application/json"}, ip)
}

// setRule stores a tenant rule the store's own setters would not let through.
func (e *sshEnv) setRule(column, value string) {
	e.t.Helper()
	if _, err := e.mgr.store.(*store.SQL).DB().Exec(`UPDATE tenant SET `+column+`=? WHERE id=?`, value, e.tenant.ID); err != nil {
		e.t.Fatal(err)
	}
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
		// Through the browser write gate as well, from another origin: not the gate's 403.
		for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			req := httptest.NewRequest(m, testBase+p, strings.NewReader("a=b"))
			req.Header.Set("Origin", "https://evil.example")
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			cfg.authGate(browserWriteGate(mux)).ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Errorf("cross-origin %s %s with sign-in off: %d, want 404", m, p, rec.Code)
			}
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
		"valid":                       {nil, true},
		"another loopback port":       {func(q url.Values) { q.Set("callback", "http://127.0.0.1:49999/callback") }, true},
		"key with a comment":          {func(q url.Values) { q.Set("pubkey", k.line+" me@host") }, false},
		"key with options":            {func(q url.Values) { q.Set("pubkey", `command="x" `+k.line) }, false},
		"two keys":                    {func(q url.Values) { q.Set("pubkey", k.line+"\n"+other.line) }, false},
		"rsa":                         {func(q url.Values) { q.Set("pubkey", "ssh-rsa AAAAB3NzaC1yc2E=") }, false},
		"short state":                 {func(q url.Values) { q.Set("state", "short") }, false},
		"state with symbols":          {func(q url.Values) { q.Set("state", "0123456789abcdef012&") }, false},
		"localhost":                   {func(q url.Values) { q.Set("callback", "http://localhost:53682/callback") }, false},
		"https callback":              {func(q url.Values) { q.Set("callback", "https://127.0.0.1:53682/callback") }, false},
		"other host":                  {func(q url.Values) { q.Set("callback", "http://127.0.0.2:53682/callback") }, false},
		"another path":                {func(q url.Values) { q.Set("callback", "http://127.0.0.1:53682/other") }, false},
		"query on callback":           {func(q url.Values) { q.Set("callback", sshTestCallback+"?x=1") }, false},
		"userinfo":                    {func(q url.Values) { q.Set("callback", "http://a@127.0.0.1:53682/callback") }, false},
		"privileged port":             {func(q url.Values) { q.Set("callback", "http://127.0.0.1:80/callback") }, false},
		"port too high":               {func(q url.Values) { q.Set("callback", "http://127.0.0.1:99999/callback") }, false},
		"leading zero port":           {func(q url.Values) { q.Set("callback", "http://127.0.0.1:05368/callback") }, false},
		"no callback":                 {func(q url.Values) { q.Del("callback") }, false},
		"repeated parameter":          {func(q url.Values) { q.Add("state", "fedcba9876543210fedc") }, false},
		"a tenant slug":               {func(q url.Values) { q.Set("tenant_slug", "team-a") }, true},
		"a one-letter slug":           {func(q url.Values) { q.Set("tenant_slug", "a") }, true},
		"an upper-case slug":          {func(q url.Values) { q.Set("tenant_slug", "Team-A") }, false},
		"a slug with a slash":         {func(q url.Values) { q.Set("tenant_slug", "team/a") }, false},
		"a slug that is too long":     {func(q url.Values) { q.Set("tenant_slug", strings.Repeat("a", 41)) }, false},
		"a slug with a dash end":      {func(q url.Values) { q.Set("tenant_slug", "team-") }, false},
		"both selectors":              {func(q url.Values) { q.Set("tenant_slug", "team-a"); q.Set("tenant", "mem_1") }, false},
		"a repeated slug":             {func(q url.Values) { q.Add("tenant_slug", "team-a"); q.Add("tenant_slug", "team-b") }, false},
		"an empty slug":               {func(q url.Values) { q.Set("tenant_slug", "") }, false},
		"a slug with an empty tenant": {func(q url.Values) { q.Set("tenant_slug", "team-a"); q.Set("tenant", "") }, false},
		"an empty tenant alone":       {func(q url.Values) { q.Set("tenant", "") }, true},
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
			e.setRule("allowed_cidrs", c.cidrs)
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
	// Someone who has the code signs it with their own key: the signature is good, the key is not
	// the approved one. It changes nothing: the member's own exchange still works.
	if rec := e.exchange(thief, code, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("another key with a valid signature: %d", rec.Code)
	}
	if rec := e.exchange(k, code, nil); rec.Code != http.StatusOK {
		t.Errorf("the member's exchange after a stranger tried the code: %d %s, want it unspent", rec.Code, rec.Body)
	}
	// The same request that works, with one field more, is refused.
	k2 := newSSHKey(t) // k is registered by now, and a key registers once
	fresh, _ := e.approve(k2)
	signed, _ := json.Marshal(sshExchangeRequest{Code: fresh, PublicKey: k2.line,
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(k2.priv, sshExchangeMessage(fresh, testBase)))})
	withExtra := strings.TrimSuffix(string(signed), "}") + `,"extra":1}`
	if rec := e.request(http.MethodPost, sshLoginExchange, withExtra, map[string]string{"Content-Type": "application/json"}, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d, want 400", rec.Code)
	}
	if rec := e.exchange(k2, fresh, nil); rec.Code != http.StatusOK {
		t.Errorf("the same request without it: %d %s, want 200 (so the refusal above was the field)", rec.Code, rec.Body)
	}
	// A body that is not JSON, or too large.
	for _, body := range []string{`not json`, strings.Repeat("a", sshMaxExchangeBytes+1)} {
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
	if err := json.Unmarshal(ex.Body.Bytes(), &out); err != nil || out.DeviceID == "" {
		t.Fatalf("response %s: %v", ex.Body, err)
	}
	ctx := context.Background()
	if _, ok, err := e.mgr.store.GetLiveSSHDevice(ctx, out.DeviceID, e.clock.Unix()+1); err != nil || !ok {
		t.Fatalf("the device is not live before the replay (%v)", err)
	}
	if rec := e.exchange(k, code, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("replay: %d", rec.Code)
	}
	if _, ok, err := e.mgr.store.GetLiveSSHDevice(ctx, out.DeviceID, e.clock.Unix()+1); err != nil || ok {
		t.Errorf("a replayed code left its device live (%v)", err)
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

// Whoever holds the code but not the approved key can neither spend it nor revoke the device
// that came of it.
func TestSSHExchangeByAStrangerChangesNothing(t *testing.T) {
	k, thief := newSSHKey(t), newSSHKey(t)
	e := newSSHEnv(t, true, true)
	ctx := context.Background()
	code, _ := e.approve(k)
	ex := e.exchange(k, code, nil)
	if ex.Code != http.StatusOK {
		t.Fatalf("exchange: %d", ex.Code)
	}
	var out sshExchangeResponse
	if err := json.Unmarshal(ex.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	// The code is spent now. A stranger who read it from a history replays it with their own key.
	if rec := e.exchange(thief, code, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("a stranger's replay: %d", rec.Code)
	}
	if _, ok, err := e.mgr.store.GetLiveSSHDevice(ctx, out.DeviceID, e.clock.Unix()+1); err != nil || !ok {
		t.Errorf("a stranger's replay revoked the device (%v)", err)
	}
	// The approved key's own replay is what revokes.
	if rec := e.exchange(k, code, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("the key holder's replay: %d", rec.Code)
	}
	if _, ok, _ := e.mgr.store.GetLiveSSHDevice(ctx, out.DeviceID, e.clock.Unix()+1); ok {
		t.Error("the key holder's replay left the device live")
	}
}

// The tenant's network rule applies to the exchange too, from the address that request comes from.
func TestSSHExchangeAppliesTheNetworkRuleAndTheProvider(t *testing.T) {
	k := newSSHKey(t)
	ctx := context.Background()
	t.Run("another network", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		e.setRule("allowed_cidrs", "203.0.113.0/24")
		page := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "203.0.113.9")
		ticket, mem := sshTicketRE.FindStringSubmatch(page.Body.String())[1], sshMembershipRE.FindStringSubmatch(page.Body.String())[1]
		rec := e.request(http.MethodPost, sshLoginAllow, url.Values{"ticket": {ticket}, "membership": {mem}}.Encode(), sameSite, "203.0.113.9")
		if rec.Code != http.StatusFound {
			t.Fatalf("allow: %d", rec.Code)
		}
		loc, _ := url.Parse(rec.Header().Get("Location"))
		code := loc.Query().Get("code")
		for _, ip := range []string{"198.51.100.7", ""} {
			if ex := e.exchangeFrom(k, code, ip, nil); ex.Code != http.StatusForbidden {
				t.Errorf("exchange from %q: %d %s, want 403", ip, ex.Code, ex.Body)
			}
		}
		// A refusal spends nothing: from the allowed network the same code works.
		if ex := e.exchangeFrom(k, code, "203.0.113.9", nil); ex.Code != http.StatusOK {
			t.Errorf("exchange from the allowed network: %d %s", ex.Code, ex.Body)
		}
	})
	t.Run("a rule added between approval and exchange", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		code, _ := e.approve(k)
		e.setRule("allowed_cidrs", "198.51.100.0/24")
		if ex := e.exchangeFrom(k, code, "203.0.113.9", nil); ex.Code != http.StatusForbidden {
			t.Errorf("exchange after the rule was added: %d, want 403", ex.Code)
		}
	})
	t.Run("a provider rule", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		if err := e.mgr.store.SetTenantLogin(ctx, e.tenant.ID, "github", "", "", ""); err != nil {
			t.Fatal(err)
		}
		e.provider = "google"
		if rec := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, ""); rec.Code != http.StatusForbidden {
			t.Errorf("page with the wrong provider: %d, want 403", rec.Code)
		}
		e.provider = "github"
		code, rec := e.approve(k)
		if code == "" {
			t.Fatalf("approve: %d", rec.Code)
		}
		// The exchange has no session: it passes on the provider kept on the code.
		code2, rec2 := e.approve(newSSHKey(t))
		if code2 == "" {
			t.Fatalf("approve: %d", rec2.Code)
		}
		k2 := newSSHKey(t)
		code3, _ := e.approve(k2)
		if ex := e.exchange(k2, code3, nil); ex.Code != http.StatusOK {
			t.Errorf("exchange with an allowed stored provider: %d %s", ex.Code, ex.Body)
		}
		// The administrator changes the rule before the exchange: the provider the member
		// approved with is what is checked, against the rule now in force.
		if err := e.mgr.store.SetTenantLogin(ctx, e.tenant.ID, "google", "", "", ""); err != nil {
			t.Fatal(err)
		}
		if ex := e.exchange(k, code, nil); ex.Code != http.StatusForbidden {
			t.Errorf("exchange after the provider rule changed: %d %s, want 403", ex.Code, ex.Body)
		}
	})
}

// One source address range is one bucket however many addresses it uses.
func TestSSHExchangeRateLimitKeysOnTheSource(t *testing.T) {
	e := newSSHEnv(t, true, true)
	k := newSSHKey(t)
	var last int
	for i := 0; i <= sshExchangesPerHour; i++ {
		// A different address of the same /64 each time.
		last = e.exchangeFrom(k, "afssh_code_x", "2001:db8:1:2::"+strconv.Itoa(i+1), nil).Code
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("exchange %d from one /64: %d, want 429", sshExchangesPerHour+1, last)
	}
	if rec := e.exchangeFrom(k, "afssh_code_x", "2001:db8:9:9::1", nil); rec.Code == http.StatusTooManyRequests {
		t.Error("another network shares the limit")
	}
}

// withTenant adds the chooser's tenant parameter to the page query.
func withTenant(k sshKey, membership string) string {
	return sshLoginQuery(k, func(q url.Values) { q.Set("tenant", membership) })
}

// addTenant gives the member another opted-in membership.
func (e *sshEnv) addTenant() store.Membership {
	e.t.Helper()
	ctx := context.Background()
	tn, err := e.mgr.store.CreateTenant(ctx, "extra-"+store.NewID()[:8], "Extra")
	if err != nil {
		e.t.Fatal(err)
	}
	mem, err := e.mgr.store.EnsureMembership(ctx, e.ident.ID, tn.ID, "member")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.mgr.store.SetTenantSSH(ctx, tn.ID, true, e.ident.ID, 1); err != nil {
		e.t.Fatal(err)
	}
	return mem
}

func (e *sshEnv) approvalRows() int {
	var n int
	if err := e.mgr.store.(*store.SQL).DB().QueryRow(`SELECT COUNT(*) FROM ssh_approval`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// With more than one tenant the page asks which, and writes nothing; the choice opens the
// approval page for that tenant alone, with its one ticket.
func TestSSHSigninAsksWhichTenantWhenThereAreSeveral(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	mem2 := e.addTenant()
	page := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "")
	if page.Code != http.StatusOK || sshTicketRE.MatchString(page.Body.String()) {
		t.Fatalf("the chooser: %d, ticket on it: %v", page.Code, sshTicketRE.MatchString(page.Body.String()))
	}
	if n := e.approvalRows(); n != 0 {
		t.Errorf("the chooser wrote %d rows", n)
	}
	for _, mid := range []string{e.mem.ID, mem2.ID} {
		if !strings.Contains(page.Body.String(), "tenant="+mid) {
			t.Errorf("no link for membership %s", mid)
		}
	}
	// One of them, by its link.
	chosen := e.request(http.MethodGet, withTenant(k, mem2.ID), "", nil, "")
	if chosen.Code != http.StatusOK || len(sshTicketRE.FindAllString(chosen.Body.String(), -1)) != 1 {
		t.Fatalf("the approval page: %d", chosen.Code)
	}
	if got := sshMembershipRE.FindStringSubmatch(chosen.Body.String())[1]; got != mem2.ID {
		t.Errorf("the ticket is for %s, want %s", got, mem2.ID)
	}
	if n := e.approvalRows(); n != 1 {
		t.Errorf("%d rows, want one ticket", n)
	}
	// A tenant that is not the member's, or not eligible, is not offered.
	if rec := e.request(http.MethodGet, withTenant(k, "not-mine"), "", nil, ""); sshTicketRE.MatchString(rec.Body.String()) {
		t.Error("a ticket for a membership that is not the member's")
	}
}

// Nobody is left out by a cap: the tenth of ten opted-in tenants can be chosen.
func TestSSHSigninOffersEveryTenant(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	var last store.Membership
	for i := 0; i < 9; i++ {
		last = e.addTenant()
	}
	page := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "")
	if got := strings.Count(page.Body.String(), "tenant="); got != 10 {
		t.Errorf("%d tenants offered, want 10", got)
	}
	chosen := e.request(http.MethodGet, withTenant(k, last.ID), "", nil, "")
	if m := sshMembershipRE.FindStringSubmatch(chosen.Body.String()); m == nil || m[1] != last.ID {
		t.Errorf("the last tenant could not be chosen: %d", chosen.Code)
	}
}

// A ticket made for one membership does not work with another membership of the same member.
func TestSSHAllowRefusesATicketForAnotherMembership(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	mem2 := e.addTenant()
	page := func(mid string) (ticket, membership string) {
		body := e.request(http.MethodGet, withTenant(k, mid), "", nil, "").Body.String()
		return sshTicketRE.FindStringSubmatch(body)[1], sshMembershipRE.FindStringSubmatch(body)[1]
	}
	t1, m1 := page(e.mem.ID)
	_, m2 := page(mem2.ID)
	swapped := url.Values{"ticket": {t1}, "membership": {m2}}.Encode()
	if rec := e.request(http.MethodPost, sshLoginAllow, swapped, sameSite, ""); rec.Code == http.StatusFound {
		t.Error("a ticket was used with another membership of the same member")
	}
	own := url.Values{"ticket": {t1}, "membership": {m1}}.Encode()
	if rec := e.request(http.MethodPost, sshLoginAllow, own, sameSite, ""); rec.Code != http.StatusFound {
		t.Errorf("the ticket with its own membership: %d (a swapped attempt must not have spent it)", rec.Code)
	}
}

// Keys of small or mixed order verify signatures nobody made, so they are not approved.
func TestSSHKeysOfSmallOrderAreRefused(t *testing.T) {
	line := func(raw []byte) string {
		var blob []byte
		for _, part := range [][]byte{[]byte("ssh-ed25519"), raw} {
			blob = binary.BigEndian.AppendUint32(blob, uint32(len(part)))
			blob = append(blob, part...)
		}
		return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)
	}
	hexKey := func(h string) []byte {
		b := make([]byte, len(h)/2)
		for i := range b {
			v, _ := strconv.ParseUint(h[2*i:2*i+2], 16, 8)
			b[i] = byte(v)
		}
		return b
	}
	for name, h := range map[string]string{
		"identity":                 "0100000000000000000000000000000000000000000000000000000000000000",
		"order 4 (y = 0)":          "0000000000000000000000000000000000000000000000000000000000000000",
		"order 2":                  "ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"order 8":                  "26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05",
		"another of order 8":       "c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a",
		"identity, not canonical":  "eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"not a point on the curve": "0200000000000000000000000000000000000000000000000000000000000000",
	} {
		if _, _, _, ok := parseSSHEd25519(line(hexKey(h))); ok {
			t.Errorf("%s was accepted", name)
		}
	}
	// And the keys the helper really makes pass.
	for i := 0; i < 20; i++ {
		if _, _, _, ok := parseSSHEd25519(newSSHKey(t).line); !ok {
			t.Fatal("a generated key was refused")
		}
	}
	// A prime-order point plus a small-order one is refused too.
	k := newSSHKey(t)
	mixed := addTorsion(t, k.pub, hexKey("26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05"))
	if _, _, _, ok := parseSSHEd25519(line(mixed)); ok {
		t.Error("a key with a torsion component was accepted")
	}
}

func TestSSHOriginIsNormalised(t *testing.T) {
	for in, want := range map[string]string{
		"https://af.example.com":          "https://af.example.com",
		"https://af.example.com/":         "https://af.example.com",
		"https://AF.Example.com:443":      "https://af.example.com",
		"https://af.example.com:8443/":    "https://af.example.com:8443",
		"https://[2001:db8::1]:443":       "https://[2001:db8::1]",
		"https://[2001:0db8:0:0:0:0:0:1]": "https://[2001:db8::1]",
		"https://af.example.com:0443":     "https://af.example.com",
		"https://af.example.com:08443":    "https://af.example.com:8443",
		"https://bücher.example":          "https://xn--bcher-kva.example",
		"https://af.example.com:0":        "",
		"https://af.example.com:99999":    "",
		"http://af.example.com":           "",
		"https://af.example.com/console":  "",
		"https://u:p@af.example.com":      "",
		"https://af.example.com?x=1":      "",
		"":                                "",
		"not a url":                       "",
	} {
		got, ok := sshOrigin(in)
		if got != want || ok != (want != "") {
			t.Errorf("sshOrigin(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	// A base URL with the default port still signs in: the browser's Origin has no port.
	e := newSSHEnv(t, true, true)
	e.mgr.publicBaseURL = "https://af.example.com:443/"
	e.api = newSSHSigninAPIWith(config{mgr: e.mgr, publicBaseURL: e.mgr.publicBaseURL, brand: newBrandResolver(brandConfig{}, nil)}, sshSigninSwitches{on: true})
	e.api.now = func() time.Time { return e.clock }
	e.mux = http.NewServeMux()
	e.api.mount(e.mux)
	k := newSSHKey(t)
	code, rec := e.approve(k)
	if code == "" {
		t.Fatalf("approve with a default port in the base URL: %d", rec.Code)
	}
	// And the signature over the normalised origin is the one the exchange accepts.
	if ex := e.exchange(k, code, nil); ex.Code != http.StatusOK {
		t.Errorf("exchange: %d %s", ex.Code, ex.Body)
	}
}

// With the sign-in off, the write gate's 403 must not be what a cross-origin write meets,
// whatever the auth mode: the 404 comes from the chain every mode has.
func TestSSHSigninGateIsAheadOfTheWriteGate(t *testing.T) {
	for _, served := range []bool{false, true} {
		e := newSSHEnv(t, served, true)
		h := e.mgr.sshSigninGate(browserWriteGate(e.mux))
		for _, p := range []string{sshLoginPath, sshLoginAllow} {
			req := httptest.NewRequest(http.MethodPost, testBase+p, strings.NewReader("a=b"))
			req.Header.Set("Origin", "https://evil.example")
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if served && rec.Code != http.StatusForbidden {
				t.Errorf("served: cross-origin POST %s got %d, want the write gate's 403", p, rec.Code)
			}
			if !served && rec.Code != http.StatusNotFound {
				t.Errorf("not served: cross-origin POST %s got %d, want 404", p, rec.Code)
			}
		}
	}
}

func TestSSHRulesAllow(t *testing.T) {
	ip := func(s string) clientIPInfo { return clientIPInfo{IP: netip.MustParseAddr(s), OK: true} }
	on := store.SSHTenantRules{Slug: "acme", Enabled: true}
	cases := map[string]struct {
		rules store.SSHTenantRules
		prov  string
		ip    clientIPInfo
		want  bool
	}{
		"no rules":                 {on, "google", ip("203.0.113.9"), true},
		"not opted in":             {store.SSHTenantRules{Slug: "acme"}, "google", ip("203.0.113.9"), false},
		"provider listed":          {store.SSHTenantRules{Slug: "acme", Enabled: true, AllowedProviders: "github,google"}, "google", ip("203.0.113.9"), true},
		"provider not listed":      {store.SSHTenantRules{Slug: "acme", Enabled: true, AllowedProviders: "github"}, "google", ip("203.0.113.9"), false},
		"no provider to name":      {store.SSHTenantRules{Slug: "acme", Enabled: true, AllowedProviders: "github"}, "", ip("203.0.113.9"), true},
		"another tenant's own IdP": {on, auth.TenantProviderID("other", "okta"), ip("203.0.113.9"), false},
		"this tenant's own IdP":    {on, auth.TenantProviderID("acme", "okta"), ip("203.0.113.9"), true},
		"inside the network":       {store.SSHTenantRules{Slug: "acme", Enabled: true, AllowedCIDRs: "203.0.113.0/24"}, "", ip("203.0.113.9"), true},
		"outside the network":      {store.SSHTenantRules{Slug: "acme", Enabled: true, AllowedCIDRs: "198.51.100.0/24"}, "", ip("203.0.113.9"), false},
		"unknown address":          {store.SSHTenantRules{Slug: "acme", Enabled: true, AllowedCIDRs: "198.51.100.0/24"}, "", clientIPInfo{}, false},
		"a rule that breaks":       {store.SSHTenantRules{Slug: "acme", Enabled: true, AllowedCIDRs: "nonsense"}, "", ip("203.0.113.9"), false},
	}
	for name, c := range cases {
		if got := sshRulesAllow(c.rules, c.prov, c.ip); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// The request budget is kept under the proven provider and subject when there are any, so two
// logins whose names fold to the same text do not share one.
func TestSSHBudgetKeyUsesTheProvenSubject(t *testing.T) {
	e := newSSHEnv(t, true, true)
	req := httptest.NewRequest(http.MethodGet, testBase+sshLoginPath, nil)
	_, plain, ok := e.api.who(req)
	if !ok || plain != "id:dev-user" {
		t.Fatalf("key without a subject = %q ok=%v", plain, ok)
	}
	withSub := req.WithContext(withLoginRef(req.Context(), loginRef{provider: "google", subject: "sub-1"}))
	_, keyed, _ := e.api.who(withSub)
	if keyed != "sub:google:sub-1" {
		t.Errorf("key with a subject = %q", keyed)
	}
}

// When every key slot is taken, a new key does not make the limiter forget the busy ones, and the
// new keys share one bucket that still lets some through.
func TestRateLimiterKeepsBusyKeysWhenFull(t *testing.T) {
	rl := newRateLimiter(2, time.Hour, 2)
	now := time.Now()
	for _, k := range []string{"a", "b"} {
		if !rl.allow(k, now) || !rl.allow(k, now) {
			t.Fatalf("%s: the first two were refused", k)
		}
	}
	if rl.allow("a", now) {
		t.Fatal("a busy key was not limited")
	}
	// New keys share one bucket of the same size: two pass, then they are refused together.
	var passed int
	for i := 0; i < 6; i++ {
		if rl.allow("new-"+strconv.Itoa(i), now) {
			passed++
		}
	}
	if passed != 2 {
		t.Errorf("%d new keys passed, want the shared bucket's 2", passed)
	}
	if rl.allow("a", now) || rl.allow("b", now) {
		t.Error("a flood of new keys made the limiter forget a busy key")
	}
	// Once the window has gone by, the idle keys are swept and a new key has a bucket of its own.
	later := now.Add(2 * time.Hour)
	if !rl.allow("fresh", later) || !rl.allow("fresh", later) || rl.allow("fresh", later) {
		t.Error("a new key after the window did not get its own bucket of two")
	}
}

// A full table is swept now and then, not on every call: keys that expire just after a sweep are
// dropped at the next one, and until then a new key meets the shared bucket.
func TestRateLimiterSweepsAFullTableOnlyNowAndThen(t *testing.T) {
	rl := newRateLimiter(1, time.Hour, 2)
	t0 := time.Now()
	rl.allow("a", t0)
	rl.allow("b", t0)
	// Just before they expire the table is full of busy keys: a sweep finds nothing, and the next
	// one is scheduled a minute out.
	t1 := t0.Add(time.Hour - time.Second)
	if !rl.allow("new-1", t1) {
		t.Fatal("the shared bucket refused its first caller")
	}
	if !rl.nextSweep.After(t1) {
		t.Fatal("no sweep was scheduled")
	}
	scheduled := rl.nextSweep
	// "a" and "b" have expired, but the next sweep is not due: a new key still meets the shared
	// bucket, which is spent.
	t2 := t0.Add(time.Hour + 10*time.Second)
	if rl.allow("new-2", t2) {
		t.Error("a new key had its own bucket before the sweep was due")
	}
	if !rl.nextSweep.Equal(scheduled) {
		t.Error("the table was swept before it was due")
	}
	// Once it is due the idle keys go and the new key has a bucket of its own.
	t3 := scheduled.Add(time.Second)
	if !rl.allow("new-3", t3) {
		t.Error("a new key still shared the bucket after the sweep was due")
	}
	if rl.nextSweep.Equal(scheduled) {
		t.Error("the sweep did not move its schedule")
	}
}

// A tenant that is suspended offers nothing, SSH on or not.
func TestSSHSigninRefusesASuspendedTenant(t *testing.T) {
	e := newSSHEnv(t, true, true)
	k := newSSHKey(t)
	if _, err := e.mgr.store.(*store.SQL).DB().Exec(`UPDATE tenant SET status='suspended' WHERE id=?`, e.tenant.ID); err != nil {
		t.Fatal(err)
	}
	if rec := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, ""); rec.Code != http.StatusForbidden {
		t.Errorf("page for a suspended tenant: %d, want 403", rec.Code)
	}
}

// A chosen tenant is that tenant or nothing: if it is not eligible the page does not quietly
// fall back to another one.
func TestSSHSigninNeverSwitchesAnExplicitChoice(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	mem2 := e.addTenant()
	// SSH is turned off for the second tenant after the member picked it.
	if err := e.mgr.store.SetTenantSSH(context.Background(), mem2.TenantID, false, e.ident.ID, 1); err != nil {
		t.Fatal(err)
	}
	rec := e.request(http.MethodGet, withTenant(k, mem2.ID), "", nil, "")
	if rec.Code != http.StatusForbidden || sshTicketRE.MatchString(rec.Body.String()) {
		t.Errorf("the chosen tenant is off: %d, ticket on the page: %v", rec.Code, sshTicketRE.MatchString(rec.Body.String()))
	}
	if n := e.approvalRows(); n != 0 {
		t.Errorf("%d rows written for a choice that was refused", n)
	}
	// Without a choice, the one tenant that remains is the only one offered.
	if m := sshMembershipRE.FindStringSubmatch(e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "").Body.String()); m == nil || m[1] != e.mem.ID {
		t.Error("with no choice made, the remaining tenant was not the one offered")
	}
}

// What is offered does not depend on how many memberships come first: sixty tenants with SSH off
// do not hide the one that is on.
func TestSSHSigninEligibilityComesBeforeAnyCap(t *testing.T) {
	ctx := context.Background()
	k := newSSHKey(t)
	e := newSSHEnv(t, true, false) // the default tenant has SSH off
	for i := 0; i < 60; i++ {
		tn, err := e.mgr.store.CreateTenant(ctx, "aa-off-"+strconv.Itoa(1000+i), "Off")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.mgr.store.EnsureMembership(ctx, e.ident.ID, tn.ID, "member"); err != nil {
			t.Fatal(err)
		}
	}
	tn, err := e.mgr.store.CreateTenant(ctx, "zz-on", "On")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.mgr.store.EnsureMembership(ctx, e.ident.ID, tn.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.store.SetTenantSSH(ctx, tn.ID, true, e.ident.ID, 1); err != nil {
		t.Fatal(err)
	}
	rec := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "")
	if rec.Code != http.StatusOK || !sshTicketRE.MatchString(rec.Body.String()) {
		t.Fatalf("the one tenant with SSH on was not offered after 60 that are off: %d", rec.Code)
	}
}

// The chooser's links carry what was vetted, bounded, and nothing else from the query.
func TestSSHChooserLinksCarryOnlyWhatWasVetted(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	e.addTenant()
	huge := strings.Repeat("x", 20_000)
	rec := e.request(http.MethodGet, sshLoginQuery(k, func(q url.Values) {
		q.Set("name", strings.Repeat("n", 500))
		q.Set("junk", huge)
	}), "", nil, "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "junk") || strings.Contains(body, strings.Repeat("n", sshMaxFieldRunes+1)) {
		t.Fatalf("chooser: %d, carried junk or an unbounded name", rec.Code)
	}
	if len(body) > 20_000 {
		t.Errorf("the chooser is %d bytes", len(body))
	}
}

// addTorsion returns the encoding of P + T.
func addTorsion(t *testing.T, pub, torsion []byte) []byte {
	t.Helper()
	p, err := new(edwards25519.Point).SetBytes(pub)
	if err != nil {
		t.Fatal(err)
	}
	q, err := new(edwards25519.Point).SetBytes(torsion)
	if err != nil {
		t.Fatal(err)
	}
	return new(edwards25519.Point).Add(p, q).Bytes()
}

// More tenants than a page: the chooser pages, and the last tenant can be reached from the screen.
func TestSSHChooserPagesAndReachesTheLastTenant(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	for i := 0; i < sshChooserPage+1; i++ { // with the default tenant: a page and two more
		e.addTenant()
	}
	first := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "").Body.String()
	if got := strings.Count(first, "tenant="); got != sshChooserPage {
		t.Fatalf("the first page lists %d tenants, want %d", got, sshChooserPage)
	}
	nextRE := regexp.MustCompile(`href="(/ssh/login\?[^"]*skip=[0-9]+[^"]*)"`)
	m := nextRE.FindStringSubmatch(first)
	if m == nil {
		t.Fatal("no link to the next tenants on the first page")
	}
	next := html.UnescapeString(m[1])
	second := e.request(http.MethodGet, next, "", nil, "").Body.String()
	if got := strings.Count(second, "tenant="); got != 2 {
		t.Fatalf("the second page lists %d tenants, want the 2 left", got)
	}
	// Whatever the second page lists is reachable: follow its first tenant to its ticket.
	hrefs := regexp.MustCompile(`href="([^"]*tenant=[^"]*)"`).FindAllStringSubmatch(second, -1)
	if len(hrefs) == 0 {
		t.Fatal("the second page has no tenant links")
	}
	link := html.UnescapeString(hrefs[0][1])
	u, err := url.Parse(link)
	if err != nil || u.Query().Get("tenant") == "" {
		t.Fatalf("link %q: %v", link, err)
	}
	chosen := e.request(http.MethodGet, link, "", nil, "")
	if mm := sshMembershipRE.FindStringSubmatch(chosen.Body.String()); mm == nil || mm[1] != u.Query().Get("tenant") {
		t.Errorf("a tenant on the second page did not lead to its ticket: %d", chosen.Code)
	}
	if !strings.Contains(second, "前のテナント") && !strings.Contains(second, "Previous tenants") {
		t.Error("the second page has no way back")
	}
	if strings.Contains(second, "次のテナント") || strings.Contains(second, "Next tenants") {
		t.Error("the last page offers a next page")
	}
}

// What a member is offered is read in one statement however many memberships there are.
func TestSSHEligibilityIsOneRead(t *testing.T) {
	k := newSSHKey(t)
	e := newSSHEnv(t, true, true)
	for i := 0; i < 20; i++ {
		tn, err := e.mgr.store.CreateTenant(context.Background(), "off-"+strconv.Itoa(100+i), "Off")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.mgr.store.EnsureMembership(context.Background(), e.ident.ID, tn.ID, "member"); err != nil {
			t.Fatal(err)
		}
	}
	rec := e.request(http.MethodGet, sshLoginQuery(k, nil), "", nil, "")
	if rec.Code != http.StatusOK || !sshTicketRE.MatchString(rec.Body.String()) {
		t.Fatalf("one tenant on among 20 that are off: %d", rec.Code)
	}
}

// --- tenant_slug: the selector of `af-ssh-helper login --tenant` ------------------------

// addTenantWithSlug is addTenant that also returns the new tenant's slug.
func (e *sshEnv) addTenantWithSlug() (store.Membership, string) {
	e.t.Helper()
	mem := e.addTenant()
	rules, ok, err := e.mgr.store.GetSSHTenantRules(context.Background(), mem.TenantID)
	if err != nil || !ok {
		e.t.Fatalf("rules: %v %v", ok, err)
	}
	return mem, rules.Slug
}

func withSlug(k sshKey, slug string) string {
	return sshLoginQuery(k, func(q url.Values) { q.Set("tenant_slug", slug) })
}

// approveAt opens the given page address, presses Allow on what it shows and exchanges the code.
func (e *sshEnv) approveAt(k sshKey, target string) sshExchangeResponse {
	e.t.Helper()
	page := e.request(http.MethodGet, target, "", nil, "")
	ticket, mem := sshTicketRE.FindStringSubmatch(page.Body.String()), sshMembershipRE.FindStringSubmatch(page.Body.String())
	if page.Code != http.StatusOK || ticket == nil || mem == nil {
		e.t.Fatalf("page: %d %s", page.Code, page.Body)
	}
	rec := e.request(http.MethodPost, sshLoginAllow, url.Values{"ticket": {ticket[1]}, "membership": {mem[1]}}.Encode(), sameSite, "")
	loc, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil {
		e.t.Fatalf("allow: %d %s", rec.Code, rec.Body)
	}
	ex := e.exchange(k, loc.Query().Get("code"), nil)
	var out sshExchangeResponse
	if ex.Code != http.StatusOK || json.Unmarshal(ex.Body.Bytes(), &out) != nil {
		e.t.Fatalf("exchange: %d %s", ex.Code, ex.Body)
	}
	return out
}

// A slug picks the member's own membership of that tenant, with no chooser, whatever else the
// member belongs to.
func TestSSHSigninSlugSelectsThatTenantsMembership(t *testing.T) {
	e := newSSHEnv(t, true, true)
	mem2, slug2 := e.addTenantWithSlug()
	k := newSSHKey(t)
	page := e.request(http.MethodGet, withSlug(k, slug2), "", nil, "")
	if page.Code != http.StatusOK || len(sshTicketRE.FindAllString(page.Body.String(), -1)) != 1 {
		t.Fatalf("the approval page: %d", page.Code)
	}
	if got := sshMembershipRE.FindStringSubmatch(page.Body.String())[1]; got != mem2.ID {
		t.Fatalf("the ticket is for %s, want %s", got, mem2.ID)
	}
	if n := e.approvalRows(); n != 1 {
		t.Fatalf("%d rows, want one ticket", n)
	}
	// The default tenant, by its own slug.
	k2 := newSSHKey(t)
	page = e.request(http.MethodGet, withSlug(k2, e.tenant.Slug), "", nil, "")
	if got := sshMembershipRE.FindStringSubmatch(page.Body.String()); got == nil || got[1] != e.mem.ID {
		t.Fatalf("default tenant by slug: %d %s", page.Code, page.Body)
	}
}

// A slug that is not one of the member's memberships, and one that is theirs but not allowed, get
// the same refusal page and write nothing; a foreign tenant's existence cannot be learned.
func TestSSHSigninSlugOfAnotherTenantOrAForbiddenOneIsRefusedAlike(t *testing.T) {
	e := newSSHEnv(t, true, true)
	_, mine := e.addTenantWithSlug()
	ctx := context.Background()
	foreign, err := e.mgr.store.CreateTenant(ctx, "someone-elses", "Not mine")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.store.SetTenantSSH(ctx, foreign.ID, true, e.ident.ID, 1); err != nil {
		t.Fatal(err)
	}
	// Mine, with SSH switched off for it.
	if err := e.mgr.store.SetTenantSSH(ctx, e.mem.TenantID, false, e.ident.ID, 2); err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for name, slug := range map[string]string{"foreign": "someone-elses", "unknown": "nobody-here", "mine but off": e.tenant.Slug} {
		k := newSSHKey(t)
		page := e.request(http.MethodGet, withSlug(k, slug), "", nil, "")
		if page.Code != http.StatusForbidden || sshTicketRE.MatchString(page.Body.String()) {
			t.Errorf("%s: %d, ticket on it: %v", name, page.Code, sshTicketRE.MatchString(page.Body.String()))
		}
		bodies = append(bodies, page.Body.String())
	}
	if bodies[0] != bodies[1] || bodies[1] != bodies[2] {
		t.Error("the refusal pages differ, so they tell the cases apart")
	}
	if n := e.approvalRows(); n != 0 {
		t.Errorf("a refusal wrote %d rows", n)
	}
	_ = mine
}

func TestSSHSigninRefusesASlugAndAMembershipTogether(t *testing.T) {
	e := newSSHEnv(t, true, true)
	k := newSSHKey(t)
	page := e.request(http.MethodGet, sshLoginQuery(k, func(q url.Values) { q.Set("tenant_slug", e.tenant.Slug); q.Set("tenant", e.mem.ID) }), "", nil, "")
	if page.Code != http.StatusBadRequest || e.approvalRows() != 0 {
		t.Fatalf("%d, %d rows", page.Code, e.approvalRows())
	}
}

// The exchange names the membership and the tenant the device was approved for, from the approval
// and nothing the request said.
func TestSSHExchangeNamesTheTenantOfTheDevice(t *testing.T) {
	e := newSSHEnv(t, true, true)
	mem2, slug2 := e.addTenantWithSlug()
	k1 := newSSHKey(t)
	out := e.approveAt(k1, withSlug(k1, e.tenant.Slug))
	if out.MembershipID != e.mem.ID || out.Tenant != e.tenant.Slug {
		t.Fatalf("answer = %+v", out)
	}
	k2 := newSSHKey(t)
	out = e.approveAt(k2, withSlug(k2, slug2))
	if out.MembershipID != mem2.ID || out.Tenant != slug2 {
		t.Fatalf("answer = %+v, want %s %s", out, mem2.ID, slug2)
	}
	// A refused exchange carries neither.
	if rec := e.exchange(k2, "afssh_code_nope", nil); strings.Contains(rec.Body.String(), "membership_id") || strings.Contains(rec.Body.String(), "tenant") {
		t.Errorf("an error body names a tenant: %s", rec.Body)
	}
}
