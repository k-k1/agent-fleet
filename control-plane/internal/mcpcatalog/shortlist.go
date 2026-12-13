package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrShortlistUnavailable is a shortlist that could not be had: mcporigin publishes
	// none (404, when it has no usable prominence list). It is never an empty list: a
	// tenant keeps the list it holds (ADR 0150 decision 4).
	ErrShortlistUnavailable = errors.New("mcpcatalog: shortlist unavailable")
	// ErrShortlistNotNewer is a publication no newer than the list the tenant holds.
	ErrShortlistNotNewer = errors.New("mcpcatalog: shortlist is not newer than the one held")
	// ErrShortlistFuture is a publication dated too far ahead of this clock (MaxShortlistSkew).
	ErrShortlistFuture = errors.New("mcpcatalog: shortlist is dated in the future")
)

// Shortlist is /v0/shortlist.json, validated.
type Shortlist struct {
	Info       OriginInfo
	Prominence Prominence
	Servers    []ShortlistServer
	Verified   bool
}

// Prominence names the ranking the shortlist was selected with. It orders and selects; it
// changes no tier.
type Prominence struct {
	Source   string `json:"source"`
	List     string `json:"list"`
	ListDate string `json:"listDate"`
	URL      string `json:"url"`
	Top      int    `json:"top"`
}

// ShortlistServer is one listed server and its listed remotes, in mcporigin's order.
type ShortlistServer struct {
	Name    string            `json:"name"`
	Version string            `json:"version"`
	Title   string            `json:"title,omitempty"`
	Remotes []ShortlistRemote `json:"remotes"`
}

// ShortlistRemote is a verdict with why it is listed.
type ShortlistRemote struct {
	Verdict
	ListedBy ListedBy `json:"listedBy"`
}

// UnmarshalJSON decodes the verdict with its own checks, then listedBy. Without it the
// embedded Verdict's UnmarshalJSON would be promoted and listedBy never read.
func (r *ShortlistRemote) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &r.Verdict); err != nil {
		return err
	}
	var l struct {
		ListedBy ListedBy `json:"listedBy"`
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return err
	}
	r.ListedBy = l.ListedBy
	return nil
}

// ListedBy is an overlay organisation's id, or the prominence the remote's domain met.
type ListedBy struct {
	Organisation string             `json:"organisation,omitempty"`
	Prominence   *ProminenceListing `json:"prominence,omitempty"`
}

// ProminenceListing is the ranked domain and the depth it was within.
type ProminenceListing struct {
	Source string `json:"source"`
	Domain string `json:"domain"`
	Top    int    `json:"top"`
}

// Shortlist fetches and validates /v0/shortlist.json, verifying the signed manifest
// unless the deployment opted out.
func (c *OriginClient) Shortlist(ctx context.Context) (Shortlist, error) {
	s, err := c.readShortlist(ctx, false)
	if c.verifyManifest == nil {
		if errors.Is(err, ErrNotFound) {
			err = fmt.Errorf("%w: %v", ErrShortlistUnavailable, err)
		}
		return s, err
	}
	if err != nil && !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
		// The CDN may have served files from different publications. A retry must read
		// all three again, without using any part of the first attempt.
		s, err = c.readShortlist(ctx, true)
	}
	if err != nil {
		return Shortlist{}, fmt.Errorf("%w: %v", ErrShortlistUnverified, err)
	}
	s.Verified = true
	return s, nil
}

func (c *OriginClient) shortlistFile(ctx context.Context, name string, noCache bool) ([]byte, error) {
	u, err := c.f.endpoint(nil, "v0", name)
	if err != nil {
		return nil, err
	}
	body, err := c.f.getBytes(ctx, u, noCache)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return body, nil
}

func (c *OriginClient) readShortlist(ctx context.Context, noCache bool) (Shortlist, error) {
	body, err := c.shortlistFile(ctx, "shortlist.json", noCache)
	if err != nil {
		return Shortlist{}, err
	}
	if c.verifyManifest == nil {
		return decodeShortlist(body, time.Time{})
	}
	manifest, err := c.shortlistFile(ctx, "manifest.json", noCache)
	if err != nil {
		return Shortlist{}, err
	}
	signature, err := c.shortlistFile(ctx, "manifest.json.sigstore.json", noCache)
	if err != nil {
		return Shortlist{}, err
	}
	if err := c.verifyManifest(manifest, signature); err != nil {
		return Shortlist{}, fmt.Errorf("manifest signature: %w", err)
	}
	generatedAt, err := shortlistManifest(manifest, body)
	if err != nil {
		return Shortlist{}, err
	}
	return decodeShortlist(body, generatedAt)
}

