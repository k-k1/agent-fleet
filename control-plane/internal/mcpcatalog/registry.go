package mcpcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultRegistryURL is the official MCP Registry, the only source mcporigin judges.
const DefaultRegistryURL = "https://registry.modelcontextprotocol.io"

const (
	// metaOfficial is the one registry-set metadata key. Everything under
	// "io.modelcontextprotocol.registry/publisher-provided" is the publisher's own text
	// (verifiedPublisher and the like) and is never decoded (ADR 0150, Rejected).
	metaOfficial = "io.modelcontextprotocol.registry/official"
	// typeStreamableHTTP is the only remote type af's registry supports (ADR 0031).
	typeStreamableHTTP = "streamable-http"

	defaultPageLimit = 100
	defaultMaxPages  = 3
)

// RegistryStatus is the Registry's status for one version.
type RegistryStatus string

const (
	StatusActive     RegistryStatus = "active"
	StatusDeprecated RegistryStatus = "deprecated"
	StatusDeleted    RegistryStatus = "deleted"
	// StatusUnknown is a status the Registry did not use before, or none at all. It is
	// treated like deprecated: never Official or Publisher's own domain.
	StatusUnknown RegistryStatus = "unknown"
)

func parseStatus(s string) RegistryStatus {
	switch RegistryStatus(s) {
	case StatusActive, StatusDeprecated, StatusDeleted:
		return RegistryStatus(s)
	}
	return StatusUnknown
}

// RegistryServer is one server version as the Registry gives it, reduced to what the catalog
// uses.
type RegistryServer struct {
	Name        string
	Version     string
	Title       string
	Description string
	WebsiteURL  string
	// Remotes holds the streamable-http remotes only, each with its position in the
	// Registry's server.remotes[]. Other types are dropped and keep their places, so
	// indexes can skip.
	Remotes []RegistryRemote

	Status          RegistryStatus
	RawStatus       string // as the Registry wrote it, for display; empty when absent
	StatusMessage   string
	StatusChangedAt time.Time
	IsLatest        bool

	// Official is true when the server was read from the official Registry. mcporigin's
	// verdicts are joined to such servers only (ADR 0150 decision 7).
	Official bool
}

// RegistryRemote is one streamable-http remote.
type RegistryRemote struct {
	Index int
	URL   string
	// Headers and Variables are carried verbatim for the add flow, which fills in a
	// definition from them; they are not interpreted here.
	Headers   json.RawMessage
	Variables json.RawMessage
}

// RegistryClient reads one registry that speaks the Registry's API.
type RegistryClient struct {
	f        *fetcher
	official bool
	// PageLimit is the limit sent with each search page; MaxPages bounds how many pages
	// one Search reads.
	PageLimit int
	MaxPages  int
}

// NewRegistryClient returns a client for base (DefaultRegistryURL when empty) on the
// public-only HTTP client.
func NewRegistryClient(base string) (*RegistryClient, error) {
	if base == "" {
		base = DefaultRegistryURL
	}
	f, err := newFetcher(base)
	if err != nil {
		return nil, err
	}
	return &RegistryClient{
		f:         f,
		official:  f.base.String() == DefaultRegistryURL,
		PageLimit: defaultPageLimit,
		MaxPages:  defaultMaxPages,
	}, nil
}

// Base is the registry's base URL, as the add records it in a definition's reference.
func (c *RegistryClient) Base() string { return c.f.base.String() }

// wire shapes

type registryEntry struct {
	Server struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Title       string `json:"title"`
		Description string `json:"description"`
		WebsiteURL  string `json:"websiteUrl"`
		Remotes     []struct {
			Type      string          `json:"type"`
			URL       string          `json:"url"`
			Headers   json.RawMessage `json:"headers"`
			Variables json.RawMessage `json:"variables"`
		} `json:"remotes"`
	} `json:"server"`
	Meta map[string]json.RawMessage `json:"_meta"`
}

type officialMeta struct {
	Status          string    `json:"status"`
	StatusMessage   string    `json:"statusMessage"`
	StatusChangedAt time.Time `json:"statusChangedAt"`
	IsLatest        bool      `json:"isLatest"`
}

type registryPage struct {
	Servers  []registryEntry `json:"servers"`
	Metadata struct {
		NextCursor string `json:"nextCursor"`
	} `json:"metadata"`
}

// readOfficial decodes the registry-set metadata only. A missing or undecodable object
// leaves the status unknown rather than failing the entry.
func readOfficial(meta map[string]json.RawMessage) officialMeta {
	var m officialMeta
	if raw, ok := meta[metaOfficial]; ok {
		if err := json.Unmarshal(raw, &m); err != nil {
			return officialMeta{}
		}
	}
	return m
}

