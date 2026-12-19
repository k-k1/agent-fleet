package main

// Workspace SSH names its caller through withClientIP, like every other route. These tests send
// real requests through that middleware, because the SSH suites inject the address into the
// request context and so never run the hop-count rule that decides it in a deployment.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"crypto/ed25519"

	"github.com/gorilla/websocket"
)

// setTrustedProxyHops sets AF_TRUSTED_PROXY_HOPS for one test.
func setTrustedProxyHops(t *testing.T, n int) {
	t.Helper()
	old := trustedProxyHops
	trustedProxyHops = n
	t.Cleanup(func() { trustedProxyHops = old })
}

// behindProxy is a request as a reverse proxy on the same host delivers it: the peer is
// loopback, and the address the proxy saw is in X-Forwarded-For.
func behindProxy(req *http.Request, xff string) *http.Request {
	req.RemoteAddr = "127.0.0.1:40000"
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	return req
}

// requestAt is sshEnv.request through withClientIP, from behind a loopback proxy.
func (e *sshEnv) requestAt(xff, method, target, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, testBase+target, strings.NewReader(body))
	if body != "" && hdr["Content-Type"] == "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	withClientIP(e.mux).ServeHTTP(rec, behindProxy(req, xff))
	return rec
}

// ticket opens the approval page from xff and returns what the Allow button posts, and the page's
// status.
func (e *sshEnv) ticket(t *testing.T, xff string) (form string, page int) {
	t.Helper()
	rec := e.requestAt(xff, http.MethodGet, sshLoginQuery(newSSHKey(t), nil), "", nil)
	ticket, mem := sshTicketRE.FindStringSubmatch(rec.Body.String()), sshMembershipRE.FindStringSubmatch(rec.Body.String())
	if ticket == nil || mem == nil {
		return "", rec.Code
	}
	return url.Values{"ticket": {ticket[1]}, "membership": {mem[1]}}.Encode(), rec.Code
}

// The "last address" column and the audit line carry the client the deployment's hop count names,
// and the proxy's own address when the count is left at 0 behind a proxy.
func TestSSHStreamRecordsTheClientAddressTheHopCountNames(t *testing.T) {
	for _, c := range []struct {
		name string
		hops int
		xff  string
		want string
	}{
		{"no hops declared records the peer", 0, "198.51.100.7", "127.0.0.1"},
		{"one proxy, a forged prefix is ignored", 1, "192.0.2.66, 198.51.100.7", "198.51.100.7"},
		{"two proxies", 2, "198.51.100.7, 203.0.113.1", "198.51.100.7"},
		{"one proxy that sent no header", 1, "", "unknown"},
		{"a chain shorter than declared", 2, "198.51.100.7", "unknown"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRelayEnv(t)
			setTrustedProxyHops(t, c.hops)
			edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				// The connection is a real loopback one, as behind a proxy on the same host.
				withClientIP(r.mux).ServeHTTP(w, req)
			}))
			t.Cleanup(edge.Close)

			h := r.signed().header()
			if c.xff != "" {
				h.Set("X-Forwarded-For", c.xff)
			}
			u := "ws" + strings.TrimPrefix(edge.URL, "http") + sshStreamPath
			conn, resp, err := (&websocket.Dialer{}).Dial(u, h)
			if err != nil {
				t.Fatalf("dial: %v %v", err, resp)
			}
			defer conn.Close() // a Fatal below must not leave the socket open; the explicit Close is the one that is waited for
			echoes(t, conn, "ping")
			if got := r.deviceRow(t).LastAddr; got != c.want {
				t.Errorf("last_addr = %q, want %q", got, c.want)
			}
			waitSSH(t, "the opening to be audited", func() bool { return r.auditCount(t, "ssh.stream.open") == 1 })
			rows, err := r.mgr.store.ListAuditByTenant(context.Background(), r.tenant.ID, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range rows {
				if a.Action == "ssh.stream.open" && !strings.HasSuffix(a.Detail, " from "+c.want) {
					t.Errorf("audit detail = %q, want it to end in %q", a.Detail, " from "+c.want)
				}
			}
			// The closing record is written after the client hangs up; the fixture's database must
			// outlive it.
			conn.Close()
			waitSSH(t, "the closing to be audited", func() bool { return r.auditCount(t, "ssh.stream.close") == 1 })
		})
	}
}

