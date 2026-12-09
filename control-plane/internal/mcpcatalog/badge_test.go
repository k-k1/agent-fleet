package mcpcatalog

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The measured rows of ADR 0150's Context, on responses recorded from the Registry and from
// mcporigin's lookup on 2026-12-09, through both clients and the join.
func TestMeasuredRows(t *testing.T) {
	rows := []struct {
		name string
		want Badge
		org  string
	}{
		{"com.notion/mcp", BadgeOfficial, "notion"},
		{"app.linear/linear", BadgeOfficial, "linear"},
		{"com.atlassian/atlassian-mcp-server", BadgeOfficial, "atlassian"},
		{"com.figma.mcp/mcp", BadgeOfficial, "figma"},
		{"com.stripe/mcp", BadgeOfficial, "stripe"},
		{"com.vercel/vercel-mcp", BadgeOfficial, "vercel"},
		// GitHub only through its organisation: the namespace is an account, the host
		// githubcopilot.com.
		{"io.github.github/github-mcp-server", BadgeOfficial, "github"},
		{"com.insightfulpipe/notion", BadgeThirdParty, ""},
		{"io.github.pipeworx-io/notion_connect", BadgeThirdParty, ""},
	}
	fs := newFakeServer(t)
	for _, r := range rows {
		file := strings.ReplaceAll(r.name, "/", "_") + ".json"
		fs.json("/v0/servers/"+escapedName(r.name)+"/versions/latest", readTestdata(t, "registry/reg_"+file))
		fs.json("/v0/lookup?name="+escapedName(r.name), readTestdata(t, "mcporigin/lookup_"+file))
	}
	rc, oc := testRegistry(t, fs), testOrigin(t, fs)
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			s, err := rc.Latest(context.Background(), r.name)
			if err != nil {
				t.Fatal(err)
			}
			_, e, err := oc.Lookup(context.Background(), r.name)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Remotes) == 0 {
				t.Fatal("no streamable-http remote")
			}
			for _, rem := range s.Remotes {
				v := Join(s, rem, &e)
				b := BadgeFor(v)
				if b.Badge != r.want || b.Organisation != r.org {
					t.Errorf("remote %d: %+v, want %s %q", rem.Index, b, r.want, r.org)
				}
				ba, err := BadgeAtAdd(s.Status, true, v)
				if err != nil || ba != b {
					t.Errorf("remote %d at add: %+v, %v", rem.Index, ba, err)
				}
			}

			// mcporigin judged this version; one version earlier gets no verdict.
			older := s
			older.Version = "0.0.0-older"
			if b := BadgeFor(Join(older, s.Remotes[0], &e)); b.Badge != BadgeNotJudged {
				t.Errorf("older version: %+v", b)
			}
		})
	}
}

