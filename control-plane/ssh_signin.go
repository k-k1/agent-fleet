package main

// Sign-in for Workspace SSH (ADR 0152, addendum 2026-12-18): the approval page a member opens
// from `af-ssh-helper login`, and the exchange that turns the approval into a registered device.
// It is a flow of its own, not the /mcp authorization server: no dynamic registration, no
// refresh token, and a device key instead of a bearer token.
//
// Served only when AF_SSH=1 and the public URL is https. While it is not served every route
// here answers 404, a signed-out visitor included (authGate).

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"filippo.io/edwards25519"

	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	sshLoginPath     = "/ssh/login"
	sshLoginAllow    = "/ssh/login/allow"
	sshLoginExchange = "/ssh/login/exchange"

	// The consent ticket lives while the member reads the page. The code only has to cross from
	// the browser to the helper on the same machine, so it lives seconds.
	sshTicketTTL = 5 * time.Minute
	sshCodeTTL   = 30 * time.Second
	// A device that is not used for sshDeviceIdle ends, and none lasts past sshDeviceAbs.
	sshDeviceIdle = 30 * 24 * time.Hour
	sshDeviceAbs  = 90 * 24 * time.Hour

	// sshSignPrefix separates the exchange signature from anything else the device key signs
	// (a connection request, an OpenSSH user authentication).
	sshSignPrefix = "af-ssh-signin/v1\n"

	// sshRetention is how long an ended device and a spent code are kept, and sshPruneEvery how
	// often a request pays for removing them.
	sshRetention  = 7 * 24 * time.Hour
	sshPruneEvery = 10 * time.Minute

	// sshMaxChoices bounds the tickets one page view writes, one per eligible membership.
	sshMaxChoices = 8

	sshPagesPerHour        = 30
	sshAllowsPerHour       = 60
	sshExchangesPerHour    = 120
	sshMaxFieldRunes       = 64
	sshMaxExchangeBytes    = 4 << 10
	sshMinPort, sshMaxPort = 1024, 65535
)

// sshSigninSwitches is the process environment the sign-in reads at construction.
type sshSigninSwitches struct{ on bool } // AF_SSH == "1"

func sshSigninSwitchesFromEnv() sshSigninSwitches {
	return sshSigninSwitches{on: envx.Or("AF_SSH", "") == "1"}
}

type sshSigninAPI struct {
	mgr    *manager
	now    func() time.Time
	brand  *brandResolver
	served bool
	// origin is the Console's origin in the one form a browser sends it and the helper signs it:
	// https, lower-case host, no default port, no trailing slash.
	origin    string
	pages     *rateLimiter
	allows    *rateLimiter
	exch      *rateLimiter
	lastPrune atomic.Int64
}

// sshOrigin normalises the public base URL to an https origin, or reports that it is none.
func sshOrigin(base string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" && port != "443" {
		host += ":" + port
	}
	return "https://" + host, true
}

func newSSHSigninAPI(cfg config) *sshSigninAPI {
	return newSSHSigninAPIWith(cfg, sshSigninSwitchesFromEnv())
}

func newSSHSigninAPIWith(cfg config, sw sshSigninSwitches) *sshSigninAPI {
	m := cfg.mgr
	a := &sshSigninAPI{mgr: m, now: time.Now, brand: cfg.brand,
		pages:  newRateLimiter(sshPagesPerHour, time.Hour, 10000),
		allows: newRateLimiter(sshAllowsPerHour, time.Hour, 10000),
		exch:   newRateLimiter(sshExchangesPerHour, time.Hour, 10000)}
	origin, httpsOK := sshOrigin(m.publicBaseURL)
	a.origin = origin
	a.served = sw.on && httpsOK
	m.sshSigninServed.Store(a.served)
	return a
}

func registerSSHSigninRoutes(mux *http.ServeMux, cfg config) *sshSigninAPI {
	a := newSSHSigninAPI(cfg)
	a.mount(mux)
	return a
}

func (a *sshSigninAPI) mount(mux *http.ServeMux) {
	// The exchange carries no session: the device key's signature is its authentication.
	exemptExact(sshLoginExchange)
	mux.HandleFunc(sshLoginPath, a.gate(http.MethodGet, a.page))
	mux.HandleFunc(sshLoginAllow, a.gate(http.MethodPost, a.allow))
	mux.HandleFunc(sshLoginExchange, a.gate(http.MethodPost, a.exchange))
}

