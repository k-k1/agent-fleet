package mcpreg

// Adding a server from the MCP catalog (ADR 0150 decision 5). The Control Plane picks the
// entry and judges it; the Agent runs the connection test, because only the member's workspace
// sees the server as the member's CLIs will, and records what the test selected. The add is
// reachable from the Control Plane alone: the Console's relay table has no route to it, so a
// member cannot store a catalog reference of their own making.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/idna"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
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
	// CatalogErrHeadersWithOAuth: the remote takes static headers and publishes OAuth metadata
	// as well. A catalog definition signs in by OAuth alone or by its headers alone, so neither
	// would be the server as published; nothing is stored.
	CatalogErrHeadersWithOAuth = "catalog_headers_with_oauth"
	// OAuthErrCatalogIssuerChangedTenant is OAuthErrCatalogIssuerChanged for a definition the
	// tenant distributes: the tenant's administrator confirms the new issuer, not the member.
	OAuthErrCatalogIssuerChangedTenant = "catalog_issuer_changed_tenant"
	// OAuthErrCatalogIssuerChanged: a sign-in to a definition added from the catalog found
	// another issuer than the add recorded, or an issuer where the add found no OAuth. Nothing
	// was registered or redirected; the member confirms the new issuer first.
	OAuthErrCatalogIssuerChanged = "catalog_issuer_changed"
	// OAuthErrCatalogIssuerStale: the issuer a confirmation names is not the one discovery
	// selects now. Nothing was recorded.
	OAuthErrCatalogIssuerStale = "catalog_issuer_stale"
	// OAuthErrNotCatalog: the definition was not added from the catalog (409: the request is
	// well formed, the definition is not one it applies to).
	OAuthErrNotCatalog = "not_catalog_server"
	// OAuthErrCatalogRefLost: the definition was added from the catalog and has lost its
	// reference (an older Agent rewrote the store). It is neither signed in to nor handed to a
	// session until the member removes it and adds it again.
	OAuthErrCatalogRefLost = "catalog_ref_lost"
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

// catalogProbe is Probe under the catalog's network rules (catalog_net.go), replaceable by tests.
var catalogProbe = func(ctx context.Context, d ServerDef) ProbeResult { return Probe(withCatalogNet(ctx), d) }

