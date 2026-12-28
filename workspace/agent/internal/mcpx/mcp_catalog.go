package mcpx

// The Agent half of adding from the MCP catalog (ADR 0150 decision 5). Both routes are for the
// Control Plane alone, acting for the member: it picks and judges the catalog entry, then asks
// this Agent to test and store it, or to record an issuer the member confirmed. AGENT_TOKEN is not
// enough, since every session's shell holds it: routes.go wraps both in memberorigin.Require, so
// only a request the CP signed for this member (ADR 0113) reaches them, and a session cannot store
// a catalog reference of its own making or move a definition's issuer without the member.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
)

// The bodies memberorigin.Require buffers for the routes: a definition with its headers and the
// catalog reference, an issuer URL, and a remote's URL with its headers.
const (
	CatalogAddMaxRequest    = 256 << 10
	CatalogIssuerMaxRequest = 4 << 10
	CatalogProbeMaxRequest  = 256 << 10
)

// CatalogAddMaxAnswer bounds the catalog add's answer, a success or a refusal: the Control Plane
// reads that much and no more (AddAnswerMax in control-plane/internal/mcpcatalogsrv, held equal by
// TestCatalogAnswerBoundMatchesTheCP), so a success cut short would read as a broken answer for
// a definition already stored. Above the request's bound, so the stored definition always fits;
// the connection test is what gets trimmed (fitCatalogAnswer).
const CatalogAddMaxAnswer = 512 << 10

// fitCatalogAnswer marshals v, trimming *probe step by step until it fits CatalogAddMaxAnswer:
// first the tool names, the server's own text and the protocol details, then the OAuth report and
// the refusal. What the add is decided and shown by stays: ok, oauthCheck, code, toolCount.
func fitCatalogAnswer(v any, probe *mcpreg.ProbeResult) ([]byte, error) {
	for step := 0; ; step++ {
		b, err := json.Marshal(v)
		if err != nil || len(b) <= CatalogAddMaxAnswer || probe == nil || step == 2 {
			return b, err
		}
		switch step {
		case 0:
			probe.Tools, probe.Detail, probe.SupportedVersions = nil, "", nil
			probe.ServerName, probe.ServerVersion = clip(probe.ServerName, 256), clip(probe.ServerVersion, 256)
			probe.Error = clip(probe.Error, 1024)
		case 1:
			probe.OAuth, probe.Refusal, probe.Params, probe.Error = nil, nil, nil, ""
		}
	}
}

// ProbeWithheld is the probe code a catalog add answers with in place of the server's own text
// when the request carried header values (withholdUpstreamText).
const ProbeWithheld = "upstream_withheld"

// structuredParams are the probe params whose values the Agent itself produces (a transport name,
// a time budget, a JSON-RPC method it sent, an HTTP status), as opposed to the server's words
// ("message", "error").
var structuredParams = map[string]bool{"transport": true, "timeoutMs": true, "method": true, "status": true}

