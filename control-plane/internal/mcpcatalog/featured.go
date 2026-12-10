package mcpcatalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// FeaturedList is a tenant's featured list (ADR 0150 decision 4) in the form it is kept and
// compared: one entry per listed remote, in mcporigin's order, with the evidence the badge
// and the change set need. The URL is mcporigin's redacted form; the unredacted URL is never
// kept, it is read from the Registry when the list is shown.
type FeaturedList struct {
	GeneratedAt    time.Time        `json:"generatedAt"`
	SpecVersion    string           `json:"specVersion"`
	ProminenceList string           `json:"prominenceList"`
	Remotes        []FeaturedRemote `json:"remotes"`
}

// FeaturedRemote is one listed remote. Name and RemoteIndex identify it across publications.
type FeaturedRemote struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Title       string `json:"title,omitempty"`
	RemoteIndex int    `json:"remoteIndex"`
	// URL is as mcporigin publishes it: redacted.
	URL           string      `json:"url"`
	Tier          Tier        `json:"tier"`
	RelativeTo    *RelativeTo `json:"relativeTo,omitempty"`
	UnconfirmedBy string      `json:"unconfirmedBy,omitempty"`
	WarningBy     string      `json:"warningBy,omitempty"`
	// IssuerHost is the host of the issuer mcporigin observed, "" when it observed none. Only
	// the host: the published issuer is redacted.
	IssuerHost string `json:"issuerHost,omitempty"`
	// ReadAt is when mcporigin read the remote; nil when it has not.
	ReadAt   *time.Time `json:"readAt,omitempty"`
	ListedBy ListedBy   `json:"listedBy"`
}

// FeaturedFrom flattens a validated shortlist into the featured list it offers. Times are UTC
// and whole milliseconds, the form storage keeps, so that a list read back has the same Digest.
func FeaturedFrom(s Shortlist) FeaturedList {
	out := FeaturedList{
		GeneratedAt:    s.Info.GeneratedAt.UTC().Truncate(time.Millisecond),
		SpecVersion:    s.Info.SpecVersion,
		ProminenceList: s.Prominence.List,
		Remotes:        []FeaturedRemote{},
	}
	for _, srv := range s.Servers {
		for _, r := range srv.Remotes {
			host, _ := issuerHost(r.Auth.Issuer)
			fr := FeaturedRemote{
				Name: srv.Name, Version: srv.Version, Title: srv.Title, RemoteIndex: r.Index,
				URL: r.URL, Tier: r.Tier, UnconfirmedBy: r.UnconfirmedBy, WarningBy: r.WarningBy,
				IssuerHost: host, ListedBy: r.ListedBy,
			}
			if r.RelativeTo != nil {
				rt := *r.RelativeTo
				fr.RelativeTo = &rt
			}
			if r.ReadAt != nil {
				t := r.ReadAt.UTC().Truncate(time.Millisecond)
				fr.ReadAt = &t
			}
			if p := r.ListedBy.Prominence; p != nil {
				pp := *p
				fr.ListedBy.Prominence = &pp
			}
			out.Remotes = append(out.Remotes, fr)
		}
	}
	return out
}

