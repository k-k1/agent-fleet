package mcpcatalog

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestShardKey(t *testing.T) {
	// SPEC, Feed, By name: com.notion/mcp hashes to 5604fe60…
	if got := ShardKey("com.notion/mcp"); got != "56" {
		t.Fatalf("ShardKey = %q", got)
	}
}

func TestByNameRecorded(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/by-name/56.json", readTestdata(t, "mcporigin/by-name_56.json"))
	oc := testOrigin(t, fs)
	info, e, err := oc.ByName(context.Background(), "com.notion/mcp")
	if err != nil {
		t.Fatal(err)
	}
	if info.GeneratedAt.IsZero() || e.Name != "com.notion/mcp" || e.Version != "1.2.0" || e.Status != StatusActive {
		t.Fatalf("info %+v entry %+v", info, e)
	}
	v := e.Verdict(0)
	if v == nil || v.Tier != TierFirstParty || v.RelativeTo == nil || v.RelativeTo.Organisation != "notion" {
		t.Fatalf("verdict = %+v", v)
	}
	// A name hashing to the same shard but absent from it, and one in another shard, whose
	// file the fake server does not have.
	inShard, elsewhere := nameInShard(t, "56", true), nameInShard(t, "56", false)
	if _, _, err := oc.ByName(context.Background(), inShard); !errors.Is(err, ErrNotFound) {
		t.Fatalf("absent name: %v", err)
	}
	if _, _, err := oc.ByName(context.Background(), elsewhere); !errors.Is(err, ErrNotFound) {
		t.Fatalf("absent shard: %v", err)
	}
	if got := fs.requests(); got[len(got)-1] != "/v0/by-name/"+ShardKey(elsewhere)+".json" {
		t.Fatalf("requests %q", got)
	}
}

func nameInShard(t *testing.T, shard string, in bool) string {
	t.Helper()
	for i := 0; i < 100000; i++ {
		n := fmt.Sprintf("com.example/s%d", i)
		if (ShardKey(n) == shard) == in {
			return n
		}
	}
	t.Fatal("no name found")
	return ""
}

func TestByNameIndexMissing(t *testing.T) {
	b := mutateJSON(t, readTestdata(t, "mcporigin/by-name_56.json"), func(m map[string]any) {
		e := m["servers"].(map[string]any)["com.notion/mcp"].(map[string]any)
		r := e["_meta"].(map[string]any)["dev.mcporigin/origin"].(map[string]any)["remotes"].([]any)[0].(map[string]any)
		delete(r, "index")
	})
	fs := newFakeServer(t)
	fs.json("/v0/by-name/56.json", b)
	if _, _, err := testOrigin(t, fs).ByName(context.Background(), "com.notion/mcp"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("err = %v, want ErrMalformed", err)
	}
}

