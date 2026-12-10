package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func recordedFeatured(t *testing.T) FeaturedList {
	t.Helper()
	fs := newFakeServer(t)
	fs.json("/v0/shortlist.json", readTestdata(t, "mcporigin/shortlist.json"))
	s, err := testOrigin(t, fs).Shortlist(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return FeaturedFrom(s)
}

// cloneFeatured deep-copies l through JSON, the form it is kept in.
func cloneFeatured(t *testing.T, l FeaturedList) FeaturedList {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var out FeaturedList
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFeaturedFromRecorded(t *testing.T) {
	l := recordedFeatured(t)
	if len(l.Remotes) != 8 || l.ProminenceList != "648YX" || l.GeneratedAt.Location() != time.UTC {
		t.Fatalf("list = %+v", l)
	}
	seen := map[FeaturedKey]bool{}
	for i, r := range l.Remotes {
		if seen[r.Key()] {
			t.Fatalf("remote %d: %v twice", i, r.Key())
		}
		seen[r.Key()] = true
		if r.Name == "" || r.Version == "" || r.URL == "" || r.Tier != TierFirstParty || r.RelativeTo == nil {
			t.Errorf("remote %d = %+v", i, r)
		}
	}
	// The first entry of the recording: Atlassian, whose issuer is published redacted. Only its
	// host is kept.
	a := l.Remotes[0]
	if a.Name != "com.atlassian/atlassian-mcp-server" || a.IssuerHost != "auth.atlassian.com" || a.ReadAt == nil ||
		a.ListedBy.Organisation != "atlassian" || a.Title == "" {
		t.Fatalf("atlassian = %+v", a)
	}
}

// TestFeaturedFromTimes: times are kept as UTC whole milliseconds, the form storage keeps, so
// a list read back digests the same.
func TestFeaturedFromTimes(t *testing.T) {
	zone := time.FixedZone("JST", 9*3600)
	gen := time.Date(2026, 12, 9, 5, 56, 12, 123456789, zone)
	read := time.Date(2026, 12, 8, 23, 35, 59, 987654321, zone)
	l := FeaturedFrom(Shortlist{
		Info:       OriginInfo{GeneratedAt: gen},
		Prominence: Prominence{List: "L"},
		Servers: []ShortlistServer{{Name: "n", Version: "1", Remotes: []ShortlistRemote{
			{Verdict: Verdict{URL: "https://n.example/mcp", Tier: TierFirstParty, ReadAt: &read}}}}},
	})
	if l.GeneratedAt != gen.UTC().Truncate(time.Millisecond) || l.GeneratedAt.Location() != time.UTC {
		t.Fatalf("generatedAt %v", l.GeneratedAt)
	}
	if r := l.Remotes[0].ReadAt; *r != read.UTC().Truncate(time.Millisecond) || r.Location() != time.UTC {
		t.Fatalf("readAt %v", r)
	}
	if read.Nanosecond() != 987654321 {
		t.Fatal("FeaturedFrom changed the shortlist's own time")
	}
}

func TestFeaturedDigest(t *testing.T) {
	l := recordedFeatured(t)
	d := l.Digest()
	if len(d) != 64 {
		t.Fatalf("digest %q", d)
	}
	// What storage gives back digests the same.
	if got := cloneFeatured(t, l).Digest(); got != d {
		t.Fatalf("round trip digest %s, want %s", got, d)
	}
	m := cloneFeatured(t, l)
	m.Remotes[3].URL += "x"
	if m.Digest() == d {
		t.Fatal("a changed URL kept the digest")
	}
	m = cloneFeatured(t, l)
	m.Remotes[0], m.Remotes[1] = m.Remotes[1], m.Remotes[0]
	if m.Digest() == d {
		t.Fatal("a changed order kept the digest")
	}
}

func TestFeaturedChangeSetNone(t *testing.T) {
	l := recordedFeatured(t)
	if c := FeaturedChangeSet(l, cloneFeatured(t, l)); !c.Empty() {
		t.Fatalf("same list: %+v", c)
	}
	// Nothing held: every remote is added, in the publication's order.
	c := FeaturedChangeSet(FeaturedList{}, l)
	if len(c.Added) != len(l.Remotes) || len(c.Removed) != 0 || len(c.Changed) != 0 || c.Added[0].Key() != l.Remotes[0].Key() {
		t.Fatalf("first list: %+v", c)
	}
}

func TestFeaturedChangeSet(t *testing.T) {
	base := recordedFeatured(t)
	type want struct {
		added, removed []FeaturedKey
		changed        map[FeaturedKey]FeaturedChange // flags only; Before and After are not compared
	}
	k := func(i int) FeaturedKey { return base.Remotes[i].Key() }
	cases := []struct {
		name   string
		mutate func(pub *FeaturedList)
		want   want
	}{
		{"version", func(p *FeaturedList) { p.Remotes[2].Version = "9.9.9" },
			want{changed: map[FeaturedKey]FeaturedChange{k(2): {Version: true}}}},
		{"url", func(p *FeaturedList) { p.Remotes[1].URL = "https://elsewhere.example/mcp" },
			want{changed: map[FeaturedKey]FeaturedChange{k(1): {URL: true}}}},
		{"tier", func(p *FeaturedList) {
			p.Remotes[0].Tier, p.Remotes[0].RelativeTo, p.Remotes[0].UnconfirmedBy = TierUnconfirmed, nil, "not-read"
		}, want{changed: map[FeaturedKey]FeaturedChange{k(0): {Tier: true, RelativeTo: true}}}},
		{"warningBy alone is a tier change", func(p *FeaturedList) { p.Remotes[0].WarningBy = "issuer" },
			want{changed: map[FeaturedKey]FeaturedChange{k(0): {Tier: true}}}},
		{"relativeTo", func(p *FeaturedList) {
			p.Remotes[4].RelativeTo = &RelativeTo{Domain: "other.example"}
		}, want{changed: map[FeaturedKey]FeaturedChange{k(4): {RelativeTo: true}}}},
		{"issuer host", func(p *FeaturedList) { p.Remotes[0].IssuerHost = "evil.example" },
			want{changed: map[FeaturedKey]FeaturedChange{k(0): {IssuerHost: true}}}},
		{"readAt alone is no change", func(p *FeaturedList) {
			t := p.Remotes[0].ReadAt.Add(time.Hour)
			p.Remotes[0].ReadAt = &t
		}, want{}},
		{"added at the top moves nothing below", func(p *FeaturedList) {
			p.Remotes = append([]FeaturedRemote{{Name: "new/one", Version: "1", URL: "https://new.example/mcp", Tier: TierFirstParty}}, p.Remotes...)
		}, want{added: []FeaturedKey{{"new/one", 0}}}},
		{"removed at the top moves nothing below", func(p *FeaturedList) { p.Remotes = p.Remotes[1:] },
			want{removed: []FeaturedKey{k(0)}}},
		{"same name, another index is another remote", func(p *FeaturedList) { p.Remotes[5].RemoteIndex += 7 },
			want{added: []FeaturedKey{{base.Remotes[5].Name, base.Remotes[5].RemoteIndex + 7}}, removed: []FeaturedKey{k(5)}}},
		{"swap is a position change of both", func(p *FeaturedList) { p.Remotes[2], p.Remotes[3] = p.Remotes[3], p.Remotes[2] },
			want{changed: map[FeaturedKey]FeaturedChange{k(2): {Position: true}, k(3): {Position: true}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pub := cloneFeatured(t, base)
			tc.mutate(&pub)
			got := FeaturedChangeSet(base, pub)
			keys := func(rs []FeaturedRemote) []FeaturedKey {
				var out []FeaturedKey
				for _, r := range rs {
					out = append(out, r.Key())
				}
				return out
			}
			if !reflect.DeepEqual(keys(got.Added), tc.want.added) || !reflect.DeepEqual(keys(got.Removed), tc.want.removed) {
				t.Fatalf("added %v removed %v, want %v %v", keys(got.Added), keys(got.Removed), tc.want.added, tc.want.removed)
			}
			if len(got.Changed) != len(tc.want.changed) {
				t.Fatalf("changed %+v, want %+v", got.Changed, tc.want.changed)
			}
			for _, c := range got.Changed {
				w, ok := tc.want.changed[c.After.Key()]
				if !ok {
					t.Fatalf("unexpected change %+v", c)
				}
				c.Before, c.After = FeaturedRemote{}, FeaturedRemote{}
				if c != w {
					t.Fatalf("%v: flags %+v, want %+v", w, c, w)
				}
			}
		})
	}
}

// TestFeaturedChangeSetRedactedURL: across two versions, an equal published URL with a redacted
// part may stand for two different URLs, so it is "may have changed", never no change (ADR 0150
// decision 4).
func TestFeaturedChangeSetRedactedURL(t *testing.T) {
	for _, tc := range []struct {
		url string
		may bool
	}{
		{"https://mcp.example/mcp", false},
		{"https://mcp.example/mcp?x=1&y=2", false},
		{"…", true},
		{"https://mcp.example/…/mcp", true},
		{"https://mcp.example/t/…", true},
		{"https://mcp.example/mcp?key=…", true},
		{"https://mcp.example/mcp?…", true},
		{"https://mcp.example/mcp?a=1&…=x", true},
		// An escaped marker is a real segment (mcporigin SPEC, Redaction).
		{"https://mcp.example/%E2%80%A6/mcp", false},
		// A marker inside a segment is part of a name, not a replaced segment.
		{"https://mcp.example/a…b/mcp", false},
	} {
		held := FeaturedList{Remotes: []FeaturedRemote{{Name: "n", Version: "1", URL: tc.url, Tier: TierFirstParty}}}
		pub := FeaturedList{Remotes: []FeaturedRemote{{Name: "n", Version: "2", URL: tc.url, Tier: TierFirstParty}}}
		c := FeaturedChangeSet(held, pub)
		if len(c.Changed) != 1 || c.Changed[0].URL || c.Changed[0].URLMayHaveChanged != tc.may {
			t.Errorf("%s: %+v, may have changed %v", tc.url, c, tc.may)
		}
		// The same version is the same URL: a Registry version is immutable.
		if c := FeaturedChangeSet(held, held); !c.Empty() {
			t.Errorf("%s, same version: %+v", tc.url, c)
		}
	}
	// Two different published forms are a URL change, redacted or not, with both shown.
	held := FeaturedList{Remotes: []FeaturedRemote{{Name: "n", URL: "https://mcp.example/…/a"}}}
	pub := FeaturedList{Remotes: []FeaturedRemote{{Name: "n", URL: "https://mcp.example/…/b"}}}
	c := FeaturedChangeSet(held, pub)
	if len(c.Changed) != 1 || !c.Changed[0].URL || c.Changed[0].Before.URL != held.Remotes[0].URL || c.Changed[0].After.URL != pub.Remotes[0].URL {
		t.Fatalf("%+v", c)
	}
}

func TestVerdictWarningBy(t *testing.T) {
	parse := func(js string) (Verdict, error) {
		var v Verdict
		if err := json.Unmarshal([]byte(js), &v); err != nil {
			return v, err
		}
		return v, validVerdict(v)
	}
	v, err := parse(`{"index":0,"url":"https://x.example/mcp","tier":"warning","warningBy":"lookalike","auth":{"kind":"none"}}`)
	if err != nil || v.WarningBy != "lookalike" {
		t.Fatalf("warning: %+v %v", v, err)
	}
	// A code SPEC does not list yet is kept: no closed list.
	if v, err := parse(`{"index":0,"url":"u","tier":"warning","warningBy":"some-new-reason-2","auth":{"kind":"none"}}`); err != nil || v.WarningBy != "some-new-reason-2" {
		t.Fatalf("new code: %+v %v", v, err)
	}
	// Absent on a warning published before spec 0.23-draft: still valid.
	if _, err := parse(`{"index":0,"url":"u","tier":"warning","auth":{"kind":"none"}}`); err != nil {
		t.Fatal(err)
	}
	// Not of a code's shape: dropped, not shown, and not malformed.
	for _, bad := range []string{`"<b>x</b>"`, `"Lookalike"`, `"a b"`, `"` + strings.Repeat("a", 65) + `"`} {
		v, err := parse(`{"index":0,"url":"u","tier":"warning","warningBy":` + bad + `,"auth":{"kind":"none"}}`)
		if err != nil || v.WarningBy != "" {
			t.Errorf("%s: %+v %v", bad, v, err)
		}
	}
	// On another tier SPEC's schema refuses it.
	if _, err := parse(`{"index":0,"url":"u","tier":"third-party","warningBy":"issuer","auth":{"kind":"none"}}`); !errors.Is(err, ErrMalformed) {
		t.Fatalf("warningBy on third-party: %v", err)
	}
}
