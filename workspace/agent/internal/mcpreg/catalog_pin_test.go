package mcpreg

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// pinCP is a Control Plane whose poll answer and live pins the test sets apart, so a workspace's
// cache can be stale against the live pin as it is between two polls.
type pinCP struct {
	srv *httptest.Server
	mu  sync.Mutex
	// defs is the poll's answer; live, when set for an id, the live pin (else the one defs has).
	defs []ServerDef
	live map[string]livePinAnswer
	// pollDown and pinDown fail the poll or the pin check with a 503; throttle answers that many
	// pin checks 429 first.
	pollDown, pinDown bool
	// noRoute answers the pin check 404, as a Control Plane from before the route does.
	noRoute  bool
	throttle int
	// signAs signs the answers with another token; replay answers every check with this one.
	signAs string
	replay *livePinAnswer
	// otherID signs the answer for another definition's id.
	otherID bool
	asks    int
	nonces  []string
	// afterAnswer, when set, runs once an answer is written (c.mu held): a Control Plane change
	// that commits right after.
	afterAnswer func(c *pinCP)
}

func newPinCP(t *testing.T) *pinCP {
	t.Helper()
	c := &pinCP{live: map[string]livePinAnswer{}}
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.srv.Close)
	t.Setenv("AF_CP_BASE_URL", c.srv.URL)
	t.Setenv("AF_MCP_TOKEN", "tok")
	return c
}

