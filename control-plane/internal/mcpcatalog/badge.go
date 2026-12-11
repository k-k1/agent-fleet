package mcpcatalog

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"

	"golang.org/x/net/idna"
)

// Badge is what the catalog shows for one remote (ADR 0150 decision 2).
type Badge string

const (
	BadgeWarning              Badge = "warning"
	BadgeThirdParty           Badge = "third-party"
	BadgeOfficial             Badge = "official"
	BadgePublisherOwnDomain   Badge = "publisher-own-domain"
	BadgeOperatorNotConfirmed Badge = "operator-not-confirmed"
	BadgeNotJudged            Badge = "not-judged"
)

// BadgeInfo is a badge with what it names.
type BadgeInfo struct {
	Badge Badge
	// Organisation and OrganisationName are set for Official ("official: Notion").
	Organisation     string
	OrganisationName string
	// Domain is set for Publisher's own domain.
	Domain string
	// UnconfirmedBy is set for Operator not confirmed.
	UnconfirmedBy string
}

// BadgeFor maps a verdict to its badge. nil is Not judged. "Official" is kept for a remote
// first-party relative to an overlay organisation; first-party relative to its own domain
// is Publisher's own domain, because that holds for tens of thousands of small services
// and the word would no longer pick out the services a member means.
func BadgeFor(v *Verdict) BadgeInfo {
	if v == nil {
		return BadgeInfo{Badge: BadgeNotJudged}
	}
	switch v.Tier {
	case TierWarning:
		return BadgeInfo{Badge: BadgeWarning}
	case TierThirdParty:
		return BadgeInfo{Badge: BadgeThirdParty}
	case TierFirstParty:
		switch r := v.RelativeTo; {
		case r != nil && r.Organisation != "":
			return BadgeInfo{Badge: BadgeOfficial, Organisation: r.Organisation, OrganisationName: r.Name}
		case r != nil && r.Domain != "":
			return BadgeInfo{Badge: BadgePublisherOwnDomain, Domain: r.Domain}
		}
	case TierUnconfirmed:
		return BadgeInfo{Badge: BadgeOperatorNotConfirmed, UnconfirmedBy: v.UnconfirmedBy}
	}
	// A shape validVerdict rejects; when in doubt, no verdict.
	return BadgeInfo{Badge: BadgeNotJudged}
}

// ErrAddRefused is a version the Registry no longer offers: deleted, or missing. It is
// refused for everyone, whatever the verdict says.
var ErrAddRefused = errors.New("mcpcatalog: the Registry no longer offers this version")

// BadgeAtAdd applies ADR 0150 decision 1's re-check to the Registry's fresh status of the
// exact version (found false when the Registry answered 404) and mcporigin's fresh verdict
// for it (nil when unavailable or for another version).
//
// A deleted or missing version is refused. A version that is not active (deprecated, or a
// status the Registry did not use before, or none) is never Official or Publisher's own
// domain: mcporigin never calls such a version first-party, so a first-party verdict for it
// contradicts the fresh status and counts as Not judged. Other badges stand.
func BadgeAtAdd(status RegistryStatus, found bool, v *Verdict) (BadgeInfo, error) {
	if !found || status == StatusDeleted {
		return BadgeInfo{}, ErrAddRefused
	}
	return BadgeShown(status, v), nil
}

// BadgeShown is the badge for a version with the given Registry status, without the add's
// refusal: the catalog lists a deleted version with its badge and says it cannot be added. A
// first-party verdict for a version that is not active contradicts the status and counts as
// Not judged, as at adding.
func BadgeShown(status RegistryStatus, v *Verdict) BadgeInfo {
	b := BadgeFor(v)
	if status != StatusActive && (b.Badge == BadgeOfficial || b.Badge == BadgePublisherOwnDomain) {
		return BadgeInfo{Badge: BadgeNotJudged}
	}
	return b
}

// ServerPageURL is the server's page on mcporigin, which shows each fact behind a verdict.
// Only a badge taken from mcporigin links to it; Not judged has no such page.
func ServerPageURL(name string) string {
	return DefaultOriginURL + "/server/?" + url.Values{"name": {name}}.Encode()
}

// IssuerHost is the host CompareIssuerHost compares: lower case, IDNA ASCII, without a port
// or a trailing dot. ok is false when the issuer has no readable host.
func IssuerHost(issuer string) (host string, ok bool) { return issuerHost(issuer) }

// IssuerComparison is the outcome of comparing the issuer mcporigin observed with the one
// the Agent's probe selected (ADR 0150 decision 5).
type IssuerComparison string

const (
	// IssuerNotCompared: nothing to compare with (no observation, an observation without an
	// issuer, no probed issuer, or a host that cannot be read). The Console says "issuer not
	// compared with mcporigin"; it is not a match and not a mismatch.
	IssuerNotCompared IssuerComparison = "not-compared"
	IssuerSameHost    IssuerComparison = "same-host"
	// IssuerDifferentHost makes the entry a Warning, whatever the verdict.
	IssuerDifferentHost IssuerComparison = "different-host"
)

// CompareIssuerHost compares hosts only: the published issuer is redacted (a path segment
// may be "…"), so paths cannot be compared. Hosts are compared in lower case and IDNA ASCII
// form, without a port or a trailing dot.
func CompareIssuerHost(observed, probed string) IssuerComparison {
	a, ok := issuerHost(observed)
	if !ok {
		return IssuerNotCompared
	}
	b, ok := issuerHost(probed)
	if !ok {
		return IssuerNotCompared
	}
	if a == b {
		return IssuerSameHost
	}
	return IssuerDifferentHost
}

func issuerHost(issuer string) (string, bool) {
	if strings.TrimSpace(issuer) == "" {
		return "", false
	}
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" {
		return "", false
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if h == "" {
		return "", false
	}
	// An IP literal is no DNS name: IDNA refuses an IPv6 address, and two spellings of one
	// address ("2001:DB8::1", "2001:db8:0::1", "::ffff:192.0.2.1") must compare equal.
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.Unmap().WithZone("").String(), true
	}
	a, err := idna.Lookup.ToASCII(h)
	if err != nil || a == "" {
		return "", false
	}
	return a, true
}

// IssuerEquivalent compares issuers the way the Agent compares a catalog pin (mcpreg
// issuerEquivalent): equal, or differing only by the "/" of an origin with no path.
// https://as.example/realm and https://as.example/realm/ are two issuers here.
func IssuerEquivalent(a, b string) bool {
	if a == b {
		return true
	}
	short, long := a, b
	if len(short) > len(long) {
		short, long = long, short
	}
	if long != short+"/" || strings.ContainsAny(short, "?#") {
		return false
	}
	u, err := url.Parse(short)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Opaque == "" && u.Path == "" && u.RawPath == ""
}