// gate answers 404 while the deployment does not serve SSH sign-in, whatever the method, then 405.
func (a *sshSigninAPI) gate(method string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.served {
			http.NotFound(w, r)
			return
		}
		if r.Method != method {
			w.Header().Set("Allow", method)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h(w, r)
	}
}

// --- what the helper sends -----------------------------------------------------

var (
	sshStateRE    = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	sshCallbackRE = regexp.MustCompile(`^http://127\.0\.0\.1:([1-9][0-9]{3,4})/callback$`)
)

// parseSSHEd25519 accepts exactly "ssh-ed25519 <base64>" with no comment, options or second line,
// and returns the key, the canonical line and its OpenSSH SHA256 fingerprint.
func parseSSHEd25519(line string) (key ed25519.PublicKey, canonical, fingerprint string, ok bool) {
	const kind = "ssh-ed25519"
	enc, found := strings.CutPrefix(line, kind+" ")
	if !found || strings.ContainsAny(enc, " \t\r\n") {
		return nil, "", "", false
	}
	blob, err := base64.StdEncoding.Strict().DecodeString(enc)
	if err != nil || len(blob) != 4+len(kind)+4+ed25519.PublicKeySize {
		return nil, "", "", false
	}
	if binary.BigEndian.Uint32(blob) != uint32(len(kind)) || string(blob[4:4+len(kind)]) != kind ||
		binary.BigEndian.Uint32(blob[4+len(kind):]) != ed25519.PublicKeySize {
		return nil, "", "", false
	}
	if !strongEd25519(blob[4+len(kind)+4:]) {
		return nil, "", "", false
	}
	sum := sha256.Sum256(blob)
	return ed25519.PublicKey(blob[4+len(kind)+4:]), kind + " " + enc, "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), true
}

// strongEd25519 accepts only a canonically encoded point of the prime-order subgroup. A key of
// small or mixed order makes ed25519.Verify accept signatures made without any private key, which
// would turn "the approved key signed this" into nothing.
func strongEd25519(pub []byte) bool {
	if len(pub) != ed25519.PublicKeySize {
		return false
	}
	p, err := new(edwards25519.Point).SetBytes(pub)
	if err != nil || !bytes.Equal(p.Bytes(), pub) {
		return false
	}
	// [8]P is the identity exactly for a point of order 1, 2, 4 or 8.
	if new(edwards25519.Point).MultByCofactor(p).Equal(edwards25519.NewIdentityPoint()) == 1 {
		return false
	}
	// [l]P = [l-1]P + P is the identity exactly when P has no torsion part (l = 5 mod 8).
	one, err := new(edwards25519.Scalar).SetCanonicalBytes(append([]byte{1}, make([]byte, 31)...))
	if err != nil {
		return false
	}
	q := new(edwards25519.Point).ScalarMult(new(edwards25519.Scalar).Negate(one), p)
	return q.Add(q, p).Equal(edwards25519.NewIdentityPoint()) == 1
}

// cleanLabel makes a self-reported string fit for a label: printable, one line, bounded.
func cleanLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > sshMaxFieldRunes {
		s = string([]rune(s)[:sshMaxFieldRunes])
	}
	return s
}

// sshRequest is what `af-ssh-helper login` asked for, vetted.
type sshRequest struct {
	key                 string // canonical line
	fingerprint         string
	state               string
	port                int
	name, os, helperVer string
}

// parseSSHRequest vets the query. Nothing may be redirected to until every part is valid, and a
// repeated parameter is refused rather than resolved.
func parseSSHRequest(q url.Values) (sshRequest, bool) {
	for _, k := range []string{"pubkey", "state", "callback", "name", "os", "version"} {
		if len(q[k]) > 1 {
			return sshRequest{}, false
		}
	}
	_, canonical, fp, ok := parseSSHEd25519(q.Get("pubkey"))
	if !ok || !sshStateRE.MatchString(q.Get("state")) {
		return sshRequest{}, false
	}
	m := sshCallbackRE.FindStringSubmatch(q.Get("callback"))
	if m == nil {
		return sshRequest{}, false
	}
	port, err := strconv.Atoi(m[1])
	if err != nil || port < sshMinPort || port > sshMaxPort {
		return sshRequest{}, false
	}
	req := sshRequest{key: canonical, fingerprint: fp, state: q.Get("state"), port: port,
		name: cleanLabel(q.Get("name")), os: cleanLabel(q.Get("os")), helperVer: cleanLabel(q.Get("version"))}
	if req.name == "" {
		req.name = "device"
	}
	return req, true
}

