package writegate

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPolicyCheck(t *testing.T) {
	p := Policy{
		Exempt: func(path string) bool {
			for _, pre := range []string{"/internal/", "/git/", "/engine/", "/oauth2/", "/mcp"} {
				if strings.HasPrefix(path, pre) {
					return true
				}
			}
			return false
		},
		Multipart: func(r *http.Request) bool { return r.URL.Path == "/api/fs/upload" },
		SameOrigin: func(r *http.Request) bool {
			u, err := url.Parse(r.Header.Get("Origin"))
			return err == nil && u.Host == r.Host
		},
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rej := p.Check(r); rej != nil {
			w.WriteHeader(rej.Status)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	type hdr map[string]string
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		h      hdr
		want   int
	}{
		// rejected
		{"cross-site fetch metadata", "POST", "/api/sessions", `{}`, hdr{"Sec-Fetch-Site": "cross-site", "Content-Type": "application/json"}, 403},
		{"same-site fetch metadata", "POST", "/api/sessions", `{}`, hdr{"Sec-Fetch-Site": "same-site", "Content-Type": "application/json"}, 403},
		{"foreign origin", "POST", "/api/sessions", `{}`, hdr{"Origin": "https://evil.example.org", "Content-Type": "application/json"}, 403},
		{"foreign origin with same-origin metadata", "POST", "/api/sessions", `{}`, hdr{"Origin": "https://evil.example.org", "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"}, 403},
		{"null origin", "DELETE", "/api/sessions/x", "", hdr{"Origin": "null"}, 403},
		{"same-site origin on a sibling host", "PUT", "/api/fs/file", `{}`, hdr{"Origin": "https://p-3000.console.test", "Content-Type": "application/json"}, 403},
		{"text/plain body", "POST", "/api/sessions", `{}`, hdr{"Content-Type": "text/plain"}, 415},
		{"urlencoded body", "POST", "/api/sessions", `a=b`, hdr{"Content-Type": "application/x-www-form-urlencoded"}, 415},
		{"body without content type", "POST", "/api/sessions", `{}`, hdr{}, 415},
		// legitimate
		{"console JSON", "POST", "/api/sessions", `{}`, hdr{"Origin": "https://console.test", "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"}, 204},
		{"JSON with charset", "PUT", "/api/fs/file", `{}`, hdr{"Origin": "https://console.test", "Content-Type": "application/json; charset=utf-8"}, 204},
		{"multipart upload", "POST", "/api/fs/upload", `x`, hdr{"Origin": "https://console.test", "Sec-Fetch-Site": "same-origin", "Content-Type": "multipart/form-data; boundary=x"}, 204},
		{"multipart on a JSON route", "POST", "/api/sessions", `x`, hdr{"Content-Type": "multipart/form-data; boundary=x"}, 415},
		{"bodyless POST", "POST", "/api/fs/mkdir", "", hdr{"Origin": "https://console.test", "Sec-Fetch-Site": "same-origin"}, 204},
		{"bodyless DELETE", "DELETE", "/api/sessions/x", "", hdr{"Origin": "https://console.test", "Sec-Fetch-Site": "same-origin"}, 204},
		{"user-initiated none", "POST", "/api/sessions", `{}`, hdr{"Sec-Fetch-Site": "none", "Content-Type": "application/json"}, 204},
		{"non-browser caller", "POST", "/api/sessions", `{}`, hdr{"Content-Type": "application/json"}, 204},
		{"dev-idp consent form", "POST", "/dev-idp/consent", `a=b`, hdr{"Origin": "https://console.test", "Sec-Fetch-Site": "same-origin", "Content-Type": "application/x-www-form-urlencoded"}, 204},
		{"preview app form", "POST", "/preview/3000/save", `a=b`, hdr{"Origin": "https://console.test", "Sec-Fetch-Site": "same-origin", "Content-Type": "application/x-www-form-urlencoded"}, 204},
		{"cross-site GET", "GET", "/api/sessions", "", hdr{"Sec-Fetch-Site": "cross-site"}, 204},
		// exempt: not cookie-authenticated
		{"internal route", "POST", "/internal/x", `{}`, hdr{"Sec-Fetch-Site": "cross-site", "Content-Type": "text/plain"}, 204},
		{"git smart HTTP", "POST", "/git/s/r/git-upload-pack", `x`, hdr{"Content-Type": "application/x-git-upload-pack-request"}, 204},
		{"mcp", "POST", "/mcp", `{}`, hdr{"Origin": "https://other.example.org"}, 204},
		{"engine gateway", "POST", "/engine/k/v1/chat", `{}`, hdr{"Origin": "https://other.example.org"}, 204},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, "https://console.test"+c.path, strings.NewReader(c.body))
			for k, v := range c.h {
				r.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != c.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, c.want, rec.Body.String())
			}
		})
	}
}

