package main

// The Control Plane's side of the Workspace SSH helper beyond sign-in and the stream (ADR 0152,
// "Helper routes" and "Helper updates"): the helper's own logout and host-key lookup, the Console's
// list and revocation of a member's devices, and the version policy every helper route applies.
// The signed-request routes share one prologue with the stream (signed), so a refusal looks the
// same on all of them.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	sshLogoutPath  = "/ssh/logout"
	sshHostKeyPath = "/ssh/hostkey"

	// sshLogoutPrefix and sshTrustPrefix separate these signatures from the stream's and the
	// sign-in's: a request signed for one route is of no use on another.
	sshLogoutPrefix = "af-ssh-logout/v1\n"
	sshTrustPrefix  = "af-ssh-trust/v1\n"

	sshHelperHeader       = "X-AF-SSH-Helper"
	sshHelperLatestHeader = "X-AF-SSH-Helper-Latest"
	sshHelperMaxHeader    = 128

	// The helper's own routes are rare (a logout, a pin), so their budgets are small and apart from
	// the stream's: a burst of logouts must not eat the connection budget of a source behind one NAT.
	sshHelperPerSourceHour = 60
	sshHelperPerDeviceHour = 30

	sshDevicesPath = "/api/ssh/devices"

	// sshHelperInstallPath is the Console's lookup of the channel URL its install command needs.
	sshHelperInstallPath = "/api/ssh/helper"

	// sshHelperChannelEnv is the operator's override of the channel URL the Console shows. It is
	// deliberately not the installer's own channel variable (see ssh-helper/install/install.sh): that
	// one is read in the member's shell and tells the installer where to download from, while this
	// one is read by the Control Plane and only decides which address is written into the command
	// the member copies. They are set in different places, and one name for both would invite
	// setting the wrong one.
	sshHelperChannelEnv = "AF_SSH_HELPER_INSTALL_URL"

	// sshHelperDefaultChannel is the project's own channel, a fixed release of the public
	// distribution repository (ADR 0152, "Helper releases and installers").
	sshHelperDefaultChannel = "https://github.com/k-k1/agent-fleet-dist/releases/download/ssh-helper-channel"

	sshChannelMaxLen = 512
)

// sshChannelRE is the whole of what a channel URL may be: https, a plain host with an optional
// port, and path segments of unreserved characters. The value is pasted unquoted into a shell
// command, so anything either shell treats specially (quotes, `$`, backtick, `;`, `&`, `|`, `<`,
// `>`, `,`, brackets, spaces) is refused here rather than escaped there.
var sshChannelRE = regexp.MustCompile(`^https://[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~-]+)*$`)

// normalizeSSHChannelURL returns raw without surrounding spaces and trailing slashes, or says why
// it cannot be a channel URL. The installers append "/install.sh" themselves, so a trailing slash
// would otherwise read as a double one.
func normalizeSSHChannelURL(raw string) (string, error) {
	v := strings.TrimRight(strings.TrimSpace(raw), "/")
	if len(v) > sshChannelMaxLen {
		return "", errors.New("longer than 512 bytes")
	}
	if !sshChannelRE.MatchString(v) {
		return "", errors.New("not a plain https URL (https, a host, an optional port and a path of letters, digits and . _ ~ - only)")
	}
	u, err := url.Parse(v)
	if err != nil || u.Hostname() == "" {
		return "", errors.New("not a URL")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", errors.New("the port is out of range")
		}
	}
	if !sshChannelHostOK(u.Hostname()) {
		return "", errors.New("the host is not a DNS name or a dotted-decimal IPv4 address")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("the path has a dot segment")
		}
	}
	return v, nil
}

var sshDNSLabelRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$`)

// sshChannelHostOK holds a host to what every client reads the same way: DNS labels of 1 to 63
// letters, digits and inner hyphens (so no empty label and no label edged by a hyphen), or an IPv4
// address in its canonical dotted-decimal form. A host whose last label starts with a digit is read
// as a number by curl and by browsers (`127.1`, `2130706433`, `0x7f.1` all mean 127.x), so it must
// be the canonical form or it is refused; no real top-level domain starts with a digit.
func sshChannelHostOK(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	for _, l := range labels {
		if len(l) > 63 || !sshDNSLabelRE.MatchString(l) {
			return false
		}
	}
	if last := labels[len(labels)-1]; last[0] >= '0' && last[0] <= '9' {
		a, err := netip.ParseAddr(host)
		return err == nil && a.Is4() && a.String() == host
	}
	return true
}

// resolveSSHHelperChannel is the channel URL for an operator's raw setting: the project's own when
// it is unset, and also when it is malformed. Never a URL that is not https. The warning names the
// setting and a fixed reason and never the value: a mirror URL mistyped with credentials or a token
// in it must not reach the log.
func resolveSSHHelperChannel(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return sshHelperDefaultChannel
	}
	v, err := normalizeSSHChannelURL(raw)
	if err != nil {
		log.Printf("WARNING: %s is not usable (%v): the project's own channel is shown instead", sshHelperChannelEnv, err)
		return sshHelperDefaultChannel
	}
	return v
}

func sshLogoutMessage(origin, device, nonce string, expires int64) []byte {
	return sshSignedMessage(sshLogoutPrefix, origin, "POST "+sshLogoutPath, device, nonce, expires)
}

func sshTrustMessage(origin, device, nonce string, expires int64) []byte {
	return sshSignedMessage(sshTrustPrefix, origin, "GET "+sshHostKeyPath, device, nonce, expires)
}

// sshSignedMessage is what a device signs for a route: the purpose, this deployment, the method
// and path, the device, the nonce and the expiry, one per line.
func sshSignedMessage(prefix, origin, route, device, nonce string, expires int64) []byte {
	return []byte(prefix + origin + "\n" + route + "\n" + device + "\n" + nonce + "\n" + strconv.FormatInt(expires, 10))
}

// --- version policy -----------------------------------------------------------------

// sshSemverRE is semver.org's own expression: a version is strict or it is not one.
var sshSemverRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)` +
	`(?:-((?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*))?` +
	`(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

// sshHelperHeaderRE is "af-ssh-helper/<semver> (<os>/<arch>)".
var sshHelperHeaderRE = regexp.MustCompile(`^af-ssh-helper/([^ ]+) \(([a-z0-9_]+)/([a-z0-9_]+)\)$`)

type sshSemver struct {
	core [3]uint64
	pre  []string
}

func parseSSHSemver(s string) (sshSemver, bool) {
	m := sshSemverRE.FindStringSubmatch(s)
	if m == nil {
		return sshSemver{}, false
	}
	var v sshSemver
	for i := range v.core {
		n, err := strconv.ParseUint(m[i+1], 10, 64)
		if err != nil {
			return sshSemver{}, false
		}
		v.core[i] = n
	}
	if m[4] != "" {
		v.pre = strings.Split(m[4], ".")
	}
	return v, true
}

func sshNumeric(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

// less is semver precedence: the core numerically, a release above its own pre-releases, and
// pre-release identifiers one by one (numbers below words, a shorter list below a longer one).
func (a sshSemver) less(b sshSemver) bool {
	for i := range a.core {
		if a.core[i] != b.core[i] {
			return a.core[i] < b.core[i]
		}
	}
	switch {
	case len(a.pre) == 0 || len(b.pre) == 0:
		return len(a.pre) != 0 && len(b.pre) == 0
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		x, y := a.pre[i], b.pre[i]
		if x == y {
			continue
		}
		xn, yn := sshNumeric(x), sshNumeric(y)
		switch {
		case xn && yn:
			// No leading zeros, so a longer number is the larger one.
			if len(x) != len(y) {
				return len(x) < len(y)
			}
			return x < y
		case xn != yn:
			return xn
		default:
			return x < y
		}
	}
	return len(a.pre) < len(b.pre)
}

// parseSSHHelperVersion reads the semver out of an X-AF-SSH-Helper value. ok is false for
// anything that is not exactly the documented form.
func parseSSHHelperVersion(h string) (sshSemver, bool) {
	if h == "" || len(h) > sshHelperMaxHeader {
		return sshSemver{}, false
	}
	m := sshHelperHeaderRE.FindStringSubmatch(h)
	if m == nil {
		return sshSemver{}, false
	}
	return parseSSHSemver(m[1])
}

// sshHelperPolicy is the deployment's AF_SSH_HELPER_MIN and AF_SSH_HELPER_LATEST. The zero value
// is no policy: nothing is refused and nothing is announced.
type sshHelperPolicy struct {
	min, latest       string
	minSV             sshSemver
	hasMin, hasLatest bool
}

// newSSHHelperPolicy keeps a setting only when it is a strict semantic version. A value that is
// not one is logged and ignored, never guessed at.
func newSSHHelperPolicy(min, latest string) sshHelperPolicy {
	var p sshHelperPolicy
	if min = strings.TrimSpace(min); min != "" {
		if v, ok := parseSSHSemver(min); ok {
			p.min, p.minSV, p.hasMin = min, v, true
		} else {
			log.Printf("WARNING: AF_SSH_HELPER_MIN %q is not a semantic version: no minimum is enforced", min)
		}
	}
	if latest = strings.TrimSpace(latest); latest != "" {
		if _, ok := parseSSHSemver(latest); ok {
			p.latest, p.hasLatest = latest, true
		} else {
			log.Printf("WARNING: AF_SSH_HELPER_LATEST %q is not a semantic version: it is not announced", latest)
		}
	}
	return p
}

func sshHelperPolicyFromEnv() sshHelperPolicy {
	return newSSHHelperPolicy(envx.Or("AF_SSH_HELPER_MIN", ""), envx.Or("AF_SSH_HELPER_LATEST", ""))
}

// announce puts the latest version on an answer, whoever asked and whatever the answer is: it is
// the same on every answer of a route, so it tells nothing about the request.
func (p sshHelperPolicy) announce(w http.ResponseWriter) {
	if p.hasLatest {
		w.Header().Set(sshHelperLatestHeader, p.latest)
	}
}

// tooOld reports whether a helper that sent this X-AF-SSH-Helper value is refused. A missing or
// unparsable value is an old helper only where a minimum is set.
func (p sshHelperPolicy) tooOld(header string) bool {
	if !p.hasMin {
		return false
	}
	v, ok := parseSSHHelperVersion(header)
	return !ok || v.less(p.minSV)
}

// sshHelperTooOldWire is the body of a 426.
type sshHelperTooOldWire struct {
	Error  string `json:"error"`
	Min    string `json:"min"`
	Latest string `json:"latest,omitempty"`
}

func (p sshHelperPolicy) writeTooOld(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUpgradeRequired)
	_ = json.NewEncoder(w).Encode(sshHelperTooOldWire{Error: "helper_too_old", Min: p.min, Latest: p.latest})
}

// sshVerify is the signature check of the signed routes; a test swaps it to see which requests
// reach it.
var sshVerify = ed25519.Verify

// sshDummyKeyLine is a valid ed25519 key in the OpenSSH text form. Its seed is fixed and public, so
// anyone can sign with it; that is harmless because a request passes only when the device lookup
// found a real device as well (found is required beside the signature).
var sshDummyKeyLine = func() string {
	pub := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	var blob []byte
	for _, part := range [][]byte{[]byte("ssh-ed25519"), pub} {
		blob = binary.BigEndian.AppendUint32(blob, uint32(len(part)))
		blob = append(blob, part...)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)
}()

// --- the signed-request prologue -----------------------------------------------------

// sshSignedRequest is the four headers a device signs a request with.
type sshSignedRequest struct {
	device, nonce string
	expires       int64
	sig           []byte
}

func readSSHSigned(r *http.Request) (sshSignedRequest, bool) {
	q := sshSignedRequest{device: r.Header.Get("X-AF-SSH-Device"), nonce: r.Header.Get("X-AF-SSH-Nonce")}
	expires, expErr := strconv.ParseInt(r.Header.Get("X-AF-SSH-Expires"), 10, 64)
	sig, sigErr := base64.StdEncoding.DecodeString(r.Header.Get("X-AF-SSH-Signature"))
	if q.device == "" || len(q.device) > 64 || !sshNonceRE.MatchString(q.nonce) || expErr != nil || sigErr != nil || len(sig) != ed25519.SignatureSize {
		return sshSignedRequest{}, false
	}
	q.expires, q.sig = expires, sig
	return q, true
}

// sshSignedSpec is what differs between the signed routes: the purpose and route a signature
// covers, and the budgets that come before and after it.
type sshSignedSpec struct {
	prefix, route    string
	sources, devices *rateLimiter
}

// signed is everything a signed route does before it may touch the database for anything but
// reading the device: it answers the server's time, applies the version policy (426 ahead of any
// other work), spends the source's budget, reads the headers, judges the expiry window, finds the
// device, verifies the signature and spends the device's budget. Nothing is written, and an
// unknown device, a wrong signature and a malformed request answer alike, headers included.
// seen is the one reading of the clock the caller took, and begun the reading of the monotonic
// clock beside it, which the device read's deadline is measured from; ok is false once the answer
// is given.
func (a *sshRelayAPI) signed(w http.ResponseWriter, r *http.Request, spec sshSignedSpec, seen, begun time.Time) (store.SSHDevice, sshSignedRequest, bool) {
	w.Header().Set("X-AF-Server-Time", strconv.FormatInt(seen.Unix(), 10))
	a.helper.announce(w)
	if a.helper.tooOld(r.Header.Get(sshHelperHeader)) {
		a.helper.writeTooOld(w)
		return store.SSHDevice{}, sshSignedRequest{}, false
	}
	if !spec.sources.allow(registerSource(r), seen) {
		a.refuse(w, http.StatusTooManyRequests, "rate_limited")
		return store.SSHDevice{}, sshSignedRequest{}, false
	}
	req, ok := readSSHSigned(r)
	if !ok {
		a.refuse(w, http.StatusUnauthorized, "invalid_request")
		return store.SSHDevice{}, sshSignedRequest{}, false
	}
	// A request is accepted when its expiry lies after now and at most TTL+skew ahead of it; the
	// store judges the lower bound again once it holds its locks.
	if req.expires <= seen.Unix() || req.expires > seen.Add(sshRequestTTL+sshRequestSkew).Unix() {
		a.refuse(w, http.StatusUnauthorized, "invalid_request") // the server's time rides in X-AF-Server-Time
		return store.SSHDevice{}, sshSignedRequest{}, false
	}
	// The read is bounded by the request's own expiry: a database that accepts the connection and
	// never answers would otherwise hold this handler and its pool slot until the client gives up.
	// The window check above caps the expiry at sshRequestTTL+sshRequestSkew from seen, so that is
	// also the ceiling.
	rctx, rcancel := context.WithDeadline(r.Context(), sshRequestDeadline(begun, seen, req.expires))
	dev, found, err := a.mgr.store.GetSSHDevice(rctx, req.device)
	rcancel()
	if err != nil {
		log.Printf("ssh %s: read device: %v", spec.route, err)
		a.refuse(w, http.StatusServiceUnavailable, "unavailable")
		return store.SSHDevice{}, sshSignedRequest{}, false
	}
	// An unknown device goes through the same key parse and signature check as a known one, against
	// a fixed, publicly known key, so the time it takes does not tell whether the device exists. Only
	// a device that exists and verifies passes.
	keyLine := sshDummyKeyLine
	if found {
		keyLine = dev.PublicKey
	}
	pub, _, _, parsed := parseSSHEd25519(keyLine)
	verified := parsed && sshVerify(pub, sshSignedMessage(spec.prefix, a.origin, spec.route, req.device, req.nonce, req.expires), req.sig)
	if !(found && verified) {
		a.refuse(w, http.StatusUnauthorized, "invalid_request")
		return store.SSHDevice{}, sshSignedRequest{}, false
	}
	if !spec.devices.allow(req.device, seen) {
		a.refuse(w, http.StatusTooManyRequests, "rate_limited")
		return store.SSHDevice{}, sshSignedRequest{}, false
	}
	return dev, req, true
}

// sshRequestDeadline is the instant a signed request's expiry falls at, on the monotonic clock:
// begun is the reading taken together with seen, so the lookups made after it neither shorten nor
// lengthen the signature's life.
func sshRequestDeadline(begun, seen time.Time, expires int64) time.Time {
	return begun.Add(time.Unix(expires, 0).Sub(seen))
}

func (a *sshRelayAPI) reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// --- POST /ssh/logout -----------------------------------------------------------------

type sshLogoutWire struct {
	Revoked bool `json:"revoked"`
}

// logout is the device revoking itself. A device that is live or already revoked answers 200, so
// repeating a logout with a fresh nonce is safe; an unknown device, a wrong signature and a replay
// answer alike. This replica's streams of the device end only after the revocation has committed.
func (a *sshRelayAPI) logout(w http.ResponseWriter, r *http.Request) {
	seen, begun := a.now(), time.Now()
	dev, req, ok := a.signed(w, r, sshSignedSpec{sshLogoutPrefix, "POST " + sshLogoutPath, a.helperSources, a.helperDevices}, seen, begun)
	if !ok {
		return
	}
	_, err := a.mgr.store.LogoutSSHDevice(r.Context(), dev.ID, req.nonce, req.expires, func() int64 { return a.now().Unix() })
	switch {
	case err == nil:
	case errors.Is(err, store.ErrSSHReplay), errors.Is(err, store.ErrSSHDeviceGone), errors.Is(err, store.ErrSSHRequestExpired):
		a.refuse(w, http.StatusUnauthorized, "invalid_request")
		return
	default:
		log.Printf("ssh logout: %v", err)
		a.refuse(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	// The change is committed. Another replica that handled a revocation first closed its own; this
	// one closes what it holds whichever of the two revoked the device.
	a.mgr.sshStreams.closeDevice(dev.ID)
	a.reply(w, http.StatusOK, sshLogoutWire{Revoked: true})
}

// --- GET /ssh/hostkey -----------------------------------------------------------------

// sshHostKeyWire is the answer of the host-key lookup: state is "trusted" with the recorded key,
// or "held" with none.
type sshHostKeyWire struct {
	State   string `json:"state"`
	HostKey string `json:"host_key,omitempty"`
	// MembershipID and Tenant say which membership and tenant the signing device is bound to. They
	// come from the device's own membership, never from the request, and ride only in answers to a
	// request signed by a live device (this 200 and the 409 below).
	MembershipID string `json:"membership_id,omitempty"`
	Tenant       string `json:"tenant,omitempty"`
}

// hostKey is what `af-ssh-helper trust` calls. It reads the key the Control Plane has recorded for
// the member's Workspace and creates, starts and writes nothing about it. A held key is never
// returned.
func (a *sshRelayAPI) hostKey(w http.ResponseWriter, r *http.Request) {
	seen, begun := a.now(), time.Now()
	dev, req, ok := a.signed(w, r, sshSignedSpec{sshTrustPrefix, "GET " + sshHostKeyPath, a.helperSources, a.helperDevices}, seen, begun)
	if !ok {
		return
	}
	ctx := r.Context()
	got, err := a.mgr.store.ReadSSHHostKey(ctx, dev.ID, req.nonce, req.expires, func() int64 { return a.now().Unix() }, ruleCheck("", clientIPFrom(ctx)))
	switch {
	case err == nil:
	case errors.Is(err, store.ErrSSHReplay), errors.Is(err, store.ErrSSHDeviceGone), errors.Is(err, store.ErrSSHRequestExpired):
		a.refuse(w, http.StatusUnauthorized, "invalid_request")
		return
	case errors.Is(err, store.ErrSSHDisabled), errors.Is(err, store.ErrMembershipInactive), errors.Is(err, store.ErrSSHRuleRefused):
		a.audit(ctx, dev.TenantID, dev.IdentityID, "ssh.hostkey.deny", dev.ID, "refused: "+err.Error())
		a.refuse(w, http.StatusForbidden, "forbidden")
		return
	case errors.Is(err, store.ErrSSHNeverStarted):
		slug, ok := a.tenantSlugOf(ctx, dev)
		if !ok {
			a.refuse(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		a.refuseTenant(w, http.StatusConflict, "workspace_never_started", dev.MembershipID, slug)
		return
	case errors.Is(err, store.ErrSSHKeyUnverified):
		// A start is under way and its key is not checked yet; the answer would be the previous
		// start's key. Nothing was spent, so the same request, signed again, works shortly.
		w.Header().Set("Retry-After", "5")
		a.refuse(w, http.StatusServiceUnavailable, "host_key_unverified")
		return
	default:
		log.Printf("ssh hostkey: %v", err)
		a.refuse(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	slug, ok := a.tenantSlugOf(ctx, dev)
	if !ok {
		a.refuse(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	if got.Held {
		a.reply(w, http.StatusOK, sshHostKeyWire{State: "held", MembershipID: dev.MembershipID, Tenant: slug})
		return
	}
	a.reply(w, http.StatusOK, sshHostKeyWire{State: "trusted", HostKey: got.Key, MembershipID: dev.MembershipID, Tenant: slug})
}

// --- the Console's devices ------------------------------------------------------------

// sshDeviceWire is one device in the member's list. It carries no key material and no code.
type sshDeviceWire struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	OS            string `json:"os"`
	HelperVersion string `json:"helper_version"`
	Fingerprint   string `json:"fingerprint"`
	CreatedAt     int64  `json:"created_at"`
	LastUsedAt    int64  `json:"last_used_at"`
	LastAddr      string `json:"last_addr"`
	IdleExpiresAt int64  `json:"idle_expires_at"`
	AbsExpiresAt  int64  `json:"abs_expires_at"`
	Revoked       bool   `json:"revoked"`
}

type sshDevicesWire struct {
	Devices []sshDeviceWire `json:"devices"`
}

// sshDevicesAPI is the member's own view of their devices, under the session and the browser
// write gate. Every call is scoped to the membership the session resolved: a device of anyone
// else is a 404, the same answer as for one that does not exist.
type sshDevicesAPI struct {
	mgr     *manager
	now     func() time.Time
	served  func() bool
	channel string // the channel URL the Console's install command uses, validated by the constructor
}

// registerSSHDeviceRoutes mounts the Console's SSH routes. channel is the operator's raw
// AF_SSH_HELPER_INSTALL_URL (empty is unset): it is resolved and validated here, once, so whatever
// a caller passes, the route can only serve the project's channel or a value that passed the check.
func registerSSHDeviceRoutes(mux *http.ServeMux, cfg config, now func() time.Time, channel string) {
	d := &sshDevicesAPI{mgr: cfg.mgr, now: now, served: cfg.mgr.sshRelayServed, channel: resolveSSHHelperChannel(channel)}
	d.mount(mux)
}

func (d *sshDevicesAPI) mount(mux *http.ServeMux) {
	a := memberAuth{d.mgr}
	mux.HandleFunc("GET "+sshDevicesPath, d.gate(a.withMembership(d.list)))
	mux.HandleFunc("DELETE "+sshDevicesPath+"/{id}", d.gate(a.withMembership(d.revoke)))
	mux.HandleFunc("GET "+sshHelperInstallPath, d.gate(a.withMembership(d.install)))
}

// sshHelperInstallWire is what the Console needs to write the install command: the channel URL
// that serves install.sh and install.ps1. Nothing else rides on it.
type sshHelperInstallWire struct {
	ChannelURL string `json:"channel_url"`
}

// install answers the channel URL to a signed-in member. The value is the deployment's, the same
// for everyone, and public in effect (the guide prints it), but it sits behind the session like
// the device list so that an unauthenticated probe cannot tell a mirror from the default.
func (d *sshDevicesAPI) install(w http.ResponseWriter, _ *http.Request, _ store.Identity, _ store.MembershipView) {
	writeJSON(w, http.StatusOK, sshHelperInstallWire{ChannelURL: d.channel})
}

// gate answers 404 for a deployment that does not serve SSH, before the session is looked at.
func (d *sshDevicesAPI) gate(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !d.served() {
			http.NotFound(w, r)
			return
		}
		// The list carries the addresses and labels of the member's devices and the URL is the same
		// for everyone: no shared cache may keep an answer for another member.
		w.Header().Set("Cache-Control", "no-store")
		h(w, r)
	}
}

func (d *sshDevicesAPI) list(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	devs, err := d.mgr.store.ListSSHDevices(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := sshDevicesWire{Devices: make([]sshDeviceWire, 0, len(devs))}
	for _, v := range devs {
		out.Devices = append(out.Devices, sshDeviceWire{ID: v.ID, Name: v.Name, OS: v.OS, HelperVersion: v.HelperVersion,
			Fingerprint: v.Fingerprint, CreatedAt: v.CreatedAt, LastUsedAt: v.LastUsedAt, LastAddr: v.LastAddr,
			IdleExpiresAt: v.IdleExpiresAt, AbsExpiresAt: v.AbsExpiresAt, Revoked: v.RevokedAt != 0})
	}
	writeJSON(w, http.StatusOK, out)
}

// revoke ends one of the member's own devices. The store audits it. This replica's streams of the
// device end only once the write has committed; other replicas' end at their next re-check.
func (d *sshDevicesAPI) revoke(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView) {
	id := r.PathValue("id")
	notFound := &apiError{http.StatusNotFound, "not_found", "no such device"}
	if id == "" || len(id) > 64 {
		writeAPIErr(w, notFound)
		return
	}
	ctx := r.Context()
	revoked, err := d.mgr.store.RevokeSSHDeviceOf(ctx, id, mv.MembershipID, ident.ID, "revoked in the Console", d.now().Unix())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !revoked {
		// Not the member's, unknown, or revoked already. Only the last is a success, and only for
		// the member's own device: what the other two answer must not differ.
		dev, found, err := d.mgr.store.GetSSHDevice(ctx, id)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		if !found || dev.MembershipID != mv.MembershipID || dev.RevokedAt == 0 {
			writeAPIErr(w, notFound)
			return
		}
	}
	d.mgr.sshStreams.closeDevice(id)
	w.WriteHeader(http.StatusNoContent)
}

// tenantSlugOf is the slug of the tenant a device is bound to. false: it could not be read, and the
// caller answers 503 rather than an answer without the label (which a helper reads as an older
// server).
func (a *sshRelayAPI) tenantSlugOf(ctx context.Context, dev store.SSHDevice) (string, bool) {
	rules, ok, err := a.mgr.store.GetSSHTenantRules(ctx, dev.TenantID)
	if err != nil || !ok {
		if err != nil {
			log.Printf("ssh hostkey: read tenant: %v", err)
		}
		return "", false
	}
	return rules.Slug, true
}