func (c *pinCP) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	id, isPin := strings.CutPrefix(r.URL.Path, "/internal/mcp-servers/")
	if !isPin {
		c.mu.Lock()
		down, defs := c.pollDown, append([]ServerDef(nil), c.defs...)
		c.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": defs})
		return
	}
	id = strings.TrimSuffix(id, "/catalog-pin")
	var in struct {
		Nonce string `json:"nonce"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asks++
	c.nonces = append(c.nonces, in.Nonce)
	c.answerPin(w, id, in.Nonce)
	if f := c.afterAnswer; f != nil {
		f(c)
	}
}

// answerPin writes the answer to an ask for id's pin with nonce; c.mu is held.
func (c *pinCP) answerPin(w http.ResponseWriter, id, nonce string) {
	switch {
	case c.noRoute:
		w.WriteHeader(http.StatusNotFound)
		return
	case c.pinDown:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	case c.throttle > 0:
		c.throttle--
		w.WriteHeader(http.StatusTooManyRequests)
		return
	case c.replay != nil:
		_ = json.NewEncoder(w).Encode(*c.replay)
		return
	}
	a, ok := c.live[id]
	if !ok {
		a = livePinOf(c.defs, id)
	}
	token, signedID := "tok", id
	if c.signAs != "" {
		token = c.signAs
	}
	if c.otherID {
		signedID = id + "-other"
	}
	_ = json.NewEncoder(w).Encode(signedPin(nonce, signedID, a, token))
}

func (c *pinCP) set(f func(c *pinCP)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(c)
}

func (c *pinCP) askCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asks
}

// pinnedAt is the tenant catalog definition of the server at f, pinned to issuer at generation gen.
func pinnedAt(f *asFake, issuer string, gen int64) ServerDef {
	d := tenantCatalogDef(f.url(""), issuer, false)
	d.CatalogRef.PinGen = gen
	return d
}

// livePinFor is the live pin of d moved to generation gen at issuer.
func livePinFor(d ServerDef, issuer string, gen int64) livePinAnswer {
	return livePinAnswer{Pinned: true, Gen: gen, URL: d.URL, Issuer: issuer}
}

// pinMovedCount counts the polls the check asks for, for one test.
func pinMovedCount(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	old := catalogPinMovedHook.Load()
	SetCatalogPinMovedHook(func() { n.Add(1) })
	t.Cleanup(func() { catalogPinMovedHook.Store(old) })
	return &n
}

// pinEnv is a workspace whose cache holds d (from cp's poll) and, signed in through f, a grant
// made at d's generation.
func pinEnv(t *testing.T, gen int64) (*asFake, *pinCP, ServerDef) {
	t.Helper()
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	cp := newPinCP(t)
	d := pinnedAt(f, f.url(""), gen)
	cp.set(func(c *pinCP) { c.defs = []ServerDef{d} })
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	signInVia(t, f, d.ID)
	if g := currentGrant(d.ID); g == nil || g.CatalogPinGen != gen {
		t.Fatalf("the grant does not record generation %d: %+v", gen, g)
	}
	if _, err := AccessToken(context.Background(), d.ID); err != nil {
		t.Fatalf("the confirmed pin: %v", err)
	}
	return f, cp, d
}

func grantsOf(t *testing.T, id string) int {
	t.Helper()
	s, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, g := range s.MCPOAuth {
		if g.ServerID == id {
			n++
		}
	}
	return n
}

// expire makes id's grant need a renewal at its next use.
func expire(t *testing.T, id string) {
	t.Helper()
	if err := secrets.Update(func(s *secrets.Data) error {
		for i := range s.MCPOAuth {
			if s.MCPOAuth[i].ServerID == id {
				s.MCPOAuth[i].ExpiresAt = 1
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func tokenRequests(f *asFake) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.tokens)
}

// A stale cache: the Control Plane moved the pin (here, another generation at the same issuer)
// and this workspace has not polled. An access token it holds is still presented (the window the
// next poll closes), but no renewal is sent: it is refused, the grant ends, and a poll is asked for.
func TestCatalogPinStaleCacheRefusesTheRenewalAndEndsTheGrant(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	moved := pinMovedCount(t)
	cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 2) })
	asks := cp.askCount()
	if _, err := AccessToken(context.Background(), d.ID); err != nil || cp.askCount() != asks {
		t.Fatalf("presenting a held token: %v, %d asks", err, cp.askCount()-asks)
	}
	expire(t, d.ID)
	sent := tokenRequests(f)
	if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
		t.Fatalf("a renewal on a stale cache: %v", err)
	}
	if tokenRequests(f) != sent {
		t.Fatal("the refresh token was sent")
	}
	if n := grantsOf(t, d.ID); n != 0 {
		t.Fatalf("%d grants of the old pin are left", n)
	}
	if moved.Load() != 1 {
		t.Fatalf("%d polls asked for", moved.Load())
	}
}

// A failed poll keeps the cache, never the renewal: the live pin decides.
func TestCatalogPinFailedPollStillRefuses(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	next := d
	ref := *d.CatalogRef
	ref.Issuer, ref.PinGen = "https://as.b.example", 2
	next.CatalogRef = &ref
	cp.set(func(c *pinCP) { c.defs, c.pollDown = []ServerDef{next}, true })
	if _, err := fetchTenant(); err == nil {
		t.Fatal("the poll did not fail")
	}
	if got, _ := Get(d.ID); got.CatalogRef.PinGen != 1 {
		t.Fatalf("the failed poll changed the cache: %+v", got.CatalogRef)
	}
	expire(t, d.ID)
	sent := tokenRequests(f)
	if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
		t.Fatalf("after a failed poll: %v", err)
	}
	if tokenRequests(f) != sent || grantsOf(t, d.ID) != 0 {
		t.Fatalf("token requests %d, grants %d", tokenRequests(f)-sent, grantsOf(t, d.ID))
	}
}

// A->B->A: the pin moved away and back between two polls of this workspace. The issuer is the
// same, the generation is not: the grant of the first A is neither renewed on the live check, nor
// kept by the poll that brings the second A, nor served after a restart.
func TestCatalogPinMovedAwayAndBackDoesNotReviveTheGrant(t *testing.T) {
	t.Run("before the poll", func(t *testing.T) {
		_, cp, d := pinEnv(t, 1)
		cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 3) })
		expire(t, d.ID)
		if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
			t.Fatalf("the second A: %v", err)
		}
		if grantsOf(t, d.ID) != 0 {
			t.Fatal("the grant of the first A is left")
		}
	})
	t.Run("the poll brings it", func(t *testing.T) {
		f, cp, d := pinEnv(t, 1)
		back := pinnedAt(f, d.CatalogRef.Issuer, 3)
		cp.set(func(c *pinCP) { c.defs = []ServerDef{back} })
		res, err := fetchTenant()
		if err != nil {
			t.Fatal(err)
		}
		if len(res.EndedOAuth) != 1 || !res.EndedOAuth[0].IssuerMoved || len(res.EndedOAuth[0].Removed) != 1 {
			t.Fatalf("the poll ended %+v", res.EndedOAuth)
		}
		// Even a grant of the first A that had stayed in the store does not apply.
		addGrant(t, secrets.MCPOAuthGrant{ServerID: d.ID, Registration: OAuthRegDCR, ClientID: "c", TokenAuth: "none",
			AccessToken: "at-first-a", RefreshToken: "rt-first-a", ExpiresAt: time.Now().Unix() + 3600, ConnectedAt: 1,
			CatalogPinGen: 1})
		if g := currentGrant(d.ID); g != nil {
			t.Fatalf("the first A's grant serves the second: %+v", g)
		}
		restartInMemory()
		if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrNotSignedIn) {
			t.Fatalf("after a restart: %v", err)
		}
	})
}

// addGrant stores g for its definition, at the definition's issuer and URL.
func addGrant(t *testing.T, g secrets.MCPOAuthGrant) {
	t.Helper()
	d, err := Get(g.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	g.Issuer, g.Resource, g.TokenEndpoint = d.CatalogRef.Issuer, d.URL, d.CatalogRef.Issuer+"/token"
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, g)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A Control Plane that cannot be reached, or refuses, confirms nothing: no code is exchanged and
// no token renewed. The grant is kept (nothing says the pin moved) and its held access token is
// still presented.
func TestCatalogPinUnreachableRefusesTheExchangeAndTheRenewal(t *testing.T) {
	for name, down := range map[string]func(t *testing.T, cp *pinCP){
		"refused":     func(_ *testing.T, cp *pinCP) { cp.set(func(c *pinCP) { c.pinDown = true }) },
		"unreachable": func(t *testing.T, _ *pinCP) { t.Setenv("AF_CP_BASE_URL", "http://127.0.0.1:1") },
		"no bridge":   func(t *testing.T, _ *pinCP) { t.Setenv("AF_MCP_TOKEN", "") },
	} {
		t.Run(name, func(t *testing.T) {
			f, cp, d := pinEnv(t, 1)
			moved := pinMovedCount(t)
			req := startReq(nil)
			mustStart(t, d.ID, req)
			down(t, cp)
			sent := tokenRequests(f)
			_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
			wantCode(t, err, OAuthErrCatalogPinUnconfirmed)
			if _, err := AccessToken(context.Background(), d.ID); err != nil {
				t.Fatalf("presenting a held token: %v", err)
			}
			expire(t, d.ID)
			if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinUnconfirmed) {
				t.Fatalf("a renewal: %v", err)
			}
			if tokenRequests(f) != sent || grantsOf(t, d.ID) != 1 || moved.Load() != 0 {
				t.Fatalf("token requests %d, grants %d, polls asked %d", tokenRequests(f)-sent, grantsOf(t, d.ID), moved.Load())
			}
		})
	}
}

// Only an answer signed for this ask counts: another key, another definition's, or a replay of
// an earlier one is no answer. One 429 is retried once.
func TestCatalogPinTakesOnlyItsOwnSignedAnswer(t *testing.T) {
	_, cp, d := pinEnv(t, 1)
	old := catalogPinRetryAfter
	catalogPinRetryAfter = time.Millisecond
	t.Cleanup(func() { catalogPinRetryAfter = old })
	earlier := signedPin("an-earlier-nonce-aaaaaaaaaaaaaaaaaaaaaaa", d.ID, livePinFor(d, d.CatalogRef.Issuer, 1), "tok")
	for name, f := range map[string]func(c *pinCP){
		"another key": func(c *pinCP) { c.signAs = "another-token" },
		"another id":  func(c *pinCP) { c.otherID = true },
		"a replay":    func(c *pinCP) { c.replay = &earlier },
		"twice a 429": func(c *pinCP) { c.throttle = 2 },
		"a bad sig":   func(c *pinCP) { c.replay = &livePinAnswer{Sig: "!"} },
		"unsigned yes": func(c *pinCP) {
			c.replay = &livePinAnswer{Pinned: true, Gen: 1, URL: d.URL, Issuer: d.CatalogRef.Issuer}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cp.set(func(c *pinCP) { c.signAs, c.otherID, c.replay, c.throttle = "", false, nil, 0 })
			cp.set(f)
			expire(t, d.ID)
			if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinUnconfirmed) {
				t.Fatalf("%v", err)
			}
		})
	}
	cp.set(func(c *pinCP) { c.signAs, c.otherID, c.replay, c.throttle = "", false, nil, 1 })
	expire(t, d.ID)
	before := cp.askCount()
	if _, err := AccessToken(context.Background(), d.ID); err != nil || cp.askCount()-before != 2 {
		t.Fatalf("one 429, then the answer: %v after %d asks", err, cp.askCount()-before)
	}
	cp.mu.Lock()
	n := cp.nonces[len(cp.nonces)-2:]
	cp.mu.Unlock()
	if n[0] == n[1] || n[0] == "" {
		t.Fatalf("the retry reused the nonce %q", n[0])
	}
}

// Two workspaces, one pin: an administrator's confirmation in the other workspace moves the pin on
// the Control Plane. This workspace's next renewals are refused before its poll and its grant
// ends; after the poll a sign-in at the new pin is renewed, until the pin moves again.
func TestCatalogPinTwoWorkspacesDoNotOverlap(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	next := pinnedAt(f, d.CatalogRef.Issuer, 2)
	cp.set(func(c *pinCP) { c.defs = []ServerDef{next} }) // the other workspace's confirmation
	expire(t, d.ID)
	sent := tokenRequests(f)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = AccessToken(context.Background(), d.ID)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if !errors.Is(err, ErrCatalogPinMoved) && !errors.Is(err, ErrNotSignedIn) {
			t.Fatalf("renewal %d during the overlap: %v", i, err)
		}
	}
	if tokenRequests(f) != sent || grantsOf(t, d.ID) != 0 {
		t.Fatalf("token requests %d, grants %d", tokenRequests(f)-sent, grantsOf(t, d.ID))
	}
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	signInVia(t, f, d.ID)
	if g := currentGrant(d.ID); g == nil || g.CatalogPinGen != 2 {
		t.Fatalf("the new sign-in: %+v", g)
	}
	expire(t, d.ID)
	if _, err := AccessToken(context.Background(), d.ID); err != nil {
		t.Fatalf("renewed at the new pin: %v", err)
	}
	cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 3) })
	expire(t, d.ID)
	if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
		t.Fatalf("moved again: %v", err)
	}
}

// The code is spent only at the pin the sign-in started at: a move while the browser is away
// ends it before the token request, whether the live pin or a poll brings the move.
func TestCatalogPinMovedDuringTheSignInSpendsNoCode(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	req := startReq(nil)
	mustStart(t, d.ID, req)
	sent := tokenRequests(f)
	cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 2) })
	_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrCatalogPinMoved)
	if tokenRequests(f) != sent {
		t.Fatal("the code was spent")
	}
	if grantsOf(t, d.ID) != 0 {
		t.Fatal("the grant of the old pin is left")
	}
	cp.set(func(c *pinCP) { delete(c.live, d.ID) })
	req = startReq(nil)
	mustStart(t, d.ID, req)
	cp.set(func(c *pinCP) { c.defs = []ServerDef{pinnedAt(f, d.CatalogRef.Issuer, 2)} })
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	_, err = CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	var oe *OAuthError
	if !errors.As(err, &oe) || (oe.Code != OAuthErrStateMismatch && oe.Code != OAuthErrStateUnknown) || tokenRequests(f) != sent {
		t.Fatalf("after the poll: %v", err)
	}
}

// A group's grant: a definition the tenant pins leaves its group's grant (it signs in alone at its
// pin), the grant keeps serving the others and is renewed without any pin check.
func TestCatalogPinLeavesTheGroupGrantToTheOthers(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	cp := newPinCP(t)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c, "s:a")
	b := grantSetDef("t-b", f.url("/b/mcp"), c, "s:b")
	cp.set(func(p *pinCP) { p.defs = []ServerDef{a, b} })
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	signInVia(t, f, "t-a")
	if g := currentGrant("t-b"); g == nil || g.Group == "" {
		t.Fatalf("no group grant: %+v", g)
	}
	pinned := b
	pinned.CatalogRef = &secrets.MCPCatalogRef{Registry: "r", Name: "n", Version: "1", URL: b.URL, Issuer: f.url(""), PinGen: 1}
	cp.set(func(p *pinCP) { p.defs = []ServerDef{a, pinned} })
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	if g := currentGrant("t-b"); g != nil {
		t.Fatalf("the group's grant serves the pinned definition: %+v", g)
	}
	expire(t, "t-a")
	asks := cp.askCount()
	if _, err := AccessToken(context.Background(), "t-a"); err != nil || cp.askCount() != asks {
		t.Fatalf("the group's renewal: %v, %d pin asks", err, cp.askCount()-asks)
	}
}

// The relay answers a refused renewal with a status the CLI cannot take for a sign-in challenge,
// naming the code, and sends nothing upstream.
func TestCatalogPinRelayRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		set    func(c *pinCP, d ServerDef)
		status int
		code   string
	}{
		"moved":       {func(c *pinCP, d ServerDef) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 2) }, http.StatusBadGateway, OAuthErrCatalogPinMoved},
		"unconfirmed": {func(c *pinCP, _ ServerDef) { c.pinDown = true }, http.StatusServiceUnavailable, OAuthErrCatalogPinUnconfirmed},
	} {
		t.Run(name, func(t *testing.T) {
			up := newUpstream(t, okFor("tok-tenant", "at-0"))
			e := newRelayEnv(t, up)
			cp := newPinCP(t)
			d := tenantCatalogDef(up.srv.URL, e.as.url(""), false)
			d.CatalogRef.PinGen = 1
			cp.set(func(p *pinCP) { p.defs = []ServerDef{d} })
			if _, err := fetchTenant(); err != nil {
				t.Fatal(err)
			}
			if err := secrets.Update(func(s *secrets.Data) error {
				s.MCPOAuth = append(s.MCPOAuth, secrets.MCPOAuthGrant{ServerID: d.ID, Issuer: e.as.url(""), Registration: OAuthRegDCR,
					ClientID: "c", TokenAuth: "none", TokenEndpoint: e.as.url("/token"), Resource: d.URL,
					AccessToken: "tok-tenant", RefreshToken: "rt-tenant", ExpiresAt: 1, ConnectedAt: 1, CatalogPinGen: 1})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			cp.set(func(p *pinCP) { c.set(p, d) })
			resp := e.do(http.MethodPost, relayPathPrefix+d.ID, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`), nil)
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			body := string(b) + resp.Header.Get("WWW-Authenticate")
			if resp.StatusCode != c.status || !strings.Contains(body, c.code) || strings.Contains(body, "Bearer") || up.count() != 0 {
				t.Fatalf("%d %s, upstream %d", resp.StatusCode, body, up.count())
			}
		})
	}
}

