package mcpreg

// OAuth discovery for the connection test (ADR 0119 decisions 2, 3 and 8). A 401 from the
// server is not always "wrong credentials": hosted MCP servers answer it to every client
// that has not signed in. The probe therefore reads what the server offers and reports it,
// without signing in. The order and the refusals follow the MCP authorization specification:
//
//   - the Protected Resource Metadata (RFC 9728) comes from the challenge's resource_metadata,
//     else from the well-known URL with the path, then the root;
//   - its `resource` must be the registered URL in canonical form, otherwise the document is
//     about some other resource and nothing in it is used;
//   - the authorization server's metadata is fetched in the fixed order (RFC 8414 path
//     insertion, OIDC path insertion, OIDC path appending) and a document whose `issuer`
//     differs byte-for-byte from the issuer the URL was built from is refused, with the one
//     allowance issuerEquivalent names.
//
// Every metadata request is a bare GET: the definition's static headers go to the MCP server
// only, never to a host the server's own documents point at.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// maxMetadataBody bounds one metadata document. Real ones are a few KB; an endless body
	// from a hostile host would otherwise sit in memory for the whole probe.
	maxMetadataBody = 256 << 10
	// metadataTimeout bounds one metadata request, inside the probe's overall deadline, so a
	// single black-holed host cannot eat the whole budget before the others are tried.
	metadataTimeout = 4 * time.Second
	maxMetadataHops = 3 // same-origin redirects followed for one metadata URL
	// maxAuthServers caps how many entries of `authorization_servers` are examined.
	maxAuthServers = 3
	maxListEntries = 32 // scopes reported per list
)

// Problem codes of an OAuth report. They are the wire contract with the Console, which maps
// each one to its own text; add, never rename.
const (
	OAuthProblemPRMUnreachable   = "prm_unreachable"
	OAuthProblemPRMInvalid       = "prm_invalid"
	OAuthProblemPRMResource      = "prm_resource_mismatch"
	OAuthProblemNoAuthServers    = "prm_no_authorization_servers"
	OAuthProblemASIssuerUnusable = "as_issuer_unusable"
	OAuthProblemASUnreachable    = "as_unreachable"
	OAuthProblemASInvalid        = "as_invalid"
	OAuthProblemASIssuerMismatch = "as_issuer_mismatch"
	OAuthProblemASNoS256         = "as_no_s256"
)

// Client registration paths an authorization server advertises (ADR 0119 decision 3).
const (
	OAuthRegCIMD = "cimd"
	OAuthRegDCR  = "dcr"
)

// OAuthReport is what the connection test learned from an OAuth-protected server.
type OAuthReport struct {
	// Required is true whenever the server was recognised as OAuth-protected, even when the
	// discovery then failed: Problems say how far it got.
	Required    bool   `json:"required"`
	Resource    string `json:"resource,omitempty"`    // the registered URL in canonical form
	MetadataURL string `json:"metadataUrl,omitempty"` // where the protected-resource metadata came from
	// ChallengedScope is the `scope` of the 401 challenge, which is authoritative for the
	// first authorization request.
	ChallengedScope string `json:"challengedScope,omitempty"`
	// ScopesSupported is the protected-resource metadata's `scopes_supported`.
	ScopesSupported []string `json:"scopesSupported,omitempty"`
	// Servers lists the authorization servers examined, in the metadata's order.
	Servers []OAuthServer `json:"servers,omitempty"`
	// Selected is the issuer of the first server that validated; empty when none did.
	Selected string         `json:"selected,omitempty"`
	Problems []OAuthProblem `json:"problems,omitempty"`

	// prmScopes is the PRM's scopes_supported uncapped, for the first authorization request.
	prmScopes []string
}

