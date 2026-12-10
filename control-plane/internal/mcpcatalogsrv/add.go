package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Wire codes of the add and the verdict re-read. Declared in control-plane/errcodes.go too.
const (
	// codeRefused: the Registry no longer offers the version (deleted or missing). Refused for
	// every policy.
	codeRefused = "mcp_catalog_refused"
	// codeRemoteUnusable: the version has no streamable-http remote at that index, or the remote
	// cannot be added from the catalog (a URL template, or declared headers left out).
	codeRemoteUnusable = "mcp_catalog_remote_unusable"
	// codeWarning: the fresh badge is Warning, never addable by a member (decision 6).
	codeWarning = "mcp_catalog_warning"
	// codePolicy: the tenant's policy does not admit the fresh badge.
	codePolicy = "mcp_catalog_policy"
	// codeHeadersInvalid: the header values do not match what the remote declares.
	codeHeadersInvalid = "mcp_catalog_headers_invalid"
	// codeOriginUnavailable: mcporigin could not be read for the verdict re-read.
	codeOriginUnavailable = "mcp_catalog_origin_unavailable"
	// codeVerdictURL: mcporigin's verdict for the remote's index is for another scheme or host
	// than the Registry's URL (mcpcatalog.VerdictURLDiffers). Refused for every policy.
	codeVerdictURL = "mcp_catalog_verdict_url"
)

// auditBudget bounds the audit write of an add the Agent stored, which runs after the client and
// the membership may both be gone.
const auditBudget = 10 * time.Second

// addDeadline bounds the Registry and mcporigin reads of one add. The Agent's connection test
// that follows has its own time.
const addDeadline = 20 * time.Second

// maxHeaderValueBytes bounds one header value the member types.
const maxHeaderValueBytes = 4096

// Fresh is what the add reads again: the exact version from the Registry and mcporigin's entry,
// never from the search cache (ADR 0150 decision 1).
type Fresh interface {
	Version(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, error)
	Lookup(ctx context.Context, name string) (mcpcatalog.OriginInfo, mcpcatalog.OriginEntry, error)
	// Registry is the base URL of the registry read, recorded in the definition's reference.
	Registry() string
}

// EgressProposal is what became of one host the added server dials.
type EgressProposal struct {
	Host string `json:"host"`
	// State: active (already allowed), proposed (requested now or before), capped (the queue of
	// requests is full; nothing filed) or invalid (not an allowlist entry).
	State string `json:"state"`
	ID    string `json:"id,omitempty"`
}

// addRequest is POST /api/mcp-catalog/add. The URL and the reference are never the client's: the
// add takes them from the Registry's answer.
type addRequest struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	RemoteIndex *int   `json:"remoteIndex"`
	// DefName and Label name the definition in the workspace.
	DefName string            `json:"defName"`
	Label   string            `json:"label,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// agentAddRequest is the Agent's POST /mcp-servers/catalog (mcpreg.CatalogRequest).
type agentAddRequest struct {
	Def            agentDef `json:"def"`
	Ref            agentRef `json:"ref"`
	ObservedIssuer string   `json:"observedIssuer,omitempty"`
}

type agentDef struct {
	Name      string            `json:"name"`
	Label     string            `json:"label,omitempty"`
	Transport string            `json:"transport"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	Enabled   bool              `json:"enabled"`
	Targets   agentTargets      `json:"targets"`
}

type agentTargets struct {
	Assistant bool `json:"assistant"`
	Session   bool `json:"session"`
}

