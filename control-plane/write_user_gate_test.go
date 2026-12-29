package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"github.com/k-k1/agent-fleet/control-plane/internal/writegate"
)

// Two tabs share one login cookie. A write of the tab opened as the first user, sent after another
// tab signed in as the second, must not reach a handler (it would be stored as the second user's).
func TestWriteNamingAnotherUserIsRefused(t *testing.T) {
	const first, second = "first@acme.co.jp", "second@acme.co.jp"
	type sent struct{ method, path, named string }
	cases := []struct {
		name    string
		req     sent
		reached bool
	}{
		{"write by the signed-in user", sent{"PUT", "/api/x", second}, true},
		{"write that names nobody", sent{"PUT", "/api/x", ""}, true},
		{"read by the first user's tab", sent{"GET", "/api/x", first}, true},
		{"write by the first user's tab", sent{"PUT", "/api/x", first}, false},
		{"delete by the first user's tab", sent{"DELETE", "/api/x", first}, false},
		{"write on a path outside the login", sent{"POST", "/api/push/release", first}, true},
	}
	exemptExact("/api/push/release") // as its route registration does
	run := func(t *testing.T, h func(next http.Handler) http.Handler, sign func(r *http.Request)) {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				reached, leaked := false, ""
				mux := http.NewServeMux()
				mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
					reached, leaked = true, r.Header.Get(writegate.UserHeader)
				})
				r := httptest.NewRequest(c.req.method, testBase+c.req.path, nil)
				if c.req.named != "" {
					r.Header.Set(writegate.UserHeader, strings.ReplaceAll(c.req.named, "@", "%40"))
				}
				sign(r)
				w := httptest.NewRecorder()
				h(mux).ServeHTTP(w, r)
				if reached != c.reached {
					t.Fatalf("reached the handler = %v, want %v (%d %s)", reached, c.reached, w.Code, w.Body.String())
				}
				if leaked != "" {
					t.Errorf("the handler still sees %s: %q", writegate.UserHeader, leaked)
				}
				if c.reached {
					return
				}
				var body struct {
					Error struct{ Code string } `json:"error"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if w.Code != http.StatusForbidden || body.Error.Code != errCodeSignedInAsOther {
					t.Errorf("answered %d %q, want 403 %s", w.Code, body.Error.Code, errCodeSignedInAsOther)
				}
			})
		}
	}

	t.Run("oauth", func(t *testing.T) {
		cfg := oauthTestConfig(t, stubProvider(auth.GoogleProviderID, newStubIdP(t, &stubIdP{}), auth.TrustEmailVerified))
		cfg.mgr.store = brandTestStore(t)
		b, err := json.Marshal(sessionClaims{Email: second, Exp: time.Now().Add(time.Hour).Unix(), Prov: auth.GoogleProviderID, Sub: "s"})
		if err != nil {
			t.Fatal(err)
		}
		cookie := &http.Cookie{Name: sessionCookie, Value: cfg.signCookie(cookiePurposeSession, b)}
		run(t, func(next http.Handler) http.Handler { return cfg.authGate(cfg.guard(next)) }, func(r *http.Request) { r.AddCookie(cookie) })
	})
	t.Run("proxy", func(t *testing.T) {
		cfg := config{mgr: &manager{store: brandTestStore(t), authMode: "proxy", emailHeader: "X-Forwarded-Email"}}
		run(t, cfg.guard, func(r *http.Request) { r.Header.Set("X-Forwarded-Email", second) })
	})
}

// The Console names the user whoami gave it, so the gate has to compare with that same answer in
// every auth mode. AUTH=dev behind a proxy answers the proxy's email, and its writes must pass.
func TestWriteNamingWhoamiEmailPassesInDevMode(t *testing.T) {
	cfg := config{mgr: &manager{store: brandTestStore(t), authMode: "dev", devUser: "dev", emailHeader: "X-Forwarded-Email"}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/whoami", newWorkspaceAPI(cfg.mgr, false).whoami)
	mux.HandleFunc("PUT /api/x", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	send := func(method, path, named string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, testBase+path, nil)
		r.Header.Set("X-Forwarded-Email", "me@acme.co.jp")
		r.Header.Set(writegate.UserHeader, named)
		w := httptest.NewRecorder()
		cfg.guard(mux).ServeHTTP(w, r)
		return w
	}
	var who struct{ Email string }
	if err := json.Unmarshal(send("GET", "/api/whoami", "").Body.Bytes(), &who); err != nil || who.Email == "" {
		t.Fatalf("whoami: %+v, %v", who, err)
	}
	if w := send("PUT", "/api/x", who.Email); w.Code != http.StatusNoContent {
		t.Errorf("a write naming whoami's email: %d %s", w.Code, w.Body.String())
	}
}