// Every SSH step that judges the tenant's allowed-networks rule sees the same client: the one the
// hop count names. With the count left at 0 behind a proxy the rule matches the proxy, so a member
// inside the allowed network is refused (and a rule naming the proxy would admit everyone).
func TestSSHAllowedNetworksUseTheClientTheHopCountNames(t *testing.T) {
	const inside, outside = "198.51.100.7", "203.0.113.5"

	t.Run("approval page and approval", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		e.setRule("allowed_cidrs", "198.51.100.0/24")
		for _, c := range []struct {
			name string
			hops int
			xff  string
			ok   bool
		}{
			{"inside, one proxy declared", 1, "192.0.2.66, " + inside, true},
			{"outside, one proxy declared", 1, inside + ", " + outside, false},
			{"inside by header, no proxy declared", 0, inside, false},
			{"a chain shorter than declared", 2, inside, false},
			{"no header behind a declared proxy", 1, "", false},
		} {
			// The ticket comes from the allowed path, so the approval below is judged on its own.
			setTrustedProxyHops(t, 1)
			form, _ := e.ticket(t, "192.0.2.66, "+inside)
			if form == "" {
				t.Fatalf("%s: no ticket from an allowed address", c.name)
			}
			setTrustedProxyHops(t, c.hops)
			want := http.StatusForbidden
			if c.ok {
				want = http.StatusFound
			}
			if got := e.requestAt(c.xff, http.MethodPost, sshLoginAllow, form, sameSite).Code; got != want {
				t.Errorf("%s: approval %d, want %d", c.name, got, want)
			}
			// The page that offers the approval is judged the same way.
			wantPage := http.StatusForbidden
			if c.ok {
				wantPage = http.StatusOK
			}
			if pageForm, page := e.ticket(t, c.xff); page != wantPage || (pageForm != "") != c.ok {
				t.Errorf("%s: the page answered %d with an approval=%v, want %d and %v", c.name, page, pageForm != "", wantPage, c.ok)
			}
		}
	})

	t.Run("code exchange alone", func(t *testing.T) {
		e := newSSHEnv(t, true, true)
		k := newSSHKey(t)
		code, rec := e.approve(k) // approved from an address the rule is not yet asked about
		if code == "" {
			t.Fatalf("approve: %d %s", rec.Code, rec.Body)
		}
		e.setRule("allowed_cidrs", "198.51.100.0/24")
		body, _ := json.Marshal(sshExchangeRequest{Code: code, PublicKey: k.line,
			Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(k.priv, sshExchangeMessage(code, testBase)))})
		hdr := map[string]string{"Content-Type": "application/json"}
		for _, c := range []struct {
			hops int
			xff  string
			want int
		}{{0, inside, http.StatusForbidden}, {1, outside, http.StatusForbidden}, {2, inside, http.StatusForbidden}, {1, outside + ", " + inside, http.StatusOK}} {
			setTrustedProxyHops(t, c.hops)
			if got := e.requestAt(c.xff, http.MethodPost, sshLoginExchange, string(body), hdr).Code; got != c.want {
				t.Errorf("hops=%d xff=%q: exchange %d, want %d", c.hops, c.xff, got, c.want)
			}
		}
	})

	t.Run("host-key read", func(t *testing.T) {
		r := newRelayEnv(t)
		r.recordHostKey(t, newSSHKey(t).line)
		r.setRule("allowed_cidrs", "198.51.100.0/24")
		for _, c := range []struct {
			hops int
			xff  string
			ok   bool
		}{{1, "192.0.2.66, " + inside, true}, {1, outside, false}, {0, inside, false}, {2, inside, false}} {
			setTrustedProxyHops(t, c.hops)
			req := httptest.NewRequest(http.MethodGet, testBase+sshHostKeyPath, nil)
			req.Header = r.trustReq().header()
			rec := httptest.NewRecorder()
			withClientIP(r.mux).ServeHTTP(rec, behindProxy(req, c.xff))
			want := http.StatusForbidden // the rule's refusal, not a 409 or a 5xx
			if c.ok {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Errorf("hops=%d xff=%q: host-key read %d, want %d", c.hops, c.xff, rec.Code, want)
			}
		}
	})

	t.Run("stream admission", func(t *testing.T) {
		r := newRelayEnv(t)
		r.setRule("allowed_cidrs", "198.51.100.0/24")
		edge := httptest.NewServer(withClientIP(r.mux))
		t.Cleanup(edge.Close)
		admitted := 0
		for _, c := range []struct {
			hops int
			xff  string
			ok   bool
		}{{1, "192.0.2.66, " + inside, true}, {1, outside, false}, {0, inside, false}, {2, inside, false}} {
			setTrustedProxyHops(t, c.hops)
			h := r.signed().header()
			h.Set("X-Forwarded-For", c.xff)
			conn, resp, err := (&websocket.Dialer{}).Dial("ws"+strings.TrimPrefix(edge.URL, "http")+sshStreamPath, h)
			switch {
			case c.ok && err != nil:
				t.Errorf("hops=%d xff=%q: stream dial: %v %v, want it admitted", c.hops, c.xff, err, resp)
			case !c.ok && (err == nil || resp == nil || resp.StatusCode != http.StatusForbidden):
				t.Errorf("hops=%d xff=%q: stream dial err=%v resp=%v, want 403 from the rule", c.hops, c.xff, err, resp)
			}
			if conn != nil {
				conn.Close()
				admitted++
			}
		}
		// Every admitted stream writes a closing record once its client hangs up; the fixture's
		// database must outlive them.
		waitSSH(t, "the closings to be audited", func() bool { return r.auditCount(t, "ssh.stream.close") == admitted })
	})
}