type agentRef struct {
	Registry    string `json:"registry"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	RemoteIndex int    `json:"remoteIndex"`
	URL         string `json:"url"`
	VerdictAt   string `json:"verdictAt,omitempty"`
}

// agentAddAnswer is the Agent's success answer; server and probe pass through as they are.
type agentAddAnswer struct {
	Server      json.RawMessage `json:"server"`
	Probe       json.RawMessage `json:"probe"`
	EgressHosts []string        `json:"egressHosts"`
}

// addWire is the add's answer: the Agent's stored definition and connection test, the badge the
// add was judged by, and what became of each host the server dials.
type addWire struct {
	Server json.RawMessage  `json:"server"`
	Probe  json.RawMessage  `json:"probe"`
	Badge  badgeWire        `json:"badge"`
	Egress []EgressProposal `json:"egress"`
	// Incomplete: the Agent stored the definition, but its answer could not be read; server,
	// probe and egress are missing. The Console reads the definitions again.
	Incomplete bool `json:"incomplete,omitempty"`
}

// add is POST /api/mcp-catalog/add (ADR 0150 decisions 1, 5, 6). In order, each step refusing
// before the next runs:
//
//  1. the exact version, read fresh from the Registry: an unreadable Registry is 503, a deleted
//     or missing version is refused for everyone;
//  2. the remote at that index: streamable-http, no URL template, declared headers all kept,
//     and the member's header values matching them;
//  3. mcporigin's entry, read fresh (unreadable: no verdict, Not judged). A verdict for that
//     index on another scheme or host is refused for everyone; otherwise it is joined and badged
//     as at adding (mcpcatalog.BadgeAtAdd), and Warning is refused;
//  4. the workspace of the membership resolved at step 0, still the caller's and running
//     (CP.AddToWorkspace);
//  5. the tenant's policy, read now: this is the point the add is decided at. A change an admin
//     commits during the reads above applies; one committed after this read applies to the next
//     add, and a definition stored meanwhile stays (the policy governs adding, not what was added);
//  6. the Agent's own add, signed: its connection test and the comparison with the issuer
//     mcporigin observed (a different host is refused there);
//  7. a proposed allowlist row for each host the server dials, never an approved one, and the
//     audit row, both after a client that went away too.
//
// Nothing read by the search is used: the search cache is for display only.
func (a api) add(w http.ResponseWriter, r *http.Request) {
	ident, mv, ok := a.cp.MemberFor(w, r)
	if !ok {
		return
	}
	if a.cat == nil {
		writeOff(w)
		return
	}
	var in addRequest
	if !decodeBody(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Name) == "" || strings.TrimSpace(in.Version) == "" || in.RemoteIndex == nil || strings.TrimSpace(in.DefName) == "" {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "name, version, remoteIndex and defName are required"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), addDeadline)
	s, aerr := a.readVersion(ctx, in.Name, in.Version)
	if aerr == nil && s.Status == mcpcatalog.StatusDeleted {
		aerr = &APIError{http.StatusConflict, codeRefused, "the MCP Registry no longer offers this version"}
	}
	var rem mcpcatalog.RegistryRemote
	if aerr == nil {
		rem, aerr = remoteAt(s, *in.RemoteIndex)
	}
	var headers map[string]string
	if aerr == nil {
		headers, aerr = headerValues(rem, in.Headers)
	}
	if aerr != nil {
		cancel()
		writeAPIErr(w, aerr)
		return
	}
	info, entry := a.freshOrigin(ctx, s)
	cancel()
	if mcpcatalog.VerdictURLDiffers(s, rem, entry) {
		writeAPIErr(w, &APIError{http.StatusConflict, codeVerdictURL,
			"mcporigin judged this remote at another address than the MCP Registry gives now; try again later"})
		return
	}
	v := mcpcatalog.Join(s, rem, entry)
	b, err := mcpcatalog.BadgeAtAdd(s.Status, true, v)
	if err != nil {
		writeAPIErr(w, &APIError{http.StatusConflict, codeRefused, "the MCP Registry no longer offers this version"})
		return
	}
	if b.Badge == mcpcatalog.BadgeWarning {
		writeAPIErr(w, &APIError{http.StatusForbidden, codeWarning, "this server is marked as a warning and cannot be added from the catalog"})
		return
	}
	judged := v != nil && b.Badge != mcpcatalog.BadgeNotJudged
	req := agentAddRequest{
		Def: agentDef{Name: in.DefName, Label: in.Label, Transport: "http", URL: rem.URL, Headers: headers,
			Enabled: true, Targets: agentTargets{Session: true}},
		Ref: agentRef{Registry: a.cat.Registry(), Name: s.Name, Version: s.Version, RemoteIndex: rem.Index, URL: rem.URL},
	}
	if judged {
		req.Ref.VerdictAt = info.GeneratedAt.UTC().Format(time.RFC3339)
	}
	if v != nil {
		// Compared by the Agent with the issuer its own test selects, whatever the badge: a
		// different host is a Warning there (decision 5).
		req.ObservedIssuer = v.Auth.Issuer
	}
	judge := func(ctx context.Context) ([]byte, bool) {
		p, _, err := a.policy(ctx, mv.TenantID)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return nil, false
		}
		if !p.Admits(b.Badge) {
			writeAPIErr(w, &APIError{http.StatusForbidden, codePolicy, "your organisation's catalog policy does not allow this server"})
			return nil, false
		}
		body, err := json.Marshal(req)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return nil, false
		}
		return body, true
	}
	a.cp.AddToWorkspace(w, r, ident, mv, judge, func(ctx context.Context, ans AgentAnswer) {
		a.added(ctx, w, ident, mv, s, rem, b, v, req.Ref, judged, ans)
	})
}

// added answers the Agent's answer to an add. A refusal is the member's answer as it came: its
// code (catalog_probe_inconclusive, catalog_issuer_mismatch, …) and the connection test it carries.
// A success files the egress requests and the audit row; when its body could not be read, the
// definition is stored all the same, so the row is still written and the answer says what is
// missing. ctx outlives the client; the audit row outlives the membership's removal too.
func (a api) added(ctx context.Context, w http.ResponseWriter, ident store.Identity, mv store.MembershipView,
	s mcpcatalog.RegistryServer, rem mcpcatalog.RegistryRemote, b mcpcatalog.BadgeInfo, v *mcpcatalog.Verdict,
	ref agentRef, judged bool, ans AgentAnswer) {
	if ans.Status < 200 || ans.Status > 299 {
		if !ans.Complete || !json.Valid(ans.Body) {
			writeAPIErr(w, &APIError{http.StatusBadGateway, "agent_unreachable", "the workspace's answer could not be read"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(ans.Status)
		_, _ = w.Write(ans.Body)
		return
	}
	// The definition is stored: its version is checked daily from now on, whatever the answer.
	a.seen(ctx, mv, s)
	var got agentAddAnswer
	complete := ans.Complete && json.Unmarshal(ans.Body, &got) == nil && storedAs(got.Server, s)
	if !complete {
		log.Printf("mcp catalog: the add of %s was stored, but its answer could not be read (%d bytes)", s.Name, len(ans.Body))
		got = agentAddAnswer{}
	}
	out := addWire{Server: got.Server, Probe: got.Probe, Badge: badgeOf(b, v), Egress: []EgressProposal{}, Incomplete: !complete}
	for _, h := range dedupHosts(got.EgressHosts) {
		ep, err := a.cp.ProposeEgress(ctx, ident, mv, h, "MCP catalog: "+s.Name)
		if err != nil {
			log.Printf("mcp catalog: egress request for %s: %v", h, err)
			ep = EgressProposal{Host: h, State: "error"}
		}
		out.Egress = append(out.Egress, ep)
	}
	detail := addAuditDetail(s.Version, rem.Index) + " badge=" + string(b.Badge) + " " + storedIssuer(got.Server)
	if judged {
		detail += " verdictAt=" + ref.VerdictAt
		if v.ReadAt != nil {
			detail += " readAt=" + v.ReadAt.UTC().Format(time.RFC3339)
		}
	}
	if !complete {
		detail += " answer=unreadable"
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditBudget)
	defer cancel()
	if err := a.cp.Store().InsertAudit(actx, store.AuditLog{ID: store.NewID(), TenantID: mv.TenantID,
		ActorKind: "user", ActorID: ident.ID, Action: auditActionAdd, Target: s.Name, Detail: detail,
		HTTPStatus: http.StatusOK, At: store.NowTS()}); err != nil {
		log.Printf("mcp catalog: audit of the add of %s: %v", s.Name, err)
	}
	writeJSON(w, http.StatusOK, out)
}

// storedAs reports whether the Agent's answer names the definition it stored for s: an id, and
// the catalog reference to this name and version. A body that parses but lacks them ({}, null,
// a server without its reference) is not a whole answer.
func storedAs(server json.RawMessage, s mcpcatalog.RegistryServer) bool {
	var d struct {
		ID         string `json:"id"`
		CatalogRef *struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"catalogRef"`
	}
	if json.Unmarshal(server, &d) != nil || strings.TrimSpace(d.ID) == "" || d.CatalogRef == nil {
		return false
	}
	return d.CatalogRef.Name == s.Name && d.CatalogRef.Version == s.Version
}

