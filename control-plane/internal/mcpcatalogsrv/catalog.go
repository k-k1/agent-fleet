package mcpcatalogsrv

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
)

// Wire codes. When the Console starts showing them, each needs "err.<code>" in
// console/src/lib/i18n/locales/{ja,en}/errors.ts.
const (
	codeOff                 = "mcp_catalog_off"
	codeQueryInvalid        = "mcp_catalog_query_invalid"
	codeBusy                = "mcp_catalog_busy"
	codeRegistryUnavailable = "mcp_catalog_registry_unavailable"
	codePolicyInvalid       = "mcp_catalog_policy_invalid"
)

// Why a listed remote cannot be added from the catalog, in the order they are checked.
const (
	notAddableDeleted   = "deleted"   // the Registry marks the version deleted
	notAddableWarning   = "warning"   // never addable by a member (decision 6)
	notAddableVariables = "variables" // a URL template: the URL form is the way to add it
	notAddablePolicy    = "policy"    // the tenant's policy does not admit the badge
)

// searchDeadline bounds one search request. The upstream search has its own budget and keeps
// running for the others waiting on it when this one gives up.
const searchDeadline = 35 * time.Second

// Catalog answers searches; *mcpcatalog.Searcher in production.
type Catalog interface {
	Search(ctx context.Context, query string) (mcpcatalog.SearchView, error)
}

// Environment of FromEnv.
const (
	envSwitch      = "AF_MCP_CATALOG"
	envRegistryURL = "AF_MCP_CATALOG_REGISTRY_URL"
)

// FromEnv builds the catalog when AF_MCP_CATALOG is on (1, true or on), reading
// AF_MCP_CATALOG_REGISTRY_URL in place of the official Registry when set. It returns nil, the
// catalog off, otherwise or when the URL is unusable.
func FromEnv() Catalog {
	switch strings.ToLower(strings.TrimSpace(envx.Or(envSwitch, ""))) {
	case "1", "true", "on":
	default:
		return nil
	}
	reg, err := mcpcatalog.NewRegistryClient(strings.TrimSpace(envx.Or(envRegistryURL, "")))
	if err != nil {
		log.Printf("WARN: MCP catalog off: %s: %v", envRegistryURL, err)
		return nil
	}
	org, err := mcpcatalog.NewOriginClient("")
	if err != nil {
		log.Printf("WARN: MCP catalog off: %v", err)
		return nil
	}
	return mcpcatalog.NewSearcher(reg, org)
}

// Register adds the catalog's routes. cat nil is the catalog off.
func Register(mux *http.ServeMux, cp CP, cat Catalog) {
	a := api{cp: cp, cat: cat}
	mux.HandleFunc("GET /api/mcp-catalog", a.info)
	mux.HandleFunc("GET /api/mcp-catalog/search", a.search)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/mcp-catalog-policy", a.getPolicy)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/mcp-catalog-policy", a.putPolicy)
}

type api struct {
	cp  CP
	cat Catalog
}

// infoWire is GET /api/mcp-catalog: whether the catalog is on, and the policy the member's
// tenant applies to it.
type infoWire struct {
	Enabled         bool   `json:"enabled"`
	Policy          string `json:"policy,omitempty"`
	PolicyIsDefault bool   `json:"policyIsDefault,omitempty"`
}

func (a api) info(w http.ResponseWriter, r *http.Request) {
	_, mv, ok := a.cp.MemberFor(w, r)
	if !ok {
		return
	}
	if a.cat == nil {
		writeJSON(w, http.StatusOK, infoWire{})
		return
	}
	p, isDefault, err := a.policy(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, infoWire{Enabled: true, Policy: string(p), PolicyIsDefault: isDefault})
}

func (a api) policy(ctx context.Context, tenantID string) (mcpcatalog.Policy, bool, error) {
	stored, err := a.cp.Store().GetTenantMCPCatalogPolicy(ctx, tenantID)
	if err != nil {
		return "", false, err
	}
	p, isDefault := mcpcatalog.PolicyOf(stored)
	return p, isDefault, nil
}

// searchWire is GET /api/mcp-catalog/search?q=. Everything in it is for display: the add
// reads the Registry and mcporigin again and applies the policy to what it reads then.
type searchWire struct {
	Query     string    `json:"query"`
	Policy    string    `json:"policy"`
	FetchedAt time.Time `json:"fetchedAt"`
	// Truncated: the Registry had more results than one search reads.
	Truncated bool `json:"truncated"`
	// HiddenCount is the number of remotes with hidden set, which the Console puts behind
	// its "show all" toggle.
	HiddenCount int         `json:"hiddenCount"`
	Entries     []entryWire `json:"entries"`
}

type entryWire struct {
	Name          string `json:"name"`
	Version       string `json:"version"`
	Title         string `json:"title,omitempty"`
	Description   string `json:"description,omitempty"`
	WebsiteURL    string `json:"websiteUrl,omitempty"`
	Status        string `json:"status"`
	StatusMessage string `json:"statusMessage,omitempty"`
	// Official is false for an entry read from a registry that replaced the official one; such
	// an entry is never judged by mcporigin.
	Official bool `json:"official"`
	// OriginUnavailable: mcporigin could not be read for this name; the badge is Not judged.
	OriginUnavailable bool         `json:"originUnavailable,omitempty"`
	Remotes           []remoteWire `json:"remotes"`
}