// What the poll compares: another pin generation is a move even at the same issuer, and a grant
// serves its own generation only. A member's own catalog definition (no generation) is unaffected.
func TestCatalogPinGenerationRules(t *testing.T) {
	a := &secrets.MCPCatalogRef{Issuer: "https://as.example", PinGen: 1}
	b := *a
	b.PinGen = 3
	if !catalogIssuerMoved(a, &b) || catalogIssuerMoved(a, a) {
		t.Fatal("catalogIssuerMoved")
	}
	d := tenantCatalogDef("https://m.example", "https://as.example", false)
	d.CatalogRef.PinGen = 3
	g := &secrets.MCPOAuthGrant{ServerID: d.ID, Issuer: "https://as.example", Registration: OAuthRegDCR, CatalogPinGen: 1}
	if grantApplies(g, d) {
		t.Fatal("a grant of generation 1 serves generation 3")
	}
	g.CatalogPinGen = 3
	if !grantApplies(g, d) {
		t.Fatal("a grant of the live generation does not serve")
	}
	own := d
	ref := *d.CatalogRef
	ref.PinGen = 0
	own.Origin, own.CatalogRef = OriginUser, &ref
	g.CatalogPinGen = 0
	if tenantPinned(own) || !grantApplies(g, own) {
		t.Fatal("a member's own catalog definition")
	}
	if tenantPinned(tenantCatalogDef("https://m.example", "", true)) {
		t.Fatal("a definition without OAuth is checked")
	}
	bad := d
	neg := *d.CatalogRef
	neg.PinGen = -1
	bad.CatalogRef = &neg
	if tenantCatalogRefValid(bad) {
		t.Fatal("a negative generation is accepted")
	}
}

