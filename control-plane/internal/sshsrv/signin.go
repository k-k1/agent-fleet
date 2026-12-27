package sshsrv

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
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"filippo.io/edwards25519"
	"golang.org/x/net/idna"

	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"github.com/k-k1/agent-fleet/control-plane/internal/cidrlist"
	"github.com/k-k1/agent-fleet/control-plane/internal/consolepage"
	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/ratelimit"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	LoginPath        = "/ssh/login"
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

	// sshChooserPage is how many tenants the chooser lists at a time.
	sshChooserPage = 50

	sshPagesPerHour        = 30
	sshAllowsPerHour       = 60
	sshExchangesPerHour    = 120
	sshMaxFieldRunes       = 64
	sshMaxExchangeBytes    = 4 << 10
	sshMinPort, sshMaxPort = 1024, 65535
)

// sshSigninSwitches is the process environment the sign-in reads at construction.
type sshSigninSwitches struct {
	on      bool            // AF_SSH == "1"
	helper  sshHelperPolicy // AF_SSH_HELPER_MIN, AF_SSH_HELPER_LATEST
	channel string          // AF_SSH_HELPER_INSTALL_URL as set; the device routes validate it
}

func sshSigninSwitchesFromEnv() sshSigninSwitches {
	return sshSigninSwitches{on: envx.Or("AF_SSH", "") == "1", helper: sshHelperPolicyFromEnv(), channel: envx.Or(sshHelperChannelEnv, "")}
}

type sshSigninAPI struct {
	mgr    *Service
	now    func() time.Time
	served bool
	// origin is the Console's origin in the one form a browser sends it and the helper signs it:
	// https, lower-case host, no default port, no trailing slash.
	origin    string
	pages     *ratelimit.Limiter
	allows    *ratelimit.Limiter
	exch      *ratelimit.Limiter
	lastPrune atomic.Int64
	helper    sshHelperPolicy
	channel   string
}

// sshOrigin normalises the public base URL to the https origin a browser sends: an ASCII host
// in lower case, an IP literal in its canonical text, and no port when it is the default one.
func sshOrigin(base string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return "", false
		}
		host = ip.String()
		if ip.Is6() {
			host = "[" + host + "]"
		}
	} else {
		ascii, err := idna.Lookup.ToASCII(strings.ToLower(host))
		if err != nil || ascii == "" {
			return "", false
		}
		host = ascii
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", false
		}
		if n != 443 {
			host += ":" + strconv.Itoa(n)
		}
	}
	return "https://" + host, true
}

func newSSHSigninAPI(m *Service) *sshSigninAPI {
	return newSSHSigninAPIWith(m, sshSigninSwitchesFromEnv())
}

func newSSHSigninAPIWith(m *Service, sw sshSigninSwitches) *sshSigninAPI {
	a := &sshSigninAPI{mgr: m, now: time.Now, helper: sw.helper, channel: sw.channel,
		pages:  ratelimit.New(sshPagesPerHour, time.Hour, 10000),
		allows: ratelimit.New(sshAllowsPerHour, time.Hour, 10000),
		exch:   ratelimit.New(sshExchangesPerHour, time.Hour, 10000)}
	origin, httpsOK := sshOrigin(m.cp.PublicBaseURL())
	a.origin = origin
	a.served = sw.on && httpsOK
	m.sshSigninServed.Store(a.served)
	m.sshHelper.Store(&a.helper)
	return a
}

// Register mounts every route of Workspace SSH.
func Register(mux *http.ServeMux, m *Service) {
	a := newSSHSigninAPI(m)
	a.mount(mux)
	// The relay shares the switch, the origin and the version policy, and answers 404 on the same
	// terms.
	rel := newSSHRelayAPI(a.mgr, a.origin, a.served, a.now)
	rel.helper = a.helper
	rel.mount(mux)
	registerSSHDeviceRoutes(mux, m, a.now, a.channel)
}