// OAuthServer is one authorization server's validated offer.
type OAuthServer struct {
	Issuer      string `json:"issuer"`
	MetadataURL string `json:"metadataUrl,omitempty"`
	// Valid means the document was fetched, its issuer matched and it offers S256. Once the
	// document is fetched, Issuer is the issuer it states: that is what the authorization
	// response's iss is compared with, and what the grant is stored under.
	Valid bool `json:"valid"`
	// Registration lists the client registration paths on offer: "cimd" (client ID metadata
	// documents), "dcr" (a registration endpoint). Empty means neither.
	Registration []string `json:"registration"`
	S256         bool     `json:"s256"`
	// IssParam is `authorization_response_iss_parameter_supported` (RFC 9207).
	IssParam        bool     `json:"issParam"`
	ScopesSupported []string `json:"scopesSupported,omitempty"`

	// ep is what sign-in needs beyond the report; it never reaches the wire.
	ep asEndpoints
	// rootSlash marks a server that validated only through issuerEquivalent's root "/"
	// allowance. Selection ranks it after every exactly matching server, so a PRM that lists
	// such an issuer before one that already worked keeps signing in where it did.
	rootSlash bool
}

// asEndpoints are the parts of a validated authorization-server document the sign-in flow
// uses. asScopes is not capped like ScopesSupported: "offline_access" must be found wherever
// the AS lists it.
type asEndpoints struct {
	authorization, token, revocation, registration string
	tokenAuthMethods                               []string
	asScopes                                       []string
}

// OAuthProblem is one validation failure, identified by a stable Code.
type OAuthProblem struct {
	Code   string `json:"code"`
	Issuer string `json:"issuer,omitempty"` // the authorization server it concerns, if any
	Detail string `json:"detail,omitempty"`
}

// bearerChallenge is one `Bearer` challenge of a WWW-Authenticate header.
type bearerChallenge struct {
	resourceMetadata string
	scope            string
	// errCode is the `error` parameter (RFC 6750 §3), e.g. insufficient_scope.
	errCode string
}

// parseBearerChallenges extracts every Bearer challenge from the WWW-Authenticate header
// values. It tolerates what servers really send: several challenges in one header or in
// several headers, any case for the scheme and parameter names, quoted or bare values, and
// stray whitespace and commas. Other schemes are skipped over.
func parseBearerChallenges(values []string) []bearerChallenge {
	var out []bearerChallenge
	for _, v := range values {
		out = append(out, parseChallengeLine(v)...)
	}
	return out
}

func isTokenChar(c byte) bool {
	switch {
	case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func parseChallengeLine(s string) []bearerChallenge {
	var out []bearerChallenge
	cur := -1 // index in out of the Bearer challenge being filled; -1 for another scheme
	i := 0
	skip := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == ',') {
			i++
		}
	}
	token := func() string {
		st := i
		for i < len(s) && isTokenChar(s[i]) {
			i++
		}
		return s[st:i]
	}
	for {
		skip()
		if i >= len(s) {
			return out
		}
		word := token()
		if word == "" {
			i++ // a byte that belongs to nothing; step over it
			continue
		}
		j := i
		for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
			j++
		}
		if j < len(s) && s[j] == '=' {
			// word=value: a parameter of the current challenge. A token68 tail ("abc==")
			// lands here too and is harmless: the name matches nothing we read.
			i = j + 1
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			var val string
			if i < len(s) && s[i] == '"' {
				i++
				var b strings.Builder
				for i < len(s) && s[i] != '"' {
					if s[i] == '\\' && i+1 < len(s) {
						i++
					}
					b.WriteByte(s[i])
					i++
				}
				i++ // closing quote
				val = b.String()
			} else {
				st := i
				for i < len(s) && s[i] != ',' && s[i] != ' ' && s[i] != '\t' {
					i++
				}
				val = s[st:i]
			}
			if cur >= 0 {
				switch strings.ToLower(word) {
				case "resource_metadata":
					out[cur].resourceMetadata = val
				case "scope":
					out[cur].scope = val
				case "error":
					out[cur].errCode = val
				}
			}
			continue
		}
		// A bare word is a new scheme.
		if strings.EqualFold(word, "bearer") {
			out = append(out, bearerChallenge{})
			cur = len(out) - 1
		} else {
			cur = -1
		}
	}
}