type remoteWire struct {
	Index        int                      `json:"index"`
	URL          string                   `json:"url"`
	HasVariables bool                     `json:"hasVariables"`
	Headers      []mcpcatalog.HeaderInput `json:"headers,omitempty"`
	Badge        badgeWire                `json:"badge"`
	// VerdictAt (the publication's info.generatedAt) and ReadAt (when mcporigin read the
	// remote; absent when it has not) are shown apart, never one for the other. Both are
	// absent without a verdict.
	VerdictAt *time.Time `json:"verdictAt,omitempty"`
	ReadAt    *time.Time `json:"readAt,omitempty"`
	// AuthKind and IssuerHost are what mcporigin's reading saw; IssuerHost is the host only,
	// as the published issuer is redacted.
	AuthKind   string `json:"authKind,omitempty"`
	IssuerHost string `json:"issuerHost,omitempty"`
	// OriginURL is the server's page on mcporigin, set only for a badge taken from it.
	OriginURL  string `json:"originUrl,omitempty"`
	Hidden     bool   `json:"hidden"`
	Addable    bool   `json:"addable"`
	NotAddable string `json:"notAddable,omitempty"`
}

type badgeWire struct {
	Kind             string `json:"kind"`
	Organisation     string `json:"organisation,omitempty"`
	OrganisationName string `json:"organisationName,omitempty"`
	Domain           string `json:"domain,omitempty"`
	UnconfirmedBy    string `json:"unconfirmedBy,omitempty"`
}

func (a api) search(w http.ResponseWriter, r *http.Request) {
	_, mv, ok := a.cp.MemberFor(w, r)
	if !ok {
		return
	}
	if a.cat == nil {
		writeAPIErr(w, &APIError{http.StatusNotFound, codeOff, "the MCP catalog is not enabled on this deployment"})
		return
	}
	q, ok := mcpcatalog.NormalizeQuery(r.URL.Query().Get("q"))
	if !ok {
		writeAPIErr(w, &APIError{http.StatusBadRequest, codeQueryInvalid, "q must be 2 to 100 characters, with no control characters"})
		return
	}
	p, _, err := a.policy(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), searchDeadline)
	defer cancel()
	view, err := a.cat.Search(ctx, q)
	switch {
	case err == nil:
	case errors.Is(err, mcpcatalog.ErrBusy):
		writeAPIErr(w, &APIError{http.StatusServiceUnavailable, codeBusy, "too many catalog searches are running; try again shortly"})
		return
	default:
		log.Printf("mcp catalog: search %q: %v", q, err)
		writeAPIErr(w, &APIError{http.StatusServiceUnavailable, codeRegistryUnavailable, "the MCP Registry could not be read"})
		return
	}
	writeJSON(w, http.StatusOK, searchAnswer(q, p, view))
}

// searchAnswer builds the wire for one view under policy p.
func searchAnswer(q string, p mcpcatalog.Policy, view mcpcatalog.SearchView) searchWire {
	out := searchWire{Query: q, Policy: string(p), FetchedAt: view.At, Truncated: view.Truncated, Entries: []entryWire{}}
	for _, sv := range view.Servers {
		s := sv.Server
		e := entryWire{
			Name: s.Name, Version: s.Version, Title: s.Title, Description: s.Description, WebsiteURL: s.WebsiteURL,
			Status: string(s.Status), StatusMessage: s.StatusMessage, Official: s.Official,
			OriginUnavailable: sv.OriginUnavailable, Remotes: []remoteWire{},
		}
		for _, rem := range s.Remotes {
			rw := remoteAnswer(p, sv, rem)
			if rw.Hidden {
				out.HiddenCount++
			}
			e.Remotes = append(e.Remotes, rw)
		}
		out.Entries = append(out.Entries, e)
	}
	return out
}

func remoteAnswer(p mcpcatalog.Policy, sv mcpcatalog.ServerView, rem mcpcatalog.RegistryRemote) remoteWire {
	v := sv.Verdict(rem)
	b := mcpcatalog.BadgeShown(sv.Server.Status, v)
	rw := remoteWire{
		Index: rem.Index, URL: rem.URL, HasVariables: rem.HasVariables(), Headers: rem.HeaderInputs(),
		Badge: badgeWire{Kind: string(b.Badge), Organisation: b.Organisation, OrganisationName: b.OrganisationName,
			Domain: b.Domain, UnconfirmedBy: b.UnconfirmedBy},
		Hidden: b.Badge == mcpcatalog.BadgeOperatorNotConfirmed || b.Badge == mcpcatalog.BadgeNotJudged,
	}
	if v != nil {
		at := sv.Origin.Info.GeneratedAt
		rw.VerdictAt, rw.ReadAt = &at, v.ReadAt
		rw.AuthKind = v.Auth.Kind
		if h, ok := mcpcatalog.IssuerHost(v.Auth.Issuer); ok {
			rw.IssuerHost = h
		}
		rw.OriginURL = mcpcatalog.ServerPageURL(sv.Server.Name)
	}
	switch {
	case sv.Server.Status == mcpcatalog.StatusDeleted:
		rw.NotAddable = notAddableDeleted
	case b.Badge == mcpcatalog.BadgeWarning:
		rw.NotAddable = notAddableWarning
	case rw.HasVariables:
		rw.NotAddable = notAddableVariables
	case !p.Admits(b.Badge):
		rw.NotAddable = notAddablePolicy
	}
	rw.Addable = rw.NotAddable == ""
	return rw
}