func (c *RegistryClient) convert(e registryEntry) (RegistryServer, error) {
	if e.Server.Name == "" || e.Server.Version == "" {
		return RegistryServer{}, fmt.Errorf("%w: server without name or version", ErrMalformed)
	}
	m := readOfficial(e.Meta)
	s := RegistryServer{
		Name:            e.Server.Name,
		Version:         e.Server.Version,
		Title:           e.Server.Title,
		Description:     e.Server.Description,
		WebsiteURL:      e.Server.WebsiteURL,
		Status:          parseStatus(m.Status),
		RawStatus:       m.Status,
		StatusMessage:   m.StatusMessage,
		StatusChangedAt: m.StatusChangedAt,
		IsLatest:        m.IsLatest,
		Official:        c.official,
	}
	for i, r := range e.Server.Remotes {
		if r.Type != typeStreamableHTTP {
			continue
		}
		s.Remotes = append(s.Remotes, RegistryRemote{Index: i, URL: r.URL, Headers: r.Headers, Variables: r.Variables})
	}
	return s, nil
}

// Version reads one exact version (GET /v0/servers/{name}/versions/{version}). A 404 is
// ErrNotFound: the version is missing, which the add flow refuses. The answer must name the
// server and version asked for.
func (c *RegistryClient) Version(ctx context.Context, name, version string) (RegistryServer, error) {
	if name == "" || version == "" {
		return RegistryServer{}, fmt.Errorf("mcpcatalog: name and version are required")
	}
	s, err := c.one(ctx, name, version)
	if err != nil {
		return RegistryServer{}, err
	}
	if s.Version != version {
		return RegistryServer{}, fmt.Errorf("%w: asked for version %q, got %q", ErrMalformed, version, s.Version)
	}
	return s, nil
}

// Latest reads versions/latest, to notice a newer version of a definition's server.
func (c *RegistryClient) Latest(ctx context.Context, name string) (RegistryServer, error) {
	if name == "" {
		return RegistryServer{}, fmt.Errorf("mcpcatalog: name is required")
	}
	return c.one(ctx, name, "latest")
}

func (c *RegistryClient) one(ctx context.Context, name, version string) (RegistryServer, error) {
	var e registryEntry
	if err := c.f.get(ctx, nil, &e, "v0", "servers", name, "versions", version); err != nil {
		return RegistryServer{}, err
	}
	s, err := c.convert(e)
	if err != nil {
		return RegistryServer{}, err
	}
	if s.Name != name {
		return RegistryServer{}, fmt.Errorf("%w: asked for %q, got %q", ErrMalformed, name, s.Name)
	}
	return s, nil
}

// SearchResult is what one Search collected.
type SearchResult struct {
	// Servers are the latest versions that have at least one streamable-http remote, in
	// the Registry's order.
	Servers []RegistryServer
	// Truncated is true when MaxPages was reached and the Registry had more.
	Truncated bool
}

// Search runs GET /v0/servers?search=…&version=latest, following nextCursor for at most
// MaxPages pages. The cursor is the Registry's opaque token and is sent only as a query
// value, never as a URL.
func (c *RegistryClient) Search(ctx context.Context, query string) (SearchResult, error) {
	limit, maxPages := c.PageLimit, c.MaxPages
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if maxPages <= 0 {
		maxPages = defaultMaxPages
	}
	var out SearchResult
	cursor := ""
	seen := map[string]bool{}
	for page := 0; ; page++ {
		if page == maxPages {
			out.Truncated = true
			return out, nil
		}
		q := url.Values{}
		q.Set("search", query)
		q.Set("version", "latest")
		q.Set("limit", strconv.Itoa(limit))
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var p registryPage
		if err := c.f.get(ctx, q, &p, "v0", "servers"); err != nil {
			return SearchResult{}, err
		}
		for _, e := range p.Servers {
			s, err := c.convert(e)
			if err != nil {
				return SearchResult{}, err
			}
			if len(s.Remotes) > 0 {
				out.Servers = append(out.Servers, s)
			}
		}
		next := strings.TrimSpace(p.Metadata.NextCursor)
		if next == "" {
			return out, nil
		}
		if seen[next] {
			// A cursor that repeats would page forever.
			return SearchResult{}, fmt.Errorf("%w: cursor %q repeated", ErrMalformed, next)
		}
		seen[next] = true
		cursor = next
	}
}