// readVersion reads the exact version from the Registry: missing is refused, an unreadable
// Registry is 503.
func (a api) readVersion(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, *APIError) {
	s, err := a.cat.Version(ctx, name, version)
	switch {
	case err == nil:
		return s, nil
	case errors.Is(err, mcpcatalog.ErrNotFound):
		return s, &APIError{http.StatusConflict, codeRefused, "the MCP Registry no longer offers this version"}
	default:
		log.Printf("mcp catalog: registry version %s@%s: %v", name, version, err)
		return s, &APIError{http.StatusServiceUnavailable, codeRegistryUnavailable, "the MCP Registry could not be read"}
	}
}

// remoteAt finds the remote at index. One that is there but cannot be added from the catalog is
// returned with the refusal.
func remoteAt(s mcpcatalog.RegistryServer, index int) (mcpcatalog.RegistryRemote, *APIError) {
	for _, rem := range s.Remotes {
		if rem.Index != index {
			continue
		}
		switch {
		case rem.HasVariables():
			return rem, &APIError{http.StatusConflict, codeRemoteUnusable, "this remote's URL is a template; add it by its URL instead"}
		case !rem.HeadersFit():
			return rem, &APIError{http.StatusConflict, codeRemoteUnusable, "this remote declares headers the catalog cannot ask for; add it by its URL instead"}
		}
		return rem, nil
	}
	return mcpcatalog.RegistryRemote{}, &APIError{http.StatusConflict, codeRemoteUnusable, "this version has no streamable-http remote at that index"}
}