// Digest is the SHA-256 of the list's JSON, lower-case hex. An admin's approval names the
// digest of the publication and of the list it was computed against, so an approval never
// applies to another list than the one reviewed, whatever generatedAt says.
func (l FeaturedList) Digest() string {
	b, err := json.Marshal(l)
	if err != nil {
		// Only plain fields: Marshal cannot fail on them.
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// FeaturedKey identifies a listed remote across publications (ADR 0150 decision 4).
type FeaturedKey struct {
	Name        string
	RemoteIndex int
}

// Key is r's identity.
func (r FeaturedRemote) Key() FeaturedKey { return FeaturedKey{r.Name, r.RemoteIndex} }

// FeaturedChanges is the change set from a held list to a publication, per remote.
type FeaturedChanges struct {
	Added   []FeaturedRemote `json:"added"`
	Removed []FeaturedRemote `json:"removed"`
	Changed []FeaturedChange `json:"changed"`
}

// Empty reports a change set with nothing in it.
func (c FeaturedChanges) Empty() bool {
	return len(c.Added) == 0 && len(c.Removed) == 0 && len(c.Changed) == 0
}

// FeaturedChange is a remote in both lists, with what differs. URL means the published forms
// differ; URLMayHaveChanged means they are equal across two versions but redaction hides part
// of them, so equality is not proven (decision 4: never shown as no change).
type FeaturedChange struct {
	Before FeaturedRemote `json:"before"`
	After  FeaturedRemote `json:"after"`

	Version           bool `json:"version,omitempty"`
	URL               bool `json:"url,omitempty"`
	URLMayHaveChanged bool `json:"urlMayHaveChanged,omitempty"`
	// Tier covers the tier and its reason codes (unconfirmedBy, warningBy).
	Tier       bool `json:"tier,omitempty"`
	RelativeTo bool `json:"relativeTo,omitempty"`
	// IssuerHost is a change of the issuer's host mcporigin observed: where a member's token
	// would go. Not in decision 4's list, and kept because an admin reviewing the list needs it.
	IssuerHost bool `json:"issuerHost,omitempty"`
	// Position is a change of the remote's place among the remotes both lists hold, so that
	// an entry added or removed above it does not move everything below.
	Position bool `json:"position,omitempty"`
}

// FeaturedChangeSet compares held with pub. Added follows pub's order, Removed held's, and
// Changed pub's. Only remotes with a difference are in Changed.
func FeaturedChangeSet(held, pub FeaturedList) FeaturedChanges {
	out := FeaturedChanges{Added: []FeaturedRemote{}, Removed: []FeaturedRemote{}, Changed: []FeaturedChange{}}
	inHeld := make(map[FeaturedKey]FeaturedRemote, len(held.Remotes))
	for _, r := range held.Remotes {
		inHeld[r.Key()] = r
	}
	inPub := make(map[FeaturedKey]bool, len(pub.Remotes))
	for _, r := range pub.Remotes {
		inPub[r.Key()] = true
	}
	heldRank := commonRanks(held.Remotes, inPub)
	pubRank := commonRanks(pub.Remotes, inHeld)
	for _, r := range held.Remotes {
		if !inPub[r.Key()] {
			out.Removed = append(out.Removed, r)
		}
	}
	for _, a := range pub.Remotes {
		b, ok := inHeld[a.Key()]
		if !ok {
			out.Added = append(out.Added, a)
			continue
		}
		c := FeaturedChange{
			Before:     b,
			After:      a,
			Version:    a.Version != b.Version,
			Tier:       a.Tier != b.Tier || a.UnconfirmedBy != b.UnconfirmedBy || a.WarningBy != b.WarningBy,
			RelativeTo: !sameRelativeTo(a.RelativeTo, b.RelativeTo),
			IssuerHost: a.IssuerHost != b.IssuerHost,
			Position:   heldRank[a.Key()] != pubRank[a.Key()],
		}
		// A published Registry version is immutable, so the same version has the same URL
		// whatever the redaction hides. Only across versions can an equal published form hide
		// a change.
		if a.URL != b.URL {
			c.URL = true
		} else if c.Version && redactionHides(a.URL) {
			c.URLMayHaveChanged = true
		}
		if c.Version || c.URL || c.URLMayHaveChanged || c.Tier || c.RelativeTo || c.IssuerHost || c.Position {
			out.Changed = append(out.Changed, c)
		}
	}
	return out
}

// commonRanks numbers, in order, the remotes of rs whose key the other list holds too.
func commonRanks[V any](rs []FeaturedRemote, other map[FeaturedKey]V) map[FeaturedKey]int {
	out := map[FeaturedKey]int{}
	for _, r := range rs {
		if _, ok := other[r.Key()]; ok {
			out[r.Key()] = len(out)
		}
	}
	return out
}

func sameRelativeTo(a, b *RelativeTo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// redactionHides reports whether mcporigin's published URL has a part replaced by the
// redaction marker: the whole URL, a path segment, a query item, or a query value. Two equal
// published URLs with such a part may stand for two different URLs.
func redactionHides(published string) bool {
	if published == redactionMarker {
		return true
	}
	path, query := urlParts(published)
	for _, seg := range path {
		if seg == redactionMarker {
			return true
		}
	}
	for _, item := range query {
		k, v, _ := strings.Cut(item, "=")
		if k == redactionMarker || v == redactionMarker {
			return true
		}
	}
	return false
}