func TestLookupNotFound(t *testing.T) {
	fs := newFakeServer(t)
	if _, _, err := testOrigin(t, fs).Lookup(context.Background(), "com.example/none"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if got := fs.requests(); len(got) != 1 || got[0] != "/v0/lookup?name=com.example%2Fnone" {
		t.Fatalf("requests %q", got)
	}
}

func TestLookupValidation(t *testing.T) {
	good := readTestdata(t, "mcporigin/lookup_com.atlassian_atlassian-mcp-server.json")
	entry := func(m map[string]any) map[string]any {
		return m["servers"].([]any)[0].(map[string]any)
	}
	origin := func(m map[string]any) map[string]any {
		return entry(m)["_meta"].(map[string]any)["dev.mcporigin/origin"].(map[string]any)
	}
	remote := func(m map[string]any, i int) map[string]any {
		return origin(m)["remotes"].([]any)[i].(map[string]any)
	}
	cases := map[string]func(m map[string]any){
		"schemaVersion 4":                func(m map[string]any) { m["info"].(map[string]any)["schemaVersion"] = 4 },
		"source another registry":        func(m map[string]any) { m["info"].(map[string]any)["source"] = "https://registry.example.com" },
		"source missing":                 func(m map[string]any) { delete(m["info"].(map[string]any), "source") },
		"generatedAt missing":            func(m map[string]any) { delete(m["info"].(map[string]any), "generatedAt") },
		"generatedAt not a time":         func(m map[string]any) { m["info"].(map[string]any)["generatedAt"] = "yesterday" },
		"two servers":                    func(m map[string]any) { m["servers"] = append(m["servers"].([]any), entry(m)) },
		"no servers":                     func(m map[string]any) { m["servers"] = []any{} },
		"another name":                   func(m map[string]any) { entry(m)["server"].(map[string]any)["name"] = "com.atlassian/other" },
		"verdict for another version":    func(m map[string]any) { origin(m)["version"] = "1.0.0" },
		"no origin meta":                 func(m map[string]any) { delete(entry(m)["_meta"].(map[string]any), "dev.mcporigin/origin") },
		"unknown tier":                   func(m map[string]any) { remote(m, 0)["tier"] = "trusted" },
		"first-party without relativeTo": func(m map[string]any) { delete(remote(m, 0), "relativeTo") },
		"relativeTo on third-party":      func(m map[string]any) { remote(m, 0)["tier"] = "third-party" },
		"relativeTo both shapes": func(m map[string]any) {
			remote(m, 0)["relativeTo"] = map[string]any{"organisation": "atlassian", "name": "Atlassian", "domain": "atlassian.com"}
		},
		"relativeTo organisation without name": func(m map[string]any) {
			remote(m, 0)["relativeTo"] = map[string]any{"organisation": "atlassian"}
		},
		"unconfirmed without unconfirmedBy": func(m map[string]any) {
			remote(m, 0)["tier"] = "unconfirmed"
			delete(remote(m, 0), "relativeTo")
		},
		"unconfirmedBy on first-party": func(m map[string]any) { remote(m, 0)["unconfirmedBy"] = "not-read" },
		"repeated index":               func(m map[string]any) { remote(m, 1)["index"] = 0 },
		// Index 1 without its index would decode as 0 and take remote 0's place.
		"index missing": func(m map[string]any) {
			origin(m)["remotes"] = []any{remote(m, 1)}
			delete(remote(m, 0), "index")
		},
		"index null":     func(m map[string]any) { remote(m, 0)["index"] = nil },
		"url missing":    func(m map[string]any) { delete(remote(m, 0), "url") },
		"url empty":      func(m map[string]any) { remote(m, 0)["url"] = "" },
		"negative index": func(m map[string]any) { remote(m, 1)["index"] = -1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			fs := newFakeServer(t)
			fs.json("/v0/lookup?name=com.atlassian%2Fatlassian-mcp-server", mutateJSON(t, good, mutate))
			_, _, err := testOrigin(t, fs).Lookup(context.Background(), "com.atlassian/atlassian-mcp-server")
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("err = %v, want ErrMalformed", err)
			}
		})
	}
	t.Run("recorded", func(t *testing.T) {
		fs := newFakeServer(t)
		fs.json("/v0/lookup?name=com.atlassian%2Fatlassian-mcp-server", good)
		info, e, err := testOrigin(t, fs).Lookup(context.Background(), "com.atlassian/atlassian-mcp-server")
		if err != nil {
			t.Fatal(err)
		}
		if info.SchemaVersion != 3 || len(e.Verdicts) != 2 || e.Verdicts[1].ReadAt == nil {
			t.Fatalf("info %+v entry %+v", info, e)
		}
		// The published issuer stays redacted.
		if e.Verdicts[0].Auth.Issuer != "https://auth.atlassian.com/…" {
			t.Fatalf("issuer %q", e.Verdicts[0].Auth.Issuer)
		}
	})
}

func TestJoin(t *testing.T) {
	e := &OriginEntry{Name: "x.example/s", Version: "2.0.0", Verdicts: []Verdict{
		{Index: 1, Tier: TierThirdParty},
		{Index: 3, Tier: TierWarning},
	}}
	s := RegistryServer{Name: "x.example/s", Version: "2.0.0", Official: true,
		Remotes: []RegistryRemote{{Index: 1}, {Index: 3}}}
	if v := Join(s, s.Remotes[0], e); v == nil || v.Tier != TierThirdParty {
		t.Errorf("index 1: %+v", v)
	}
	if v := Join(s, s.Remotes[1], e); v == nil || v.Tier != TierWarning {
		t.Errorf("index 3: %+v", v)
	}
	if v := Join(s, RegistryRemote{Index: 0}, e); v != nil {
		t.Errorf("index 0 has no verdict: %+v", v)
	}
	older := s
	older.Version = "1.9.0"
	if v := Join(older, s.Remotes[0], e); v != nil {
		t.Errorf("another version joined: %+v", v)
	}
	other := s
	other.Name = "x.example/t"
	if v := Join(other, s.Remotes[0], e); v != nil {
		t.Errorf("another name joined: %+v", v)
	}
	tenant := s
	tenant.Official = false
	if v := Join(tenant, s.Remotes[0], e); v != nil {
		t.Errorf("a server from another registry joined: %+v", v)
	}
	if v := Join(s, s.Remotes[0], nil); v != nil {
		t.Errorf("nil entry joined: %+v", v)
	}
}