// --- who may sign in -----------------------------------------------------------

// eligible are the member's active memberships that may add a device from this browser right
// now: the tenant opted in, its sign-in provider rule allows this login, and the network rule,
// read from the database for this decision, allows this address.
func (a *sshSigninAPI) eligible(r *http.Request) (store.Identity, string, []store.MembershipView, *apiError) {
	ctx := r.Context()
	m := a.mgr
	id := m.resolveIdentity(r)
	if id.key == "" {
		return store.Identity{}, "", nil, &apiError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"}
	}
	ident, err := m.upsertIdentity(ctx, id.email, id.key, m.roleHintFor(id.email))
	if err != nil {
		return store.Identity{}, "", nil, identityErr(err)
	}
	ms, aerr := m.membershipsFor(ctx, ident)
	if aerr != nil {
		return store.Identity{}, "", nil, aerr
	}
	var out []store.MembershipView
	for _, mv := range ms {
		on, err := m.store.GetTenantSSH(ctx, mv.TenantID)
		if err != nil {
			return store.Identity{}, "", nil, internalErr(err)
		}
		if !on {
			continue
		}
		okProv, err := a.providerAllowed(ctx, mv.TenantID, sessionProviderFrom(ctx))
		if err != nil {
			return store.Identity{}, "", nil, internalErr(err)
		}
		if !okProv {
			continue
		}
		allowed, err := a.networkAllowed(r, mv.TenantID)
		if err != nil {
			return store.Identity{}, "", nil, internalErr(err)
		}
		if allowed {
			out = append(out, mv)
		}
	}
	account := id.email
	if account == "" {
		account = id.key // no email behind this login (a dev login): the name it signs in with
	}
	return ident, account, out, nil
}

// providerAllowed applies the tenant's sign-in provider rule to a login provider, from the
// database for this decision. Unlike the Console's check it fails closed: a rule that cannot be
// read, or a tenant that is not there, refuses. A login with no provider to name (AUTH=dev or
// proxy) matches no list, as in the Console.
func (a *sshSigninAPI) providerAllowed(ctx context.Context, tenantID, prov string) (bool, error) {
	rules, err := a.mgr.store.ListTenantLoginRules(ctx)
	if err != nil {
		return false, err
	}
	for _, t := range rules {
		if t.ID != tenantID {
			continue
		}
		if slug, _, ok := auth.ParseTenantProviderID(prov); ok && slug != t.Slug {
			return false, nil
		}
		if len(t.AllowedProviders) == 0 || prov == "" {
			return true, nil
		}
		for _, p := range t.AllowedProviders {
			if p == prov {
				return true, nil
			}
		}
		return false, nil
	}
	return false, nil
}

// networkAllowed applies the tenant's allowed_cidrs to this request's address. Unlike the
// Console's check it reads the rule from the database and fails closed (a rule that cannot be
// read or parsed, or an address that is unknown, refuses), and no role is exempt: a device is a
// credential that outlives the request, so the operator's lock-out remedy does not apply.
func (a *sshSigninAPI) networkAllowed(r *http.Request, tenantID string) (bool, error) {
	cidrs, err := a.mgr.store.GetTenantAllowedCIDRs(r.Context(), tenantID)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(cidrs) == "" {
		return true, nil
	}
	prefixes, _, perr := parseCIDRList(cidrs)
	if perr != nil || len(prefixes) == 0 {
		return false, nil
	}
	ip := clientIPFrom(r.Context())
	return ip.OK && ipInAny(ip.IP, prefixes), nil
}

// --- the approval page ---------------------------------------------------------

type sshShell struct{ Lang, Accent, BrandLabel, Icon string }

func (a *sshSigninAPI) shell(r *http.Request, lang string) sshShell {
	br := a.brand.get(r.Context())
	s := sshShell{Lang: lang, Accent: brandBaseHex, BrandLabel: br.label, Icon: "/brand/icon-192.png"}
	if br.hex != "" {
		s.Accent = br.hex
	}
	return s
}