func decodeShortlist(body []byte, manifestTime time.Time) (Shortlist, error) {
	var w struct {
		Info       wireInfo          `json:"info"`
		Prominence *Prominence       `json:"prominence"`
		Servers    []ShortlistServer `json:"servers"`
	}
	if err := decodeJSON(body, &w); err != nil {
		return Shortlist{}, err
	}
	info, err := validInfo(w.Info)
	if err != nil {
		return Shortlist{}, err
	}
	if !manifestTime.IsZero() && !manifestTime.Equal(info.GeneratedAt) {
		return Shortlist{}, fmt.Errorf("%w: shortlist generatedAt differs from manifest", ErrMalformed)
	}
	if w.Prominence == nil {
		return Shortlist{}, fmt.Errorf("%w: prominence missing", ErrMalformed)
	}
	if err := validProminence(*w.Prominence); err != nil {
		return Shortlist{}, err
	}
	// An empty list would read as "remove every featured entry". mcporigin publishes no
	// shortlist when it has nothing usable, so an empty one is malformed, not a list.
	if len(w.Servers) == 0 {
		return Shortlist{}, fmt.Errorf("%w: no servers", ErrMalformed)
	}
	if err := validShortlistServers(w.Servers); err != nil {
		return Shortlist{}, err
	}
	// A shortlist is kept, so its times must be ones storage can keep (RepresentableTime).
	if !RepresentableTime(info.GeneratedAt) {
		return Shortlist{}, fmt.Errorf("%w: generatedAt out of range", ErrMalformed)
	}
	for _, srv := range w.Servers {
		for _, r := range srv.Remotes {
			if r.ReadAt != nil && !RepresentableTime(*r.ReadAt) {
				return Shortlist{}, fmt.Errorf("%w: %s remote %d: readAt out of range", ErrMalformed, srv.Name, r.Index)
			}
		}
	}
	return Shortlist{Info: info, Prominence: *w.Prominence, Servers: w.Servers}, nil
}

// MaxShortlistSkew is how far past the Control Plane's clock a publication's generatedAt may be.
// A copy only ever moves to a newer publication, so one dated far ahead would refuse every real
// publication after it until that date.
const MaxShortlistSkew = time.Hour

// CheckNewer rejects a publication that is not newer than held, the generatedAt of the
// list the tenant holds (zero when it holds none), or that is dated more than
// MaxShortlistSkew after now. It runs before a publication is stored anywhere.
func (s Shortlist) CheckNewer(held, now time.Time) error {
	if s.Info.GeneratedAt.After(now.Add(MaxShortlistSkew)) {
		return fmt.Errorf("%w: %s is ahead of this clock (%s)", ErrShortlistFuture, s.Info.GeneratedAt.Format(time.RFC3339), now.Format(time.RFC3339))
	}
	if !held.IsZero() && !s.Info.GeneratedAt.After(held) {
		return fmt.Errorf("%w: %s, held %s", ErrShortlistNotNewer, s.Info.GeneratedAt.Format(time.RFC3339), held.Format(time.RFC3339))
	}
	return nil
}

func validProminence(p Prominence) error {
	if p.Source != "tranco" || p.List == "" || p.Top < 1 {
		return fmt.Errorf("%w: prominence %+v", ErrMalformed, p)
	}
	return nil
}

// validShortlistServers checks each name once (a name is listed with one version), each
// remote index once per server, and every remote's shape. Listed remotes are first-party by
// definition (SPEC, Shortlist), so any other tier is a malformed publication.
func validShortlistServers(ss []ShortlistServer) error {
	names := map[string]bool{}
	for _, s := range ss {
		if s.Name == "" || s.Version == "" {
			return fmt.Errorf("%w: listed server without name or version", ErrMalformed)
		}
		if names[s.Name] {
			return fmt.Errorf("%w: %s listed twice", ErrMalformed, s.Name)
		}
		names[s.Name] = true
		if len(s.Remotes) == 0 {
			return fmt.Errorf("%w: %s lists no remote", ErrMalformed, s.Name)
		}
		vs := make([]Verdict, 0, len(s.Remotes))
		for _, r := range s.Remotes {
			if r.Tier != TierFirstParty {
				return fmt.Errorf("%w: %s remote %d is %q, not first-party", ErrMalformed, s.Name, r.Index, r.Tier)
			}
			if err := validVerdict(r.Verdict); err != nil {
				return fmt.Errorf("%s remote %d: %w", s.Name, r.Index, err)
			}
			if err := validListedBy(r.ListedBy); err != nil {
				return fmt.Errorf("%s remote %d: %w", s.Name, r.Index, err)
			}
			vs = append(vs, r.Verdict)
		}
		if err := uniqueIndexes(vs); err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
	}
	return nil
}

func validListedBy(l ListedBy) error {
	switch {
	case l.Organisation != "" && l.Prominence == nil:
		return nil
	case l.Organisation == "" && l.Prominence != nil:
		p := l.Prominence
		if p.Source != "tranco" || p.Domain == "" || p.Top < 1 {
			return fmt.Errorf("%w: listedBy.prominence %+v", ErrMalformed, *p)
		}
		return nil
	}
	return fmt.Errorf("%w: listedBy must be exactly one of organisation and prominence", ErrMalformed)
}
