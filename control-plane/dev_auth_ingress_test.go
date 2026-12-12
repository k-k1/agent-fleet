package main

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
)

func TestPublicDevAuthListeners(t *testing.T) {
	old := trustedProxyHops
	t.Cleanup(func() { trustedProxyHops = old })
	for _, cfg := range []struct {
		name string
		hops int
	}{{"no trusted proxy", 0}, {"one trusted proxy", 1}} {
		trustedProxyHops = cfg.hops
		t.Run(cfg.name, testPublicDevAuthListeners)
	}
}

func testPublicDevAuthListeners(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux := http.NewServeMux()
	mux.Handle("GET /internal/docs", next)

	for _, cfg := range []struct{ name, authMode, runtime, optIn string }{
		{name: "native default", runtime: "native"},
		{name: "explicit dev opt-in", authMode: "dev", runtime: "local", optIn: "1"},
		{name: "oauth", authMode: "oauth", runtime: "local"},
		{name: "proxy", authMode: "proxy", runtime: "local"},
	} {
		t.Run(cfg.name, func(t *testing.T) {
			mode, err := auth.ResolveMode(cfg.authMode, cfg.runtime, cfg.optIn, "http://localhost:8099")
			if err != nil {
				t.Fatal(err)
			}
			mgr := &manager{authMode: mode}
			for _, listener := range []struct {
				name string
				h    http.Handler
			}{
				{"main", mainListenerHandler(next, mgr)},
				{"workspace", workspaceListenerHandler(mux, mgr)},
			} {
				t.Run(listener.name, func(t *testing.T) {
					assertPublicDevAuthCases(t, listener.h, mode == "dev")
				})
			}
		})
	}
}

func assertPublicDevAuthCases(t *testing.T, handler http.Handler, dev bool) {
	for _, tc := range []struct {
		name    string
		peer    string
		header  string
		values  []string
		refused bool
	}{
		{name: "localhost"},
		{name: "workspace peer", peer: "172.17.0.2:5432"},
		{name: "IPv6 link-local peer", peer: "[fe80::1%eth0]:5432"},
		{name: "Funnel", header: "Tailscale-Funnel-Request", values: []string{"?1"}, refused: true},
		{name: "Funnel false value", header: "Tailscale-Funnel-Request", values: []string{"?0"}, refused: true},
		{name: "Funnel empty value", header: "Tailscale-Funnel-Request", values: []string{""}, refused: true},
		{name: "public peer", peer: "192.0.2.1:5432", refused: true},
		{name: "public peer with private forwarding", peer: "[2001:db8::1]:5432", header: "X-Forwarded-For", values: []string{"10.0.0.2"}, refused: true},
		{name: "public XFF IPv4", header: "X-Forwarded-For", values: []string{"198.51.100.1:5432, 10.0.0.1", "172.17.0.2"}, refused: true},
		{name: "public XFF IPv6", header: "X-Forwarded-For", values: []string{"127.0.0.1", "[2001:db8::1]:5432"}, refused: true},
		{name: "tailnet XFF", header: "X-Forwarded-For", values: []string{"100.64.0.1, 100.127.255.254"}},
		{name: "private XFF", header: "X-Forwarded-For", values: []string{"10.0.0.1, 172.17.0.1, 192.168.0.1, fc00::1, fd7a:115c:a1e0::1"}},
		{name: "loopback XFF", header: "X-Forwarded-For", values: []string{"127.0.0.1, ::1, ::ffff:127.0.0.1"}},
		{name: "link-local XFF", header: "X-Forwarded-For", values: []string{"169.254.2.1, fe80::1"}},
		{name: "public Forwarded IPv4", header: "Forwarded", values: []string{`for=unknown`, `By=127.0.0.1; For="203.0.113.4:5432"; proto=https, for=10.0.0.1`}, refused: true},
		{name: "public Forwarded mapped IPv4", header: "Forwarded", values: []string{`for="[::ffff:203.0.113.4]:5432"`}, refused: true},
		{name: "public Forwarded IPv6 without port", header: "Forwarded", values: []string{`for="[2001:db8::1]"`}, refused: true},
		{name: "public Forwarded escaped quoted value", header: "Forwarded", values: []string{`for="[2001\:db8::1]"`}, refused: true},
		{name: "public Forwarded proxy", header: "Forwarded", values: []string{`for=10.0.0.1;by=203.0.113.1`}, refused: true},
		{name: "unterminated Forwarded node", header: "Forwarded", values: []string{`for="10.0.0.1`}, refused: true},
		{name: "unterminated Forwarded extension", header: "Forwarded", values: []string{`note="private`}, refused: true},
		{name: "private and obfuscated Forwarded", header: "Forwarded", values: []string{`by=10.0.0.1; for="[fd00::1]", for=_hidden, for=unknown, note="x\",for=203.0.113.2;for=203.0.113.3,y"`}},
		{name: "public real IP", header: "X-Real-IP", values: []string{"203.0.113.1"}, refused: true},
		{name: "public Cloudflare IP", header: "CF-Connecting-IP", values: []string{"2001:db8::1"}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/internal/docs", nil)
			r.RemoteAddr = "127.0.0.1:5432"
			if tc.peer != "" {
				r.RemoteAddr = tc.peer
			}
			for _, v := range tc.values {
				r.Header.Add(tc.header, v)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if dev && tc.refused {
				if w.Code != http.StatusForbidden || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || !strings.Contains(w.Body.String(), "AUTH=dev") {
					t.Fatalf("response = %d %s %q, want 403 with a plain explanation", w.Code, w.Header().Get("Content-Type"), w.Body.String())
				}
			} else if w.Code != http.StatusNoContent {
				t.Fatalf("response = %d %q, want the downstream response", w.Code, w.Body.String())
			}
		})
	}
}

func TestPublicDevAuthWarnsOnceAcrossListeners(t *testing.T) {
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(old) })
	mgr := &manager{authMode: "dev"}
	mux := http.NewServeMux()
	main := mainListenerHandler(mux, mgr)
	workspace := workspaceListenerHandler(mux, mgr)
	request := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/internal/docs", nil)
		r.RemoteAddr = "127.0.0.1:5432"
		r.Header.Set("X-Forwarded-For", "203.0.113.1")
		return r
	}
	main.ServeHTTP(httptest.NewRecorder(), request())
	workspace.ServeHTTP(httptest.NewRecorder(), request())
	logged := output.String()
	if strings.Count(logged, "WARNING: AUTH=dev refused") != 1 || !strings.Contains(logged, "public address in X-Forwarded-For") || strings.Contains(logged, "203.0.113.1") {
		t.Fatalf("want a single warning with the reason and without addresses, got %q", logged)
	}
}