func (a *sshSigninAPI) errPage(w http.ResponseWriter, r *http.Request, status int, kind string) {
	lang := auth.PreferredUILang(r)
	data := struct {
		sshShell
		T sshErrText
	}{a.shell(r, lang), sshErrTexts[lang][kind]}
	var buf bytes.Buffer
	if err := sshErrTmpl.Execute(&buf, data); err != nil {
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	setDevIdPPageHeaders(w)
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (a *sshSigninAPI) page(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	req, ok := parseSSHRequest(r.URL.Query())
	if !ok {
		a.errPage(w, r, http.StatusBadRequest, "request")
		return
	}
	// The request budget is spent before any database work, by the name the login resolves to.
	who := a.mgr.resolveIdentity(r)
	if who.key == "" {
		writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"})
		return
	}
	if !a.pages.allow("id:"+who.key, a.now()) {
		a.errPage(w, r, http.StatusTooManyRequests, "busy")
		return
	}
	a.maybePrune(ctx)
	ident, email, ms, aerr := a.eligible(r)
	if aerr != nil {
		if aerr.status == http.StatusUnauthorized {
			writeAPIErr(w, aerr)
			return
		}
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	}
	if len(ms) == 0 {
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	}
	if len(ms) > sshMaxChoices {
		ms = ms[:sshMaxChoices]
	}
	type choice struct{ Ticket, MembershipID, Label, Role string }
	var choices []choice
	for _, mv := range ms {
		ticket := "afssh_ask_" + devIdPRandom(32)
		err := a.mgr.store.InsertSSHTicket(ctx, store.SSHApproval{
			Hash: devIdPHash(ticket), Kind: store.SSHApprovalTicket, MembershipID: mv.MembershipID,
			TenantID: mv.TenantID, IdentityID: ident.ID, PublicKey: req.key, Fingerprint: req.fingerprint,
			Name: req.name, OS: req.os, HelperVersion: req.helperVer, State: req.state, CallbackPort: req.port,
			ExpiresAt: a.now().Add(sshTicketTTL).Unix(),
		})
		if errors.Is(err, store.ErrSSHDisabled) || errors.Is(err, store.ErrMembershipInactive) {
			continue // turned off or deactivated since the list was read
		}
		if err != nil {
			log.Printf("ssh signin: store ticket: %v", err)
			a.errPage(w, r, http.StatusInternalServerError, "unavailable")
			return
		}
		label := mv.TenantName
		if label == "" {
			label = mv.TenantSlug
		}
		choices = append(choices, choice{ticket, mv.MembershipID, label, mv.Role})
	}
	if len(choices) == 0 {
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	}
	lang := auth.PreferredUILang(r)
	data := struct {
		sshShell
		T                                sshPageText
		Action, Email, Name, OS, Version string
		Fingerprint, Callback            string
		Choices                          []choice
	}{a.shell(r, lang), sshPageTexts[lang], sshLoginAllow, email, req.name, req.os, req.helperVer,
		req.fingerprint, "127.0.0.1:" + strconv.Itoa(req.port), choices}
	var buf bytes.Buffer
	if err := sshPageTmpl.Execute(&buf, data); err != nil {
		log.Printf("ssh signin: page: %v", err)
		a.errPage(w, r, http.StatusInternalServerError, "unavailable")
		return
	}
	setDevIdPPageHeaders(w)
	_, _ = w.Write(buf.Bytes())
}

// maybePrune removes what has ended, at most once in sshPruneEvery per process, from the
// request that notices it is due.
func (a *sshSigninAPI) maybePrune(ctx context.Context) {
	now := a.now().Unix()
	last := a.lastPrune.Load()
	if now-last < int64(sshPruneEvery/time.Second) || !a.lastPrune.CompareAndSwap(last, now) {
		return
	}
	if err := a.mgr.store.PruneSSH(ctx, now, now-int64(sshRetention/time.Second)); err != nil {
		log.Printf("ssh signin: prune: %v", err)
	}
}

// allow is the member's "Allow". The ticket is the CSRF token: random, bound to this member,
// shown only on the page, single use. The redirect target is the one stored with it.
func (a *sshSigninAPI) allow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !sameConsoleOrigin(a.origin, r) {
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	}
	who := a.mgr.resolveIdentity(r)
	if who.key == "" {
		writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"})
		return
	}
	if !a.allows.allow("id:"+who.key, a.now()) {
		a.errPage(w, r, http.StatusTooManyRequests, "busy")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		a.errPage(w, r, http.StatusBadRequest, "request")
		return
	}
	ticket, membership := r.PostForm.Get("ticket"), r.PostForm.Get("membership")
	if ticket == "" || membership == "" {
		a.errPage(w, r, http.StatusBadRequest, "request")
		return
	}
	if r.PostForm.Get("action") == "cancel" {
		a.errPage(w, r, http.StatusOK, "cancelled")
		return
	}
	ident, _, ms, aerr := a.eligible(r)
	if aerr != nil {
		if aerr.status == http.StatusUnauthorized {
			writeAPIErr(w, aerr)
			return
		}
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	}
	var chosen *store.MembershipView
	for i := range ms {
		if ms[i].MembershipID == membership {
			chosen = &ms[i]
		}
	}
	if chosen == nil {
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	}
	code := "afssh_code_" + devIdPRandom(32)
	ap, err := a.mgr.store.ApproveSSHTicket(ctx, devIdPHash(ticket), chosen.MembershipID, ident.ID,
		sessionProviderFrom(ctx), devIdPHash(code), a.now().Unix(), int64(sshCodeTTL/time.Second))
	switch {
	case err == nil:
	case errors.Is(err, store.ErrSSHApprovalGone):
		a.errPage(w, r, http.StatusBadRequest, "expired")
		return
	case errors.Is(err, store.ErrSSHDisabled), errors.Is(err, store.ErrMembershipInactive):
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	default:
		log.Printf("ssh signin: approve: %v", err)
		a.errPage(w, r, http.StatusInternalServerError, "unavailable")
		return
	}
	back := url.Values{"code": {code}, "state": {ap.State}}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, "http://127.0.0.1:"+strconv.Itoa(ap.CallbackPort)+"/callback?"+back.Encode(), http.StatusFound)
}