// pickChallenge chooses the Bearer challenge to act on: the first that names a
// resource_metadata, else the first. Scope comes from the chosen one, falling back to any
// Bearer challenge that carries one.
func pickChallenge(cs []bearerChallenge) (c bearerChallenge, ok bool) {
	if len(cs) == 0 {
		return c, false
	}
	c = cs[0]
	for _, x := range cs {
		if x.resourceMetadata != "" {
			c = x
			break
		}
	}
	if c.scope == "" {
		for _, x := range cs {
			if x.scope != "" {
				c.scope = x.scope
				break
			}
		}
	}
	return c, true
}

// canonicalResource is the registered URL in the form RFC 8707 / RFC 9728 compare: lower-case
// scheme and host, default port dropped, no fragment. A bare "/" path is the root and is
// written with no path at all.
func canonicalResource(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	path := u.EscapedPath()
	if path == "/" {
		path = ""
	}
	out := strings.ToLower(u.Scheme) + "://" + host + path
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	return out, true
}

// resourceMatches reports whether a PRM `resource` is the registered URL. The comparison is
// exact against the canonical form; the one allowance is the root URL written with its "/".
func resourceMatches(prmResource, canonical string) bool {
	if prmResource == canonical {
		return true
	}
	u, err := url.Parse(canonical)
	return err == nil && u.Path == "" && u.RawQuery == "" && prmResource == canonical+"/"
}

// issuerUsable reports whether an issuer identifier may be used to build metadata URLs:
// https (plain http only for a loopback host, where tests and local servers live), a host,
// and no query or fragment (RFC 8414 §2).
func issuerUsable(issuer string) (*url.URL, bool) {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || strings.Contains(issuer, "#") {
		return nil, false
	}
	switch u.Scheme {
	case "https":
		return u, true
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return u, true
		}
	}
	return nil, false
}

// issuerEquivalent reports whether the issuer an authorization server's metadata states is the
// issuer it was fetched for (ADR 0146 decision 2). It is byte equality with one allowance: an
// http(s) URL whose path is exactly "/" equals the same URL with an empty path (RFC 3986 §6.2.3).
// Google's protected resource metadata names "https://accounts.google.com/" while its OIDC
// document says "https://accounts.google.com". Nothing else is normalized: case, ports,
// percent-encoding and a "/" after a longer path stay significant, so "https://as/t/" is not
// "https://as/t".
func issuerEquivalent(a, b string) bool {
	if a == b {
		return true
	}
	short, long := a, b
	if len(short) > len(long) {
		short, long = long, short
	}
	if long != short+"/" || strings.ContainsAny(short, "?#") {
		return false
	}
	u, err := url.Parse(short)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" &&
		u.User == nil && u.Opaque == "" && u.Path == "" && u.RawPath == ""
}

// metadataURLUsable is the gate before any metadata request leaves the process: https, or
// plain http for a loopback host only, and no userinfo. A plain-http document could be altered
// on the path, and the PRM or AS metadata is exactly what decides which server gets trusted.
func metadataURLUsable(u *url.URL, parseErr error) bool {
	if parseErr != nil || u.Host == "" || u.User != nil {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHost(u.Hostname()))
}

func isLoopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// prmCandidates are the protected-resource metadata URLs to try when the challenge named
// none (RFC 9728 §3.1): the well-known URL inserted between the host and the resource's path
// and query, then the root form. Only a lone "/" right after the host is dropped; the rest of
// the path, including a trailing "/", is kept as is.
func prmCandidates(resource string) []string {
	u, err := url.Parse(resource)
	if err != nil {
		return nil
	}
	origin := u.Scheme + "://" + u.Host
	const wk = "/.well-known/oauth-protected-resource"
	path := u.EscapedPath()
	if path == "/" {
		path = ""
	}
	if path == "" && u.RawQuery == "" {
		return []string{origin + wk}
	}
	with := origin + wk + path
	if u.RawQuery != "" {
		with += "?" + u.RawQuery
	}
	return []string{with, origin + wk}
}

