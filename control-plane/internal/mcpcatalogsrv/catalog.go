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

// Wire codes. Each is declared in control-plane/errcodes.go too, which is what puts it under
// TestCPEmittedErrCodesHaveConsoleCatalogEntry, and has "err.<code>" in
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
	notAddableHeaders   = "headers"   // its declared headers were left out of the listing
	notAddablePolicy    = "policy"    // the tenant's policy does not admit the badge
	// mcporigin's verdict for the index is for another scheme or host (mcpcatalog.VerdictURLDiffers)
	notAddableVerdictURL = "verdict-url"
)

// searchDeadline bounds one search request. The upstream search has its own budget and keeps
// running for the others waiting on it when this one gives up.
const searchDeadline = 35 * time.Second

// Catalog answers searches (*mcpcatalog.Searcher in production), the add's fresh reads and the
// status check's.
type Catalog interface {
	Search(ctx context.Context, query string) (mcpcatalog.SearchView, error)
	Fresh
	// Latest reads the Registry's latest version of name, to notice a newer version than a
	// definition's.
	Latest(ctx context.Context, name string) (mcpcatalog.RegistryServer, error)
}

// sources is the production Catalog: the cached searcher, and the clients themselves for the
// fresh reads.
type sources struct {
	*mcpcatalog.Searcher
	reg    *mcpcatalog.RegistryClient
	origin *mcpcatalog.OriginClient
}

func (s sources) Version(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, error) {
	return s.reg.Version(ctx, name, version)
}

func (s sources) Latest(ctx context.Context, name string) (mcpcatalog.RegistryServer, error) {
	return s.reg.Latest(ctx, name)
}

func (s sources) Lookup(ctx context.Context, name string) (mcpcatalog.OriginInfo, mcpcatalog.OriginEntry, error) {
	return s.origin.Lookup(ctx, name)
}

// Changes reads mcporigin's changes.json, for the status check's memo (changeSource).
func (s sources) Changes(ctx context.Context) (mcpcatalog.OriginChanges, error) {
	return s.origin.Changes(ctx)
}

func (s sources) Registry() string { return s.reg.Base() }

// Shortlist reads mcporigin's shortlist, for the featured list (NewFeatured).
func (s sources) Shortlist(ctx context.Context) (mcpcatalog.Shortlist, error) {
	return s.origin.Shortlist(ctx)
}

// Environment of FromEnv.
const (
	envSwitch      = "AF_MCP_CATALOG"
	envRegistryURL = "AF_MCP_CATALOG_REGISTRY_URL"
)