// --- the exchange --------------------------------------------------------------

type sshExchangeRequest struct {
	Code      string `json:"code"`
	PublicKey string `json:"public_key"`
	Signature string `json:"signature"` // base64 of an ed25519 signature over sshExchangeMessage
}

// sshErrorWire is the exchange's error body: a short code, never text for a person.
type sshErrorWire struct {
	Error string `json:"error"`
}

type sshExchangeResponse struct {
	DeviceID    string `json:"device_id"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

// sshExchangeMessage is what the device key signs: this purpose, the code and this deployment's
// origin, so the signature is of no use against another deployment or for another purpose.
func sshExchangeMessage(code, origin string) []byte {
	return []byte(sshSignPrefix + code + "\n" + origin)
}

func (a *sshSigninAPI) exchangeErr(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(sshErrorWire{Error: code})
}

// exchange registers the device. The code alone is not enough: the request has to be signed by
// the key that was approved, and nothing happens to the code or to a device until it is. A third
// party who read the code from a browser history can therefore neither spend it nor, with a code
// already spent, revoke the device made from it.
func (a *sshSigninAPI) exchange(w http.ResponseWriter, r *http.Request) {
	if !a.exch.allow(registerSource(r), a.now()) {
		a.exchangeErr(w, http.StatusTooManyRequests, "rate_limited")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, sshMaxExchangeBytes))
	var req sshExchangeRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err != nil || dec.Decode(&req) != nil || req.Code == "" {
		a.exchangeErr(w, http.StatusBadRequest, "invalid_request")
		return
	}
	pub, canonical, fp, ok := parseSSHEd25519(req.PublicKey)
	sig, serr := base64.StdEncoding.DecodeString(req.Signature)
	if !ok || serr != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, sshExchangeMessage(req.Code, a.origin), sig) {
		a.exchangeErr(w, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx := r.Context()
	hash := devIdPHash(req.Code)
	ap, found, err := a.mgr.store.GetSSHApproval(ctx, hash, store.SSHApprovalCode)
	if err != nil {
		log.Printf("ssh signin: read code: %v", err)
		a.exchangeErr(w, http.StatusInternalServerError, "unavailable")
		return
	}
	if !found || ap.PublicKey != canonical {
		a.exchangeErr(w, http.StatusBadRequest, "invalid_code")
		return
	}
	// The tenant's rules apply here as at the approval. This request has no session, so the
	// provider is the one the member pressed Allow with, and the address is this request's.
	allowed, err := a.providerAllowed(ctx, ap.TenantID, ap.Provider)
	if err == nil && allowed {
		allowed, err = a.networkAllowed(r, ap.TenantID)
	}
	if err != nil {
		log.Printf("ssh signin: tenant rules: %v", err)
		a.exchangeErr(w, http.StatusInternalServerError, "unavailable")
		return
	}
	if !allowed {
		a.exchangeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	d, err := a.mgr.store.RedeemSSHCode(ctx, hash, canonical, store.NewID(),
		a.now().Unix(), int64(sshDeviceIdle/time.Second), int64(sshDeviceAbs/time.Second))
	switch {
	case err == nil:
	case errors.Is(err, store.ErrSSHApprovalGone), errors.Is(err, store.ErrSSHKeyMismatch), errors.Is(err, store.ErrSSHDeviceExists):
		a.exchangeErr(w, http.StatusBadRequest, "invalid_code")
		return
	case errors.Is(err, store.ErrSSHDisabled), errors.Is(err, store.ErrMembershipInactive):
		a.exchangeErr(w, http.StatusForbidden, "forbidden")
		return
	default:
		log.Printf("ssh signin: redeem: %v", err)
		a.exchangeErr(w, http.StatusInternalServerError, "unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(sshExchangeResponse{DeviceID: d.ID, Name: d.Name, Fingerprint: fp})
}

// --- page text -----------------------------------------------------------------

type sshPageText struct {
	Title, Heading, Lead                          string
	Account, Tenant, Device, Fingerprint, Reports string
	SelfDeclared, GoesTo, Allow, Cancel           string
	Warn, Footer                                  string
}

var sshPageTexts = map[string]sshPageText{
	"ja": {
		Title: "端末の追加を許可 · Agent Fleet", Heading: "この端末から Workspace に SSH 接続できるようにしますか？",
		Lead:    "許可すると、この端末は「ssh」や Claude Code・Codex のデスクトップアプリから、あなたとして Workspace に接続できます。",
		Account: "アカウント", Tenant: "接続先のテナント", Device: "端末", Fingerprint: "鍵の指紋",
		Reports: "名前・OS・バージョン", SelfDeclared: "端末自身の申告であり、確認されたものではありません",
		GoesTo: "許可後の戻り先", Allow: "許可する", Cancel: "キャンセル",
		Warn:   "押してよいのは、たった今この画面を開く「af-ssh-helper login」を自分で実行した直後だけです。このページのアドレスや、許可後の移動先のアドレスを他の人に渡さないでください。",
		Footer: "端末は Console からいつでも取り消せます。取り消すと接続は閉じますが、起動済みのプロセスは終了しません。",
	},
	"en": {
		Title: "Allow a device · Agent Fleet", Heading: "Let this device connect to your Workspace over SSH?",
		Lead:    "If you allow it, this device can connect to your Workspace as you, from ssh or the Claude Code and Codex desktop apps.",
		Account: "Account", Tenant: "Tenant to connect to", Device: "Device", Fingerprint: "Key fingerprint",
		Reports: "Name, OS and version", SelfDeclared: "declared by the device itself, not verified",
		GoesTo: "After you allow it you are sent back to", Allow: "Allow", Cancel: "Cancel",
		Warn:   "Press Allow only right after you ran af-ssh-helper login yourself, which opened this page. Never give the address of this page, or of where it sends you, to anyone.",
		Footer: "You can revoke a device in the Console at any time. Revoking closes its connections but does not end processes already started.",
	},
}

type sshErrText struct{ Title, What, Next string }

var sshErrTexts = map[string]map[string]sshErrText{
	"ja": {
		"request":     {"リクエストを確認できません", "端末から届いた内容が正しくありません。", "もう一度 af-ssh-helper login を実行してください。"},
		"refused":     {"許可できません", "このテナントでは SSH が許可されていないか、いまの接続元ではご利用になれません。", "管理者に確認してください。"},
		"expired":     {"この画面は使えません", "期限が切れたか、すでに使われています。", "もう一度 af-ssh-helper login を実行してください。"},
		"busy":        {"しばらくお待ちください", "短時間に何度も開かれました。", "少し待ってからもう一度お試しください。"},
		"unavailable": {"いまは使えません", "サーバー側の問題で処理できませんでした。", "しばらくしてからもう一度お試しください。"},
		"cancelled":   {"キャンセルしました", "端末は追加されていません。", "このタブは閉じてかまいません。"},
	},
	"en": {
		"request":     {"Request not recognised", "What the device sent is not valid.", "Run af-ssh-helper login again."},
		"refused":     {"Cannot allow this", "SSH is not enabled for your tenant, or not from where you are connecting.", "Ask your administrator."},
		"expired":     {"This page cannot be used", "It has expired or was already used.", "Run af-ssh-helper login again."},
		"busy":        {"Please wait", "This page was opened too many times in a short while.", "Wait a moment and try again."},
		"unavailable": {"Not available right now", "The server could not process this.", "Try again in a while."},
		"cancelled":   {"Cancelled", "No device was added.", "You can close this tab."},
	},
}

const sshTopTmpl = `{{define "ssh-top"}}<div class="top"><img src="{{.Icon}}" alt=""><span class="brand">Agent Fleet</span>{{if .BrandLabel}}<span class="dep">· {{.BrandLabel}}</span>{{end}}</div>{{end}}`

var sshErrTmpl = template.Must(template.Must(template.Must(devIdPShellTmpl.Clone()).Parse(sshTopTmpl)).New("error").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.T.Title}} · Agent Fleet</title>
<style>
{{template "devidp-shell-css"}}.next{margin:0;padding-top:14px;border-top:1px solid var(--border);font-size:14px}
</style></head><body style="--accent:{{.Accent}}">
<main class="card">
{{template "ssh-top" .}}
<div class="body">
<h1>{{.T.Title}}</h1>
<p class="lead">{{.T.What}}</p>
<p class="next">{{.T.Next}}</p>
</div>
</main>
</body></html>`))