func (a *sshSigninAPI) mount(mux *http.ServeMux) {
	// The exchange carries no session: the device key's signature is its authentication.
	a.mgr.cp.ExemptFromAuth(sshLoginExchange)
	mux.HandleFunc(LoginPath, a.gate(http.MethodGet, a.page))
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
		a.mgr.cp.WarnForwardedWithoutHops(r)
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
	sshStateRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	sshTenantRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// sshTenantSlugRE is the shape of a tenant slug (lower-case letters, digits and hyphens, at
	// most 40), the name `af-ssh-helper login --tenant` sends.
	sshTenantSlugRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$`)
	sshCallbackRE   = regexp.MustCompile(`^http://127\.0\.0\.1:([1-9][0-9]{3,4})/callback$`)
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
	// versionParam is the helper's `version` value as it arrived (capped), kept apart from the label
	// above: a link to the next page of the chooser carries it back, and the policy judges it again.
	versionParam string
	// tenant is the membership the member chose on the chooser page, or "".
	tenant string
	// tenantSlug is the tenant `af-ssh-helper login --tenant` named, or "". It is a different
	// parameter from tenant on purpose: one parameter meaning a slug or a membership id would let a
	// tenant whose slug equals another membership's id steer the choice.
	tenantSlug string
	// skip is how many tenants the chooser has already shown.
	skip int
}