// A poll that brings another generation while the code is being exchanged: the token the exchange
// got is not stored.
func TestCatalogPinMovedDuringTheExchangeStoresNothing(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	req := startReq(nil)
	mustStart(t, d.ID, req)
	completeAfterExchange = func() {
		completeAfterExchange = func() {}
		cp.set(func(c *pinCP) { c.defs = []ServerDef{pinnedAt(f, d.CatalogRef.Issuer, 2)} })
		if _, err := fetchTenant(); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { completeAfterExchange = func() {} })
	_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrStateMismatch)
	if g := currentGrant(d.ID); g != nil {
		t.Fatalf("a grant serves: %+v", g)
	}
	if n := revokeCount(f); n != 0 {
		t.Fatalf("%d revocations at the issuer the pin left", n)
	}
}

func revokeCount(f *asFake) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.revokes)
}

// A grant whose pin moved is retired here and nothing is sent for it to the authorization server
// the pin left: not by the refused renewal, the poll, or a member's Disconnect on a stale cache.
// A Disconnect the Control Plane confirms still revokes.
func TestCatalogPinMovedRevokesNothingAtTheOldIssuer(t *testing.T) {
	moved := func(cp *pinCP, d ServerDef) {
		cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 2) })
	}
	for name, c := range map[string]struct {
		run     func(t *testing.T, f *asFake, cp *pinCP, d ServerDef)
		revokes int
	}{
		"the renewal": {func(t *testing.T, _ *asFake, cp *pinCP, d ServerDef) {
			moved(cp, d)
			expire(t, d.ID)
			if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
				t.Fatal(err)
			}
		}, 0},
		"the poll": {func(t *testing.T, f *asFake, cp *pinCP, d ServerDef) {
			cp.set(func(c *pinCP) { c.defs = []ServerDef{pinnedAt(f, d.CatalogRef.Issuer, 2)} })
			res, err := fetchTenant()
			if err != nil || len(res.EndedOAuth) != 1 {
				t.Fatalf("%v %+v", err, res.EndedOAuth)
			}
			if err := EndTenantSignIn(context.Background(), res.EndedOAuth[0]); err != nil {
				t.Fatal(err)
			}
		}, 0},
		"a disconnect on a stale cache": {func(t *testing.T, _ *asFake, cp *pinCP, d ServerDef) {
			moved(cp, d)
			if res, err := DisconnectOAuth(context.Background(), d.ID); err != nil || !res.HadGrant || res.Revoked {
				t.Fatalf("%+v %v", res, err)
			}
		}, 0},
		"a disconnect with no answer": {func(t *testing.T, _ *asFake, cp *pinCP, d ServerDef) {
			cp.set(func(c *pinCP) { c.pinDown = true })
			if res, err := DisconnectOAuth(context.Background(), d.ID); err != nil || !res.HadGrant || res.Revoked {
				t.Fatalf("%+v %v", res, err)
			}
		}, 0},
		"a confirmed disconnect": {func(t *testing.T, _ *asFake, _ *pinCP, d ServerDef) {
			if res, err := DisconnectOAuth(context.Background(), d.ID); err != nil || !res.Revoked {
				t.Fatalf("%+v %v", res, err)
			}
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f, cp, d := pinEnv(t, 1)
			if g := currentGrant(d.ID); g == nil || g.RevocationEndpoint == "" || g.RefreshToken == "" {
				t.Fatalf("the grant offers nothing to revoke: %+v", g)
			}
			c.run(t, f, cp, d)
			if grantsOf(t, d.ID) != 0 {
				t.Fatal("the grant is left")
			}
			if n := revokeCount(f); n != c.revokes {
				t.Fatalf("%d revocations, want %d", n, c.revokes)
			}
		})
	}
}

// A pinned sign-in's token that is not stored (here a Disconnect landed meanwhile) is dropped
// without a revocation; the Disconnect's own revocation, confirmed, still goes.
func TestCatalogPinUnstoredTokenIsDroppedLocally(t *testing.T) {
	f, _, d := pinEnv(t, 1)
	req := startReq(nil)
	mustStart(t, d.ID, req)
	completeAfterExchange = func() {
		completeAfterExchange = func() {}
		if _, err := DisconnectOAuth(context.Background(), d.ID); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { completeAfterExchange = func() {} })
	_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrStateMismatch)
	if n := revokeCount(f); n != 1 { // the disconnected grant only
		t.Fatalf("%d revocations", n)
	}
}

// A retirement that runs late, after a poll brought a newer pin and the member signed in at it,
// takes only the generation it found stale: the new grant and a sign-in open at the new pin stay.
func TestCatalogPinLateRetirementLeavesANewerPin(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 2) })
	ended, err := catalogPinCheck(context.Background(), d, false)
	if !errors.Is(err, ErrCatalogPinMoved) || ended == nil {
		t.Fatalf("%v", err)
	}
	cp.set(func(c *pinCP) {
		delete(c.live, d.ID)
		c.defs = []ServerDef{pinnedAt(f, d.CatalogRef.Issuer, 3)}
	})
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	signInVia(t, f, d.ID)
	mustStart(t, d.ID, startReq(nil))
	ended()
	if g := currentGrant(d.ID); g == nil || g.CatalogPinGen != 3 {
		t.Fatalf("the grant at the newer pin: %+v", g)
	}
	if pendingAuthCount() != 1 {
		t.Fatal("the sign-in open at the newer pin ended")
	}
}