// asCandidates are the authorization-server metadata URLs for an issuer, in the order the
// MCP specification fixes. A trailing "/" of the issuer's path is dropped for building the
// URL only; the issuer itself is compared untouched.
func asCandidates(issuer *url.URL) []string {
	origin := issuer.Scheme + "://" + issuer.Host
	path := strings.TrimRight(issuer.EscapedPath(), "/")
	if path == "" {
		return []string{
			origin + "/.well-known/oauth-authorization-server",
			origin + "/.well-known/openid-configuration",
		}
	}
	return []string{
		origin + "/.well-known/oauth-authorization-server" + path,
		origin + "/.well-known/openid-configuration" + path,
		origin + path + "/.well-known/openid-configuration",
	}
}

var (
	errMetadataStatus      = errors.New("unexpected status")
	errRedirectRefused     = errors.New("redirect refused")
	errMetadataURLUnusable = errors.New("metadata URL must be https (http only for a loopback host) without credentials")
	errMetadataTooLarge    = errors.New("metadata document too large")
)

// metadataStatusError is a metadata GET answered with a status other than 200.
type metadataStatusError struct{ code int }

func (e *metadataStatusError) Error() string {
	return fmt.Sprintf("%v: HTTP %d", errMetadataStatus, e.code)
}
func (e *metadataStatusError) Unwrap() error { return errMetadataStatus }

// metadataGetter fetches metadata documents with a bare GET: no static headers, no cookies,
// the process's default transport (the same egress as the probe itself), and redirects only
// within the origin the request started at.
type metadataGetter struct{}

func (metadataGetter) get(ctx context.Context, raw string, out any) error {
	start, err := url.Parse(raw)
	if !metadataURLUsable(start, err) {
		return errMetadataURLUnusable
	}
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	client := &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > maxMetadataHops {
			return fmt.Errorf("%w: too many redirects", errRedirectRefused)
		}
		if r.URL.Scheme != start.Scheme || r.URL.Host != start.Host {
			return fmt.Errorf("%w: redirect leaves %s://%s", errRedirectRefused, start.Scheme, start.Host)
		}
		return nil
	}}
	if catalogNet(ctx) {
		client.Transport = catalogTransport(nil)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &metadataStatusError{code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBody+1))
	if err != nil {
		return err
	}
	if len(body) > maxMetadataBody {
		return fmt.Errorf("%w: larger than %d bytes", errMetadataTooLarge, maxMetadataBody)
	}
	return json.Unmarshal(body, out)
}

type protectedResourceMeta struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type authServerMeta struct {
	Issuer                        string   `json:"issuer"`
	RegistrationEndpoint          string   `json:"registration_endpoint"`
	CIMDSupported                 bool     `json:"client_id_metadata_document_supported"`
	CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
	IssParameterSupported         bool     `json:"authorization_response_iss_parameter_supported"`
	ScopesSupported               []string `json:"scopes_supported"`
	AuthorizationEndpoint         string   `json:"authorization_endpoint"`
	TokenEndpoint                 string   `json:"token_endpoint"`
	RevocationEndpoint            string   `json:"revocation_endpoint"`
	TokenEndpointAuthMethods      []string `json:"token_endpoint_auth_methods_supported"`
}

func capList(l []string) []string {
	if len(l) > maxListEntries {
		l = l[:maxListEntries]
	}
	return l
}

// probeOAuth runs the discovery for a 401 answer from the server at serverURL, or for a server
// that answered without credentials (an empty header). ok is false when the answer does not
// look like an OAuth challenge at all (no Bearer challenge naming metadata and no
// protected-resource metadata at the well-known URLs), in which case the caller reports the
// plain 401, or the plain success, as before.
func probeOAuth(ctx context.Context, serverURL string, header http.Header) (OAuthReport, bool) {
	rep, ok, _ := probeOAuthSettled(ctx, serverURL, header)
	return rep, ok
}