// A verdict joins only the remote on its own scheme and host: the redacted path never decides,
// and a verdict for another host is not lent to the URL the Registry answers now.
func TestJoinComparesTheRemotesOrigin(t *testing.T) {
	e := &OriginEntry{Name: "x.example/s", Version: "2.0.0", Verdicts: []Verdict{
		{Index: 0, URL: "https://MCP.X.example./…/mcp", Tier: TierFirstParty}}}
	for url, joins := range map[string]bool{
		"https://mcp.x.example/v1/mcp":       true,
		"https://mcp.x.example:443/any/mcp":  true,
		"https://mcp.other.example/v1/mcp":   false,
		"http://mcp.x.example/v1/mcp":        false,
		"https://mcp.x.example.evil.example": false,
		"https://mcp.x.example:8443/v1/mcp":  false,
		"https://mcp.x.example/v1/other":     false,
		"https://mcp.x.example/v1/mcp/":      false,
		"https://mcp.x.example/v1/mcp?a=1":   false,
	} {
		s := RegistryServer{Name: "x.example/s", Version: "2.0.0", Official: true, Remotes: []RegistryRemote{{Index: 0, URL: url}}}
		if v := Join(s, s.Remotes[0], e); (v != nil) != joins {
			t.Errorf("%s: joined %v, want %v", url, v != nil, joins)
		}
		if d := VerdictURLDiffers(s, s.Remotes[0], e); d == joins {
			t.Errorf("%s: differs %v", url, d)
		}
	}
	s := RegistryServer{Name: "x.example/s", Version: "2.0.0", Official: true, Remotes: []RegistryRemote{{Index: 1, URL: "https://a.example"}}}
	if VerdictURLDiffers(s, s.Remotes[0], e) {
		t.Error("a remote without a verdict differs from nothing")
	}
}

// The published URL's redacted parts match anything in their place and nothing else is left out:
// an account in the path tells two remotes on one host apart, a port is part of the origin, and
// the query is compared by its keys.
func TestSameRemote(t *testing.T) {
	for _, c := range []struct {
		published, registry string
		same                bool
	}{
		{"https://h.example/u/alice/mcp", "https://h.example/u/alice/mcp", true},
		{"https://h.example/u/alice/mcp", "https://h.example/u/bob/mcp", false},
		{"https://h.example/@alice/mcp", "https://h.example/@Alice/mcp", false},
		{"https://h.example/api/apps/…/functions/mcp", "https://h.example/api/apps/0f3a9c2e7b1d4e6f8a0b/functions/mcp", true},
		{"https://h.example/api/apps/…/functions/mcp", "https://h.example/api/apps/x/y/functions/mcp", false},
		{"https://h.example/mcp%2Fv1", "https://h.example/mcp%2fv1", false},
		{"https://h.example:443/mcp", "https://H.Example./mcp", true},
		{"http://h.example:80/mcp", "http://h.example/mcp", true},
		{"https://h.example:8443/mcp", "https://h.example/mcp", false},
		{"https://h.example/mcp?token=…&x=…", "https://h.example/mcp?token=s3cr3t&x=1", true},
		{"https://h.example/mcp?token=…", "https://h.example/mcp?key=s3cr3t", false},
		{"https://h.example/mcp?…", "https://h.example/mcp?sk_" + "live_0123456789abcdefgh", true}, // built: no credential-shaped literal
		{"https://h.example/mcp?token=…", "https://h.example/mcp", false},
		{"…", "https://h.example/mcp", false},
		{"https://h.example", "https://h.example/", true},
	} {
		if got := sameRemote(c.published, c.registry); got != c.same {
			t.Errorf("sameRemote(%q, %q) = %v", c.published, c.registry, got)
		}
	}
}

