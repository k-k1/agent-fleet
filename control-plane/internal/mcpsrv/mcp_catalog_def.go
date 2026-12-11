package mcpsrv

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Wire codes of a catalog distribution's store step. Declared in control-plane/errcodes.go too.
const (
	// codeMCPAdoptOther: an adoption names a definition not pinned to the same Registry entry.
	codeMCPAdoptOther = "mcp_catalog_adopt_other"
	// codeMCPAdoptClient: an adoption would take a definition with a registered client off that
	// client's issuer.
	codeMCPAdoptClient = "mcp_catalog_adopt_client"
	// codeMCPAdoptHeaders: an adoption names a definition that carries headers, static or each
	// member's own, which were given for its old address and the connection test never used.
	codeMCPAdoptHeaders = "mcp_catalog_adopt_headers"
)

// CatalogDefinition is a tenant definition made from an MCP catalog entry by the distribution
// (ADR 0150 decision 6): the remote's URL as the Registry gives it, and what the administrator's
// connection test selected, in Ref (Issuer, or NoOAuth). It carries no headers: a remote that
// declares any is refused before this (#6124).
type CatalogDefinition struct {
	Name, Label        string
	Assistant, Session bool
	Kinds              []string
	Ref                store.MCPServerCatalog
}

// catalogBody is d as the admin form's body, so a catalog definition is held to the same rules as
// a typed one (name, URL, kinds, targets) and to this deployment's own endpoints.
func catalogBody(d CatalogDefinition) mcpServerBody {
	b := mcpServerBody{Name: d.Name, Label: d.Label, URL: d.Ref.URL, Kinds: d.Kinds,
		Targets: mcpTargets{Assistant: d.Assistant, Session: d.Session}, Enabled: true}
	if !d.Ref.NoOAuth {
		b.Auth = mcpAuthOAuth
	}
	return b
}

// CreateCatalogDefinition stores d as a new definition of tenant t, enabled, with no registered
// client (members sign in with the server's own registration). It answers the stored row.
func (a ServerAPI) CreateCatalogDefinition(ctx context.Context, t store.Tenant, createdBy string, d CatalogDefinition) (store.MCPServerRow, *APIError) {
	b := catalogBody(d)
	if aerr := validateMCPBody(b); aerr != nil {
		return store.MCPServerRow{}, aerr
	}
	if aerr := refuseOwnMCP(b.URL, a.cp.ServerIdentity(ctx).PublicBaseURL); aerr != nil {
		return store.MCPServerRow{}, aerr
	}
	kinds := append([]string(nil), b.Kinds...)
	sort.Strings(kinds)
	now := store.NowTS()
	row := store.MCPServerRow{
		ID: store.NewID(), TenantID: t.ID, Name: strings.TrimSpace(b.Name), Label: strings.TrimSpace(b.Label),
		Transport: "http", URL: b.URL, Targets: joinTargets(b.Targets), Kinds: strings.Join(kinds, ","),
		Enabled: true, Auth: b.Auth, Catalog: d.Ref, Revision: 1,
		CreatedBy: createdBy, CreatedAt: now, UpdatedAt: now,
	}
	if err := a.store.CreateMCPServer(ctx, row); err != nil {
		if errors.Is(err, store.ErrMCPServerNameTaken) {
			return store.MCPServerRow{}, mcpNameConflict(row.Name)
		}
		return store.MCPServerRow{}, mcpServerWriteError(err)
	}
	return row, nil
}

// AdoptCatalogDefinition moves definition id of tenant t, as it was at revision, to ref in place:
// its URL, auth, client issuer and whole reference in one write (store.AdoptMCPServerCatalog). A
// registered client stays only while ref's issuer is its own (catalogIssuerEquivalent); otherwise
// the adoption is refused, since its secret belongs to another authorization server. Name,
// label, targets and kinds stay as the definition has them. It answers the stored row.
func (a ServerAPI) AdoptCatalogDefinition(ctx context.Context, t store.Tenant, id string, revision int64, ref store.MCPServerCatalog) (store.MCPServerRow, *APIError) {
	row, found, err := a.store.GetMCPServer(ctx, t.ID, id)
	if err != nil {
		return store.MCPServerRow{}, internalErr(err)
	}
	if !found {
		return store.MCPServerRow{}, &APIError{http.StatusNotFound, codeMCPNotFound, "unknown MCP server"}
	}
	if aerr := validateMCPURL(ref.URL); aerr != nil {
		return store.MCPServerRow{}, aerr
	}
	if aerr := refuseOwnMCP(ref.URL, a.cp.ServerIdentity(ctx).PublicBaseURL); aerr != nil {
		return store.MCPServerRow{}, aerr
	}
	auth, issuer := mcpAuthOAuth, ""
	if ref.NoOAuth {
		auth = ""
	}
	if row.OAuthClientID != "" {
		if auth != mcpAuthOAuth || !catalogIssuerEquivalent(row.OAuthIssuer, ref.Issuer) {
			return store.MCPServerRow{}, adoptClientErr()
		}
		issuer = row.OAuthIssuer
	}
	next, err := a.store.AdoptMCPServerCatalog(ctx, store.MCPServerAdopt{TenantID: t.ID, ID: id, Revision: revision,
		URL: ref.URL, Auth: auth, OAuthIssuer: issuer, Catalog: ref, UpdatedAt: store.NowTS()})
	switch {
	case errors.Is(err, store.ErrMCPServerNotFound):
		return store.MCPServerRow{}, &APIError{http.StatusNotFound, codeMCPNotFound, "unknown MCP server"}
	case errors.Is(err, store.ErrMCPServerChanged):
		return store.MCPServerRow{}, &APIError{http.StatusConflict, codeMCPChanged, "the server was changed meanwhile; read it again and retry"}
	case errors.Is(err, store.ErrMCPServerAdoptOther):
		return store.MCPServerRow{}, &APIError{http.StatusConflict, codeMCPAdoptOther,
			"this server was not added from the same MCP catalog entry; add the entry as a new server instead"}
	case errors.Is(err, store.ErrMCPServerAdoptClient):
		return store.MCPServerRow{}, adoptClientErr()
	case errors.Is(err, store.ErrMCPServerAdoptHeaders):
		return store.MCPServerRow{}, adoptHeadersErr()
	case err != nil:
		return store.MCPServerRow{}, mcpServerWriteError(err)
	}
	row.URL, row.Auth, row.OAuthIssuer, row.Catalog, row.Revision = ref.URL, auth, issuer, ref, next
	return row, nil
}

func adoptClientErr() *APIError {
	return &APIError{http.StatusConflict, codeMCPAdoptClient,
		"this version signs in at another authorization server than the server's registered client; remove the client first"}
}

// adoptHeadersErr refuses adopting a definition that carries headers: remove them in the server's
// form first, or add the version as a new server.
func adoptHeadersErr() *APIError {
	return &APIError{http.StatusConflict, codeMCPAdoptHeaders,
		"this server carries headers, which were given for its current address; remove them first, or add the version as a new server"}
}
