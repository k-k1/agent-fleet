package mcpcatalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// DefaultOriginURL is mcporigin's publication (ADR 0150 decision 3).
const DefaultOriginURL = "https://mcporigin.dev"

const (
	metaOrigin = "dev.mcporigin/origin"
	// schemaVersion is the feed schema this client reads. A new value removed a field or
	// changed its meaning (mcporigin SPEC, Versions), so anything else is rejected.
	schemaVersion = 3
)

// Tier is mcporigin's tier for one remote.
type Tier string

const (
	TierWarning     Tier = "warning"
	TierThirdParty  Tier = "third-party"
	TierFirstParty  Tier = "first-party"
	TierUnconfirmed Tier = "unconfirmed"
)

// OriginInfo is a publication's info.
type OriginInfo struct {
	SchemaVersion int
	SpecVersion   string
	GeneratedAt   time.Time
	Source        string
}

// RelativeTo is what a first-party tier is relative to: an overlay organisation
// (Organisation and Name) or the namespace domain (Domain, with RegistrableDomain when D
// has one). Exactly one of the two shapes is set.
type RelativeTo struct {
	Organisation      string `json:"organisation,omitempty"`
	Name              string `json:"name,omitempty"`
	Domain            string `json:"domain,omitempty"`
	RegistrableDomain string `json:"registrableDomain,omitempty"`
}

// Auth is how a client authenticates to the remote, as mcporigin's reading saw it.
type Auth struct {
	Kind string `json:"kind"`
	// Issuer is the selected issuer, redacted: an opaque path segment may be "…", the host
	// never is. Only its host may be compared (CompareIssuerHost).
	Issuer string `json:"issuer,omitempty"`
}

// Verdict is mcporigin's judgement of one remote.
type Verdict struct {
	Index         int         `json:"index"`
	URL           string      `json:"url"` // redacted
	Tier          Tier        `json:"tier"`
	RelativeTo    *RelativeTo `json:"relativeTo,omitempty"`
	UnconfirmedBy string      `json:"unconfirmedBy,omitempty"`
	// WarningBy is why a warning remote is one (mcporigin SPEC, Why a remote is a warning): a
	// code shown as text, never checked against a closed list, since SPEC may add values within
	// schemaVersion 3. Absent on other tiers, and on a warning published before spec 0.23-draft.
	WarningBy string `json:"warningBy,omitempty"`
	// URLUnchanged is mcporigin's evidence that URL, as published, equals the Registry's URL
	// before redaction. Absent in feeds older than the field, and whenever redaction changed the
	// URL, which it may do without leaving a marker (userinfo, a fragment).
	URLUnchanged bool `json:"urlUnchanged,omitempty"`
	Auth         Auth `json:"auth"`
	// ReadAt is when the remote was read; nil when it has not been.
	ReadAt *time.Time `json:"readAt,omitempty"`
	// Facts are the values the tier was computed from (mcporigin SPEC, A remote). The Console
	// names a Warning's and a Third party's reason from them (ADR 0150 decision 2).
	Facts Facts `json:"facts"`
	// Reasons is mcporigin's text for people on why the tier is not first-party. Not a stable
	// interface: shown as written, never parsed.
	Reasons []string `json:"reasons,omitempty"`
}

// Facts are the facts of a verdict that name a reason a member is shown: N, H, R, O and S
// only as far as a Warning or Third party needs them. Others are not read.
type Facts struct {
	Host       Fact `json:"host"`
	Issuer     Fact `json:"issuer"`
	BrandClaim Fact `json:"brandClaim"`
	Lookalike  Fact `json:"lookalike"`
	Status     Fact `json:"status"`
}

// FactResult is a fact's outcome.
type FactResult string

const (
	FactPass    FactResult = "pass"
	FactFail    FactResult = "fail"
	FactUnknown FactResult = "unknown"
	FactNA      FactResult = "n/a"
)

// Fact is one fact's result and the values it was computed from. Which values are present
// depends on the fact and its result (mcporigin SPEC, the fact table).
type Fact struct {
	Result FactResult `json:"result"`
	// Match is how a fact failed or passed: for C term, websiteUrl or integrator; for L idn,
	// confusable, editDistance or brandTerm; for R sameDomain, organisation or identityProvider.
	Match        string `json:"match,omitempty"`
	Organisation string `json:"organisation,omitempty"`
	Term         string `json:"term,omitempty"`
	Integrator   string `json:"integrator,omitempty"`
	// Domain is L's imitating domain.
	Domain        string `json:"domain,omitempty"`
	Host          string `json:"host,omitempty"`
	HostDomain    string `json:"hostDomain,omitempty"`
	IssuerDomain  string `json:"issuerDomain,omitempty"`
	WebsiteDomain string `json:"websiteDomain,omitempty"`
	Status        string `json:"status,omitempty"`
}