// A request that reaches an SSH route with X-Forwarded-For while the hop count is 0 is the
// misconfiguration behind "every device shows the proxy's address". It is logged once per process,
// without the address or the header.
func TestSSHWarnsOnceWhenForwardedWithoutDeclaredHops(t *testing.T) {
	var buf bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(oldOut); log.SetFlags(oldFlags) })
	sshForwardedWarned.Store(false)
	t.Cleanup(func() { sshForwardedWarned.Store(false) })

	const marker = "a request carried X-Forwarded-For" // once per warning line
	count := func() int { return strings.Count(buf.String(), marker) }
	e := newSSHEnv(t, true, true)
	hit := func(xff string) {
		e.requestAt(xff, http.MethodGet, sshLoginQuery(newSSHKey(t), nil), "", nil)
		e.requestAt(xff, http.MethodPost, sshLoginExchange, "{}", map[string]string{"Content-Type": "application/json"})
	}

	setTrustedProxyHops(t, 0)
	hit("") // no forwarding header: nothing to say
	if count() != 0 {
		t.Fatalf("warned without a forwarded request: %q", buf.String())
	}
	hit("198.51.100.7")
	hit("198.51.100.8")
	if count() != 1 {
		t.Fatalf("warnings = %d, want 1 per process: %q", count(), buf.String())
	}
	if strings.Contains(buf.String(), "198.51.100") {
		t.Errorf("the warning carries a client address: %q", buf.String())
	}

	// A deployment that declared its proxies has nothing to be told.
	buf.Reset()
	sshForwardedWarned.Store(false)
	setTrustedProxyHops(t, 1)
	hit("198.51.100.7")
	if count() != 0 {
		t.Errorf("warned although AF_TRUSTED_PROXY_HOPS is set: %q", buf.String())
	}

	// The relay's routes warn too.
	buf.Reset()
	setTrustedProxyHops(t, 0)
	r := newRelayEnv(t)
	req := httptest.NewRequest(http.MethodGet, testBase+sshHostKeyPath, nil)
	withClientIP(r.mux).ServeHTTP(httptest.NewRecorder(), behindProxy(req, "198.51.100.7"))
	if count() != 1 {
		t.Errorf("host-key route warnings = %d, want 1: %q", count(), buf.String())
	}
}