// parseSSHRequest vets the query. Nothing may be redirected to until every part is valid, and a
// repeated parameter is refused rather than resolved.
func parseSSHRequest(q url.Values) (sshRequest, bool) {
	for _, k := range []string{"pubkey", "state", "callback", "name", "os", "version", "tenant", "tenant_slug", "skip"} {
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
	if t := q.Get("tenant"); t != "" && !sshTenantRE.MatchString(t) {
		return sshRequest{}, false
	}
	// A slug that is present must be a slug (an empty one is not), and a slug with a tenant, empty or
	// not, is two selectors: never resolved into one another.
	if _, has := q["tenant_slug"]; has {
		if _, both := q["tenant"]; both || !sshTenantSlugRE.MatchString(q.Get("tenant_slug")) {
			return sshRequest{}, false
		}
	}
	skip := 0
	if v := q.Get("skip"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100000 {
			return sshRequest{}, false
		}
		skip = n
	}
	versionParam := q.Get("version")
	if len(versionParam) > sshHelperMaxHeader {
		versionParam = versionParam[:sshHelperMaxHeader]
	}
	req := sshRequest{versionParam: versionParam, key: canonical, fingerprint: fp, state: q.Get("state"), port: port,
		name: cleanLabel(q.Get("name")), os: cleanLabel(q.Get("os")), helperVer: cleanLabel(q.Get("version")),
		tenant: q.Get("tenant"), tenantSlug: q.Get("tenant_slug"), skip: skip}
	if req.name == "" {
		req.name = "device"
	}
	return req, true
}

// --- who may sign in -----------------------------------------------------------

// sshRulesAllow decides from a tenant's rules whether a sign-in from this login provider and
// this address may go on. It fails closed: SSH has to be on for the tenant, a provider rule that
// names others refuses, a network rule that cannot be parsed or an address that is not known
// refuses, and no role is exempt: a device is a credential that outlives the request, so the
// Console's lock-out remedy for operators does not apply. A login with no provider to name
// (AUTH=dev or proxy) matches no provider list, as in the Console.
func sshRulesAllow(r store.SSHTenantRules, prov string, ip ClientIP) bool {
	if !r.Enabled {
		return false
	}
	if slug, _, ok := auth.ParseTenantProviderID(prov); ok && slug != r.Slug {
		return false
	}
	if allowed := csvLower(r.AllowedProviders); len(allowed) > 0 && prov != "" && !slices.Contains(allowed, strings.ToLower(prov)) {
		return false
	}
	if strings.TrimSpace(r.AllowedCIDRs) != "" {
		prefixes, _, perr := cidrlist.Parse(r.AllowedCIDRs)
		if perr != nil || len(prefixes) == 0 || !ip.OK || !cidrlist.Contains(ip.IP, prefixes) {
			return false
		}
	}
	return true
}

// ruleCheck is sshRulesAllow as the store runs it inside a transaction, after the tenant row's
// lock: the rules it sees are the ones in force when the step commits.
func ruleCheck(prov string, ip ClientIP) store.SSHRuleCheck {
	return func(r store.SSHTenantRules) bool { return sshRulesAllow(r, prov, ip) }
}

// who resolves the login behind a request without touching the database, and the key its
// request budget is kept under: the proven provider and subject when there are any, else the
// name the login resolves to.
func (a *sshSigninAPI) who(r *http.Request) (id Identity, budgetKey string, ok bool) {
	id = a.mgr.cp.ResolveIdentity(r)
	if id.Key == "" {
		return id, "", false
	}
	if provider, subject, has := a.mgr.cp.LoginSubject(r.Context()); has {
		return id, "sub:" + provider + ":" + subject, true
	}
	return id, "id:" + id.Key, true
}

// member resolves the identity and the memberships behind a request.
func (a *sshSigninAPI) member(r *http.Request, id Identity) (store.Identity, []store.MembershipView, *APIError) {
	ctx := r.Context()
	m := a.mgr
	ident, err := m.cp.UpsertIdentity(ctx, id)
	if err != nil {
		return store.Identity{}, nil, m.cp.IdentityError(err)
	}
	ms, aerr := m.cp.Memberships(ctx, ident)
	if aerr != nil {
		return store.Identity{}, nil, aerr
	}
	return ident, ms, nil
}

// eligible are the memberships that may add a device from this browser right now, each judged
// on its own tenant's rules, all read in one go for this view. The decision that counts is made
// again inside the transaction that approves.
func (a *sshSigninAPI) eligible(r *http.Request, ms []store.MembershipView) ([]store.MembershipView, *APIError) {
	ctx := r.Context()
	prov, ip := a.mgr.cp.LoginProvider(ctx), a.mgr.cp.ClientIP(ctx)
	ids := make([]string, 0, len(ms))
	for _, mv := range ms {
		ids = append(ids, mv.TenantID)
	}
	rules, err := a.mgr.cp.Store().ListSSHOptedInRules(ctx, ids)
	if err != nil {
		return nil, internalErr(err)
	}
	var out []store.MembershipView
	for _, mv := range ms {
		if rl, ok := rules[mv.TenantID]; ok && sshRulesAllow(rl, prov, ip) {
			out = append(out, mv)
		}
	}
	return out, nil
}

// --- the approval page ---------------------------------------------------------

type sshShell struct{ Lang, Accent, BrandLabel, Icon string }

func (a *sshSigninAPI) shell(r *http.Request, lang string) sshShell {
	hex, label := a.mgr.cp.Brand(r.Context())
	s := sshShell{Lang: lang, Accent: consolepage.DefaultAccent, BrandLabel: label, Icon: "/brand/icon-192.png"}
	if hex != "" {
		s.Accent = hex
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
	consolepage.SetHeaders(w)
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (a *sshSigninAPI) page(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// The page is opened by a browser, which cannot send the helper's header: the helper's own
	// version rides in the query instead (see helperValue), and the policy is judged first.
	a.helper.announce(w)
	if a.helper.tooOld(helperValue(r)) {
		OldHelperPage(w, r)
		return
	}
	req, ok := parseSSHRequest(r.URL.Query())
	if !ok {
		a.errPage(w, r, http.StatusBadRequest, "request")
		return
	}
	// The request budget is spent before any database work.
	id, budgetKey, ok := a.who(r)
	if !ok {
		writeAPIErr(w, &APIError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"})
		return
	}
	if !a.pages.Allow(budgetKey, a.now()) {
		a.errPage(w, r, http.StatusTooManyRequests, "busy")
		return
	}
	a.maybePrune(ctx)
	ident, all, aerr := a.member(r, id)
	if aerr != nil {
		if aerr.Status == http.StatusUnauthorized {
			writeAPIErr(w, aerr)
			return
		}
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	}
	account := id.Email
	if account == "" {
		account = id.Key // no email behind this login (a dev login): the name it signs in with
	}
	lang := auth.PreferredUILang(r)

	var chosen store.MembershipView
	if req.tenant != "" || req.tenantSlug != "" {
		// An explicit choice is that membership or nothing: it never turns into another one. A slug
		// is looked up among the signed-in member's own memberships only, so one that is not theirs
		// (unknown, or someone else's) gets the same refusal page and discloses nothing.
		var mine []store.MembershipView
		for _, mv := range all {
			if req.tenant != "" && mv.MembershipID == req.tenant || req.tenantSlug != "" && mv.TenantSlug == req.tenantSlug {
				mine = append(mine, mv)
			}
		}
		one, aerr := a.eligible(r, mine)
		if aerr != nil {
			a.errPage(w, r, http.StatusInternalServerError, "unavailable")
			return
		}
		if len(one) == 0 {
			a.errPage(w, r, http.StatusForbidden, "refused")
			return
		}
		chosen = one[0]
	} else {
		ms, aerr := a.eligible(r, all)
		if aerr != nil {
			a.errPage(w, r, http.StatusInternalServerError, "unavailable")
			return
		}
		switch len(ms) {
		case 0:
			a.errPage(w, r, http.StatusForbidden, "refused")
			return
		case 1:
			chosen = ms[0]
		default:
			a.chooser(w, r, lang, account, req, ms)
			return
		}
	}

	// One ticket, for the tenant that was chosen: a view writes one row however many tenants the
	// member has.
	ticket := "afssh_ask_" + randomToken(32)
	err := a.mgr.cp.Store().InsertSSHTicket(ctx, store.SSHApproval{
		Hash: hashToken(ticket), Kind: store.SSHApprovalTicket, MembershipID: chosen.MembershipID,
		TenantID: chosen.TenantID, IdentityID: ident.ID, PublicKey: req.key, Fingerprint: req.fingerprint,
		Name: req.name, OS: req.os, HelperVersion: req.helperVer, State: req.state, CallbackPort: req.port,
		ExpiresAt: a.now().Add(sshTicketTTL).Unix(),
	})
	if errors.Is(err, store.ErrSSHDisabled) || errors.Is(err, store.ErrMembershipInactive) {
		a.errPage(w, r, http.StatusForbidden, "refused") // turned off or deactivated since it was read
		return
	}
	if err != nil {
		log.Printf("ssh signin: store ticket: %v", err)
		a.errPage(w, r, http.StatusInternalServerError, "unavailable")
		return
	}
	label := chosen.TenantName
	if label == "" {
		label = chosen.TenantSlug
	}
	data := struct {
		sshShell
		T                                sshPageText
		Action, Email, Name, OS, Version string
		Fingerprint, Callback            string
		Ticket, MembershipID, Label      string
		Role                             string
	}{a.shell(r, lang), sshPageTexts[lang], sshLoginAllow, account, req.name, req.os, req.helperVer,
		req.fingerprint, "127.0.0.1:" + strconv.Itoa(req.port), ticket, chosen.MembershipID, label, chosen.Role}
	var buf bytes.Buffer
	if err := sshPageTmpl.Execute(&buf, data); err != nil {
		log.Printf("ssh signin: page: %v", err)
		a.errPage(w, r, http.StatusInternalServerError, "unavailable")
		return
	}
	consolepage.SetHeaders(w)
	_, _ = w.Write(buf.Bytes())
}

// chooser lists the tenants the member can add the device to. It writes nothing: choosing one
// opens the approval page for it, which makes the ticket.
func (a *sshSigninAPI) chooser(w http.ResponseWriter, r *http.Request, lang, account string, req sshRequest, ms []store.MembershipView) {
	type option struct{ URL, Label, Role string }
	// Built from what was vetted, not from the query as it came: nothing unused is carried into
	// a link, and what is carried is bounded.
	link := func(tenant string, skip int) string {
		q := url.Values{"pubkey": {req.key}, "state": {req.state},
			"callback": {"http://127.0.0.1:" + strconv.Itoa(req.port) + "/callback"},
			"name":     {req.name}, "os": {req.os}, "version": {req.versionParam}}
		if tenant != "" {
			q.Set("tenant", tenant)
		}
		if skip > 0 {
			q.Set("skip", strconv.Itoa(skip))
		}
		return LoginPath + "?" + q.Encode()
	}
	skip := req.skip
	if skip >= len(ms) {
		skip = 0
	}
	end := min(skip+sshChooserPage, len(ms))
	var opts []option
	for _, mv := range ms[skip:end] {
		label := mv.TenantName
		if label == "" {
			label = mv.TenantSlug
		}
		opts = append(opts, option{link(mv.MembershipID, 0), label, mv.Role})
	}
	var prev, next string
	if skip > 0 {
		prev = link("", max(skip-sshChooserPage, 0))
	}
	if end < len(ms) {
		next = link("", end)
	}
	data := struct {
		sshShell
		T          sshPageText
		Email      string
		Options    []option
		Prev, Next string
	}{a.shell(r, lang), sshPageTexts[lang], account, opts, prev, next}
	var buf bytes.Buffer
	if err := sshChooseTmpl.Execute(&buf, data); err != nil {
		log.Printf("ssh signin: chooser: %v", err)
		a.errPage(w, r, http.StatusInternalServerError, "unavailable")
		return
	}
	consolepage.SetHeaders(w)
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
	if err := a.mgr.cp.Store().PruneSSH(ctx, now, now-int64(sshRetention/time.Second)); err != nil {
		log.Printf("ssh signin: prune: %v", err)
	}
}

// allow is the member's "Allow". The ticket is the CSRF token: random, bound to this member,
// shown only on the page, single use. The redirect target is the one stored with it, and the
// tenant's rules are checked by the store inside the transaction that spends the ticket.
func (a *sshSigninAPI) allow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !consolepage.SameOrigin(a.origin, r) {
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	}
	id, budgetKey, ok := a.who(r)
	if !ok {
		writeAPIErr(w, &APIError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"})
		return
	}
	if !a.allows.Allow(budgetKey, a.now()) {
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
	m := a.mgr
	ident, err := m.cp.UpsertIdentity(ctx, id)
	if err != nil {
		a.errPage(w, r, http.StatusForbidden, "refused")
		return
	}
	prov := a.mgr.cp.LoginProvider(ctx)
	code := "afssh_code_" + randomToken(32)
	ap, err := m.cp.Store().ApproveSSHTicket(ctx, hashToken(ticket), membership, ident.ID,
		prov, hashToken(code), a.now().Unix(), int64(sshCodeTTL/time.Second), ruleCheck(prov, a.mgr.cp.ClientIP(ctx)))
	switch {
	case err == nil:
	case errors.Is(err, store.ErrSSHApprovalGone):
		a.errPage(w, r, http.StatusBadRequest, "expired")
		return
	case errors.Is(err, store.ErrSSHDisabled), errors.Is(err, store.ErrMembershipInactive), errors.Is(err, store.ErrSSHRuleRefused):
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

// ErrorWire is the exchange's error body: a short code, never text for a person.
type ErrorWire struct {
	Error string `json:"error"`
}

type sshExchangeResponse struct {
	DeviceID    string `json:"device_id"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	// MembershipID and Tenant name what the device is bound to, filled from the approval the code
	// came from (never from the request), so a helper can keep one device per tenant.
	MembershipID string `json:"membership_id,omitempty"`
	Tenant       string `json:"tenant,omitempty"`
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
	_ = json.NewEncoder(w).Encode(ErrorWire{Error: code})
}

// exchange registers the device. The code alone is not enough: the request has to be signed by
// the key that was approved, and nothing happens to the code or to a device until it is. A third
// party who read the code from a browser history can therefore neither spend it nor, with a code
// already spent, revoke the device made from it.
func (a *sshSigninAPI) exchange(w http.ResponseWriter, r *http.Request) {
	a.helper.announce(w)
	if a.helper.tooOld(r.Header.Get(sshHelperHeader)) {
		a.helper.writeTooOld(w)
		return
	}
	if !a.exch.Allow(a.mgr.cp.RequestSource(r), a.now()) {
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
	hash := hashToken(req.Code)
	ap, found, err := a.mgr.cp.Store().GetSSHApproval(ctx, hash, store.SSHApprovalCode)
	if err != nil {
		log.Printf("ssh signin: read code: %v", err)
		a.exchangeErr(w, http.StatusInternalServerError, "unavailable")
		return
	}
	if !found || ap.PublicKey != canonical {
		a.exchangeErr(w, http.StatusBadRequest, "invalid_code")
		return
	}
	// The tenant's slug is read before the code is spent, so a failed read leaves the code usable.
	rules, haveTenant, err := a.mgr.cp.Store().GetSSHTenantRules(ctx, ap.TenantID)
	if err != nil {
		log.Printf("ssh signin: read tenant: %v", err)
		a.exchangeErr(w, http.StatusInternalServerError, "unavailable")
		return
	}
	if !haveTenant {
		a.exchangeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	// The tenant's rules apply here as at the approval, checked inside the transaction that spends
	// the code. This request has no session, so the provider is the one the member pressed Allow
	// with, and the address is this request's.
	d, err := a.mgr.cp.Store().RedeemSSHCode(ctx, hash, canonical, store.NewID(),
		a.now().Unix(), int64(sshDeviceIdle/time.Second), int64(sshDeviceAbs/time.Second),
		ruleCheck(ap.Provider, a.mgr.cp.ClientIP(ctx)))
	switch {
	case err == nil:
	case errors.Is(err, store.ErrSSHApprovalGone), errors.Is(err, store.ErrSSHKeyMismatch), errors.Is(err, store.ErrSSHDeviceExists):
		a.exchangeErr(w, http.StatusBadRequest, "invalid_code")
		return
	case errors.Is(err, store.ErrSSHDisabled), errors.Is(err, store.ErrMembershipInactive), errors.Is(err, store.ErrSSHRuleRefused):
		a.exchangeErr(w, http.StatusForbidden, "forbidden")
		return
	default:
		log.Printf("ssh signin: redeem: %v", err)
		a.exchangeErr(w, http.StatusInternalServerError, "unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(sshExchangeResponse{DeviceID: d.ID, Name: d.Name, Fingerprint: fp,
		MembershipID: d.MembershipID, Tenant: rules.Slug})
}

// --- page text -----------------------------------------------------------------

type sshPageText struct {
	Title, Heading, Lead                          string
	Account, Tenant, Device, Fingerprint, Reports string
	SelfDeclared, GoesTo, Allow, Cancel           string
	Warn, Footer                                  string
	ChooseHeading, ChooseLead                     string
	Prev, Next                                    string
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
		Prev:   "← 前のテナント", Next: "次のテナント →",
		ChooseHeading: "どのテナントの Workspace に接続しますか？", ChooseLead: "SSH を使えるテナントが複数あります。この端末を追加するテナントを選んでください。",
	},
	"en": {
		Title: "Allow a device · Agent Fleet", Heading: "Let this device connect to your Workspace over SSH?",
		Lead:    "If you allow it, this device can connect to your Workspace as you, from ssh or the Claude Code and Codex desktop apps.",
		Account: "Account", Tenant: "Tenant to connect to", Device: "Device", Fingerprint: "Key fingerprint",
		Reports: "Name, OS and version", SelfDeclared: "declared by the device itself, not verified",
		GoesTo: "After you allow it you are sent back to", Allow: "Allow", Cancel: "Cancel",
		Warn:   "Press Allow only right after you ran af-ssh-helper login yourself, which opened this page. Never give the address of this page, or of where it sends you, to anyone.",
		Footer: "You can revoke a device in the Console at any time. Revoking closes its connections but does not end processes already started.",
		Prev:   "← Previous tenants", Next: "Next tenants →",
		ChooseHeading: "Which tenant's Workspace?", ChooseLead: "SSH is on for more than one of your tenants. Choose the one to add this device to.",
	},
}

type sshErrText struct{ Title, What, Next string }

var sshErrTexts = map[string]map[string]sshErrText{
	"ja": {
		"request":     {"リクエストを確認できません", "端末から届いた内容が正しくありません。", "もう一度 af-ssh-helper login を実行してください。"},
		"helper_old":  {"af-ssh-helper が古すぎます", "このバージョンの af-ssh-helper は、このサーバーではもう使えません。", "af-ssh-helper update を実行してから、もう一度 af-ssh-helper login を実行してください。"},
		"refused":     {"許可できません", "このテナントでは SSH が許可されていないか、いまの接続元ではご利用になれません。", "管理者に確認してください。"},
		"expired":     {"この画面は使えません", "期限が切れたか、すでに使われています。", "もう一度 af-ssh-helper login を実行してください。"},
		"busy":        {"しばらくお待ちください", "短時間に何度も開かれました。", "少し待ってからもう一度お試しください。"},
		"unavailable": {"いまは使えません", "サーバー側の問題で処理できませんでした。", "しばらくしてからもう一度お試しください。"},
		"cancelled":   {"キャンセルしました", "端末は追加されていません。", "このタブは閉じてかまいません。"},
	},
	"en": {
		"request":     {"Request not recognised", "What the device sent is not valid.", "Run af-ssh-helper login again."},
		"helper_old":  {"af-ssh-helper is too old", "This version of af-ssh-helper can no longer be used with this server.", "Run af-ssh-helper update, then run af-ssh-helper login again."},
		"refused":     {"Cannot allow this", "SSH is not enabled for your tenant, or not from where you are connecting.", "Ask your administrator."},
		"expired":     {"This page cannot be used", "It has expired or was already used.", "Run af-ssh-helper login again."},
		"busy":        {"Please wait", "This page was opened too many times in a short while.", "Wait a moment and try again."},
		"unavailable": {"Not available right now", "The server could not process this.", "Try again in a while."},
		"cancelled":   {"Cancelled", "No device was added.", "You can close this tab."},
	},
}

const sshTopTmpl = `{{define "ssh-top"}}<div class="top"><img src="{{.Icon}}" alt=""><span class="brand">Agent Fleet</span>{{if .BrandLabel}}<span class="dep">· {{.BrandLabel}}</span>{{end}}</div>{{end}}`

var sshErrTmpl = template.Must(template.Must(template.Must(consolepage.Shell.Clone()).Parse(sshTopTmpl)).New("error").Parse(`<!doctype html>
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

var sshPageTmpl = template.Must(template.Must(template.Must(consolepage.Shell.Clone()).Parse(sshTopTmpl)).New("page").Parse(`<!doctype html>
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
<form class="choice" method="post" action="{{.Action}}">
<input type="hidden" name="ticket" value="{{.Ticket}}"><input type="hidden" name="membership" value="{{.MembershipID}}">
<div><small>{{.T.Tenant}}</small> <b>{{.Label}}</b> · {{.Role}}</div>
<div class="actions"><button type="submit">{{.T.Allow}}</button><button type="submit" class="cancel" name="action" value="cancel" formnovalidate>{{.T.Cancel}}</button></div>
</form>
</div>
<div class="foot">{{.T.Footer}}</div>
</main>
</body></html>`))

var sshChooseTmpl = template.Must(template.Must(template.Must(consolepage.Shell.Clone()).Parse(sshTopTmpl)).New("choose").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.T.Title}}</title>
<style>
{{template "devidp-shell-css"}}.row{padding:10px 12px;border:1px solid var(--border);border-radius:10px;margin-bottom:10px;overflow-wrap:anywhere}
.row small{display:block;color:var(--muted);font-size:12px}
a.opt{display:block;padding:12px;border:1px solid var(--border);border-radius:10px;margin:8px 0;color:inherit;text-decoration:none}
a.opt:hover{border-color:var(--accent)}
</style></head><body style="--accent:{{.Accent}}">
<main class="card">
{{template "ssh-top" .}}
<div class="body">
<h1>{{.T.ChooseHeading}}</h1>
<p class="lead">{{.T.ChooseLead}}</p>
<div class="row"><small>{{.T.Account}}</small>{{.Email}}</div>
{{range .Options}}<a class="opt" href="{{.URL}}"><b>{{.Label}}</b> · {{.Role}}</a>
{{end}}{{if .Prev}}<a class="opt" href="{{.Prev}}">{{.T.Prev}}</a>
{{end}}{{if .Next}}<a class="opt" href="{{.Next}}">{{.T.Next}}</a>
{{end}}</div>
</main>
</body></html>`))

// Gate answers 404 for the sign-in pages and the member's device routes while SSH is not
// served, ahead of the browser write gate, whatever the auth mode: otherwise a cross-origin write
// would meet that gate's 403 first and so show that the route exists.
func (m *Service) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if GatedRoute(r.URL.Path) && !m.sshSigninServed.Load() {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// helperValue is the helper's X-AF-SSH-Helper value for a request a browser makes on its behalf:
// the header when there is one, else the helper's `version` query value. A bare semantic version
// there is read as the header form, since the helper's operating system and architecture are
// not what the policy looks at. No version at all reads as an old helper where a minimum is set.
func helperValue(r *http.Request) string {
	if h := r.Header.Get(sshHelperHeader); h != "" {
		return h
	}
	v := r.URL.Query().Get("version")
	if len(v) > sshHelperMaxHeader {
		return "" // too long to be a version; not parsed
	}
	if _, ok := parseSSHSemver(v); ok {
		return "af-ssh-helper/" + v + " (page/page)"
	}
	return v
}

// OldHelperPage is the 426 for the sign-in page. It reads nothing from the database (no branding
// lookup, no session): a helper that is too old is refused ahead of the login and must not cost a
// query or hide behind an outage.
func OldHelperPage(w http.ResponseWriter, r *http.Request) {
	lang := auth.PreferredUILang(r)
	data := struct {
		sshShell
		T sshErrText
	}{sshShell{Lang: lang, Accent: consolepage.DefaultAccent, BrandLabel: "Agent Fleet", Icon: "/brand/icon-192.png"}, sshErrTexts[lang]["helper_old"]}
	var buf bytes.Buffer
	if err := sshErrTmpl.Execute(&buf, data); err != nil {
		http.Error(w, "af-ssh-helper is too old", http.StatusUpgradeRequired)
		return
	}
	consolepage.SetHeaders(w)
	w.WriteHeader(http.StatusUpgradeRequired)
	_, _ = w.Write(buf.Bytes())
}

// GatedRoute reports whether p is a route of the SSH sign-in or of the member's devices,
// install command and Workspace state, which answer 404 while the deployment does not serve SSH. Judged on the cleaned
// path, as the route table would read it.
func GatedRoute(p string) bool {
	p = path.Clean(p)
	return p == LoginPath || p == sshLoginAllow || p == sshDevicesPath || p == sshHelperInstallPath || p == sshWorkspacePath ||
		strings.HasPrefix(p, sshDevicesPath+"/") || strings.HasPrefix(p, sshWorkspacePath+"/")
}

// LoginTooOld reports whether a GET of the sign-in page comes from a helper the policy refuses.
// The auth gate asks it ahead of the session, so an old helper's link is refused before any login.
func (m *Service) LoginTooOld(r *http.Request) bool {
	if r.Method != http.MethodGet || path.Clean(r.URL.Path) != LoginPath || !m.sshSigninServed.Load() {
		return false
	}
	p := m.sshHelper.Load()
	return p != nil && p.tooOld(helperValue(r))
}

// NextIsLogin reports whether a login "next" value leads to the SSH sign-in, judged on the
// path the way the route table would read it, so an encoded spelling of it does not slip by. A
// value that cannot be read is treated as one.
func NextIsLogin(next string) bool {
	u, err := url.Parse(next)
	if err != nil {
		return true
	}
	p := path.Clean(u.Path)
	return p == LoginPath || strings.HasPrefix(p, LoginPath+"/")
}