// Failed reports a fact that failed.
func (f Fact) Failed() bool { return f.Result == FactFail }

// UnmarshalJSON requires index and url. A missing index would decode as 0 and join the
// verdict to the Registry's first remote, which may be another one.
//
// warningBy and urlUnchanged are judged by their presence, as SPEC's schema judges them, not by
// their decoded value: warningBy is refused on any other tier than warning, whatever it holds
// (an empty string or null included), and urlUnchanged is true or absent.
func (v *Verdict) UnmarshalJSON(b []byte) error {
	type plain Verdict
	var w struct {
		plain
		Index        *int            `json:"index"`
		WarningBy    json.RawMessage `json:"warningBy"`
		URLUnchanged json.RawMessage `json:"urlUnchanged"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	if w.Index == nil {
		return fmt.Errorf("%w: remote without index", ErrMalformed)
	}
	if w.URL == "" {
		return fmt.Errorf("%w: remote %d without url", ErrMalformed, *w.Index)
	}
	*v = Verdict(w.plain)
	v.Index = *w.Index
	v.WarningBy, v.URLUnchanged = "", false
	if w.WarningBy != nil {
		if v.Tier != TierWarning {
			return fmt.Errorf("%w: remote %d: warningBy on a %s remote", ErrMalformed, v.Index, v.Tier)
		}
		// A code is shown as text: one that is not a string of the shape SPEC's codes have is
		// dropped rather than shown, and does not make the publication malformed.
		var code string
		if json.Unmarshal(w.WarningBy, &code) == nil && warningCodeRe.MatchString(code) {
			v.WarningBy = code
		}
	}
	if w.URLUnchanged != nil {
		if string(w.URLUnchanged) != "true" {
			return fmt.Errorf("%w: remote %d: urlUnchanged is not true", ErrMalformed, v.Index)
		}
		v.URLUnchanged = true
	}
	return nil
}

// redactedURLRe is $defs/redactedUrl of mcporigin's feed schema: no userinfo, no fragment, no
// backslash, and every query value "…" (an item without "=" is "…" whole). The marker alone
// matches too. mcporigin's judgement of opaque path segments is not repeated here: a segment
// that may be a credential cannot be told from a name by its shape alone.
var redactedURLRe = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*://[^/?#@\\]*(/[^?#\\]*)?|//[^/?#@\\]*(/[^?#\\]*)?|[^:/?#@\\]*(/([^/?#\\][^?#\\]*)?)?)(\?([^=&#\\]*=)?…(&([^=&#\\]*=)?…)*)?$`)

// warningCodeRe is the shape of a warningBy code: SPEC's are lower-case words joined by "-".
var warningCodeRe = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// OriginEntry is mcporigin's entry for one server: the latest version it judged.
type OriginEntry struct {
	Name    string
	Version string
	// Status is the Registry status as mcporigin listed it. The add flow checks the
	// Registry's fresh status instead (StatusAtAdd).
	Status   RegistryStatus
	Verdicts []Verdict
}

// Verdict returns the verdict for the remote at index, or nil.
func (e *OriginEntry) Verdict(index int) *Verdict {
	if e == nil {
		return nil
	}
	for i := range e.Verdicts {
		if e.Verdicts[i].Index == index {
			return &e.Verdicts[i]
		}
	}
	return nil
}

// OriginClient reads mcporigin's feed.
type OriginClient struct {
	f              *fetcher
	verifyManifest func(manifest, signature []byte) error
}

// NewOriginClient returns a client for base (DefaultOriginURL when empty) on the public-only
// HTTP client.
func NewOriginClient(base string) (*OriginClient, error) {
	if base == "" {
		base = DefaultOriginURL
	}
	f, err := newFetcher(base)
	if err != nil {
		return nil, err
	}
	c := &OriginClient{f: f}
	if ShortlistVerificationRequired() {
		c.verifyManifest = verifyManifestSignature
	}
	return c, nil
}

// wire shapes

type wireInfo struct {
	SchemaVersion int    `json:"schemaVersion"`
	SpecVersion   string `json:"specVersion"`
	GeneratedAt   string `json:"generatedAt"`
	Source        string `json:"source"`
}

type wireEntry struct {
	Server struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"server"`
	Meta map[string]json.RawMessage `json:"_meta"`
}

type wireOrigin struct {
	SchemaVersion int       `json:"schemaVersion"`
	Name          string    `json:"name"`
	Version       string    `json:"version"`
	Remotes       []Verdict `json:"remotes"`
}

// validInfo checks what every file's info must say before any verdict in it is used:
// the schema this client reads, a publication time, and the official Registry as the
// source, since mcporigin's verdicts are about that Registry's entries alone.
func validInfo(w wireInfo) (OriginInfo, error) {
	if w.SchemaVersion != schemaVersion {
		return OriginInfo{}, fmt.Errorf("%w: schemaVersion %d", ErrMalformed, w.SchemaVersion)
	}
	if w.GeneratedAt == "" {
		return OriginInfo{}, fmt.Errorf("%w: generatedAt missing", ErrMalformed)
	}
	t, err := time.Parse(time.RFC3339, w.GeneratedAt)
	if err != nil {
		return OriginInfo{}, fmt.Errorf("%w: generatedAt: %v", ErrMalformed, err)
	}
	if strings.TrimRight(w.Source, "/") != DefaultRegistryURL {
		return OriginInfo{}, fmt.Errorf("%w: source %q is not the official Registry", ErrMalformed, w.Source)
	}
	return OriginInfo{SchemaVersion: w.SchemaVersion, SpecVersion: w.SpecVersion, GeneratedAt: t, Source: w.Source}, nil
}

// validVerdict checks the shapes SPEC defines for a tier: relativeTo exactly when
// first-party, in one of its two shapes, and unconfirmedBy exactly when unconfirmed.
// unconfirmedBy is not checked against a closed list: SPEC added a value within
// schemaVersion 3, and the badge shows it as text.
func validVerdict(v Verdict) error {
	if v.Index < 0 {
		return fmt.Errorf("%w: negative remote index", ErrMalformed)
	}
	// The URL is shown and stored as mcporigin publishes it, so it must be in the published
	// form. The reason never repeats the URL: one that fails may hold a credential.
	if !redactedURLRe.MatchString(v.URL) {
		return fmt.Errorf("%w: remote %d: url is not in mcporigin's redacted form", ErrMalformed, v.Index)
	}
	switch v.Tier {
	case TierWarning, TierThirdParty, TierFirstParty, TierUnconfirmed:
	default:
		return fmt.Errorf("%w: unknown tier %q", ErrMalformed, v.Tier)
	}
	if (v.Tier == TierFirstParty) != (v.RelativeTo != nil) {
		return fmt.Errorf("%w: relativeTo on a %s remote", ErrMalformed, v.Tier)
	}
	if v.RelativeTo != nil {
		r := v.RelativeTo
		org := r.Organisation != "" && r.Name != "" && r.Domain == "" && r.RegistrableDomain == ""
		dom := r.Domain != "" && r.Organisation == "" && r.Name == ""
		if !org && !dom {
			return fmt.Errorf("%w: relativeTo is neither {organisation, name} nor {domain}", ErrMalformed)
		}
	}
	if (v.Tier == TierUnconfirmed) != (v.UnconfirmedBy != "") {
		return fmt.Errorf("%w: unconfirmedBy on a %s remote", ErrMalformed, v.Tier)
	}
	// SPEC's schema refuses warningBy on another tier, and does not require it on a warning so
	// that a publication from before spec 0.23-draft still validates.
	if v.WarningBy != "" && v.Tier != TierWarning {
		return fmt.Errorf("%w: warningBy on a %s remote", ErrMalformed, v.Tier)
	}
	return nil
}

func uniqueIndexes(vs []Verdict) error {
	seen := map[int]bool{}
	for _, v := range vs {
		if seen[v.Index] {
			return fmt.Errorf("%w: remote index %d repeated", ErrMalformed, v.Index)
		}
		seen[v.Index] = true
	}
	return nil
}

func convertEntry(e wireEntry) (OriginEntry, error) {
	raw, ok := e.Meta[metaOrigin]
	if !ok {
		return OriginEntry{}, fmt.Errorf("%w: entry without %s", ErrMalformed, metaOrigin)
	}
	var o wireOrigin
	if err := json.Unmarshal(raw, &o); err != nil {
		return OriginEntry{}, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if o.SchemaVersion != schemaVersion {
		return OriginEntry{}, fmt.Errorf("%w: entry schemaVersion %d", ErrMalformed, o.SchemaVersion)
	}
	// The verdict identifies itself; one about another server or version is not this one's.
	if o.Name == "" || o.Version == "" || o.Name != e.Server.Name || o.Version != e.Server.Version {
		return OriginEntry{}, fmt.Errorf("%w: verdict for %s@%s inside %s@%s", ErrMalformed, o.Name, o.Version, e.Server.Name, e.Server.Version)
	}
	for _, v := range o.Remotes {
		if err := validVerdict(v); err != nil {
			return OriginEntry{}, err
		}
	}
	if err := uniqueIndexes(o.Remotes); err != nil {
		return OriginEntry{}, err
	}
	return OriginEntry{
		Name:     o.Name,
		Version:  o.Version,
		Status:   parseStatus(readOfficial(e.Meta).Status),
		Verdicts: o.Remotes,
	}, nil
}

// Lookup reads /v0/lookup?name=. ErrNotFound means mcporigin has no entry for the name,
// which the badge shows as Not judged.
func (c *OriginClient) Lookup(ctx context.Context, name string) (OriginInfo, OriginEntry, error) {
	if name == "" {
		return OriginInfo{}, OriginEntry{}, fmt.Errorf("mcpcatalog: name is required")
	}
	var w struct {
		Info    wireInfo    `json:"info"`
		Servers []wireEntry `json:"servers"`
	}
	q := url.Values{}
	q.Set("name", name)
	if err := c.f.get(ctx, q, &w, "v0", "lookup"); err != nil {
		return OriginInfo{}, OriginEntry{}, err
	}
	info, err := validInfo(w.Info)
	if err != nil {
		return OriginInfo{}, OriginEntry{}, err
	}
	if len(w.Servers) != 1 {
		return OriginInfo{}, OriginEntry{}, fmt.Errorf("%w: lookup by name answered %d servers", ErrMalformed, len(w.Servers))
	}
	if w.Servers[0].Server.Name != name {
		return OriginInfo{}, OriginEntry{}, fmt.Errorf("%w: asked for %q, got %q", ErrMalformed, name, w.Servers[0].Server.Name)
	}
	e, err := convertEntry(w.Servers[0])
	if err != nil {
		return OriginInfo{}, OriginEntry{}, err
	}
	return info, e, nil
}

// ShardKey is the by-name shard of a server: the first two lower-case hex digits of the
// SHA-256 of the name's UTF-8 bytes (mcporigin SPEC, Feed, By name).
func ShardKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:1])
}

// ByName reads the static shard /v0/by-name/<xx>.json and returns the entry for name. A
// shard without the name is ErrNotFound. The shard's path comes from the digest alone,
// never from the name.
func (c *OriginClient) ByName(ctx context.Context, name string) (OriginInfo, OriginEntry, error) {
	if name == "" {
		return OriginInfo{}, OriginEntry{}, fmt.Errorf("mcpcatalog: name is required")
	}
	var w struct {
		Info    wireInfo             `json:"info"`
		Servers map[string]wireEntry `json:"servers"`
	}
	if err := c.f.get(ctx, nil, &w, "v0", "by-name", ShardKey(name)+".json"); err != nil {
		return OriginInfo{}, OriginEntry{}, err
	}
	info, err := validInfo(w.Info)
	if err != nil {
		return OriginInfo{}, OriginEntry{}, err
	}
	we, ok := w.Servers[name]
	if !ok {
		return OriginInfo{}, OriginEntry{}, ErrNotFound
	}
	if we.Server.Name != name {
		return OriginInfo{}, OriginEntry{}, fmt.Errorf("%w: key %q holds %q", ErrMalformed, name, we.Server.Name)
	}
	e, err := convertEntry(we)
	if err != nil {
		return OriginInfo{}, OriginEntry{}, err
	}
	return info, e, nil
}

// Join returns mcporigin's verdict for one Registry remote, or nil when there is none: the
// server was not read from the official Registry, mcporigin holds another version (an
// older one included), no verdict has that remote index, or the verdict's URL names another
// remote than the Registry's (VerdictURLDiffers, sameRemote). A nil verdict is Not judged.
func Join(s RegistryServer, r RegistryRemote, e *OriginEntry) *Verdict {
	v := indexVerdict(s, r, e)
	if v == nil || !sameRemote(v.URL, r.URL) {
		return nil
	}
	return v
}

// VerdictURLDiffers reports that mcporigin has a verdict for this version's remote at r's index,
// but for another URL than the one the Registry now answers (sameRemote). The two
// sources disagree about what the remote is, so the verdict judges nothing about this URL; the
// add refuses rather than letting the policy decide as for a remote mcporigin never read.
func VerdictURLDiffers(s RegistryServer, r RegistryRemote, e *OriginEntry) bool {
	v := indexVerdict(s, r, e)
	return v != nil && !sameRemote(v.URL, r.URL)
}

func indexVerdict(s RegistryServer, r RegistryRemote, e *OriginEntry) *Verdict {
	if !s.Official || e == nil || e.Name != s.Name || e.Version != s.Version {
		return nil
	}
	return e.Verdict(r.Index)
}

// AuditIssuer is an issuer as an audit row may hold it: "issuer=<host> issuerSHA256=<hex>", the
// host and the SHA-256 of the whole issuer, to match against a recorded one. Never the path: an
// issuer's path may hold a tenant id or a credential, the reason mcporigin redacts it (mcporigin
// SPEC, Redaction). "issuer=unknown" when no host can be read.
func AuditIssuer(issuer string) string {
	h, ok := issuerHost(issuer)
	if !ok {
		return "issuer=unknown"
	}
	sum := sha256.Sum256([]byte(issuer))
	return "issuer=" + h + " issuerSHA256=" + hex.EncodeToString(sum[:])
}

// redactionMarker is what mcporigin publishes in place of a URL, a path segment, a query key or a
// query value that may hold a credential (mcporigin SPEC, Redaction).
const redactionMarker = "…"

// sameRemote reports whether mcporigin's published URL v names the Registry's URL r: the same
// scheme, host (lower case, IDNA ASCII form, no trailing dot) and port (a default port and its
// omission are the same), the same path segment by segment, and the same query items. The path
// and the query are compared as mcporigin publishes them (its RedactURL works on the string): the
// path as written, escapes kept, since a server may route "a%2Fb" and "a/b" apart, and the query
// items with the empty ones dropped. Only what the published form replaced by the redaction
// marker matches anything: a whole segment "…", a query value "…", or an item "…" (a key that may
// be a credential, or an item without "="). An escaped "%E2%80%A6" is a real segment, not the
// marker. Nothing else is left out: a hosting whose path names the account (mcporigin's
// accountPaths) is told apart by that path. A URL published as the marker alone, or one that
// cannot be read, matches only itself verbatim.
func sameRemote(v, r string) bool {
	if v == r {
		return true
	}
	if !SameOrigin(v, r) {
		return false
	}
	pv, qv := urlParts(v)
	pr, qr := urlParts(r)
	if len(pv) != len(pr) || len(qv) != len(qr) {
		return false
	}
	for i := range pv {
		if pv[i] != pr[i] && pv[i] != redactionMarker {
			return false
		}
	}
	for i := range qv {
		if !sameQueryItem(qv[i], qr[i]) {
			return false
		}
	}
	return true
}

// SameOrigin reports whether a and b are on the same origin: the same scheme, host (lower case,
// IDNA ASCII form, no trailing dot) and port, a default port and its omission being the same.
// A URL that cannot be read is on no origin.
func SameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil || !strings.EqualFold(ua.Scheme, ub.Scheme) {
		return false
	}
	ha, okA := issuerHost(a)
	hb, okB := issuerHost(b)
	return okA && okB && ha == hb && effectivePort(ua) == effectivePort(ub)
}

// effectivePort is u's port, or the scheme's default when it has none.
func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// urlParts divides raw as mcporigin's RedactURL does, on the string: the fragment dropped, the
// path as written from the first "/" after the authority (none is "/") divided at the slashes,
// and the query divided at "&" with the empty items dropped.
func urlParts(raw string) (path, query []string) {
	s, _, _ := strings.Cut(raw, "#")
	s, q, hasQuery := strings.Cut(s, "?")
	start := 0
	if i := strings.Index(s, "://"); i >= 0 {
		start = i + 3
	} else if strings.HasPrefix(s, "//") {
		start = 2
	}
	p := "/"
	if i := strings.IndexByte(s[start:], '/'); i >= 0 {
		p = s[start+i:]
	}
	if hasQuery {
		query = strings.FieldsFunc(q, func(c rune) bool { return c == '&' })
	}
	return strings.Split(p, "/"), query
}

// sameQueryItem compares a published query item with the Registry's: "…" matches any item,
// "key=…" any item with that key (as written) and a value, anything else only itself.
func sameQueryItem(v, r string) bool {
	if v == r || v == redactionMarker {
		return true
	}
	vk, vval, ok := strings.Cut(v, "=")
	if !ok || vval != redactionMarker {
		return false
	}
	rk, _, ok := strings.Cut(r, "=")
	return ok && rk == vk
}