// ProbeCatalog tests d under the catalog's network rules, as the add does: the test of a stored
// definition added from the catalog must not reach what its add could not.
func ProbeCatalog(ctx context.Context, d ServerDef) ProbeResult { return catalogProbe(ctx, d) }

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
	res, selected, err := catalogTest(ctx, d)
	if err != nil {
		return CatalogResult{}, err
	}
	if res.OAuthCheck == OAuthCheckIssuer && !issuerHostsAgree(req.ObservedIssuer, selected) {
		p := res
		return CatalogResult{}, &CatalogError{Status: http.StatusConflict, Code: CatalogErrIssuerMismatch, Probe: &p, Issuer: selected,
			Message: "the server's authorization server is on another host than the one mcporigin observed"}
	}
	ref.Issuer, ref.NoOAuth, ref.Lost = "", false, false
	if res.OAuthCheck == OAuthCheckIssuer {
		ref.Issuer = selected
		// Signed in to through the Agent, even when the server lists some tools to anyone: the
		// relay is what keeps a CLI from meeting the challenge and signing in on its own,
		// at an issuer nobody confirmed.
		d.Auth = AuthOAuth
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

// catalogTest validates d as a catalog definition and runs the connection test under the
// catalog's network rules. It answers the test and the issuer it selected when the test settled
// the server's OAuth in a form a catalog definition can be stored in: an issuer with usable
// endpoints and no static headers, or no OAuth on a server that listed its tools. Anything else
// is a CatalogError (or Validate's error), and nothing was sent when d itself is refused.
func catalogTest(ctx context.Context, d ServerDef) (ProbeResult, string, error) {
	// Validated before the test, so a request the store would refuse sends nothing to the server.
	if err := Validate(d); err != nil {
		return ProbeResult{}, "", err
	}
	if err := refuseOwnCP(d); err != nil {
		return ProbeResult{}, "", err
	}
	res := catalogProbe(ctx, d)
	switch res.OAuthCheck {
	case OAuthCheckIssuer:
		if res.OAuth == nil || res.OAuth.Selected == "" || len(res.OAuth.Selected) > catalogIssuerMax {
			return res, "", probeRefusal(res)
		}
		// Stored as OAuth-only, so it must be signable: the endpoints StartOAuth needs are there.
		if !selectedEndpointsUsable(*res.OAuth) {
			p := res
			return res, "", &CatalogError{Status: http.StatusConflict, Code: OAuthErrEndpoints, Probe: &p, Issuer: res.OAuth.Selected,
				Message: "the authorization server's authorization or token endpoint is missing or not https"}
		}
		if len(d.Headers) > 0 {
			p := res
			return res, "", &CatalogError{Status: http.StatusConflict, Code: CatalogErrHeadersWithOAuth, Probe: &p, Issuer: res.OAuth.Selected,
				Message: "the server takes a header and OAuth sign-in both; add it by its URL instead"}
		}
		return res, res.OAuth.Selected, nil
	case OAuthCheckNone:
		if !res.OK {
			return res, "", probeRefusal(res)
		}
		return res, "", nil
	}
	return res, "", probeRefusal(res)
}

// CatalogProbeRequest is the Control Plane's test of a catalog remote for a definition it may
// store itself (a tenant's): the remote's URL, the header values to test it with, and the issuer
// mcporigin observed for it ("" when none).
type CatalogProbeRequest struct {
	URL            string            `json:"url"`
	Headers        map[string]string `json:"headers,omitempty"`
	ObservedIssuer string            `json:"observedIssuer,omitempty"`
}

// CatalogProbeResult is a settled test of a catalog remote: what a catalog reference made from
// it records (Issuer, or NoOAuth), the hosts the workspace dialled, and the comparison with
// mcporigin's observation. IssuerCompared is false when there was nothing to compare (no
// observation, no issuer, or a host that cannot be read): IssuerHostAgrees then says nothing.
type CatalogProbeResult struct {
	Probe            ProbeResult `json:"probe"`
	Issuer           string      `json:"issuer,omitempty"`
	NoOAuth          bool        `json:"noOAuth,omitempty"`
	IssuerCompared   bool        `json:"issuerCompared"`
	IssuerHostAgrees bool        `json:"issuerHostAgrees"`
	EgressHosts      []string    `json:"egressHosts"`
}

// catalogProbeName is the name the tested definition carries; it is never stored.
const catalogProbeName = "catalog-probe"

// ProbeFromCatalog runs the catalog add's test on a remote and stores nothing. It refuses what
// the add refuses, except an issuer on another host than mcporigin observed: the caller decides
// what that means for its own definition, so the comparison is answered instead.
func ProbeFromCatalog(ctx context.Context, req CatalogProbeRequest) (CatalogProbeResult, error) {
	if strings.TrimSpace(req.URL) == "" {
		return CatalogProbeResult{}, &CatalogError{Status: http.StatusBadRequest, Code: CatalogErrInvalid,
			Message: "a catalog probe names the remote's URL"}
	}
	d := ServerDef{Name: catalogProbeName, Transport: TransportHTTP, URL: req.URL, Headers: req.Headers, Origin: OriginTenant}
	res, selected, err := catalogTest(ctx, d)
	if err != nil {
		return CatalogProbeResult{}, err
	}
	out := CatalogProbeResult{Probe: res, Issuer: selected, NoOAuth: selected == "", EgressHosts: egressHosts(d.URL, res.OAuth)}
	if o, ok := issuerHostOf(req.ObservedIssuer); ok && selected != "" {
		if s, ok := issuerHostOf(selected); ok {
			out.IssuerCompared, out.IssuerHostAgrees = true, o == s
		}
	}
	return out, nil
}

// catalogIssuerMax bounds the issuer a catalog test selects. It is recorded in the reference and
// echoed in the answers, which have a size bound of their own; no real issuer comes near it.
const catalogIssuerMax = 2048

// dnsNameMax is the longest host name DNS can carry; a longer one is not an egress host.
const dnsNameMax = 253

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
		if !ok || len(h) > dnsNameMax {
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
	if ref.Lost {
		return oerr(http.StatusConflict, OAuthErrCatalogRefLost,
			"this server was added from the MCP catalog and has lost what the add recorded; remove it and add it again")
	}
	if !ref.NoOAuth && ref.Issuer != "" && issuerEquivalent(ref.Issuer, srvIssuer) {
		return nil
	}
	e := oerr(http.StatusConflict, OAuthErrCatalogIssuerChanged,
		"the server now signs in at another authorization server than when it was added from the catalog; confirm the new one first")
	if d.Origin == OriginTenant {
		e = oerr(http.StatusConflict, OAuthErrCatalogIssuerChangedTenant,
			"the server now signs in at another authorization server than when your administrator added it from the catalog; your administrator must confirm the new one")
	}
	e.Issuer = srvIssuer
	return e
}

// tenantCatalogRefValid reports whether the catalog reference a tenant distributes with d
// describes it: a complete entry for d's URL, and either the issuer the administrator's test
// selected on an OAuth definition or no OAuth on one without. Lost is the registry's own mark
// and never comes from the Control Plane.
func tenantCatalogRefValid(d ServerDef) bool {
	r := d.CatalogRef
	if r == nil || r.Lost || strings.TrimSpace(r.Registry) == "" || strings.TrimSpace(r.Name) == "" ||
		strings.TrimSpace(r.Version) == "" || r.RemoteIndex < 0 || r.PinGen < 0 || r.URL != d.URL {
		return false
	}
	if r.NoOAuth {
		return r.Issuer == "" && d.Auth != AuthOAuth
	}
	_, ok := issuerUsable(r.Issuer)
	return ok && d.Auth == AuthOAuth
}

// catalogIssuerMoved reports whether next records another authorization server than prev: another
// issuer, or no OAuth on one side only. A definition that gains a reference has moved unless it
// keeps nothing to compare (it then had no grant made under a check).
func catalogIssuerMoved(prev, next *secrets.MCPCatalogRef) bool {
	if next == nil {
		return false
	}
	if prev == nil {
		return true
	}
	// Another pin generation is a move even at the same issuer: the pin went elsewhere and back.
	if prev.PinGen != next.PinGen {
		return true
	}
	if prev.NoOAuth || next.NoOAuth {
		return prev.NoOAuth != next.NoOAuth
	}
	return !issuerEquivalent(prev.Issuer, next.Issuer)
}

// defsChanged lists, sorted, the ids of the definitions of prev that next removes, or whose URL,
// sign-in, catalog reference or tenant client it changes: what a sign-in or a bearer in flight was
// checked against.
func defsChanged(prev, next []ServerDef) []string {
	now := make(map[string]ServerDef, len(next))
	for _, d := range next {
		now[d.ID] = d
	}
	var out []string
	for _, p := range prev {
		n, ok := now[p.ID]
		if !ok || p.URL != n.URL || p.Auth != n.Auth || !reflect.DeepEqual(p.CatalogRef, n.CatalogRef) ||
			!reflect.DeepEqual(p.OAuthClient, n.OAuthClient) {
			out = append(out, p.ID)
		}
	}
	sort.Strings(out)
	return out
}

// keepCatalogPins keeps the reference pins holds for a definition the new answer carries at the
// same URL without one: the Control Plane clears a reference only with a URL change, so its absence
// is an incomplete or older answer, and taking it as plain would let grants at any issuer serve
// the server again. The definition is then checked with the kept reference and dropped when it no
// longer fits (its sign-in changed); dropped counts those. A definition never pinned stays plain.
func keepCatalogPins(pins map[string]secrets.MCPCatalogRef, next []ServerDef) (kept []ServerDef, dropped int) {
	for _, n := range next {
		if p, ok := pins[n.ID]; ok && n.CatalogRef == nil && sameURL(p.URL, n.URL) {
			ref := p
			n.CatalogRef = &ref
			if !tenantCatalogRefValid(n) {
				dropped++
				continue
			}
		}
		kept = append(kept, n)
	}
	return kept, dropped
}

// cachedPins are the pins c holds, with the references of its definitions (a cache written
// before it kept pins has only those).
func cachedPins(c tenantCache) map[string]secrets.MCPCatalogRef {
	out := make(map[string]secrets.MCPCatalogRef, len(c.Pins)+len(c.Servers))
	for id, r := range c.Pins {
		out[id] = r
	}
	for _, d := range c.Servers {
		if d.CatalogRef != nil {
			out[d.ID] = *d.CatalogRef
		}
	}
	return out
}

// nextPins are the pins once servers is the set in force: a definition with a reference sets its
// pin, one at another URL than its pin clears it, and an absent one keeps it.
func nextPins(pins map[string]secrets.MCPCatalogRef, servers []ServerDef) map[string]secrets.MCPCatalogRef {
	for _, d := range servers {
		switch p, ok := pins[d.ID]; {
		case d.CatalogRef != nil:
			r := *d.CatalogRef
			r.Lost = false
			pins[d.ID] = r
		case ok && !sameURL(p.URL, d.URL):
			delete(pins, d.ID)
		}
	}
	if len(pins) == 0 {
		return nil
	}
	return pins
}

// selectedEndpointsUsable reports whether the authorization server rep selected has the
// authorization and token endpoints a sign-in needs (StartOAuth's own check).
func selectedEndpointsUsable(rep OAuthReport) bool {
	for _, s := range rep.Servers {
		if s.Valid && s.Issuer == rep.Selected {
			return endpointUsable(s.ep.authorization) && endpointUsable(s.ep.token)
		}
	}
	return false
}

// defStillAt reports, as an OAuthError, whether the definition d is still what a sign-in
// prepared from it assumed: the same URL, sign-in, catalog reference and tenant client (a
// catalog definition signs in by OAuth only), and a catalog reference records issuer. Called under
// the definition's gate, right before the request it allows.
func defStillAt(d ServerDef, issuer string) *OAuthError {
	cur, err := Get(d.ID)
	if err != nil || cur.URL != d.URL || cur.Auth != d.Auth || !reflect.DeepEqual(cur.CatalogRef, d.CatalogRef) ||
		!reflect.DeepEqual(cur.OAuthClient, d.OAuthClient) || (cur.CatalogRef != nil && cur.Auth != AuthOAuth) {
		return oerr(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed while the sign-in was being prepared; try again")
	}
	return catalogIssuerCheck(cur, issuer)
}

// pendingSameKind reports whether the sign-in p's server is still there and still is, or is not,
// a catalog definition, as when p was prepared.
func pendingSameKind(p *pendingAuth) bool {
	d, err := Get(p.serverID)
	return err == nil && (d.CatalogRef != nil) == p.catalog
}

// pinAllows reports whether d's catalog reference, if it has one, lets a grant made at issuer
// serve it (grantApplies' rule): a definition without one takes any issuer.
func pinAllows(d ServerDef, issuer string) bool {
	r := d.CatalogRef
	return r == nil || (!r.Lost && !r.NoOAuth && issuerEquivalent(r.Issuer, issuer))
}

// ConfirmCatalogIssuer records issuer as the authorization server of the catalog definition
// serverID, after the member saw it. Discovery runs again and must select that very issuer, so
// a confirmation cannot record one the server no longer uses.
//
// The record is made under the server's sign-in lock, the one CompleteOAuth stores a grant under,
// and its catalog gate (no registration, exchange or renewal is between its check and its request
// meanwhile), and only on the definition discovery ran on (same URL, same reference, same
// version): a confirmation never undoes an edit or another confirmation made meanwhile. Sign-ins
// in flight end, and grants made at any other issuer go: they were made where the member no
// longer confirms. A definition the add found no OAuth for becomes an OAuth definition.
func ConfirmCatalogIssuer(ctx context.Context, serverID, issuer string) (ServerDef, error) {
	d, err := Get(serverID)
	if err != nil {
		if err == ErrNotFound {
			return ServerDef{}, oerr(http.StatusNotFound, OAuthErrNotFound, "no such MCP server")
		}
		return ServerDef{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be read")
	}
	if d.Origin != OriginUser || d.CatalogRef == nil {
		return ServerDef{}, oerr(http.StatusConflict, OAuthErrNotCatalog, "the server was not added from the MCP catalog")
	}
	if d.CatalogRef.Lost {
		return ServerDef{}, catalogIssuerCheck(d, "")
	}
	if _, ok := issuerUsable(issuer); !ok {
		return ServerDef{}, oerr(http.StatusBadRequest, OAuthErrBadRequest, "invalid issuer")
	}
	rep, ok := discoverForSignIn(ctx, d)
	if !discoveryAnswered(rep, ok) {
		return ServerDef{}, oerr(http.StatusUnprocessableEntity, OAuthErrDiscovery,
			"the server's OAuth metadata could not be read; try again")
	}
	if rep.Selected != issuer {
		// Discovery answered and selects another issuer, or none: what the member saw is stale.
		e := oerr(http.StatusConflict, OAuthErrCatalogIssuerStale, "the server's authorization server is not the one confirmed; look again")
		e.Issuer = rep.Selected
		return ServerDef{}, e
	}
	if !selectedEndpointsUsable(rep) {
		e := oerr(http.StatusUnprocessableEntity, OAuthErrEndpoints, "the authorization server's authorization or token endpoint is missing or not https")
		e.Issuer = issuer
		return ServerDef{}, e
	}
	mu := lockFor(serverLockKey(serverID))
	mu.Lock()
	defer mu.Unlock()
	gw := catalogGate(serverID).write()
	defer gw.done()
	var out ServerDef
	err = editDefs("", func(s *secrets.Data) error {
		for i := range s.MCP {
			m := &s.MCP[i]
			if m.ID != serverID {
				continue
			}
			if m.CatalogRef == nil || m.URL != d.URL || m.UpdatedAt != d.UpdatedAt || !reflect.DeepEqual(*m.CatalogRef, *d.CatalogRef) {
				return errNotStored
			}
			ref := *m.CatalogRef
			ref.Issuer, ref.NoOAuth = issuer, false
			m.CatalogRef = &ref
			// A definition the add found no OAuth for signs in from now on. Its static headers go:
			// an OAuth definition takes none (Validate), and the sign-in is its credential.
			m.Auth, m.Headers = AuthOAuth, nil
			m.UpdatedAt = nextUpdatedAt(m.UpdatedAt)
			out = *m
			kept := s.MCPOAuth[:0]
			for _, g := range s.MCPOAuth {
				if _, member := grantMember(&g, serverID); member && g.Group == "" && !issuerEquivalent(g.Issuer, issuer) {
					continue
				}
				kept = append(kept, g)
			}
			s.MCPOAuth = kept
			return nil
		}
		return errNotStored
	})
	if errors.Is(err, errNotStored) {
		return ServerDef{}, oerr(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed meanwhile; try again")
	}
	if err != nil {
		return ServerDef{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be written")
	}
	gw.changed = true
	dropPendingFor(serverID, "")
	return out, nil
}

// catalogGates hold, per definition, the requests whose target an issuer confirmation or a
// definition change would make wrong: a sign-in's registration and code exchange, a renewal, and a
// bearer sent to the server (sendFenced). Each takes the read side from its last check of the
// definition until its request has returned (for a bearer, until the request's headers are
// written); a confirmation, an edit, a removal and a tenant poll that changes the definition take
// the write side, so none of them can land between a check and the request it allowed. Every
// definition has one, whatever the snapshot a reader started from: a tenant poll can turn a plain
// definition into a catalog one, so a reader cannot know from an earlier read that it needs none.
//
// A write side that changed the definition bumps the gate's generation when it is released. A
// sign-in records the generation it was checked at and is stored only while it is unchanged: a
// confirmation that went away and came back to the same issuer, or an edit that kept the URL's
// normalised form, still ends it; a write that failed changes nothing and ends nothing.
//
// Lock order: the server's sign-in lock, then the grant locks, then a gate; a gate is held with
// nothing taken under it but the store and staleMu (catalog_pin.go), a leaf that takes nothing
// itself: a sign-in makes its pin record under the gate, so a poll's sweep cannot run first. A reader that goes on to take the sign-in lock or a grant
// lock releases it first (StartOAuth before putPendingCurrent, CompleteOAuth before storing the
// grant, where it takes the gate again after both).
var (
	catalogGatesMu sync.Mutex
	catalogGates   = map[string]*catalogGateT{}
)

type catalogGateT struct {
	sync.RWMutex
	gen uint64 // read under the read side, bumped under the write side

	// sends are the bearer sends (sendFenced) still waiting for their answer's headers under the
	// read side, each with what cuts it; writers counts the write sides wanted or held. A write
	// side cuts every such send before it waits, so one server that never answers cannot hold a
	// change of its definition, and with it a tenant poll, for ever.
	sendMu  sync.Mutex
	sends   map[*int]func()
	writers int
}

// gateWrite is a held write side. Set changed once the write it guards is made; done releases it,
// bumping the generation only then.
type gateWrite struct {
	g       *catalogGateT
	changed bool
}

func (w *gateWrite) done() {
	if w.changed {
		w.g.gen++
	}
	w.g.Unlock()
	w.g.sendMu.Lock()
	w.g.writers--
	w.g.sendMu.Unlock()
}

// write takes the write side, cutting first the bearer sends still waiting for their answer: they
// were checked against the definition this write may change, and a send that never answers would
// otherwise keep the write waiting with no bound. A call already streaming its answer is not cut.
func (g *catalogGateT) write() *gateWrite {
	g.sendMu.Lock()
	g.writers++
	for _, cut := range g.sends {
		cut()
	}
	g.sendMu.Unlock()
	g.Lock()
	return &gateWrite{g: g}
}

func catalogGate(serverID string) *catalogGateT {
	catalogGatesMu.Lock()
	defer catalogGatesMu.Unlock()
	g, ok := catalogGates[serverID]
	if !ok {
		g = &catalogGateT{}
		catalogGates[serverID] = g
	}
	return g
}

// pendingGateCurrent reports whether the sign-in p was prepared at gate's current generation and
// its server is still the kind of definition it was. Called under gate's read side.
func pendingGateCurrent(gate *catalogGateT, p *pendingAuth) bool {
	return gate.gen == p.catalogGen && pendingSameKind(p)
}

// discoveryAnswered reports whether a sign-in discovery got the server's answer: a
// protected-resource metadata document was read (whatever it then said). Anything short of that
// (no document found, one that could not be fetched or decoded) is a failed discovery, which says
// nothing about whether an issuer is still current.
func discoveryAnswered(rep OAuthReport, ok bool) bool {
	if !ok {
		return false
	}
	for _, p := range rep.Problems {
		if p.Code == OAuthProblemPRMUnreachable || p.Code == OAuthProblemPRMInvalid {
			return false
		}
	}
	return true
}

// beforeFencedSend runs as sendFenced starts, before its check: a seam for the tests, which
// change the definition there. Production value only.
var beforeFencedSend = func(string) {}

// fencedSendChecked runs once sendFenced's check passed, before the send is registered: a seam for
// the tests, which start a change there.
var fencedSendChecked = func(string) {}

// errGrantMoved: the sign-in a bearer belongs to no longer serves its definition as it is now.
var errGrantMoved = errors.New("mcp oauth: the sign-in or the definition changed before the call was sent")

// sendFenced sends req, which carries the bearer of serverID's sign-in gen issued for resource,
// only while that sign-in is still the one serving the definition as it is now (a confirmation or
// a tenant poll may have pinned it to another issuer since the token was chosen). The check and
// the send are one step under the definition's gate, held until the response's headers or the
// error are back: the transport hands the headers to a buffer that is flushed later, and it may
// retry on another connection, so no earlier point is known to have put the bearer on the wire.
// A body or a stream is read without the gate. The client is the catalog one when the definition
// read under the gate has a catalog reference.
//
// A change of the definition does not wait for the answer: its write side cuts the send (write),
// and a send that finds one wanted is not made. errGrantMoved then, as when the check fails;
// nothing is sent after a change.
func sendFenced(req *http.Request, serverID, gen, resource string, plain, catalog *http.Client, checks ...func() error) (*http.Response, error) {
	beforeFencedSend(serverID)
	gate := catalogGate(serverID)
	gate.RLock()
	defer gate.RUnlock()
	data, _, d, err := grantLoad(serverID)
	if err != nil {
		return nil, errGrantMoved
	}
	g := findGrantFor(data, d)
	if g == nil || grantGeneration(g) != gen {
		return nil, errGrantMoved
	}
	if r, ok := grantResource(g, d); !ok || r != resource || !relayBound(r, req.URL) {
		return nil, errGrantMoved
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return nil, err
		}
	}
	client := plain
	if d.CatalogRef != nil {
		client = catalog
	}
	fencedSendChecked(serverID)
	ctx, cancel := context.WithCancel(req.Context())
	var cut atomic.Bool
	key := new(int)
	// A write side that started after the check above found nothing to cut: the send is not made.
	gate.sendMu.Lock()
	if gate.writers > 0 {
		gate.sendMu.Unlock()
		cancel()
		return nil, errGrantMoved
	}
	if gate.sends == nil {
		gate.sends = map[*int]func(){}
	}
	gate.sends[key] = func() { cut.Store(true); cancel() }
	gate.sendMu.Unlock()
	resp, err := client.Do(req.WithContext(ctx))
	gate.sendMu.Lock()
	delete(gate.sends, key)
	gate.sendMu.Unlock()
	if err != nil {
		cancel()
		if cut.Load() {
			return nil, errGrantMoved
		}
		return nil, err
	}
	resp.Body = cancelOnClose{resp.Body, cancel}
	return resp, nil
}

// cancelOnClose ends the send's context once its body is closed.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// catalogOpen reports whether d is a catalog definition the add found no OAuth for, reached
// without a credential: the relay forwards it with its static headers and keeps any later
// challenge from the CLI (relayOpenExchange).
func catalogOpen(d ServerDef) bool {
	r := d.CatalogRef
	return d.Transport == TransportHTTP && r != nil && !r.Lost && r.NoOAuth && d.Auth != AuthOAuth
}

func catalogRefLost(d ServerDef) bool { return d.CatalogRef != nil && d.CatalogRef.Lost }

// --- the record of catalog definitions ---------------------------------------
//
// The reference lives in the encrypted store, which an older Agent rewrites without the fields
// it does not know: after a rollback and a new upgrade the definition would be there with no
// reference, a plain definition whose sign-in nobody checks. The ids the catalog add created are
// therefore also kept in a file of their own that no older Agent writes. A user definition listed
// there without a reference has lost it: compose marks it Lost, and it fails closed.
//
// Every failure leaves the record wider, never narrower: an id is added inside the store
// transaction that creates the definition, before the store is written, and removed only after
// the transaction that deletes or re-points it has been written. A crash or a failed write in
// between leaves an id with no definition (harmless, ids are never reused) or a re-pointed
// definition still listed (it reads as lost; the member adds it again). A record that cannot be
// read is never written over.

var catalogIDsMu sync.Mutex

func catalogIDsPath() string { return filepath.Join(paths.AgentConfigDir(), "mcp-catalog-ids.json") }

type catalogIDs struct {
	IDs []string `json:"ids"`
}

// readCatalogIDs reads the record; a missing file is an empty one, anything else unreadable is an
// error.
func readCatalogIDs() (map[string]bool, error) {
	out := map[string]bool{}
	b, err := os.ReadFile(catalogIDsPath())
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var c catalogIDs
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("the MCP catalog record is unreadable: %w", err)
	}
	// Every writer writes an array, an empty one too: null, {} or {"ids":null} is not a record.
	if c.IDs == nil {
		return nil, errors.New("the MCP catalog record has no list of ids")
	}
	for _, id := range c.IDs {
		out[id] = true
	}
	return out, nil
}

// loadCatalogIDs is readCatalogIDs for the registry, which cannot fail. known is false when the
// record exists and cannot be read (logged): then no definition's origin can be told, and compose
// treats every remote user definition without a reference as lost. No write goes through until
// the record is readable again.
func loadCatalogIDs() (ids map[string]bool, known bool) {
	catalogIDsMu.Lock()
	defer catalogIDsMu.Unlock()
	ids, err := readCatalogIDs()
	if err != nil {
		log.Printf("mcp catalog: %v (%s); remote definitions without a catalog reference are held until it is readable", err, catalogIDsPath())
		return map[string]bool{}, false
	}
	return ids, true
}

func saveCatalogIDs(ids map[string]bool) error {
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	sort.Strings(list)
	b, err := json.Marshal(catalogIDs{IDs: list})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(catalogIDsPath()), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(catalogIDsPath(), b, 0o600)
}

// markCatalogID records id as a catalog definition, inside the store transaction that creates
// it, so a definition is never stored unrecorded.
func markCatalogID(id string) error {
	catalogIDsMu.Lock()
	defer catalogIDsMu.Unlock()
	ids, err := readCatalogIDs()
	if err != nil {
		return err
	}
	if ids[id] {
		return nil
	}
	ids[id] = true
	return saveCatalogIDs(ids)
}

// unmarkCatalogID forgets id, after the store write that deleted it or made it a plain definition
// has succeeded. A failure leaves the id recorded (logged): the definition reads as lost, closed.
func unmarkCatalogID(id string) {
	catalogIDsMu.Lock()
	defer catalogIDsMu.Unlock()
	ids, err := readCatalogIDs()
	if err == nil && ids[id] {
		delete(ids, id)
		err = saveCatalogIDs(ids)
	}
	if err != nil {
		log.Printf("mcp catalog: %s stays recorded: %v", id, err)
	}
}