// withholdUpstreamText keeps the server's own words out of an answer about a test that sent header
// values: an upstream that repeats a request in its error body, a tool name, its protocol answer or
// its OAuth metadata would otherwise hand the member's key to the Control Plane and the Console,
// and masking cannot catch a value it re-encodes. So only what the Agent produced stays: ok, the
// code, the structured params, toolCount, oauthCheck and the elapsed time. A free-text param is
// replaced by "***", the English fallback by the Agent's own sentence, and the refusal's issuer
// (from the server's metadata) is dropped; whatever stays still has every sent value masked.
func withholdUpstreamText(p *mcpreg.ProbeResult, issuer *string, headers map[string]string) {
	values := make([]string, 0, len(headers))
	for _, v := range headers {
		if v = strings.TrimSpace(v); v != "" {
			values = append(values, v)
		}
		// "Bearer <token>": a server that repeats only the token is masked too.
		for _, f := range strings.Fields(v) {
			if len(f) >= 8 && f != v {
				values = append(values, f)
			}
		}
	}
	if len(values) == 0 {
		return
	}
	mask := func(s string) string {
		for _, v := range values {
			s = strings.ReplaceAll(s, v, "***")
		}
		return s
	}
	if issuer != nil {
		*issuer = ""
	}
	if p == nil {
		return
	}
	p.ServerName, p.ServerVersion, p.Tools, p.SupportedVersions, p.Detail, p.Revision = "", "", nil, nil, "", ""
	p.OAuth, p.Refusal = nil, nil
	switch {
	case p.Code == "" && p.Error != "":
		// Error was the server's or the OS's own text.
		p.Code, p.Params = ProbeWithheld, nil
		p.Error = "the server's own message is not shown, because the request carried header values"
	case p.Code != "":
		p.Error = "the connection test failed (" + p.Code + "); the server's own message is not shown, because the request carried header values"
		for k, v := range p.Params {
			if structuredParams[k] {
				p.Params[k] = mask(v)
			} else {
				p.Params[k] = "***"
			}
		}
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

func writeCatalogAnswer(w http.ResponseWriter, status int, v any, probe *mcpreg.ProbeResult) {
	b, err := fitCatalogAnswer(v, probe)
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "internal", "the answer could not be written")
		return
	}
	// What trimming leaves outside the probe is bounded where it is made; should it still not fit,
	// a short refusal goes in its place rather than an answer the Control Plane would cut short.
	if len(b) > CatalogAddMaxAnswer {
		httpx.WriteErr(w, http.StatusBadGateway, "internal", "the answer was too large to send")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// catalogAddWire is the answer to a catalog add: the stored definition (masked), the
// connection test, and the hosts the workspace dials for it.
type catalogAddWire struct {
	Server      mcpServerWire      `json:"server"`
	Probe       mcpreg.ProbeResult `json:"probe"`
	EgressHosts []string           `json:"egressHosts"`
}

// catalogErrWire is httpx.WriteErr's envelope with the connection test and the selected issuer
// of a refused add.
type catalogErrWire struct {
	Error struct {
		Code    string              `json:"code"`
		Message string              `json:"message"`
		Issuer  string              `json:"issuer,omitempty"`
		Probe   *mcpreg.ProbeResult `json:"probe,omitempty"`
	} `json:"error"`
}

// HandleServerCatalogCreate (POST /mcp-servers/catalog) tests and stores a definition the
// Control Plane built from a catalog entry.
func HandleServerCatalogCreate(w http.ResponseWriter, r *http.Request) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in mcpreg.CatalogRequest
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	res, err := mcpreg.CreateFromCatalog(r.Context(), in)
	if err != nil {
		var ce *mcpreg.CatalogError
		if errors.As(err, &ce) {
			var body catalogErrWire
			body.Error.Code, body.Error.Message, body.Error.Issuer, body.Error.Probe = ce.Code, ce.Message, ce.Issuer, ce.Probe
			withholdUpstreamText(body.Error.Probe, &body.Error.Issuer, in.Def.Headers)
			writeCatalogAnswer(w, ce.Status, &body, body.Error.Probe)
			return
		}
		writeMCPErr(w, err)
		return
	}
	MaterializeAll()
	out := catalogAddWire{Server: wireMCPServer(res.Server), Probe: res.Probe, EgressHosts: res.EgressHosts}
	withholdUpstreamText(&out.Probe, nil, in.Def.Headers)
	writeCatalogAnswer(w, http.StatusOK, &out, &out.Probe)
}

// catalogProbeWire is the answer to a catalog probe (mcpreg.CatalogProbeResult).
type catalogProbeWire = mcpreg.CatalogProbeResult

// HandleCatalogProbe (POST /mcp-servers/catalog/probe, {url, headers?, observedIssuer?}) runs the
// catalog add's connection test on a remote in this workspace and stores nothing. The Control
// Plane asks it of the workspace of the administrator who distributes a catalog entry to the
// tenant (ADR 0150 decision 6): what the test selected is what the tenant's definition records.
// A refusal has the add's envelope and codes; an issuer on another host than mcporigin observed
// is answered, not refused (issuerHostAgrees).
func HandleCatalogProbe(w http.ResponseWriter, r *http.Request) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in mcpreg.CatalogProbeRequest
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	res, err := mcpreg.ProbeFromCatalog(r.Context(), in)
	if err != nil {
		var ce *mcpreg.CatalogError
		if errors.As(err, &ce) {
			var body catalogErrWire
			body.Error.Code, body.Error.Message, body.Error.Issuer, body.Error.Probe = ce.Code, ce.Message, ce.Issuer, ce.Probe
			withholdUpstreamText(body.Error.Probe, &body.Error.Issuer, in.Headers)
			if body.Error.Probe != nil {
				body.Error.Probe.Error = clip(body.Error.Probe.Error, 1024)
			}
			writeCatalogAnswer(w, ce.Status, &body, body.Error.Probe)
			return
		}
		// The request's own values (a URL of up to the request's bound) are not echoed back.
		writeMCPErr(w, clippedErr{err})
		return
	}
	out := catalogProbeWire(res)
	if len(in.Headers) > 0 {
		// The selected issuer came from the server's metadata: withheld with the rest of its
		// words when the test carried header values. A test with headers settles no OAuth that
		// a catalog definition could record (CatalogErrHeadersWithOAuth), so Issuer is "" here.
		withholdUpstreamText(&out.Probe, &out.Issuer, in.Headers)
	}
	writeCatalogAnswer(w, http.StatusOK, &out, &out.Probe)
}

type catalogIssuerReq struct {
	ID     string `json:"id"`
	Issuer string `json:"issuer"`
}

// HandleCatalogIssuer (POST /mcp-servers/catalog-issuer, {id, issuer}) records the issuer the member
// confirmed after a sign-in stopped with catalog_issuer_changed.
func HandleCatalogIssuer(w http.ResponseWriter, r *http.Request) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in catalogIssuerReq
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	out, err := mcpreg.ConfirmCatalogIssuer(r.Context(), in.ID, in.Issuer)
	if err != nil {
		writeOAuthErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wireMCPServer(out))
}

// clippedErr is err with its text cut to a length an error answer needs; errors.Is and errors.As
// still see err.
type clippedErr struct{ err error }

func (c clippedErr) Error() string { return clip(c.err.Error(), 512) }
func (c clippedErr) Unwrap() error { return c.err }