// freshOrigin reads mcporigin's entry for s. Unreadable or absent is no entry (Not judged); the
// error is logged.
func (a api) freshOrigin(ctx context.Context, s mcpcatalog.RegistryServer) (mcpcatalog.OriginInfo, *mcpcatalog.OriginEntry) {
	if !s.Official {
		return mcpcatalog.OriginInfo{}, nil
	}
	info, e, err := a.cat.Lookup(ctx, s.Name)
	if err != nil {
		if !errors.Is(err, mcpcatalog.ErrNotFound) {
			log.Printf("mcp catalog: mcporigin lookup %s: %v", s.Name, err)
		}
		return mcpcatalog.OriginInfo{}, nil
	}
	return info, &e
}

// headerValues checks the member's header values against the remote's declared headers: only
// declared names (matched without regard to case, sent as declared), every required one with a
// value, no line breaks, bounded length. Undeclared headers are refused: the catalog adds the
// server as published, and the URL form is the way to add anything else.
func headerValues(rem mcpcatalog.RegistryRemote, in map[string]string) (map[string]string, *APIError) {
	declared := map[string]mcpcatalog.HeaderInput{}
	for _, h := range rem.HeaderInputs() {
		declared[strings.ToLower(h.Name)] = h
	}
	out := map[string]string{}
	for name, val := range in {
		h, ok := declared[strings.ToLower(name)]
		if !ok {
			return nil, &APIError{http.StatusBadRequest, codeHeadersInvalid, "the remote does not declare the header " + strconv.Quote(name)}
		}
		if len(val) > maxHeaderValueBytes || strings.ContainsAny(val, "\r\n\x00") {
			return nil, &APIError{http.StatusBadRequest, codeHeadersInvalid, "the value of " + h.Name + " is too long or has a line break"}
		}
		if strings.TrimSpace(val) == "" {
			continue
		}
		if _, dup := out[h.Name]; dup {
			return nil, &APIError{http.StatusBadRequest, codeHeadersInvalid, "the header " + h.Name + " is given twice"}
		}
		out[h.Name] = val
	}
	for _, h := range declared {
		if _, ok := out[h.Name]; h.Required && !ok {
			return nil, &APIError{http.StatusBadRequest, codeHeadersInvalid, "the header " + h.Name + " is required"}
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// badgeOf is the badge's wire with what it names (as the search shows it).
func badgeOf(b mcpcatalog.BadgeInfo, v *mcpcatalog.Verdict) badgeWire {
	bw := badgeWire{Kind: string(b.Badge), Organisation: b.Organisation, OrganisationName: b.OrganisationName,
		Domain: b.Domain, UnconfirmedBy: b.UnconfirmedBy}
	if v != nil && b.Badge != mcpcatalog.BadgeNotJudged {
		reasonsFor(&bw, b.Badge, v)
	}
	return bw
}

// dedupHosts is hosts in lower case, each once, sorted.
func dedupHosts(hosts []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// storedIssuer is what the stored definition's reference recorded, as the audit row holds it: the
// issuer's host and hash (mcpcatalog.AuditIssuer), "issuer=none" for a server without OAuth, or
// "issuer=?" when the answer does not say.
func storedIssuer(server json.RawMessage) string {
	var s struct {
		CatalogRef *struct {
			Issuer  string `json:"issuer"`
			NoOAuth bool   `json:"noOAuth"`
		} `json:"catalogRef"`
	}
	if json.Unmarshal(server, &s) != nil || s.CatalogRef == nil {
		return "issuer=?"
	}
	if s.CatalogRef.NoOAuth {
		return "issuer=none"
	}
	return mcpcatalog.AuditIssuer(s.CatalogRef.Issuer)
}

// verdictWire is the verdict re-read's answer: the remote as the search shows it, with the
// version's Registry status and its message.
type verdictWire struct {
	Status        string `json:"status"`
	StatusMessage string `json:"statusMessage,omitempty"`
	remoteWire
}

// verdict is GET /api/mcp-catalog/verdict?name=&version=&index=: one remote's badge, read fresh,
// for the Console's dialogs (the issuer changed, the version was deleted). The policy is applied as
// the search applies it. A deleted version is answered, not refused: its definitions get a Warning
// with the Registry's statusMessage (decision 5). A version or remote that is not there, and a
// Registry or mcporigin that cannot be read, are told apart.
func (a api) verdict(w http.ResponseWriter, r *http.Request) {
	_, mv, ok := a.cp.MemberFor(w, r)
	if !ok {
		return
	}
	if a.cat == nil {
		writeOff(w)
		return
	}
	q := r.URL.Query()
	index, err := strconv.Atoi(q.Get("index"))
	if q.Get("name") == "" || q.Get("version") == "" || err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "name, version and a numeric index are required"})
		return
	}
	p, _, err := a.policy(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), addDeadline)
	defer cancel()
	s, aerr := a.readVersion(ctx, q.Get("name"), q.Get("version"))
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	// A remote that cannot be added is still shown, with why (remoteAnswer); one that is not there
	// is not.
	rem, aerr := remoteAt(s, index)
	if aerr != nil && rem.URL == "" {
		writeAPIErr(w, aerr)
		return
	}
	sv := mcpcatalog.ServerView{Server: s, HeadersOmitted: map[int]bool{rem.Index: !rem.HeadersFit()}}
	if s.Official {
		info, e, err := a.cat.Lookup(ctx, s.Name)
		switch {
		case err == nil:
			sv.Origin = &mcpcatalog.OriginLookup{Info: info, Entry: e}
		case errors.Is(err, mcpcatalog.ErrNotFound):
		default:
			log.Printf("mcp catalog: mcporigin lookup %s: %v", s.Name, err)
			writeAPIErr(w, &APIError{http.StatusServiceUnavailable, codeOriginUnavailable, "mcporigin could not be read"})
			return
		}
	}
	out := verdictWire{Status: string(s.Status), StatusMessage: s.StatusMessage, remoteWire: remoteAnswer(p, sv, rem)}
	if s.Status == mcpcatalog.StatusDeleted {
		out.Badge = badgeWire{Kind: string(mcpcatalog.BadgeWarning)}
	}
	writeJSON(w, http.StatusOK, out)
}

// auditActionAdd is the audit action of an add the Agent stored. Its rows are also the evidence
// of what a member added (addedVersion): the status claims a version only on one.
const auditActionAdd = "mcp.catalog.add"

// addAuditDetail opens the detail of an add's audit row: the version and the remote index. The
// rest follows after a space. addedVersion reads it back, so the two change together.
func addAuditDetail(version string, index int) string {
	return "version=" + version + " index=" + strconv.Itoa(index)
}

// addedVersion is the version an add's audit row records, ok false for a row it cannot read.
func addedVersion(detail string) (version string, ok bool) {
	rest, ok := strings.CutPrefix(detail, "version=")
	if !ok {
		return "", false
	}
	version, _, ok = strings.Cut(rest, " index=")
	return version, ok && version != ""
}