// redactPairs are Registry URLs and what mcporigin publishes for them, produced by its
// internal/feed RedactURL (mcporigin 7107bdd). Each published URL names its own raw URL.
var redactPairs = []struct{ raw, published string }{
	{"https://h.example/mcp", "https://h.example/mcp"},
	{"https://h.example/a%2Fb/mcp", "https://h.example/a%2Fb/mcp"},
	{"https://h.example/a/b/mcp", "https://h.example/a/b/mcp"},
	{"https://h.example/%E2%80%A6/mcp", "https://h.example/%E2%80%A6/mcp"},
	{"https://h.example/api/apps/0f3a9c2e7b1d4e6f8a0b/functions/mcp", "https://h.example/api/apps/…/functions/mcp"},
	{"https://h.example/u/alice/mcp", "https://h.example/u/alice/mcp"},
	{"https://h.example/mcp?a=1&&b=2", "https://h.example/mcp?a=…&b=…"},
	{"https://h.example/mcp?a=1&", "https://h.example/mcp?a=…"},
	{"https://h.example/mcp?&a=1", "https://h.example/mcp?a=…"},
	{"https://h.example/mcp?", "https://h.example/mcp"},
	{"https://h.example/mcp?token=s3cr3t&x=1", "https://h.example/mcp?token=…&x=…"},
	{"https://u:p@h.example:8443/mcp#frag", "https://h.example:8443/mcp"},
	{"https://h.example/mcp?flag", "https://h.example/mcp?…"},
	{"https://H.Example/MCP", "https://H.Example/MCP"},
}

// Each published URL names the raw URL it was made from, and no other raw URL of the set that
// differs in a part mcporigin keeps: an escape kept as written ("a%2Fb" is not "a/b", "%E2%80%A6"
// is not the marker), the account path, the port.
func TestSameRemoteMatchesMcporiginsRedaction(t *testing.T) {
	for _, p := range redactPairs {
		if !sameRemote(p.published, p.raw) {
			t.Errorf("%q does not name %q, the URL it was published from", p.published, p.raw)
		}
	}
	for _, c := range []struct{ published, raw string }{
		{"https://h.example/a%2Fb/mcp", "https://h.example/a/b/mcp"},
		{"https://h.example/a/b/mcp", "https://h.example/a%2Fb/mcp"},
		{"https://h.example/%E2%80%A6/mcp", "https://h.example/x/mcp"},
		{"https://h.example/u/alice/mcp", "https://h.example/u/bob/mcp"},
		{"https://h.example:8443/mcp", "https://h.example/mcp"},
		{"https://h.example/mcp?a=…&b=…", "https://h.example/mcp?a=1"},
		{"https://h.example/mcp?token=…&x=…", "https://h.example/mcp?token=s&y=1"},
	} {
		if sameRemote(c.published, c.raw) {
			t.Errorf("%q names %q", c.published, c.raw)
		}
	}
}

// An IP literal is compared as an address, a DNS name in its IDNA ASCII form.
func TestSameOriginAndIssuerHostOfIPLiterals(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"https://[2001:db8::1]:8443/mcp", "https://[2001:DB8:0::1]:8443/v2/mcp", true},
		{"https://[2001:db8::1]/mcp", "https://[2001:db8::1]:443/mcp", true},
		{"https://[2001:db8::1]:8443/mcp", "https://[2001:db8::2]:8443/mcp", false},
		{"https://[2001:db8::1]:8443/mcp", "https://[2001:db8::1]:9443/mcp", false},
		{"https://[::ffff:192.0.2.1]/mcp", "https://192.0.2.1/mcp", true},
		{"https://192.0.2.1/mcp", "https://192.0.2.2/mcp", false},
	} {
		if got := SameOrigin(c.a, c.b); got != c.same {
			t.Errorf("SameOrigin(%q, %q) = %v", c.a, c.b, got)
		}
	}
	if got := CompareIssuerHost("https://[2001:db8::1]/…", "https://[2001:DB8::1]/oauth"); got != IssuerSameHost {
		t.Errorf("same IPv6 issuer: %s", got)
	}
	if got := CompareIssuerHost("https://[2001:db8::1]/…", "https://[2001:db8::2]/oauth"); got != IssuerDifferentHost {
		t.Errorf("another IPv6 issuer: %s", got)
	}
	if h, ok := IssuerHost("https://[2001:DB8::1]:8443/x"); !ok || h != "2001:db8::1" {
		t.Errorf("IssuerHost = %q %v", h, ok)
	}
}