// The live pin is an answer about one moment. A confirmation that commits on the Control Plane
// right after the answer is signed does not stop the renewal that answer let through (the one
// request the design leaves); the next renewal is refused.
func TestCatalogPinAnswerIsOneMoment(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	cp.set(func(c *pinCP) {
		c.afterAnswer = func(c *pinCP) {
			c.afterAnswer = nil
			c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 2)
		}
	})
	expire(t, d.ID)
	sent := tokenRequests(f)
	if _, err := AccessToken(context.Background(), d.ID); err != nil {
		t.Fatalf("the renewal the answer let through: %v", err)
	}
	if tokenRequests(f) != sent+1 {
		t.Fatalf("%d token requests", tokenRequests(f)-sent)
	}
	expire(t, d.ID)
	if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
		t.Fatalf("the next renewal: %v", err)
	}
}

// The hook is set at boot while the relay may already be renewing: setting and telling race-free.
func TestCatalogPinMovedHookIsSafeToSetWhileServing(t *testing.T) {
	old := catalogPinMovedHook.Load()
	t.Cleanup(func() { catalogPinMovedHook.Store(old) })
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			SetCatalogPinMovedHook(func() {})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			tellPinMoved()
		}
	}()
	wg.Wait()
}

// A cache with no generation (from a Control Plane that sends none, or not yet polled since one
// does) is pinned at 0 and checked like any other: no code is spent and nothing renewed unless
// the Control Plane confirms it.
func TestCatalogPinWithoutAGenerationIsChecked(t *testing.T) {
	t.Run("an older Control Plane", func(t *testing.T) {
		f, cp, d := pinEnv(t, 0)
		cp.set(func(c *pinCP) { c.noRoute = true })
		req := startReq(nil)
		mustStart(t, d.ID, req)
		sent := tokenRequests(f)
		_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
		wantCode(t, err, OAuthErrCatalogPinUnconfirmed)
		expire(t, d.ID)
		if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinUnconfirmed) {
			t.Fatalf("a renewal: %v", err)
		}
		if tokenRequests(f) != sent {
			t.Fatalf("%d token requests", tokenRequests(f)-sent)
		}
	})
	t.Run("a newer Control Plane before the poll", func(t *testing.T) {
		f, cp, d := pinEnv(t, 0)
		cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 1) })
		req := startReq(nil)
		mustStart(t, d.ID, req)
		sent := tokenRequests(f)
		_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
		wantCode(t, err, OAuthErrCatalogPinMoved)
		if tokenRequests(f) != sent || revokeCount(f) != 0 {
			t.Fatalf("token requests %d, revocations %d", tokenRequests(f)-sent, revokeCount(f))
		}
	})
	t.Run("a late retirement of generation 0", func(t *testing.T) {
		f, cp, d := pinEnv(t, 0)
		cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 1) })
		ended, err := catalogPinCheck(context.Background(), d, false)
		if !errors.Is(err, ErrCatalogPinMoved) {
			t.Fatal(err)
		}
		cp.set(func(c *pinCP) {
			delete(c.live, d.ID)
			c.defs = []ServerDef{pinnedAt(f, d.CatalogRef.Issuer, 1)}
		})
		if _, err := fetchTenant(); err != nil {
			t.Fatal(err)
		}
		mustStart(t, d.ID, startReq(nil))
		ended()
		if pendingAuthCount() != 1 {
			t.Fatal("the sign-in open at generation 1 ended")
		}
	})
}

// The poll retires a pinned definition's grants locally, whatever the new set says: an unsigned
// poll is no confirmation of the pin (a moved pin left out of the set, or a reference the poll
// lacks and the cache fills in), and the cleanup asks the Control Plane nothing.
func TestCatalogPinPollRevokesNothingForAPin(t *testing.T) {
	for name, c := range map[string]struct {
		next    func(f *asFake, d ServerDef) []ServerDef
		revokes int
	}{
		"left out after a move": {func(*asFake, ServerDef) []ServerDef { return nil }, 0},
		"unpinned": {func(_ *asFake, d ServerDef) []ServerDef {
			n := d
			n.CatalogRef = nil
			n.URL += "/other"
			return []ServerDef{n}
		}, 0},
		"the same pin, another client": {func(f *asFake, d ServerDef) []ServerDef {
			n := d
			n.OAuthClient = &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp"}
			return []ServerDef{n}
		}, 0},
		// keepCatalogPins puts the cached pin back into a poll that lacks the reference: that is
		// not the Control Plane confirming it.
		"the reference missing, another client": {func(f *asFake, d ServerDef) []ServerDef {
			n := d
			n.CatalogRef = nil
			n.OAuthClient = &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp"}
			return []ServerDef{n}
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f, cp, d := pinEnv(t, 1)
			cp.set(func(p *pinCP) {
				p.live[d.ID] = livePinFor(d, "https://as.b.example", 2)
				p.defs = c.next(f, d)
			})
			res, err := fetchTenant()
			if err != nil || len(res.EndedOAuth) != 1 {
				t.Fatalf("%v %+v", err, res.EndedOAuth)
			}
			if err := EndTenantSignIn(context.Background(), res.EndedOAuth[0]); err != nil {
				t.Fatal(err)
			}
			if grantsOf(t, d.ID) != 0 || revokeCount(f) != c.revokes {
				t.Fatalf("grants %d, revocations %d, want %d", grantsOf(t, d.ID), revokeCount(f), c.revokes)
			}
		})
	}
}

// An exchange whose pin the Control Plane moves while it is out, with a Disconnect from another
// tab landing meanwhile: neither the Disconnect nor the dropped token revokes anything, though
// the cache still holds the old pin.
func TestCatalogPinMovedDuringTheExchangeAndADisconnectRevokesNothing(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	req := startReq(nil)
	mustStart(t, d.ID, req)
	completeAfterExchange = func() {
		completeAfterExchange = func() {}
		cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, "https://as.b.example", 2) })
		if res, err := DisconnectOAuth(context.Background(), d.ID); err != nil || res.Revoked {
			t.Errorf("%+v %v", res, err)
		}
	}
	t.Cleanup(func() { completeAfterExchange = func() {} })
	_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrStateMismatch)
	if n := revokeCount(f); n != 0 {
		t.Fatalf("%d revocations at the issuer the pin left", n)
	}
}

