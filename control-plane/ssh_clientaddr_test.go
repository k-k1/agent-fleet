package main

// Workspace SSH names its caller through withClientIP, like every other route. These tests send
// real requests through that middleware, because the tests of internal/sshsrv inject the address
// and so never run the hop-count rule that decides it in a deployment.

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv/sshtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslease"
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
	rec := e.requestAt(xff, http.MethodGet, sshtest.LoginQuery(sshtest.NewKey(t), nil), "", nil)
	return sshtest.AllowForm(rec.Body.String()), rec.Code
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

			h := r.streamHeader()
			if c.xff != "" {
				h.Set("X-Forwarded-For", c.xff)
			}
			u := streamURL(edge)
			conn, resp, err := (&websocket.Dialer{}).Dial(u, h)
			if err != nil {
				t.Fatalf("dial: %v %v", err, resp)
			}
			defer conn.Close() // a Fatal below must not leave the socket open; the explicit Close is the one that is waited for
			sshtest.Echoes(t, conn, "ping")
			if d, _, err := r.base.GetSSHDevice(context.Background(), r.device); err != nil || d.LastAddr != c.want {
				t.Errorf("last_addr = %q (%v), want %q", d.LastAddr, err, c.want)
			}
			sshtest.Wait(t, "the opening to be audited", func() bool { return len(r.audits("ssh.stream.open")) == 1 })
			if a := r.audits("ssh.stream.open")[0]; !strings.HasSuffix(a.Detail, " from "+c.want) {
				t.Errorf("audit detail = %q, want it to end in %q", a.Detail, " from "+c.want)
			}
			// The closing record is written after the client hangs up; the fixture's database must
			// outlive it.
			conn.Close()
			sshtest.Wait(t, "the closing to be audited", func() bool { return len(r.audits("ssh.stream.close")) == 1 })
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
			if got := e.requestAt(c.xff, http.MethodPost, "/ssh/login/allow", form, sameSite).Code; got != want {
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
		k := sshtest.NewKey(t)
		code := e.approve(k) // approved from an address the rule is not yet asked about
		e.setRule("allowed_cidrs", "198.51.100.0/24")
		body := sshtest.ExchangeBody(k, code, testBase)
		hdr := map[string]string{"Content-Type": "application/json"}
		for _, c := range []struct {
			hops int
			xff  string
			want int
		}{{0, inside, http.StatusForbidden}, {1, outside, http.StatusForbidden}, {2, inside, http.StatusForbidden}, {1, outside + ", " + inside, http.StatusOK}} {
			setTrustedProxyHops(t, c.hops)
			if got := e.requestAt(c.xff, http.MethodPost, "/ssh/login/exchange", body, hdr).Code; got != c.want {
				t.Errorf("hops=%d xff=%q: exchange %d, want %d", c.hops, c.xff, got, c.want)
			}
		}
	})

	t.Run("host-key read", func(t *testing.T) {
		r := newRelayEnv(t)
		w, _, err := r.base.GetSSHWorkspace(context.Background(), r.ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.base.RecordSSHHostKey(context.Background(), r.ws.ID, w.Incarnation, sshtest.NewKey(t).Line, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
		r.setRule("allowed_cidrs", "198.51.100.0/24")
		for _, c := range []struct {
			hops int
			xff  string
			ok   bool
		}{{1, "192.0.2.66, " + inside, true}, {1, outside, false}, {0, inside, false}, {2, inside, false}} {
			setTrustedProxyHops(t, c.hops)
			req := httptest.NewRequest(http.MethodGet, testBase+"/ssh/hostkey", nil)
			req.Header = sshtest.HostKeyHeader(r.key, testBase, r.device)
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
			h := r.streamHeader()
			h.Set("X-Forwarded-For", c.xff)
			conn, resp, err := (&websocket.Dialer{}).Dial(streamURL(edge), h)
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
		sshtest.Wait(t, "the closings to be audited", func() bool { return len(r.audits("ssh.stream.close")) == admitted })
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
		e.requestAt(xff, http.MethodGet, sshtest.LoginQuery(sshtest.NewKey(t), nil), "", nil)
		e.requestAt(xff, http.MethodPost, "/ssh/login/exchange", "{}", map[string]string{"Content-Type": "application/json"})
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
	req := httptest.NewRequest(http.MethodGet, testBase+"/ssh/hostkey", nil)
	withClientIP(r.mux).ServeHTTP(httptest.NewRecorder(), behindProxy(req, "198.51.100.7"))
	if count() != 1 {
		t.Errorf("host-key route warnings = %d, want 1: %q", count(), buf.String())
	}
}

// The relay hands its lease's end to the presence it registers: the shared row, which every replica's
// reaper reads, names that instant.
func TestSSHStreamBoundsTheSharedPresenceByTheLease(t *testing.T) {
	r := newRelayEnv(t)
	end := time.Unix(time.Now().Unix()+10, 0)
	if _, err := r.base.DB().Exec(`UPDATE ssh_workspace SET lease_until=? WHERE workspace_id=?`, end.Unix(), r.ws.ID); err != nil {
		t.Fatal(err)
	}
	edge := httptest.NewServer(r.mux)
	t.Cleanup(edge.Close)
	conn, resp, err := websocket.DefaultDialer.Dial(streamURL(edge), r.streamHeader())
	if err != nil {
		t.Fatalf("dial: %v %v", err, resp)
	}
	defer conn.Close()
	sshtest.Echoes(t, conn, "x")
	if got := connectedUntil(t, r.base, r.ws.ID); got != wslease.TS(end) {
		t.Errorf("connected_until = %s, want the lease's end %s", got, wslease.TS(end))
	}
	if !r.mgr.conns.watched(r.ws.ID, presenceGrace, end.Add(-time.Millisecond)) || r.mgr.conns.watched(r.ws.ID, presenceGrace, end) {
		t.Error("the stream does not hold the Workspace exactly until its lease's end")
	}
	conn.Close()
	sshtest.Wait(t, "the closing to be audited", func() bool { return len(r.audits("ssh.stream.close")) == 1 })
}