func TestConsoleFrameHeaders(t *testing.T) {
	h := FrameHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("X-Frame-Options = %q", rec.Header().Get("X-Frame-Options"))
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"frame-ancestors 'self'", "object-src 'none'", "base-uri 'self'", "script-src 'self' 'wasm-unsafe-eval'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "'unsafe-inline'") || strings.Contains(csp, "'unsafe-eval'") {
		t.Errorf("the Console shell must not allow inline or eval script: %q", csp)
	}
	// The built draw.io viewer documents run inline script by design; they get their own
	// policy and may be framed by the Console (SAMEORIGIN), unlike every other response.
	for _, p := range []string{"/drawio-frame-light.html", "/drawio-frame-dark.html"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
			t.Errorf("%s: X-Frame-Options = %q", p, rec.Header().Get("X-Frame-Options"))
		}
		got := rec.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'unsafe-inline'", "connect-src 'none'", "frame-ancestors 'self'", "sandbox allow-scripts"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: CSP %q lacks %q", p, got, want)
			}
		}
	}
	// A look-alike path is an ordinary Console response.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/drawio-frame-light.html/x", nil))
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("look-alike path got %q", rec.Header().Get("Content-Security-Policy"))
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/preview/3000/", nil))
	if rec.Header().Get("X-Frame-Options") != "" {
		t.Errorf("the user's preview app keeps its own framing policy")
	}
}

func TestPolicyCheckUser(t *testing.T) {
	p := Policy{Exempt: func(path string) bool { return strings.HasPrefix(path, "/internal/") }}
	const me = "a.b+c@example.com"
	cases := []struct {
		name, method, path, named, signedInAs string
		refused                               bool
	}{
		{"the same user", "PUT", "/api/fs/file", url.PathEscape(me), me, false},
		{"fully percent-encoded, as encodeURIComponent writes it", "PUT", "/api/fs/file", "a.b%2Bc%40example.com", me, false},
		{"the same address in another case", "PUT", "/api/fs/file", "A.B%2BC%40Example.com", me, false},
		{"a non-ASCII address", "PUT", "/api/fs/file", "%E5%B1%B1@example.com", "山@example.com", false},
		{"an address whoami could only answer with replacement characters", "PUT", "/api/fs/file", "%EF%BF%BD%EF%BF%BD@example.com", "\xe9\xe8@example.com", false},
		{"no user named", "PUT", "/api/fs/file", "", me, false},
		{"nobody signed in", "PUT", "/api/fs/file", "other@example.com", "", false},
		{"another user, a read", "GET", "/api/fs/file", "other@example.com", me, false},
		{"another user, an exempt path", "POST", "/internal/x", "other@example.com", me, false},
		{"another user, PUT", "PUT", "/api/fs/file", "other@example.com", me, true},
		{"another user, POST", "POST", "/api/memos", "other@example.com", me, true},
		{"another user, PATCH", "PATCH", "/api/memos/1", "other@example.com", me, true},
		{"another user, DELETE", "DELETE", "/api/memos/1", "other@example.com", me, true},
		{"a malformed name", "PUT", "/api/fs/file", "%zz", me, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, "https://console.test"+c.path, nil)
			if c.named != "" {
				r.Header.Set(UserHeader, c.named)
			}
			rej := p.CheckUser(r, c.signedInAs)
			if (rej != nil) != c.refused {
				t.Fatalf("rejection = %+v, want refused %v", rej, c.refused)
			}
			if rej != nil && (rej.Status != http.StatusForbidden || rej.Code != "signed_in_as_other") {
				t.Errorf("rejection = %d %s, want 403 signed_in_as_other", rej.Status, rej.Code)
			}
		})
	}
}