// A Disconnect asks for the live pin under the locks, right before revoking: a move that
// commits while it waits for a renewal of the grant to finish is seen.
func TestCatalogPinDisconnectAsksAfterTheLocks(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	g := currentGrant(d.ID)
	m := lockFor(grantKey(g))
	m.Lock()
	done := make(chan DisconnectResult, 1)
	go func() {
		res, err := DisconnectOAuth(context.Background(), d.ID)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	time.Sleep(100 * time.Millisecond) // the Disconnect is waiting for the grant's lock
	cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, "https://as.b.example", 2) })
	m.Unlock()
	if res := <-done; res.Revoked || revokeCount(f) != 0 {
		t.Fatalf("%+v, %d revocations", res, revokeCount(f))
	}
}

// A callback whose exchange passed its check before another request saw the pin move, and whose
// answer comes back after the retirement, stores nothing: the generation was seen stale. A sign-in
// at the newer pin stores as usual.
func TestCatalogPinLateCallbackDoesNotStoreARetiredPin(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	req := startReq(nil)
	mustStart(t, d.ID, req)
	completeAfterExchange = func() {
		completeAfterExchange = func() {}
		cp.set(func(c *pinCP) { c.live[d.ID] = livePinFor(d, d.CatalogRef.Issuer, 2) })
		expire(t, d.ID)
		if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
			t.Errorf("the renewal that sees the move: %v", err)
		}
	}
	t.Cleanup(func() { completeAfterExchange = func() {} })
	_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrStateMismatch)
	if grantsOf(t, d.ID) != 0 || revokeCount(f) != 0 {
		t.Fatalf("grants %d, revocations %d", grantsOf(t, d.ID), revokeCount(f))
	}
	cp.set(func(c *pinCP) {
		delete(c.live, d.ID)
		c.defs = []ServerDef{pinnedAt(f, d.CatalogRef.Issuer, 2)}
	})
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	signInVia(t, f, d.ID)
	if g := currentGrant(d.ID); g == nil || g.CatalogPinGen != 2 {
		t.Fatalf("the sign-in at the newer pin: %+v", g)
	}
}

// A pin hidden for a while (the row disabled, or its headers not opening: a signed pinned=false,
// and a poll that leaves the row out) and shown again at the same generation before the exchange:
// a sign-in opened in the browser before the hidden span exchanges, stores and renews, without a
// restart, and so does a fresh one.
func TestCatalogPinHiddenThenShownBeforeTheExchangeSignsIn(t *testing.T) {
	for _, polled := range []bool{false, true} {
		name := "disabled, not polled"
		if polled {
			name = "headers not opening, polled"
		}
		t.Run(name, func(t *testing.T) {
			f, cp, d := pinEnv(t, 1)
			req := startReq(nil)
			mustStart(t, d.ID, req) // opened in the browser before the hidden span
			cp.set(func(c *pinCP) { c.live[d.ID] = livePinAnswer{} })
			expire(t, d.ID)
			if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
				t.Fatalf("the renewal while hidden: %v", err)
			}
			if polled {
				cp.set(func(c *pinCP) { c.defs = nil })
				if _, err := fetchTenant(); err != nil {
					t.Fatal(err)
				}
				if _, err := Get(d.ID); err == nil {
					t.Fatal("the poll kept a row the Control Plane left out")
				}
				cp.set(func(c *pinCP) { c.defs = []ServerDef{d} })
				if _, err := fetchTenant(); err != nil {
					t.Fatal(err)
				}
				req = startReq(nil) // the poll ended the sign-in the row's removal covered
				mustStart(t, d.ID, req)
			}
			cp.set(func(c *pinCP) { delete(c.live, d.ID) }) // shown again, same generation
			if _, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
				t.Fatalf("the exchange after the pin came back: %v", err)
			}
			if g := currentGrant(d.ID); g == nil || g.CatalogPinGen != 1 {
				t.Fatalf("%+v", g)
			}
			expire(t, d.ID)
			if _, err := AccessToken(context.Background(), d.ID); err != nil {
				t.Fatalf("renewed after the pin came back: %v", err)
			}
			signInVia(t, f, d.ID)
		})
	}
}

// An exchange out while a live answer sees the pin hidden (the Control Plane moved it and then
// disabled the row, so only pinned=false is visible) stores nothing when it comes back: the
// retirement is not undone, even though the code was sent.
func TestCatalogPinHiddenDuringTheExchangeStoresNothing(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	req := startReq(nil)
	mustStart(t, d.ID, req)
	completeAfterExchange = func() {
		completeAfterExchange = func() {}
		cp.set(func(c *pinCP) { c.live[d.ID] = livePinAnswer{} })
		expire(t, d.ID)
		if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
			t.Errorf("the renewal that sees the pin hidden: %v", err)
		}
	}
	t.Cleanup(func() { completeAfterExchange = func() {} })
	_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrStateMismatch)
	if grantsOf(t, d.ID) != 0 || revokeCount(f) != 0 {
		t.Fatalf("grants %d, revocations %d", grantsOf(t, d.ID), revokeCount(f))
	}
}

// A late answer about an older generation does not stop a sign-in at the newer one.
func TestCatalogPinStaleAnswerOfAnOlderPinLeavesANewerSignIn(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	cp.set(func(c *pinCP) { c.defs = []ServerDef{pinnedAt(f, d.CatalogRef.Issuer, 2)} })
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	req := startReq(nil)
	mustStart(t, d.ID, req)
	if _, err := catalogPinCheck(context.Background(), d, false); !errors.Is(err, ErrCatalogPinMoved) {
		t.Fatalf("the late check of generation 1: %v", err)
	}
	if _, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatalf("the sign-in at generation 2: %v", err)
	}
	if g := currentGrant(d.ID); g == nil || g.CatalogPinGen != 2 {
		t.Fatalf("%+v", g)
	}
}

// Another request sees the pin hidden while this exchange's own check is out, and the pin is back
// before the Control Plane reads it for this one: the check answers the right pin, but the
// retirement that other answer ran must not be undone, so no code is sent.
func TestCatalogPinHiddenWhileTheCheckIsOutSendsNoCode(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	req := startReq(nil)
	mustStart(t, d.ID, req)
	cp.set(func(c *pinCP) {
		c.afterAnswer = func(*pinCP) {
			c.afterAnswer = nil
			// The other request's answer (pinned=false) lands now. It is recorded directly: a
			// second ask from inside the fake's handler would wait on the fake itself.
			markPinStale(d.ID, 1)
		}
	})
	sent := tokenRequests(f)
	_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrStateMismatch)
	if tokenRequests(f) != sent {
		t.Fatal("the code was sent")
	}
}