// probeOAuthSettled is probeOAuth, and also says whether the well-known lookup was settled:
// every candidate URL tried before the one used (all of them when none was) answered, so a
// missing document is the host's answer and not a timeout, a network failure, a 5xx or a 429.
// Only a settled lookup can tell that a server has no OAuth (ADR 0150 decision 5).
func probeOAuthSettled(ctx context.Context, serverURL string, header http.Header) (rep OAuthReport, ok, settled bool) {
	canon, ok := canonicalResource(serverURL)
	if !ok {
		return OAuthReport{}, false, true
	}
	var g metadataGetter
	rep = OAuthReport{Resource: canon}
	settled = true
	ch, haveChallenge := pickChallenge(parseBearerChallenges(header.Values("WWW-Authenticate")))
	rep.ChallengedScope = ch.scope

	var prm protectedResourceMeta
	switch {
	case haveChallenge && ch.resourceMetadata != "":
		rep.Required = true
		rep.MetadataURL = ch.resourceMetadata
		if err := g.get(ctx, ch.resourceMetadata, &prm); err != nil {
			code := OAuthProblemPRMUnreachable
			if isDecodeErr(err) {
				code = OAuthProblemPRMInvalid
			}
			rep.Problems = append(rep.Problems, OAuthProblem{Code: code, Detail: err.Error()})
			return rep, true, settled
		}
	default:
		// A document for another resource (the origin's root one describing a sibling path) says
		// nothing about this one: the lookup goes on to the next candidate, and only when none is
		// for this resource is the first such document reported.
		found := false
		var other protectedResourceMeta
		otherURL := ""
		for _, cand := range prmCandidates(canon) {
			var doc protectedResourceMeta
			err := g.get(ctx, cand, &doc)
			if err == nil && doc.Resource != "" {
				if resourceMatches(doc.Resource, canon) {
					prm, rep.MetadataURL, found = doc, cand, true
					break
				}
				if otherURL == "" {
					other, otherURL = doc, cand
				}
				continue
			}
			if err != nil && !lookupAnswered(err) {
				settled = false
			}
		}
		if !found && otherURL == "" {
			return OAuthReport{}, false, settled
		}
		if !found {
			prm, rep.MetadataURL = other, otherURL
		}
		rep.Required = true
	}

	if !resourceMatches(prm.Resource, canon) {
		rep.Problems = append(rep.Problems, OAuthProblem{
			Code:   OAuthProblemPRMResource,
			Detail: fmt.Sprintf("resource %q is not %q", prm.Resource, canon),
		})
		return rep, true, settled
	}
	rep.ScopesSupported = capList(prm.ScopesSupported)
	rep.prmScopes = prm.ScopesSupported
	if len(prm.AuthorizationServers) == 0 {
		rep.Problems = append(rep.Problems, OAuthProblem{Code: OAuthProblemNoAuthServers})
		return rep, true, settled
	}
	for i, issuer := range prm.AuthorizationServers {
		if i >= maxAuthServers {
			break
		}
		srv, problems := discoverAuthServer(ctx, g, issuer)
		rep.Problems = append(rep.Problems, problems...)
		rep.Servers = addAuthServer(rep.Servers, srv)
	}
	rep.Selected = selectAuthServer(rep.Servers)
	return rep, true, settled
}

// addAuthServer appends srv unless a server with the same issuer is already listed, which
// happens when the PRM names one root issuer with and without "/" (both resolve to the
// metadata's spelling). One entry per issuer keeps sign-in on the server the report selected:
// StartOAuth finds it by issuer. The entry kept is the valid one, then the exact match, then
// the earlier; the other's problems stay in Problems. A replacing entry moves to its own place
// in the PRM's order (the end so far), so it cannot jump ahead of a server listed between the
// two spellings.
func addAuthServer(servers []OAuthServer, srv OAuthServer) []OAuthServer {
	rank := func(s OAuthServer) int {
		r := 0
		if s.Valid {
			r += 2
		}
		if !s.rootSlash {
			r++
		}
		return r
	}
	for i, s := range servers {
		if s.Issuer == srv.Issuer {
			if rank(srv) > rank(s) {
				return append(append(servers[:i:i], servers[i+1:]...), srv)
			}
			return servers
		}
	}
	return append(servers, srv)
}

