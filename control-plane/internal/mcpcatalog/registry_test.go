package mcpcatalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestRegistryVersionRecorded(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/servers/com.notion%2Fmcp/versions/1.2.0", readTestdata(t, "registry/reg_notion_1.2.0.json"))
	s, err := testRegistry(t, fs).Version(context.Background(), "com.notion/mcp", "1.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "com.notion/mcp" || s.Version != "1.2.0" || s.Status != StatusActive || !s.IsLatest || !s.Official {
		t.Fatalf("server = %+v", s)
	}
	// The recorded entry lists streamable-http at 0 and sse at 1: only the first is kept.
	if len(s.Remotes) != 1 || s.Remotes[0].Index != 0 || s.Remotes[0].URL != "https://mcp.notion.com/mcp" {
		t.Fatalf("remotes = %+v", s.Remotes)
	}
}

func TestRegistryRemoteIndexesKeepGaps(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/servers/x.example%2Fs/versions/latest", []byte(`{
		"server": {"name": "x.example/s", "version": "2.0.0", "remotes": [
			{"type": "sse", "url": "https://x.example/sse"},
			{"type": "streamable-http", "url": "https://x.example/a", "headers": [{"name": "X-Key", "isSecret": true}]},
			{"type": "sse", "url": "https://x.example/sse2"},
			{"type": "streamable-http", "url": "https://x.example/{tenant}/b", "variables": {"tenant": {"isRequired": true}}}
		]},
		"_meta": {"io.modelcontextprotocol.registry/official": {"status": "active", "isLatest": true}}
	}`))
	s, err := testRegistry(t, fs).Latest(context.Background(), "x.example/s")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Remotes) != 2 || s.Remotes[0].Index != 1 || s.Remotes[1].Index != 3 {
		t.Fatalf("remotes = %+v", s.Remotes)
	}
	if len(s.Remotes[0].Headers) == 0 || len(s.Remotes[1].Variables) == 0 {
		t.Fatalf("headers and variables were not carried: %+v", s.Remotes)
	}
}

func TestRegistryStatus(t *testing.T) {
	cases := []struct {
		meta string
		want RegistryStatus
	}{
		{`{"io.modelcontextprotocol.registry/official": {"status": "active"}}`, StatusActive},
		{`{"io.modelcontextprotocol.registry/official": {"status": "deprecated"}}`, StatusDeprecated},
		{`{"io.modelcontextprotocol.registry/official": {"status": "deleted", "statusMessage": "malware"}}`, StatusDeleted},
		{`{"io.modelcontextprotocol.registry/official": {"status": "suspended"}}`, StatusUnknown},
		{`{"io.modelcontextprotocol.registry/official": {}}`, StatusUnknown},
		{`{}`, StatusUnknown},
		{`{"io.modelcontextprotocol.registry/official": "garbage"}`, StatusUnknown},
		// The publisher's own metadata is never read, whatever it claims.
		{`{"io.modelcontextprotocol.registry/official": {"status": "deleted"},
		   "io.modelcontextprotocol.registry/publisher-provided": {"status": "active", "verifiedPublisher": true}}`, StatusDeleted},
		{`{"io.modelcontextprotocol.registry/publisher-provided": {"status": "active", "verifiedPublisher": true}}`, StatusUnknown},
	}
	for i, c := range cases {
		fs := newFakeServer(t)
		fs.json("/v0/servers/x.example%2Fs/versions/1.0.0", []byte(fmt.Sprintf(
			`{"server": {"name": "x.example/s", "version": "1.0.0", "remotes": []}, "_meta": %s}`, c.meta)))
		s, err := testRegistry(t, fs).Version(context.Background(), "x.example/s", "1.0.0")
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if s.Status != c.want {
			t.Errorf("case %d: status %q, want %q", i, s.Status, c.want)
		}
	}
}

func TestRegistryAnswerMustMatchRequest(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/servers/com.notion%2Fmcp/versions/1.1.0", readTestdata(t, "registry/reg_notion_1.2.0.json"))
	fs.json("/v0/servers/com.other%2Fmcp/versions/latest", readTestdata(t, "registry/reg_notion_1.2.0.json"))
	rc := testRegistry(t, fs)
	if _, err := rc.Version(context.Background(), "com.notion/mcp", "1.1.0"); !errors.Is(err, ErrMalformed) {
		t.Errorf("another version answered: %v", err)
	}
	if _, err := rc.Latest(context.Background(), "com.other/mcp"); !errors.Is(err, ErrMalformed) {
		t.Errorf("another name answered: %v", err)
	}
	fs.handle("/v0/servers/com.gone%2Fmcp/versions/1.0.0", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(readTestdata(t, "registry/not_found.json"))
	})
	if _, err := rc.Version(context.Background(), "com.gone/mcp", "1.0.0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing version: %v", err)
	}
}

func TestRegistrySearchRecorded(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/servers?limit=100&search=notion&version=latest", readTestdata(t, "registry/search_notion.json"))
	res, err := testRegistry(t, fs).Search(context.Background(), "notion")
	if err != nil {
		t.Fatal(err)
	}
	if res.Truncated {
		t.Error("truncated without a next cursor")
	}
	names := map[string]bool{}
	for _, s := range res.Servers {
		names[s.Name] = true
		if len(s.Remotes) == 0 {
			t.Errorf("%s has no streamable-http remote but was kept", s.Name)
		}
	}
	for _, n := range []string{"com.notion/mcp", "com.insightfulpipe/notion", "io.github.pipeworx-io/notion_connect"} {
		if !names[n] {
			t.Errorf("%s missing from %v", n, names)
		}
	}
	// Package-only entries of the recording (no remotes) are left out.
	if names["com.foreverworks/notion"] {
		t.Error("a server without remotes was kept")
	}
}

func searchPage(name, next string) []byte {
	meta := `{"count": 1}`
	if next != "" {
		meta = fmt.Sprintf(`{"count": 1, "nextCursor": %q}`, next)
	}
	return []byte(fmt.Sprintf(`{"servers": [{"server": {"name": %q, "version": "1.0.0", "remotes": [{"type": "streamable-http", "url": "https://h.example/mcp"}]}, "_meta": {}}], "metadata": %s}`, name, meta))
}

func TestRegistrySearchPaging(t *testing.T) {
	fs := newFakeServer(t)
	base := "/v0/servers?limit=100&search=x&version=latest"
	// The cursor looks like a URL: it is sent back as a query value, never fetched.
	fs.json(base, searchPage("a.example/one", "https://evil.example/steal"))
	fs.json("/v0/servers?cursor=https%3A%2F%2Fevil.example%2Fsteal&limit=100&search=x&version=latest", searchPage("a.example/two", "c3"))
	fs.json("/v0/servers?cursor=c3&limit=100&search=x&version=latest", searchPage("a.example/three", "c4"))
	fs.json("/v0/servers?cursor=c4&limit=100&search=x&version=latest", searchPage("a.example/four", ""))

	rc := testRegistry(t, fs)
	rc.MaxPages = 3
	res, err := rc.Search(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Servers) != 3 {
		t.Fatalf("bounded search = %d servers, truncated %v (requests %q)", len(res.Servers), res.Truncated, fs.requests())
	}
	if n := len(fs.requests()); n != 3 {
		t.Fatalf("%d requests, want 3", n)
	}

	rc.MaxPages = 10
	res, err = rc.Search(context.Background(), "x")
	if err != nil || res.Truncated || len(res.Servers) != 4 {
		t.Fatalf("full search = %d servers, truncated %v, %v", len(res.Servers), res.Truncated, err)
	}
}

func TestRegistrySearchRepeatedCursor(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/servers?limit=100&search=x&version=latest", searchPage("a.example/one", "same"))
	fs.json("/v0/servers?cursor=same&limit=100&search=x&version=latest", searchPage("a.example/two", "same"))
	rc := testRegistry(t, fs)
	rc.MaxPages = 10
	if _, err := rc.Search(context.Background(), "x"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("repeated cursor: %v", err)
	}
}

func TestRegistryOfficialFlag(t *testing.T) {
	for base, want := range map[string]bool{
		"": true,
		"https://registry.modelcontextprotocol.io":        true,
		"https://registry.modelcontextprotocol.io/":       true,
		"https://registry.example.com":                    false,
		"https://registry.modelcontextprotocol.io/mirror": false,
	} {
		rc, err := NewRegistryClient(base)
		if err != nil {
			t.Fatalf("%q: %v", base, err)
		}
		if rc.official != want {
			t.Errorf("%q: official %v, want %v", base, rc.official, want)
		}
	}
}