// A retirement for a hidden pin that runs late, after the pin came back at the same generation and
// a sign-in confirmed after that stored its grant, leaves that grant; one confirmed before the
// hidden answer still goes.
func TestCatalogPinLateHiddenRetirementLeavesALaterSignIn(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	older := *currentGrant(d.ID) // confirmed before the hidden answer
	cp.set(func(c *pinCP) { c.live[d.ID] = livePinAnswer{} })
	ended, err := catalogPinCheck(context.Background(), d, false)
	if !errors.Is(err, ErrCatalogPinMoved) || ended == nil {
		t.Fatalf("%v", err)
	}
	cp.set(func(c *pinCP) { delete(c.live, d.ID) }) // back at the same generation
	signInVia(t, f, d.ID)                           // replaces the older grant in the store
	later := currentGrant(d.ID)
	if later == nil || later.SignInID == older.SignInID {
		t.Fatalf("no new sign-in: %+v", later)
	}
	// Put the older grant back next to the new one, as a store that kept both would hold them.
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, older)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ids := func() []string {
		s, _ := secrets.Load()
		var out []string
		for _, g := range s.MCPOAuth {
			if g.ServerID == d.ID {
				out = append(out, g.SignInID)
			}
		}
		return out
	}
	if n := len(ids()); n != 2 {
		t.Fatalf("%d grants before the retirement, want both", n)
	}
	ended()
	if left := ids(); len(left) != 1 || left[0] != later.SignInID {
		t.Fatalf("grants left %v, want only the later sign-in %s", left, later.SignInID)
	}
}

// The record of each sign-in's confirmation is only as large as the store: a sign-in's entry goes
// once its grant is no longer stored.
func TestCatalogPinStoreRecordIsPruned(t *testing.T) {
	f, _, d := pinEnv(t, 1)
	for i := 0; i < 5; i++ {
		signInVia(t, f, d.ID)
	}
	staleMu.Lock()
	n := len(pinStoredAt)
	_, ok := pinStoredAt[currentGrant(d.ID).SignInID]
	staleMu.Unlock()
	if n != 1 || !ok {
		t.Fatalf("%d records after six sign-ins of one grant (current recorded: %v)", n, ok)
	}
}