// FromEnv builds the catalog unless AF_MCP_CATALOG turns it off (0, false, off or no), reading
// AF_MCP_CATALOG_REGISTRY_URL in place of the official Registry when set. It returns nil, the
// catalog off, when it is turned off or the URL is unusable. Any other value of the switch is
// off as well, with a warning: a deployment that meant to cut the catalog's egress must not get
// it from a typo.
func FromEnv() Catalog {
	switch v := strings.ToLower(strings.TrimSpace(envx.Or(envSwitch, ""))); v {
	case "", "1", "true", "on", "yes":
	case "0", "false", "off", "no":
		return nil
	default:
		log.Printf("WARN: MCP catalog off: %s=%q is neither on nor off", envSwitch, v)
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
	return sources{Searcher: mcpcatalog.NewSearcher(reg, org), reg: reg, origin: org}
}

// Register adds the catalog's routes. cat nil is the catalog off; chk is the status checker of
// cat (NewChecker), woken when a version gets its row, and run by the caller.
func Register(mux *http.ServeMux, cp CP, cat Catalog, chk *Checker) {
	a := api{cp: cp, cat: cat, chk: chk, distSlots: make(chan struct{}, distributeFlights)}
	mux.HandleFunc("GET /api/mcp-catalog", a.info)
	mux.HandleFunc("GET /api/mcp-catalog/search", a.search)
	mux.HandleFunc("GET /api/mcp-catalog/verdict", a.verdict)
	mux.HandleFunc("POST /api/mcp-catalog/add", a.add)
	mux.HandleFunc("POST /api/mcp-catalog/status", a.status)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/mcp-catalog-policy", a.getPolicy)
	mux.HandleFunc("PUT /api/admin/tenants/{slug}/mcp-catalog-policy", a.putPolicy)
	mux.HandleFunc("POST /api/admin/tenants/{slug}/mcp-catalog/distribute", a.distribute)
	mux.HandleFunc("POST /api/admin/tenants/{slug}/mcp-servers/{id}/catalog-issuer", a.confirmIssuer)
	mux.HandleFunc("GET /api/admin/tenants/{slug}/mcp-catalog/status", a.tenantStatus)
}

type api struct {
	cp  CP
	cat Catalog
	chk *Checker
	// now is the clock, time.Now when nil.
	now func() time.Time
	// distSlots holds one token per distribution running (distributeFlights); nil refuses every
	// distribution.
	distSlots chan struct{}
}

func (a api) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// infoWire is GET /api/mcp-catalog: the policy the member's tenant applies to the catalog.
// With the catalog off the route answers 404 mcp_catalog_off like the search, so a client
// tells "off" from "on" by the code alone.
type infoWire struct {
	Enabled         bool   `json:"enabled"`
	Policy          string `json:"policy"`
	PolicyIsDefault bool   `json:"policyIsDefault"`
}

func (a api) info(w http.ResponseWriter, r *http.Request) {
	_, mv, ok := a.cp.MemberFor(w, r)
	if !ok {
		return
	}
	if a.cat == nil {
		writeOff(w)
		return
	}
	p, isDefault, err := a.policy(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, infoWire{Enabled: true, Policy: string(p), PolicyIsDefault: isDefault})
}

func writeOff(w http.ResponseWriter) {
	writeAPIErr(w, &APIError{http.StatusNotFound, codeOff, "the MCP catalog is not enabled on this deployment"})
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
	Query  string `json:"query"`
	Policy string `json:"policy"`
	// PolicyIsDefault: no administrator has chosen, read with Policy, so the Console never shows
	// one with the other from an earlier read.
	PolicyIsDefault bool      `json:"policyIsDefault"`
	FetchedAt       time.Time `json:"fetchedAt"`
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
	OriginUnavailable bool `json:"originUnavailable,omitempty"`
	// RemotesOmitted counts the remotes the listing left out (too many, or a URL too long to
	// show); the Console says so rather than showing fewer as if they were all.
	RemotesOmitted int          `json:"remotesOmitted,omitempty"`
	Remotes        []remoteWire `json:"remotes"`
}

type remoteWire struct {
	Index        int                      `json:"index"`
	URL          string                   `json:"url"`
	HasVariables bool                     `json:"hasVariables"`
	Headers      []mcpcatalog.HeaderInput `json:"headers,omitempty"`
	// HeadersOmitted: the remote declares more headers than the listing keeps, or one with a
	// name too long. Headers is then empty, and the remote is not addable from the catalog.
	HeadersOmitted bool      `json:"headersOmitted,omitempty"`
	Badge          badgeWire `json:"badge"`
	// VerdictAt (the publication's info.generatedAt) and ReadAt (when mcporigin read the
	// remote; absent when it has not) are shown apart, never one for the other. Both are
	// absent when the badge is Not judged, as are AuthKind, IssuerHost and OriginURL: a
	// verdict the badge does not show (a first-party one for a version that is not active)
	// must not lend it a date or a link.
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

// badgeWire is the badge and what it names (ADR 0150 decision 2's table).
type badgeWire struct {
	Kind             string `json:"kind"`
	Organisation     string `json:"organisation,omitempty"`
	OrganisationName string `json:"organisationName,omitempty"`
	Domain           string `json:"domain,omitempty"`
	UnconfirmedBy    string `json:"unconfirmedBy,omitempty"`
	// Brand and OperatorDomain are a Third party's "for <brand>, run by <operator>": the
	// failed brand claim, and the registrable domain the remote actually runs on.
	Brand          *brandWire `json:"brand,omitempty"`
	OperatorDomain string     `json:"operatorDomain,omitempty"`
	// WarningFacts are a Warning's failed facts, in mcporigin's order (look-alike, status,
	// issuer). Empty for a Warning by the URL rule (not https, or an IP literal), which is no
	// fact: Reasons then carries it.
	WarningFacts []warningFactWire `json:"warningFacts,omitempty"`
	// Reasons is mcporigin's text for people, shown as written and never parsed. Present for
	// a Warning and a Third party.
	Reasons []string `json:"reasons,omitempty"`
}

// brandWire is a failed brand claim (mcporigin's C): which organisation the entry claims to
// be, and how (match term: a brand term in the name or title; websiteUrl: a website on the
// organisation's domain; integrator: a publisher that wraps others' services).
type brandWire struct {
	Match         string `json:"match"`
	Organisation  string `json:"organisation,omitempty"`
	Term          string `json:"term,omitempty"`
	WebsiteDomain string `json:"websiteDomain,omitempty"`
	Integrator    string `json:"integrator,omitempty"`
}

// warningFactWire is one fact behind a Warning: lookalike (Domain imitates Organisation's
// Term, by Match), status (the Registry's Status, deleted), or issuer (the token comes from
// IssuerDomain, which nothing ties to HostDomain).
type warningFactWire struct {
	Fact         string `json:"fact"`
	Match        string `json:"match,omitempty"`
	Organisation string `json:"organisation,omitempty"`
	Term         string `json:"term,omitempty"`
	Domain       string `json:"domain,omitempty"`
	Status       string `json:"status,omitempty"`
	IssuerDomain string `json:"issuerDomain,omitempty"`
	HostDomain   string `json:"hostDomain,omitempty"`
}

func (a api) search(w http.ResponseWriter, r *http.Request) {
	_, mv, ok := a.cp.MemberFor(w, r)
	if !ok {
		return
	}
	if a.cat == nil {
		writeOff(w)
		return
	}
	q, ok := mcpcatalog.NormalizeQuery(r.URL.Query().Get("q"))
	if !ok {
		writeAPIErr(w, &APIError{http.StatusBadRequest, codeQueryInvalid, "q must be 2 to 100 characters, with no control characters"})
		return
	}
	p, isDefault, err := a.policy(r.Context(), mv.TenantID)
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
	out := searchAnswer(q, p, view)
	out.PolicyIsDefault = isDefault
	writeJSON(w, http.StatusOK, out)
}

// searchAnswer builds the wire for one view under policy p.
func searchAnswer(q string, p mcpcatalog.Policy, view mcpcatalog.SearchView) searchWire {
	out := searchWire{Query: q, Policy: string(p), FetchedAt: view.At, Truncated: view.Truncated, Entries: []entryWire{}}
	for _, sv := range view.Servers {
		s := sv.Server
		e := entryWire{
			Name: s.Name, Version: s.Version, Title: s.Title, Description: s.Description, WebsiteURL: s.WebsiteURL,
			Status: string(s.Status), StatusMessage: s.StatusMessage, Official: s.Official,
			OriginUnavailable: sv.OriginUnavailable, RemotesOmitted: sv.RemotesOmitted, Remotes: []remoteWire{},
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

// reasonsFor fills in what a Warning or a Third party badge names, from v's facts.
func reasonsFor(bw *badgeWire, b mcpcatalog.Badge, v *mcpcatalog.Verdict) {
	f := v.Facts
	switch b {
	case mcpcatalog.BadgeThirdParty:
		if c := f.BrandClaim; c.Failed() {
			bw.Brand = &brandWire{Match: c.Match, Organisation: c.Organisation, Term: c.Term,
				WebsiteDomain: c.WebsiteDomain, Integrator: c.Integrator}
			bw.OperatorDomain = c.HostDomain
		}
	case mcpcatalog.BadgeWarning:
		if l := f.Lookalike; l.Failed() {
			bw.WarningFacts = append(bw.WarningFacts, warningFactWire{Fact: "lookalike", Match: l.Match,
				Organisation: l.Organisation, Term: l.Term, Domain: l.Domain})
		}
		if st := f.Status; st.Failed() {
			bw.WarningFacts = append(bw.WarningFacts, warningFactWire{Fact: "status", Status: st.Status})
		}
		if r := f.Issuer; r.Failed() {
			bw.WarningFacts = append(bw.WarningFacts, warningFactWire{Fact: "issuer",
				IssuerDomain: r.IssuerDomain, HostDomain: r.HostDomain})
		}
	default:
		return
	}
	bw.Reasons = v.Reasons
}

func remoteAnswer(p mcpcatalog.Policy, sv mcpcatalog.ServerView, rem mcpcatalog.RegistryRemote) remoteWire {
	v := sv.Verdict(rem)
	b := mcpcatalog.BadgeShown(sv.Server.Status, v)
	rw := remoteWire{
		Index: rem.Index, URL: rem.URL, HasVariables: rem.HasVariables(), Headers: rem.HeaderInputs(),
		HeadersOmitted: sv.HeadersOmitted[rem.Index],
		Badge: badgeWire{Kind: string(b.Badge), Organisation: b.Organisation, OrganisationName: b.OrganisationName,
			Domain: b.Domain, UnconfirmedBy: b.UnconfirmedBy},
		Hidden: b.Badge == mcpcatalog.BadgeOperatorNotConfirmed || b.Badge == mcpcatalog.BadgeNotJudged,
	}
	if v != nil && b.Badge != mcpcatalog.BadgeNotJudged {
		at := sv.Origin.Info.GeneratedAt
		rw.VerdictAt, rw.ReadAt = &at, v.ReadAt
		rw.AuthKind = v.Auth.Kind
		if h, ok := mcpcatalog.IssuerHost(v.Auth.Issuer); ok {
			rw.IssuerHost = h
		}
		rw.OriginURL = mcpcatalog.ServerPageURL(sv.Server.Name)
		reasonsFor(&rw.Badge, b.Badge, v)
	}
	switch {
	case sv.Server.Status == mcpcatalog.StatusDeleted:
		rw.NotAddable = notAddableDeleted
	case sv.VerdictURLDiffers(rem):
		rw.NotAddable = notAddableVerdictURL
	case b.Badge == mcpcatalog.BadgeWarning:
		rw.NotAddable = notAddableWarning
	case rw.HasVariables:
		rw.NotAddable = notAddableVariables
	case rw.HeadersOmitted:
		rw.NotAddable = notAddableHeaders
	case !p.Admits(b.Badge):
		rw.NotAddable = notAddablePolicy
	}
	rw.Addable = rw.NotAddable == ""
	return rw
}