// selectAuthServer is the issuer sign-in uses: the first valid server in the PRM's order (ADR
// 0119), where one that matched its issuer exactly outranks one that needed the root "/"
// allowance (ADR 0146 decision 2). Empty when none is valid.
func selectAuthServer(servers []OAuthServer) string {
	for _, exact := range []bool{true, false} {
		for _, s := range servers {
			if s.Valid && s.rootSlash != exact {
				return s.Issuer
			}
		}
	}
	return ""
}

// lookupAnswered reports whether a failed metadata GET was the host's answer: a status that is
// not 5xx or 429, a body that is not the document, a redirect the lookup does not follow. A
// timeout, a refused or reset connection, a 5xx or a 429 says nothing about the document.
func lookupAnswered(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var se *metadataStatusError
	if errors.As(err, &se) {
		return se.code < 500 && se.code != http.StatusTooManyRequests
	}
	if isDecodeErr(err) {
		return true
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		// A redirect refused by CheckRedirect still had an answer; anything else of the
		// transport (dial, TLS, reset, timeout) did not.
		return ue.Err != nil && errors.Is(ue.Err, errRedirectRefused)
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return false
	}
	// The URL was refused before any request (not https, credentials in it): that is what the
	// document's location is, not a failure to read it.
	return errors.Is(err, errMetadataURLUnusable) || errors.Is(err, errMetadataTooLarge)
}

func isDecodeErr(err error) bool {
	var se *json.SyntaxError
	var ue *json.UnmarshalTypeError
	return errors.As(err, &se) || errors.As(err, &ue)
}

// discoverAuthServer fetches and validates one authorization server's metadata. The first
// URL that yields a document decides: an issuer mismatch there is a refusal, not a cue to
// try the next URL.
func discoverAuthServer(ctx context.Context, g metadataGetter, issuer string) (OAuthServer, []OAuthProblem) {
	srv := OAuthServer{Issuer: issuer, Registration: []string{}}
	iu, ok := issuerUsable(issuer)
	if !ok {
		return srv, []OAuthProblem{{Code: OAuthProblemASIssuerUnusable, Issuer: issuer}}
	}
	var lastErr error
	for _, cand := range asCandidates(iu) {
		var m authServerMeta
		err := g.get(ctx, cand, &m)
		if err != nil {
			lastErr = err
			if isDecodeErr(err) {
				// A 200 that is not JSON: this URL does answer, with rubbish.
				return srv, []OAuthProblem{{Code: OAuthProblemASInvalid, Issuer: issuer, Detail: cand}}
			}
			continue
		}
		srv.MetadataURL = cand
		if !issuerEquivalent(m.Issuer, issuer) {
			return srv, []OAuthProblem{{
				Code: OAuthProblemASIssuerMismatch, Issuer: issuer,
				Detail: fmt.Sprintf("metadata at %s says issuer %q", cand, m.Issuer),
			}}
		}
		srv.Issuer, srv.rootSlash = m.Issuer, m.Issuer != issuer
		if m.CIMDSupported {
			srv.Registration = append(srv.Registration, OAuthRegCIMD)
		}
		if m.RegistrationEndpoint != "" {
			srv.Registration = append(srv.Registration, OAuthRegDCR)
		}
		for _, method := range m.CodeChallengeMethodsSupported {
			if method == "S256" {
				srv.S256 = true
			}
		}
		srv.IssParam = m.IssParameterSupported
		srv.ep = asEndpoints{
			authorization: m.AuthorizationEndpoint, token: m.TokenEndpoint,
			revocation: m.RevocationEndpoint, registration: m.RegistrationEndpoint,
			tokenAuthMethods: m.TokenEndpointAuthMethods, asScopes: m.ScopesSupported,
		}
		srv.ScopesSupported = capList(m.ScopesSupported)
		if !srv.S256 {
			return srv, []OAuthProblem{{Code: OAuthProblemASNoS256, Issuer: issuer}}
		}
		srv.Valid = true
		return srv, nil
	}
	detail := ""
	if lastErr != nil {
		detail = lastErr.Error()
	}
	return srv, []OAuthProblem{{Code: OAuthProblemASUnreachable, Issuer: issuer, Detail: detail}}
}