var sshPageTmpl = template.Must(template.Must(template.Must(devIdPShellTmpl.Clone()).Parse(sshTopTmpl)).New("page").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.T.Title}}</title>
<style>
{{template "devidp-shell-css"}}.row{padding:10px 12px;border:1px solid var(--border);border-radius:10px;margin-bottom:10px;overflow-wrap:anywhere}
.row small{display:block;color:var(--muted);font-size:12px}
.fp{font:12.5px ui-monospace,SFMono-Regular,Menlo,monospace}
.warn{margin:14px 0;padding:10px 12px;border:1px solid var(--accent);border-radius:10px;font-size:14px}
.choice{padding:12px;border:1px solid var(--border);border-radius:10px;margin:12px 0}
.actions{display:flex;gap:10px;align-items:center;margin-top:12px}
button{font:inherit;font-weight:600;border:0;border-radius:9px;padding:10px 18px;background:var(--accent);color:var(--accent-fg);cursor:pointer}
button.cancel{background:none;color:var(--muted);font-weight:400;font-size:14px;padding:10px 6px}
.foot{border-top:1px solid var(--border);padding:12px 20px;font-size:12px;color:var(--muted)}
</style></head><body style="--accent:{{.Accent}}">
<main class="card">
{{template "ssh-top" .}}
<div class="body">
<h1>{{.T.Heading}}</h1>
<p class="lead">{{.T.Lead}}</p>
<div class="row"><small>{{.T.Account}}</small>{{.Email}}</div>
<div class="row"><small>{{.T.Device}} — {{.T.SelfDeclared}}</small>{{.Name}}{{if .OS}} · {{.OS}}{{end}}{{if .Version}} · {{.Version}}{{end}}</div>
<div class="row"><small>{{.T.Fingerprint}}</small><span class="fp">{{.Fingerprint}}</span></div>
<div class="row"><small>{{.T.GoesTo}}</small><span class="fp">{{.Callback}}</span></div>
<p class="warn">{{.T.Warn}}</p>
{{range .Choices}}<form class="choice" method="post" action="{{$.Action}}">
<input type="hidden" name="ticket" value="{{.Ticket}}"><input type="hidden" name="membership" value="{{.MembershipID}}">
<div><small>{{$.T.Tenant}}</small> <b>{{.Label}}</b> · {{.Role}}</div>
<div class="actions"><button type="submit">{{$.T.Allow}}</button><button type="submit" class="cancel" name="action" value="cancel" formnovalidate>{{$.T.Cancel}}</button></div>
</form>
{{end}}</div>
<div class="foot">{{.T.Footer}}</div>
</main>
</body></html>`))