func TestBadgeFor(t *testing.T) {
	cases := []struct {
		name string
		v    *Verdict
		want BadgeInfo
	}{
		{"no verdict", nil, BadgeInfo{Badge: BadgeNotJudged}},
		{"warning", &Verdict{Tier: TierWarning}, BadgeInfo{Badge: BadgeWarning}},
		{"third-party", &Verdict{Tier: TierThirdParty}, BadgeInfo{Badge: BadgeThirdParty}},
		{"first-party organisation",
			&Verdict{Tier: TierFirstParty, RelativeTo: &RelativeTo{Organisation: "notion", Name: "Notion"}},
			BadgeInfo{Badge: BadgeOfficial, Organisation: "notion", OrganisationName: "Notion"}},
		{"first-party domain",
			&Verdict{Tier: TierFirstParty, RelativeTo: &RelativeTo{Domain: "notion-helper.example", RegistrableDomain: "notion-helper.example"}},
			BadgeInfo{Badge: BadgePublisherOwnDomain, Domain: "notion-helper.example"}},
		{"first-party without relativeTo", &Verdict{Tier: TierFirstParty}, BadgeInfo{Badge: BadgeNotJudged}},
		{"unconfirmed", &Verdict{Tier: TierUnconfirmed, UnconfirmedBy: "github-namespace"},
			BadgeInfo{Badge: BadgeOperatorNotConfirmed, UnconfirmedBy: "github-namespace"}},
		{"unknown tier", &Verdict{Tier: "trusted"}, BadgeInfo{Badge: BadgeNotJudged}},
	}
	for _, c := range cases {
		if got := BadgeFor(c.v); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestBadgeAtAdd(t *testing.T) {
	official := &Verdict{Tier: TierFirstParty, RelativeTo: &RelativeTo{Organisation: "notion", Name: "Notion"}}
	own := &Verdict{Tier: TierFirstParty, RelativeTo: &RelativeTo{Domain: "h.example"}}
	third := &Verdict{Tier: TierThirdParty}
	warn := &Verdict{Tier: TierWarning}
	unconf := &Verdict{Tier: TierUnconfirmed, UnconfirmedBy: "status-not-active"}
	cases := []struct {
		name    string
		status  RegistryStatus
		found   bool
		v       *Verdict
		want    Badge
		refused bool
	}{
		{"active official", StatusActive, true, official, BadgeOfficial, false},
		{"active own domain", StatusActive, true, own, BadgePublisherOwnDomain, false},
		{"active no verdict", StatusActive, true, nil, BadgeNotJudged, false},
		{"missing version", "", false, official, "", true},
		{"missing version, no verdict", "", false, nil, "", true},
		{"deleted, official verdict", StatusDeleted, true, official, "", true},
		{"deleted, warning verdict", StatusDeleted, true, warn, "", true},
		{"deprecated official contradicts", StatusDeprecated, true, official, BadgeNotJudged, false},
		{"deprecated own domain contradicts", StatusDeprecated, true, own, BadgeNotJudged, false},
		{"unknown status official contradicts", StatusUnknown, true, official, BadgeNotJudged, false},
		{"deprecated third-party stands", StatusDeprecated, true, third, BadgeThirdParty, false},
		{"deprecated warning stands", StatusDeprecated, true, warn, BadgeWarning, false},
		{"deprecated unconfirmed stands", StatusDeprecated, true, unconf, BadgeOperatorNotConfirmed, false},
	}
	for _, c := range cases {
		b, err := BadgeAtAdd(c.status, c.found, c.v)
		if c.refused {
			if !errors.Is(err, ErrAddRefused) {
				t.Errorf("%s: %+v, %v, want refused", c.name, b, err)
			}
			continue
		}
		if err != nil || b.Badge != c.want {
			t.Errorf("%s: %+v, %v, want %s", c.name, b, err, c.want)
		}
	}
}

// BadgeShown lists a deleted version with the badge its verdict gives, where the add refuses
// it, and applies the same contradiction rule to a version that is not active.
func TestBadgeShown(t *testing.T) {
	official := &Verdict{Tier: TierFirstParty, RelativeTo: &RelativeTo{Organisation: "notion", Name: "Notion"}}
	cases := []struct {
		status RegistryStatus
		v      *Verdict
		want   Badge
	}{
		{StatusActive, official, BadgeOfficial},
		{StatusDeleted, &Verdict{Tier: TierWarning}, BadgeWarning},
		{StatusDeleted, official, BadgeNotJudged},
		{StatusDeprecated, official, BadgeNotJudged},
		{StatusUnknown, &Verdict{Tier: TierFirstParty, RelativeTo: &RelativeTo{Domain: "h.example"}}, BadgeNotJudged},
		{StatusActive, nil, BadgeNotJudged},
	}
	for _, c := range cases {
		if got := BadgeShown(c.status, c.v).Badge; got != c.want {
			t.Errorf("BadgeShown(%s, %+v) = %s, want %s", c.status, c.v, got, c.want)
		}
	}
	if got := BadgeShown(StatusActive, official); got.OrganisationName != "Notion" {
		t.Errorf("Official must name the organisation: %+v", got)
	}
}

func TestServerPageURL(t *testing.T) {
	if got := ServerPageURL("com.notion/mcp"); got != "https://mcporigin.dev/server/?name=com.notion%2Fmcp" {
		t.Errorf("ServerPageURL = %q", got)
	}
	if got := ServerPageURL("a&b=c#d"); got != "https://mcporigin.dev/server/?name=a%26b%3Dc%23d" {
		t.Errorf("a name must stay one query value: %q", got)
	}
}

func TestIssuerHost(t *testing.T) {
	if h, ok := IssuerHost("https://Auth.Example.COM.:8443/tenant/…"); !ok || h != "auth.example.com" {
		t.Errorf("IssuerHost = %q %v", h, ok)
	}
	if _, ok := IssuerHost(""); ok {
		t.Error("an empty issuer has no host")
	}
}

func TestCompareIssuerHost(t *testing.T) {
	cases := []struct {
		observed, probed string
		want             IssuerComparison
	}{
		// The published issuer is redacted; the probe has the real path. Hosts match.
		{"https://auth.atlassian.com/…", "https://auth.atlassian.com/0123456789abcdef0123456789abcdef", IssuerSameHost},
		{"https://mcp.notion.com", "https://MCP.Notion.com/", IssuerSameHost},
		{"https://mcp.notion.com", "https://mcp.notion.com.:443/x", IssuerSameHost},
		{"https://bücher.example", "https://xn--bcher-kva.example/oauth", IssuerSameHost},
		{"https://github.com/login/oauth", "https://github.com/login/oauth", IssuerSameHost},
		{"https://github.com/login/oauth", "https://github.example.com/login/oauth", IssuerDifferentHost},
		{"https://notion.insightfulmcp.com/", "https://evil.example/", IssuerDifferentHost},
		{"https://auth.atlassian.com/…", "https://atlassian.com/", IssuerDifferentHost},
		// Nothing to compare with: never a mismatch.
		{"", "https://mcp.notion.com", IssuerNotCompared},
		{"https://mcp.notion.com", "", IssuerNotCompared},
		{"…", "https://mcp.notion.com", IssuerNotCompared},
		{"not a url", "https://mcp.notion.com", IssuerNotCompared},
	}
	for _, c := range cases {
		if got := CompareIssuerHost(c.observed, c.probed); got != c.want {
			t.Errorf("CompareIssuerHost(%q, %q) = %s, want %s", c.observed, c.probed, got, c.want)
		}
	}
}
