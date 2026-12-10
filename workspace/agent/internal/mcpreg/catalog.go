package mcpreg

// Adding a server from the MCP catalog (ADR 0150 decision 5). The Control Plane picks the
// entry and judges it; the Agent runs the connection test, because only the member's workspace
// sees the server as the member's CLIs will, and records what the test selected. The add is
// reachable from the Control Plane alone: the Console's relay table has no route to it, so a
// member cannot store a catalog reference of their own making.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/idna"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Refusal codes of the catalog add and the issuer confirmation. Wire contract with the Control
// Plane, which passes them on to the Console: add, never rename.
const (
	// CatalogErrProbe: the connection test did not settle the server's OAuth (it failed, or the
	// metadata lookup could not finish). Nothing is stored; the member may try again.
	CatalogErrProbe = "catalog_probe_inconclusive"
	// CatalogErrIssuerMismatch: the issuer the test selected is on another host than the one
	// mcporigin observed. The entry is a Warning (decision 5); nothing is stored.
	CatalogErrIssuerMismatch = "catalog_issuer_mismatch"
	// CatalogErrInvalid: the request is not a catalog add (no reference, a reference that does
	// not describe the definition, not a remote server).
	CatalogErrInvalid = "catalog_invalid"
	// OAuthErrCatalogIssuerChanged: a sign-in to a definition added from the catalog found
	// another issuer than the add recorded, or an issuer where the add found no OAuth. Nothing
	// was registered or redirected; the member confirms the new issuer first.
	OAuthErrCatalogIssuerChanged = "catalog_issuer_changed"
	// OAuthErrCatalogIssuerStale: the issuer a confirmation names is not the one discovery
	// selects now. Nothing was recorded.
	OAuthErrCatalogIssuerStale = "catalog_issuer_stale"
	// OAuthErrNotCatalog: the definition was not added from the catalog.
	OAuthErrNotCatalog = "not_catalog_server"
)

// CatalogRequest is the Control Plane's catalog add: the definition it built from the entry,
// the entry it came from, and the issuer mcporigin observed for that remote (empty when it
// observed none, or had no verdict). Ref.Issuer, Ref.NoOAuth and Ref.AddedAt are the Agent's to
// set and are ignored here.
type CatalogRequest struct {
	Def            ServerDef             `json:"def"`
	Ref            secrets.MCPCatalogRef `json:"ref"`
	ObservedIssuer string                `json:"observedIssuer,omitempty"`
}

// CatalogResult is a stored catalog add. EgressHosts are the hosts the workspace dials for
// this server: the remote, the protected-resource metadata, the issuer, and its token and
// registration endpoints. The authorization endpoint is not among them: only the member's
// browser opens it.
type CatalogResult struct {
	Server      ServerDef   `json:"server"`
	Probe       ProbeResult `json:"probe"`
	EgressHosts []string    `json:"egressHosts"`
}

// CatalogError is a refused catalog add. Probe is the connection test's result when the
// refusal comes from it, and Issuer the issuer the test selected.
type CatalogError struct {
	Status  int
	Code    string
	Message string
	Probe   *ProbeResult
	Issuer  string
}

func (e *CatalogError) Error() string { return e.Code + ": " + e.Message }

// catalogProbe is Probe, replaceable by tests.
var catalogProbe = Probe

// CreateFromCatalog runs the connection test on req.Def and stores it with its catalog
// reference when the test settles the server's OAuth and its issuer is on the host mcporigin
// observed. Any other outcome stores nothing.
func CreateFromCatalog(ctx context.Context, req CatalogRequest) (CatalogResult, error) {
	d, ref := req.Def, req.Ref
	if d.Transport != TransportHTTP || d.URL == "" {
		return CatalogResult{}, &CatalogError{Status: http.StatusBadRequest, Code: CatalogErrInvalid,
			Message: "a catalog add is a remote server"}
	}
	if strings.TrimSpace(ref.Registry) == "" || strings.TrimSpace(ref.Name) == "" || strings.TrimSpace(ref.Version) == "" ||
		ref.RemoteIndex < 0 || ref.URL != d.URL {
		return CatalogResult{}, &CatalogError{Status: http.StatusBadRequest, Code: CatalogErrInvalid,
			Message: "the catalog reference must name the registry, the server, its version and the remote whose URL the definition has"}
	}
	d.ID, d.Origin = "", OriginUser
	// Validated before the test, so a request the store would refuse sends nothing to the server.
	if err := Validate(d); err != nil {
		return CatalogResult{}, err
	}
	if err := refuseOwnCP(d); err != nil {
		return CatalogResult{}, err
	}
	res := catalogProbe(ctx, d)
	switch res.OAuthCheck {
	case OAuthCheckIssuer:
		if res.OAuth == nil || res.OAuth.Selected == "" {
			return CatalogResult{}, probeRefusal(res)
		}
	case OAuthCheckNone:
		if !res.OK {
			return CatalogResult{}, probeRefusal(res)
		}
	default:
		return CatalogResult{}, probeRefusal(res)
	}
	selected := ""
	if res.OAuth != nil {
		selected = res.OAuth.Selected
	}
	if res.OAuthCheck == OAuthCheckIssuer && !issuerHostsAgree(req.ObservedIssuer, selected) {
		p := res
		return CatalogResult{}, &CatalogError{Status: http.StatusConflict, Code: CatalogErrIssuerMismatch, Probe: &p, Issuer: selected,
			Message: "the server's authorization server is on another host than the one mcporigin observed"}
	}
	ref.Issuer, ref.NoOAuth = "", false
	if res.OAuthCheck == OAuthCheckIssuer {
		ref.Issuer = selected
		// A server that lists nothing without a token is signed in to; one that lists its
		// tools to anyone keeps the authentication the Control Plane chose.
		if !res.OK {
			d.Auth = AuthOAuth
		}
	} else {
		ref.NoOAuth = true
	}
	ref.AddedAt = time.Now().Unix()
	d.CatalogRef = &ref
	out, err := create(d)
	if err != nil {
		return CatalogResult{}, err
	}
	return CatalogResult{Server: out, Probe: res, EgressHosts: egressHosts(d.URL, res.OAuth)}, nil
}