// The answers the Control Plane's route writes (its test checks it writes exactly these) verify
// here, each only for its own id, nonce and token.
func TestCatalogPinVerifiesTheControlPlanesAnswers(t *testing.T) {
	raw, err := os.ReadFile("testdata/catalog-pin-answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Token string `json:"token"`
		Nonce string `json:"nonce"`
		Cases []struct {
			ID     string        `json:"id"`
			Answer livePinAnswer `json:"answer"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil || len(fx.Cases) == 0 {
		t.Fatalf("%v %d", err, len(fx.Cases))
	}
	verifies := func(token, nonce, id string, a livePinAnswer) bool {
		sig, err := base64.RawURLEncoding.DecodeString(a.Sig)
		return err == nil && hmac.Equal(sig, catalogPinSig(token, catalogPinSigned(nonce, id, a)))
	}
	seen := map[string]bool{}
	for _, c := range fx.Cases {
		seen[c.ID] = true
		if !verifies(fx.Token, fx.Nonce, c.ID, c.Answer) {
			t.Errorf("%s: the Control Plane's answer does not verify", c.ID)
		}
		if verifies(fx.Token+"x", fx.Nonce, c.ID, c.Answer) || verifies(fx.Token, "B"+fx.Nonce[1:], c.ID, c.Answer) ||
			verifies(fx.Token, fx.Nonce, c.ID+"x", c.Answer) {
			t.Errorf("%s: it verifies for another token, nonce or id", c.ID)
		}
	}
	for _, id := range []string{"pinned", "unpinned", "no-oauth"} {
		if !seen[id] {
			t.Errorf("the fixture has no %q case", id)
		}
	}
	// The no-OAuth answer is read as one: a pin the cache holds with OAuth is moved by it.
	for _, c := range fx.Cases {
		if c.ID == "no-oauth" && (!c.Answer.Pinned || !c.Answer.NoOAuth || c.Answer.Issuer != "") {
			t.Errorf("the no-OAuth answer decodes as %+v", c.Answer)
		}
	}
}

// The issuer move end to end on this side: the Control Plane confirms another issuer, or adopts a
// version at another issuer and URL, or without OAuth, and this workspace has not polled. A sign-in
// open in the browser is refused at its exchange and a held grant at its renewal, nothing is sent
// to either authorization server, and the grant is retired here. A workspace that does neither
// presents its held token until its next poll (the window), and that poll retires the grant without
// a revocation; a grant of the old pin never serves again.
func TestCatalogPinIssuerMoveEndToEnd(t *testing.T) {
	moves := map[string]func(d ServerDef) (ServerDef, livePinAnswer){
		"an issuer confirmation": func(d ServerDef) (ServerDef, livePinAnswer) {
			n, r := d, *d.CatalogRef
			r.Issuer, r.PinGen = "https://as.b.example", 2
			n.CatalogRef = &r
			return n, livePinAnswer{Pinned: true, Gen: 2, URL: n.URL, Issuer: r.Issuer}
		},
		"an adoption at another issuer and URL": func(d ServerDef) (ServerDef, livePinAnswer) {
			n, r := d, *d.CatalogRef
			n.URL = d.URL + "/v2"
			r.URL, r.Issuer, r.Version, r.PinGen = n.URL, "https://as.b.example", "2", 2
			n.CatalogRef = &r
			return n, livePinAnswer{Pinned: true, Gen: 2, URL: n.URL, Issuer: r.Issuer}
		},
		"an adoption without OAuth": func(d ServerDef) (ServerDef, livePinAnswer) {
			n, r := d, *d.CatalogRef
			r.Issuer, r.NoOAuth, r.Version, r.PinGen = "", true, "2", 2
			n.CatalogRef, n.Auth = &r, ""
			return n, livePinAnswer{Pinned: true, Gen: 2, URL: n.URL, NoOAuth: true}
		},
	}
	for name, move := range moves {
		t.Run(name+": a stale workspace's exchange", func(t *testing.T) {
			f, cp, d := pinEnv(t, 1)
			req := startReq(nil)
			mustStart(t, d.ID, req)
			_, live := move(d)
			cp.set(func(c *pinCP) { c.live[d.ID] = live })
			sent, asks := tokenRequests(f), cp.askCount()
			_, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
			wantCode(t, err, OAuthErrCatalogPinMoved)
			if cp.askCount() != asks+1 || tokenRequests(f) != sent || revokeCount(f) != 0 || grantsOf(t, d.ID) != 0 {
				t.Fatalf("asks %d, token requests %d, revocations %d, grants %d",
					cp.askCount()-asks, tokenRequests(f)-sent, revokeCount(f), grantsOf(t, d.ID))
			}
		})
		t.Run(name+": a stale workspace's refresh", func(t *testing.T) {
			f, cp, d := pinEnv(t, 1)
			_, live := move(d)
			cp.set(func(c *pinCP) { c.live[d.ID] = live })
			expire(t, d.ID)
			if grantsOf(t, d.ID) != 1 {
				t.Fatal("no grant to renew")
			}
			sent, asks := tokenRequests(f), cp.askCount()
			if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrCatalogPinMoved) {
				t.Fatalf("the renewal: %v", err)
			}
			if cp.askCount() != asks+1 || tokenRequests(f) != sent || revokeCount(f) != 0 || grantsOf(t, d.ID) != 0 {
				t.Fatalf("asks %d, token requests %d, revocations %d, grants %d",
					cp.askCount()-asks, tokenRequests(f)-sent, revokeCount(f), grantsOf(t, d.ID))
			}
		})
		t.Run(name+": the poll", func(t *testing.T) {
			f, cp, d := pinEnv(t, 1)
			next, live := move(d)
			cp.set(func(c *pinCP) { c.live[d.ID] = live })
			if _, err := AccessToken(context.Background(), d.ID); err != nil {
				t.Fatalf("the held token before the poll (the window): %v", err)
			}
			cp.set(func(c *pinCP) { c.defs = []ServerDef{next}; delete(c.live, d.ID) })
			res, err := fetchTenant()
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range res.EndedOAuth {
				if err := EndTenantSignIn(context.Background(), e); err != nil {
					t.Fatal(err)
				}
			}
			if revokeCount(f) != 0 || grantsOf(t, d.ID) != 0 {
				t.Fatalf("revocations %d, grants %d", revokeCount(f), grantsOf(t, d.ID))
			}
			if _, err := AccessToken(context.Background(), d.ID); err == nil {
				t.Fatal("a token after the poll")
			}
			addGrant(t, secrets.MCPOAuthGrant{ServerID: d.ID, Registration: OAuthRegDCR, ClientID: "c", TokenAuth: "none",
				AccessToken: "at-old-pin", RefreshToken: "rt-old-pin", ExpiresAt: time.Now().Unix() + 3600, ConnectedAt: 1, CatalogPinGen: 1})
			if g := currentGrant(d.ID); g != nil {
				t.Fatalf("a grant of the old pin serves: %+v", g)
			}
		})
	}
}

// Each field of the live pin is compared on its own: an answer that differs from the cache in only
// one of them is a moved pin, even at the same generation.
func TestCatalogPinComparesEveryField(t *testing.T) {
	for name, edit := range map[string]func(a *livePinAnswer){
		"no OAuth":   func(a *livePinAnswer) { a.NoOAuth = true },
		"the issuer": func(a *livePinAnswer) { a.Issuer = "https://as.b.example" },
		"the URL":    func(a *livePinAnswer) { a.URL += "/v2" },
		"unpinned":   func(a *livePinAnswer) { a.Pinned = false },
	} {
		t.Run(name, func(t *testing.T) {
			_, cp, d := pinEnv(t, 1)
			a := livePinFor(d, d.CatalogRef.Issuer, 1)
			edit(&a)
			cp.set(func(c *pinCP) { c.live[d.ID] = a })
			if _, err := catalogPinCheck(context.Background(), d, false); !errors.Is(err, ErrCatalogPinMoved) {
				t.Fatalf("%v", err)
			}
		})
	}
}

// A sign-in's write forgets only the records of the grants it replaced. Another definition's
// sign-in that recorded after this write read the store (under its own lock) keeps its record,
// so a late retirement still sees it confirmed.
func TestCatalogPinStoreRecordOfAnotherDefinitionSurvives(t *testing.T) {
	f, _, d := pinEnv(t, 1)
	// Definition B's sign-in stores and records between this write's read and its end; its grant
	// is not in what this write sees.
	recordPinStore("sign-in-of-b", 7)
	before := currentGrant(d.ID).SignInID
	signInVia(t, f, d.ID)
	staleMu.Lock()
	b, okB := pinStoredAt["sign-in-of-b"]
	_, okOld := pinStoredAt[before]
	staleMu.Unlock()
	if !okB || b != 7 {
		t.Fatal("definition B's record went with this write")
	}
	if okOld {
		t.Fatal("the replaced sign-in's record is left")
	}
}

// A poll that ends a just-stored grant cannot sweep it between the store write and its record:
// the record is made under the gate the poll's write side waits for, so the sweep forgets it and
// no record of a removed grant is left behind. The gate's hold is asserted directly, not inferred
// from a poll failing to finish in some interval.
func TestCatalogPinPollSweepAfterTheRecord(t *testing.T) {
	f, cp, d := pinEnv(t, 1)
	req := startReq(nil)
	mustStart(t, d.ID, req)
	next, _ := func() (ServerDef, livePinAnswer) {
		n, r := d, *d.CatalogRef
		r.Issuer, r.PinGen = "https://as.b.example", 2
		n.CatalogRef = &r
		return n, livePinAnswer{}
	}()
	var stored string
	polled := make(chan error, 1)
	afterGrantStored = func() {
		afterGrantStored = nil
		stored = currentGrantIgnoringPin(t, d.ID)
		// Nothing else in this fixture reads or writes the gate: a free write side means the
		// sign-in let go of it before its record.
		if g := catalogGate(d.ID); g.TryLock() {
			g.Unlock()
			t.Error("the gate is free between the grant's write and its record")
		}
		cp.set(func(c *pinCP) { c.defs = []ServerDef{next} })
		go func() {
			res, err := fetchTenant()
			if err == nil {
				for _, e := range res.EndedOAuth {
					if err = EndTenantSignIn(context.Background(), e); err != nil {
						break
					}
				}
			}
			polled <- err
		}()
	}
	t.Cleanup(func() { afterGrantStored = nil })
	if _, err := CompleteOAuth(context.Background(), d.ID, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	if err := <-polled; err != nil {
		t.Fatal(err)
	}
	if grantsOf(t, d.ID) != 0 {
		t.Fatal("the poll left the grant")
	}
	staleMu.Lock()
	_, left := pinStoredAt[stored]
	staleMu.Unlock()
	if stored == "" || left {
		t.Fatalf("a record of the swept sign-in %q is left", stored)
	}
}

// currentGrantIgnoringPin is the SignInID of id's last stored grant, read from the store itself.
func currentGrantIgnoringPin(t *testing.T, id string) string {
	t.Helper()
	s, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	last := ""
	for _, g := range s.MCPOAuth {
		if g.ServerID == id {
			last = g.SignInID
		}
	}
	return last
}
