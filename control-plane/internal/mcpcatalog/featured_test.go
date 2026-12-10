package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
	l, err := FeaturedFrom(s)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// digestOf is l's digest, which must exist.
func digestOf(t *testing.T, l FeaturedList) string {
	t.Helper()
	d, err := l.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// republished is l as a later publication with the same content.
func republished(t *testing.T, l FeaturedList) FeaturedList {
	t.Helper()
	l = cloneFeatured(t, l)
	l.GeneratedAt = l.GeneratedAt.Add(24 * time.Hour)
	return l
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

// vouched is l with mcporigin's urlUnchanged evidence on every remote, as a current feed
// publishes it for URLs redaction left alone. The recording predates the field.
func vouched(t *testing.T, l FeaturedList) FeaturedList {
	t.Helper()
	l = cloneFeatured(t, l)
	for i := range l.Remotes {
		l.Remotes[i].URLUnchanged = true
	}
	return l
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
// a list read back digests the same; and the URL evidence is carried over.
func TestFeaturedFromTimes(t *testing.T) {
	zone := time.FixedZone("JST", 9*3600)
	gen := time.Date(2026, 12, 9, 5, 56, 12, 123456789, zone)
	read := time.Date(2026, 12, 8, 23, 35, 59, 987654321, zone)
	l, err := FeaturedFrom(Shortlist{
		Info:       OriginInfo{GeneratedAt: gen},
		Prominence: Prominence{List: "L"},
		Servers: []ShortlistServer{{Name: "n", Version: "1", Remotes: []ShortlistRemote{
			{Verdict: Verdict{URL: "https://n.example/mcp", URLUnchanged: true, Tier: TierFirstParty, ReadAt: &read}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.GeneratedAt != gen.UTC().Truncate(time.Millisecond) || l.GeneratedAt.Location() != time.UTC {
		t.Fatalf("generatedAt %v", l.GeneratedAt)
	}
	if r := l.Remotes[0].ReadAt; *r != read.UTC().Truncate(time.Millisecond) || r.Location() != time.UTC {
		t.Fatalf("readAt %v", r)
	}
	if !l.Remotes[0].URLUnchanged {
		t.Fatal("FeaturedFrom dropped urlUnchanged")
	}
	if read.Nanosecond() != 987654321 {
		t.Fatal("FeaturedFrom changed the shortlist's own time")
	}
}

func TestFeaturedDigest(t *testing.T) {
	l := recordedFeatured(t)
	d := digestOf(t, l)
	if len(d) != 64 {
		t.Fatalf("digest %q", d)
	}
	// What storage gives back digests the same.
	if got := digestOf(t, cloneFeatured(t, l)); got != d {
		t.Fatalf("round trip digest %s, want %s", got, d)
	}
	m := cloneFeatured(t, l)
	m.Remotes[3].URL += "x"
	if digestOf(t, m) == d {
		t.Fatal("a changed URL kept the digest")
	}
	m = cloneFeatured(t, l)
	m.Remotes[0], m.Remotes[1] = m.Remotes[1], m.Remotes[0]
	if digestOf(t, m) == d {
		t.Fatal("a changed order kept the digest")
	}
}

func TestFeaturedChangeSetNone(t *testing.T) {
	l := vouched(t, recordedFeatured(t))
	if c := FeaturedChangeSet(l, cloneFeatured(t, l)); !c.Empty() {
		t.Fatalf("same list: %+v", c)
	}
	// Nothing held: every remote is added, in the publication's order.
	c := FeaturedChangeSet(FeaturedList{}, l)
	if len(c.Added) != len(l.Remotes) || len(c.Removed) != 0 || len(c.Changed) != 0 || c.Added[0].Key() != l.Remotes[0].Key() {
		t.Fatalf("first list: %+v", c)
	}
	// The same publication read again has no changes, evidence or not.
	old := recordedFeatured(t)
	if c := FeaturedChangeSet(old, cloneFeatured(t, old)); !c.Empty() {
		t.Fatalf("same publication without evidence: %+v", c)
	}
	// Two publications without the evidence (feeds older than urlUnchanged): an equal
	// published URL is not proven equal, so every remote may have changed, and nothing else
	// is reported.
	c = FeaturedChangeSet(old, republished(t, old))
	if len(c.Changed) != len(old.Remotes) || len(c.Added)+len(c.Removed) != 0 {
		t.Fatalf("no evidence: %+v", c)
	}
	for _, ch := range c.Changed {
		if !ch.URLMayHaveChanged || ch.URL || ch.Version || ch.Tier || ch.RelativeTo || ch.IssuerHost || ch.Position {
			t.Fatalf("no evidence: %+v", ch)
		}
	}
	// With it, a later publication of the same content has no changes.
	if c := FeaturedChangeSet(l, republished(t, l)); !c.Empty() {
		t.Fatalf("republished with evidence: %+v", c)
	}
}

func TestFeaturedChangeSet(t *testing.T) {
	base := vouched(t, recordedFeatured(t))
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
			p.Remotes = append([]FeaturedRemote{{Name: "new/one", Version: "1", URL: "https://new.example/mcp", URLUnchanged: true, Tier: TierFirstParty}}, p.Remotes...)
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
			pub := republished(t, base)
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

// TestFeaturedChangeSetURLEvidence: equal published URLs are the same URL only when mcporigin
// vouches for both (urlUnchanged). Otherwise they are "may have changed", never no change (ADR
// 0150 decision 4), within one version too.
func TestFeaturedChangeSetURLEvidence(t *testing.T) {
	// Each pair is two publications: held from one day, pub from the next.
	day := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	n := 0
	one := func(url, version string, unchanged bool) FeaturedList {
		n++
		return FeaturedList{GeneratedAt: day.Add(time.Duration(n) * 24 * time.Hour),
			Remotes: []FeaturedRemote{{Name: "n", Version: version, URL: url, URLUnchanged: unchanged, Tier: TierFirstParty}}}
	}
	for _, tc := range []struct {
		name      string
		held, pub FeaturedList
		url, may  bool
	}{
		{"vouched on both sides", one("https://mcp.example/mcp", "1", true), one("https://mcp.example/mcp", "2", true), false, false},
		// The Registry's administrators can edit a version in place: ?tenant=a becomes ?tenant=b
		// and both publish as ?tenant=…, same version, same index.
		{"edited in place, query value redacted", one("https://mcp.example/mcp?tenant=…", "1", false), one("https://mcp.example/mcp?tenant=…", "1", false), false, true},
		// Userinfo and a fragment are dropped without a marker: the published form looks
		// verbatim but is not vouched for.
		{"redaction without a marker", one("https://mcp.example/mcp", "1", false), one("https://mcp.example/mcp", "2", false), false, true},
		{"vouched on one side only", one("https://mcp.example/mcp", "1", true), one("https://mcp.example/mcp", "1", false), false, true},
		{"marker in the path", one("https://mcp.example/…/mcp", "1", false), one("https://mcp.example/…/mcp", "1", false), false, true},
		{"different published forms", one("https://mcp.example/…/a", "1", false), one("https://mcp.example/…/b", "1", false), true, false},
		{"different and vouched", one("https://mcp.example/a", "1", true), one("https://mcp.example/b", "1", true), true, false},
	} {
		c := FeaturedChangeSet(tc.held, tc.pub)
		if !tc.url && !tc.may {
			if len(c.Changed) == 1 && (c.Changed[0].URL || c.Changed[0].URLMayHaveChanged) {
				t.Errorf("%s: %+v", tc.name, c)
			}
			continue
		}
		if len(c.Changed) != 1 || c.Changed[0].URL != tc.url || c.Changed[0].URLMayHaveChanged != tc.may {
			t.Errorf("%s: %+v, want url %v may %v", tc.name, c, tc.url, tc.may)
			continue
		}
		if tc.url && (c.Changed[0].Before.URL != tc.held.Remotes[0].URL || c.Changed[0].After.URL != tc.pub.Remotes[0].URL) {
			t.Errorf("%s: old and new URL not both shown: %+v", tc.name, c.Changed[0])
		}
	}
}

func parseVerdict(js string) (Verdict, error) {
	var v Verdict
	if err := json.Unmarshal([]byte(js), &v); err != nil {
		return v, err
	}
	return v, validVerdict(v)
}

func TestVerdictWarningBy(t *testing.T) {
	v, err := parseVerdict(`{"index":0,"url":"https://x.example/mcp","tier":"warning","warningBy":"lookalike","auth":{"kind":"none"}}`)
	if err != nil || v.WarningBy != "lookalike" {
		t.Fatalf("warning: %+v %v", v, err)
	}
	// A code SPEC does not list yet is kept: no closed list.
	if v, err := parseVerdict(`{"index":0,"url":"u","tier":"warning","warningBy":"some-new-reason-2","auth":{"kind":"none"}}`); err != nil || v.WarningBy != "some-new-reason-2" {
		t.Fatalf("new code: %+v %v", v, err)
	}
	// Absent on a warning published before spec 0.23-draft: still valid.
	if _, err := parseVerdict(`{"index":0,"url":"u","tier":"warning","auth":{"kind":"none"}}`); err != nil {
		t.Fatal(err)
	}
	// On a warning, a value not of a code's shape is dropped, not shown, and not malformed.
	for _, bad := range []string{`""`, `null`, `5`, `"<b>x</b>"`, `"Lookalike"`, `"a b"`, `"` + strings.Repeat("a", 65) + `"`} {
		v, err := parseVerdict(`{"index":0,"url":"u","tier":"warning","warningBy":` + bad + `,"auth":{"kind":"none"}}`)
		if err != nil || v.WarningBy != "" {
			t.Errorf("warning with %s: %+v %v", bad, v, err)
		}
	}
	// On another tier SPEC's schema refuses the property, whatever it holds.
	for _, tier := range []string{`"third-party"`, `"first-party","relativeTo":{"domain":"x.example"}`, `"unconfirmed","unconfirmedBy":"not-read"`} {
		for _, val := range []string{`"issuer"`, `""`, `null`, `"<b>x</b>"`} {
			_, err := parseVerdict(`{"index":0,"url":"u","tier":` + tier + `,"warningBy":` + val + `,"auth":{"kind":"none"}}`)
			if !errors.Is(err, ErrMalformed) {
				t.Errorf("warningBy %s on %s: %v", val, tier, err)
			}
		}
	}
}

func TestVerdictURLUnchanged(t *testing.T) {
	v, err := parseVerdict(`{"index":0,"url":"https://x.example/mcp","urlUnchanged":true,"tier":"third-party","auth":{"kind":"none"}}`)
	if err != nil || !v.URLUnchanged {
		t.Fatalf("true: %+v %v", v, err)
	}
	if v, err := parseVerdict(`{"index":0,"url":"https://x.example/mcp","tier":"third-party","auth":{"kind":"none"}}`); err != nil || v.URLUnchanged {
		t.Fatalf("absent: %+v %v", v, err)
	}
	// The schema's urlUnchanged is the constant true: anything else is malformed.
	for _, val := range []string{`false`, `null`, `"true"`, `1`} {
		if _, err := parseVerdict(`{"index":0,"url":"https://x.example/mcp","urlUnchanged":` + val + `,"tier":"third-party","auth":{"kind":"none"}}`); !errors.Is(err, ErrMalformed) {
			t.Errorf("urlUnchanged %s: %v", val, err)
		}
	}
}

// TestVerdictRedactedURL: a URL not in mcporigin's published form ($defs/redactedUrl) makes the
// remote malformed, and the error never repeats it.
func TestVerdictRedactedURL(t *testing.T) {
	for _, ok := range []string{
		"https://mcp.example/mcp",
		"https://mcp.example/mcp?token=…",
		"https://mcp.example/mcp?token=…&x=…",
		"https://mcp.example/mcp?…",
		"https://mcp.example/api/apps/…/functions/mcp",
		"https://mcp.example:8443/v2/mcp/",
		"…",
	} {
		if _, err := parseVerdict(`{"index":0,"url":` + jsonString(t, ok) + `,"tier":"third-party","auth":{"kind":"none"}}`); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"https://mcp.example/mcp?token=plaintext-secret",
		"https://mcp.example/mcp?token=…&x=plaintext-secret",
		"https://user:plaintext-secret@mcp.example/mcp",
		"https://mcp.example/mcp#plaintext-secret",
		`https://mcp.example\plaintext-secret`,
		"https://mcp.example/mcp?plaintext-secret",
	} {
		_, err := parseVerdict(`{"index":0,"url":` + jsonString(t, bad) + `,"tier":"third-party","auth":{"kind":"none"}}`)
		if !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", bad, err)
		} else if strings.Contains(err.Error(), "plaintext-secret") {
			t.Errorf("%s: the error repeats the URL: %v", bad, err)
		}
	}
}

// TestShortlistUnredactedURLNeverReachesTheList: one remote with a URL not in published form
// makes the whole shortlist malformed, so nothing of it can be stored.
func TestShortlistUnredactedURLNeverReachesTheList(t *testing.T) {
	body := mutateJSON(t, readTestdata(t, "mcporigin/shortlist.json"), func(m map[string]any) {
		srv := m["servers"].([]any)[1].(map[string]any)
		srv["remotes"].([]any)[0].(map[string]any)["url"] = "https://mcp.example/mcp?token=plaintext-secret"
	})
	fs := newFakeServer(t)
	fs.json("/v0/shortlist.json", body)
	s, err := testOrigin(t, fs).Shortlist(context.Background())
	if !errors.Is(err, ErrMalformed) || s.Servers != nil {
		t.Fatalf("shortlist with an unredacted URL: %d servers, %v", len(s.Servers), err)
	}
	if strings.Contains(err.Error(), "plaintext-secret") {
		t.Fatalf("the error repeats the URL: %v", err)
	}
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestFeaturedUnrepresentableTimes: a time storage cannot keep is refused before the list is
// kept (it would read back as another time, and fail its digest), and never panics.
func TestFeaturedUnrepresentableTimes(t *testing.T) {
	good := readTestdata(t, "mcporigin/shortlist.json")
	for name, mutate := range map[string]func(m map[string]any){
		"readAt at the epoch": func(m map[string]any) {
			remote(m)["readAt"] = "1970-01-01T00:00:00Z"
		},
		"readAt before the epoch": func(m map[string]any) {
			remote(m)["readAt"] = "1969-12-31T23:59:59Z"
		},
		"readAt past year 9999 in UTC": func(m map[string]any) {
			remote(m)["readAt"] = "9999-12-31T23:59:59-01:00"
		},
		"generatedAt past year 9999 in UTC": func(m map[string]any) {
			m["info"].(map[string]any)["generatedAt"] = "9999-12-31T23:30:00-01:00"
		},
	} {
		t.Run(name, func(t *testing.T) {
			fs := newFakeServer(t)
			fs.json("/v0/shortlist.json", mutateJSON(t, good, mutate))
			if s, err := testOrigin(t, fs).Shortlist(context.Background()); !errors.Is(err, ErrMalformed) || s.Servers != nil {
				t.Fatalf("%d servers, %v", len(s.Servers), err)
			}
		})
	}
	// A Shortlist built without the client is refused by FeaturedFrom too.
	epoch, far := time.Unix(0, 0), time.Date(9999, 12, 31, 23, 59, 59, 0, time.FixedZone("W", -3600))
	for _, tc := range []struct{ gen, read time.Time }{{epoch.Add(time.Hour), epoch}, {far, epoch.Add(time.Hour)}, {epoch.Add(time.Hour), far}} {
		read := tc.read
		_, err := FeaturedFrom(Shortlist{Info: OriginInfo{GeneratedAt: tc.gen}, Servers: []ShortlistServer{{Name: "n", Version: "1",
			Remotes: []ShortlistRemote{{Verdict: Verdict{URL: "https://n.example/mcp", Tier: TierFirstParty, ReadAt: &read}}}}}})
		if !errors.Is(err, ErrMalformed) {
			t.Errorf("gen %v read %v: %v", tc.gen, tc.read, err)
		}
	}
	// Digest reports a list JSON cannot encode instead of panicking.
	if _, err := (FeaturedList{GeneratedAt: far.UTC()}).Digest(); err == nil {
		t.Fatal("digest of an unencodable list")
	}
}

// remote is the first listed remote of a decoded shortlist.
func remote(m map[string]any) map[string]any {
	return m["servers"].([]any)[0].(map[string]any)["remotes"].([]any)[0].(map[string]any)
}

func TestFailureKind(t *testing.T) {
	timeout := &net.DNSError{Err: "timeout", Name: "mcporigin.example", IsTimeout: true}
	for err, want := range map[error]string{
		nil: "",
		fmt.Errorf("x: %w", ErrShortlistUnavailable): "unavailable",
		fmt.Errorf("x: %w", ErrShortlistNotNewer):    "not-newer",
		fmt.Errorf("x: %w", ErrShortlistFuture):      "future",
		ErrNotFound:                                  "not-found",
		ErrRedirect:                                  "redirect",
		ErrTooLarge:                                  "too-large",
		fmt.Errorf("%w: source %q", ErrMalformed, "https://x/?token=sk"): "malformed",
		&StatusError{Code: 503}:                         "http-503",
		fmt.Errorf("get: %w", context.DeadlineExceeded): "timeout",
		context.Canceled:                                "canceled",
		timeout:                                         "timeout",
		&net.OpError{Op: "dial", Err: errors.New("refused 203.0.113.5")}: "network",
		errors.New("https://user:secret@x.example/"):                     "error",
	} {
		got := FailureKind(err)
		if got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
		if strings.ContainsAny(got, ":/?@ ") {
			t.Errorf("%v: %q is not a code", err, got)
		}
	}
}