func probeRefusal(res ProbeResult) *CatalogError {
	return &CatalogError{Status: http.StatusConflict, Code: CatalogErrProbe, Probe: &res,
		Message: "the connection test did not settle whether and where the server signs in; nothing was added"}
}

// issuerHostsAgree compares the issuer mcporigin observed with the one the test selected, by
// host only: mcporigin publishes issuers redacted, so a path may differ in form and never
// decides. Nothing observed, or a host that cannot be read on either side, is not compared and
// does not refuse.
func issuerHostsAgree(observed, selected string) bool {
	o, ok := issuerHostOf(observed)
	if !ok {
		return true
	}
	s, ok := issuerHostOf(selected)
	if !ok {
		return true
	}
	return o == s
}

// issuerHostOf is the issuer's host in the form the Control Plane compares: lower case, IDNA
// ASCII, without a port or a trailing dot (control-plane/internal/mcpcatalog issuerHost).
func issuerHostOf(issuer string) (string, bool) {
	if strings.TrimSpace(issuer) == "" {
		return "", false
	}
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" {
		return "", false
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if h == "" {
		return "", false
	}
	a, err := idna.Lookup.ToASCII(h)
	if err != nil || a == "" {
		return "", false
	}
	return a, true
}

// egressHosts lists, once each and in this order, the hosts of the remote, of the protected
// resource metadata, and of the selected authorization server's issuer, token endpoint and
// registration endpoint.
func egressHosts(remote string, rep *OAuthReport) []string {
	var out []string
	add := func(raw string) {
		h, ok := issuerHostOf(raw)
		if !ok {
			return
		}
		for _, x := range out {
			if x == h {
				return
			}
		}
		out = append(out, h)
	}
	add(remote)
	if rep != nil && rep.Selected != "" {
		add(rep.MetadataURL)
		add(rep.Selected)
		for _, s := range rep.Servers {
			if s.Issuer == rep.Selected {
				add(s.ep.token)
				add(s.ep.registration)
				break
			}
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// catalogIssuerCheck is the sign-in's check for a definition added from the catalog, run after
// discovery selected srvIssuer and before anything is registered or stored. nil when d has no
// catalog reference or its recorded issuer is the one selected now.
func catalogIssuerCheck(d ServerDef, srvIssuer string) *OAuthError {
	ref := d.CatalogRef
	if ref == nil {
		return nil
	}
	if !ref.NoOAuth && ref.Issuer != "" && issuerEquivalent(ref.Issuer, srvIssuer) {
		return nil
	}
	e := oerr(http.StatusConflict, OAuthErrCatalogIssuerChanged,
		"the server now signs in at another authorization server than when it was added from the catalog; confirm the new one first")
	e.Issuer = srvIssuer
	return e
}

// ConfirmCatalogIssuer records issuer as the authorization server of the catalog definition
// serverID, after the member saw it. Discovery runs again and must select that very issuer, so
// a confirmation cannot record one the server no longer uses.
func ConfirmCatalogIssuer(ctx context.Context, serverID, issuer string) (ServerDef, error) {
	d, err := Get(serverID)
	if err != nil {
		if err == ErrNotFound {
			return ServerDef{}, oerr(http.StatusNotFound, OAuthErrNotFound, "no such MCP server")
		}
		return ServerDef{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be read")
	}
	if d.Origin != OriginUser || d.CatalogRef == nil {
		return ServerDef{}, oerr(http.StatusBadRequest, OAuthErrNotCatalog, "the server was not added from the MCP catalog")
	}
	if _, ok := issuerUsable(issuer); !ok {
		return ServerDef{}, oerr(http.StatusBadRequest, OAuthErrBadRequest, "invalid issuer")
	}
	rep, ok := discoverForSignIn(ctx, d)
	if !ok || rep.Selected == "" {
		return ServerDef{}, oerr(http.StatusUnprocessableEntity, OAuthErrDiscovery, "the server's OAuth metadata could not be used")
	}
	if rep.Selected != issuer {
		e := oerr(http.StatusConflict, OAuthErrCatalogIssuerStale, "the server's authorization server is not the one confirmed; look again")
		e.Issuer = rep.Selected
		return ServerDef{}, e
	}
	var out ServerDef
	found := false
	if err := updateGrantSecrets(func(s *secrets.Data) error {
		for i := range s.MCP {
			m := &s.MCP[i]
			// The definition discovery ran on: an edit meanwhile (another URL drops the
			// reference) leaves nothing to confirm.
			if m.ID != serverID || m.CatalogRef == nil || m.URL != d.URL {
				continue
			}
			ref := *m.CatalogRef
			ref.Issuer, ref.NoOAuth = issuer, false
			m.CatalogRef = &ref
			m.UpdatedAt = nextUpdatedAt(m.UpdatedAt)
			out, found = *m, true
		}
		return nil
	}); err != nil {
		return ServerDef{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be written")
	}
	if !found {
		return ServerDef{}, oerr(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed meanwhile; try again")
	}
	return out, nil
}
