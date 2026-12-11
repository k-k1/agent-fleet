package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Wire codes of the tenant distribution. Declared in control-plane/errcodes.go too.
const (
	// codeConfirm: the entry needs the administrator's confirmation, which repeats the reason
	// answered with it, and the request carried none or another one.
	codeConfirm = "mcp_catalog_confirm"
	// codeRemoteHeaders: the remote declares headers, which a tenant definition from the catalog
	// cannot carry yet (#6124).
	codeRemoteHeaders = "mcp_catalog_remote_headers"
	// codeNoWorkspace: the administrator has no workspace of their own in the tenant to run the
	// connection test in.
	codeNoWorkspace = "mcp_catalog_no_workspace"
	// codeAdoptOther: an adoption names a definition not pinned to the same Registry entry.
	codeAdoptOther = "mcp_catalog_adopt_other"
)

// distributeRequest is POST /api/admin/tenants/{slug}/mcp-catalog/distribute. As in the member's
// add, the URL and the reference are never the client's: they come from the Registry's answer and
// the administrator's own connection test.
type distributeRequest struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	RemoteIndex *int   `json:"remoteIndex"`
	// DefName, Label, Targets and Kinds make a new definition. With AdoptID they are not given:
	// the definition keeps its own.
	DefName string        `json:"defName,omitempty"`
	Label   string        `json:"label,omitempty"`
	Targets *agentTargets `json:"targets,omitempty"`
	Kinds   []string      `json:"kinds,omitempty"`
	// AdoptID moves an existing definition pinned to the same Registry entry to this version in
	// place (ADR 0150 decision 5, "adopting it is an edit by a person").
	AdoptID string `json:"adoptId,omitempty"`
	// Confirm repeats what a 409 mcp_catalog_confirm answered, for an entry that needs it.
	Confirm *confirmWire `json:"confirm,omitempty"`
}

// confirmWire is the confirmation an entry needs: its badge, and the reason, a token the
// distribution computes from the badge's facts and the connection test. Any change to either
// between the answer and the repeated request asks again.
type confirmWire struct {
	Badge  string `json:"badge"`
	Reason string `json:"reason"`
}

// agentProbeRequest is the Agent's POST /mcp-servers/catalog/probe (mcpreg.CatalogProbeRequest).
type agentProbeRequest struct {
	URL            string `json:"url"`
	ObservedIssuer string `json:"observedIssuer,omitempty"`
}

// agentProbeAnswer is the Agent's answer to a probe (mcpreg.CatalogProbeResult); the test passes
// through as it is.
type agentProbeAnswer struct {
	Probe            json.RawMessage `json:"probe"`
	Issuer           string          `json:"issuer"`
	NoOAuth          bool            `json:"noOAuth"`
	IssuerCompared   bool            `json:"issuerCompared"`
	IssuerHostAgrees bool            `json:"issuerHostAgrees"`
	EgressHosts      []string        `json:"egressHosts"`
}

// TenantCatalogDef is a new tenant definition from the catalog: the administrator's naming and
// placement, and the reference the distribution decided.
type TenantCatalogDef struct {
	Name, Label        string
	Assistant, Session bool
	Kinds              []string
	Ref                store.MCPServerCatalog
}

// distributedServer is the stored definition as the distribution answers it.
type distributedServer struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Revision   int64      `json:"revision"`
	URL        string     `json:"url"`
	Auth       string     `json:"auth,omitempty"`
	CatalogRef catalogRef `json:"catalogRef"`
}

type catalogRef struct {
	Registry    string `json:"registry"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	RemoteIndex int    `json:"remoteIndex"`
	URL         string `json:"url"`
	Issuer      string `json:"issuer,omitempty"`
	NoOAuth     bool   `json:"noOAuth,omitempty"`
	VerdictAt   string `json:"verdictAt,omitempty"`
}

// distributeWire is the distribution's answer.
type distributeWire struct {
	Server  distributedServer `json:"server"`
	Probe   json.RawMessage   `json:"probe"`
	Badge   badgeWire         `json:"badge"`
	Adopted bool              `json:"adopted,omitempty"`
	Egress  []EgressProposal  `json:"egress"`
}

// confirmAnswer is the 409 mcp_catalog_confirm body: the error envelope, the confirmation to
// repeat, and what it is about.
type confirmAnswer struct {
	Error   errorDetail     `json:"error"`
	Confirm confirmWire     `json:"confirm"`
	Badge   badgeWire       `json:"badge"`
	Issuer  string          `json:"issuer,omitempty"`
	Probe   json.RawMessage `json:"probe,omitempty"`
}

// distribute is POST /api/admin/tenants/{slug}/mcp-catalog/distribute (ADR 0150 decisions 5, 6).
// In order, each step refusing before the next runs:
//
//  1. a tenant administrator, and with AdoptID a definition pinned to this Registry entry;
//  2. the administrator's own membership in the tenant: the connection test runs in their
//     workspace (Q4 of #6081);
//  3. the exact version, read fresh: unreadable is 503, deleted or missing is refused;
//  4. the remote at that index: streamable-http, no URL template, and no declared headers, since a
//     tenant definition from the catalog cannot carry them yet (#6124);
//  5. mcporigin's entry, read fresh, joined and badged as at adding. The member policy does not
//     apply: an administrator may distribute any entry that is not deleted, Warning included;
//  6. the connection test in the administrator's workspace (the Agent's catalog probe, signed as
//     the administrator): the issuer it selects is what the definition records. An issuer on
//     another host than mcporigin observed makes the entry a Warning;
//  7. the confirmation: every badge but Official and Publisher's own domain, and a Warning from
//     step 6, needs one that repeats the reason (409 with it otherwise). Nothing is stored before;
//  8. the store: a new definition, or the adoption in place in one write;
//  9. a proposed allowlist row for each host the server dials, never an approved one, and the
//     audit row, both after a client that went away too.
func (a api) distribute(w http.ResponseWriter, r *http.Request) {
	ident, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	if a.cat == nil {
		writeOff(w)
		return
	}
	var in distributeRequest
	if !decodeBody(w, r, &in) {
		return
	}
	adopt := strings.TrimSpace(in.AdoptID) != ""
	switch {
	case strings.TrimSpace(in.Name) == "" || strings.TrimSpace(in.Version) == "" || in.RemoteIndex == nil:
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "name, version and remoteIndex are required"})
		return
	case adopt && (in.DefName != "" || in.Label != "" || in.Targets != nil || len(in.Kinds) > 0):
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "an adoption keeps the server's name, label, targets and kinds"})
		return
	case !adopt && (strings.TrimSpace(in.DefName) == "" || in.Targets == nil):
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "defName and targets are required"})
		return
	}
	var revision int64
	if adopt {
		row, found, err := a.cp.Store().GetMCPServer(r.Context(), t.ID, in.AdoptID)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		if !found {
			writeAPIErr(w, &APIError{http.StatusNotFound, "mcp_not_found", "unknown MCP server"})
			return
		}
		if row.Catalog.Registry != a.cat.Registry() || row.Catalog.Name != in.Name {
			writeAPIErr(w, &APIError{http.StatusConflict, codeAdoptOther,
				"this server was not added from the same MCP catalog entry; add the entry as a new server instead"})
			return
		}
		revision = row.Revision
	}
	mv, found, err := a.cp.AdminMembership(r.Context(), ident, t.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found {
		writeAPIErr(w, &APIError{http.StatusConflict, codeNoWorkspace,
			"distribute from your own workspace in this tenant: the connection test runs there"})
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
	if aerr == nil && len(rem.HeaderInputs()) > 0 {
		aerr = &APIError{http.StatusConflict, codeRemoteHeaders,
			"this remote declares headers, which a tenant server from the catalog cannot carry yet (#6124); add it by its URL instead"}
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
	judged := v != nil && b.Badge != mcpcatalog.BadgeNotJudged
	probeReq := agentProbeRequest{URL: rem.URL}
	if v != nil {
		probeReq.ObservedIssuer = v.Auth.Issuer
	}
	judge := func(context.Context) ([]byte, bool) {
		body, err := json.Marshal(probeReq)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return nil, false
		}
		return body, true
	}
	a.cp.ProbeInWorkspace(w, r, ident, mv, judge, func(ctx context.Context, ans AgentAnswer) {
		if ans.Status < 200 || ans.Status > 299 {
			// The Agent's refusal is the administrator's answer as it came (its code and test).
			if !ans.Complete || !json.Valid(ans.Body) {
				writeAPIErr(w, &APIError{http.StatusBadGateway, "agent_unreachable", "the workspace's answer could not be read"})
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(ans.Status)
			_, _ = w.Write(ans.Body)
			return
		}
		var p agentProbeAnswer
		if !ans.Complete || json.Unmarshal(ans.Body, &p) != nil || (p.Issuer == "") != p.NoOAuth {
			writeAPIErr(w, &APIError{http.StatusBadGateway, "agent_unreachable", "the workspace's answer could not be read"})
			return
		}
		shown := b
		hostDiffers := p.IssuerCompared && !p.IssuerHostAgrees
		if hostDiffers {
			shown = mcpcatalog.BadgeInfo{Badge: mcpcatalog.BadgeWarning}
		}
		bw := badgeOf(b, v)
		bw.Kind = string(shown.Badge)
		if need, reason := confirmationFor(b, v, p, hostDiffers); need &&
			(in.Confirm == nil || in.Confirm.Badge != string(shown.Badge) || in.Confirm.Reason != reason) {
			writeJSON(w, http.StatusConflict, confirmAnswer{
				Error:   errorDetail{Code: codeConfirm, Message: "confirm distributing this server: repeat the badge and the reason"},
				Confirm: confirmWire{Badge: string(shown.Badge), Reason: reason}, Badge: bw, Issuer: p.Issuer, Probe: p.Probe})
			return
		}
		ref := store.MCPServerCatalog{Registry: a.cat.Registry(), Name: s.Name, Version: s.Version, RemoteIndex: rem.Index,
			URL: rem.URL, Issuer: p.Issuer, NoOAuth: p.NoOAuth}
		if judged {
			ref.VerdictAt = info.GeneratedAt.UTC().Format(time.RFC3339)
		}
		var row store.MCPServerRow
		var aerr *APIError
		if adopt {
			row, aerr = a.cp.AdoptCatalogDefinition(ctx, t, in.AdoptID, revision, ref)
		} else {
			row, aerr = a.cp.CreateCatalogDefinition(ctx, t, ident.Email, TenantCatalogDef{Name: in.DefName, Label: in.Label,
				Assistant: in.Targets.Assistant, Session: in.Targets.Session, Kinds: in.Kinds, Ref: ref})
		}
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		a.distributed(ctx, w, ident, mv, s, rem, shown, bw, v, judged, in.Confirm, adopt, row, p)
	})
}

// distributed files what a stored distribution leaves behind and answers it: the version's daily
// check, a proposed allowlist row for each host the server dials, and the audit row.
func (a api) distributed(ctx context.Context, w http.ResponseWriter, ident store.Identity, mv store.MembershipView,
	s mcpcatalog.RegistryServer, rem mcpcatalog.RegistryRemote, shown mcpcatalog.BadgeInfo, bw badgeWire, v *mcpcatalog.Verdict,
	judged bool, confirm *confirmWire, adopt bool, row store.MCPServerRow, p agentProbeAnswer) {
	a.recordAdd(ctx, ident, mv, s)
	c := row.Catalog
	out := distributeWire{Probe: p.Probe, Badge: bw, Adopted: adopt, Egress: []EgressProposal{},
		Server: distributedServer{ID: row.ID, Name: row.Name, Revision: row.Revision, URL: row.URL, Auth: row.Auth,
			CatalogRef: catalogRef{Registry: c.Registry, Name: c.Name, Version: c.Version, RemoteIndex: c.RemoteIndex,
				URL: c.URL, Issuer: c.Issuer, NoOAuth: c.NoOAuth, VerdictAt: c.VerdictAt}}}
	for _, h := range dedupHosts(p.EgressHosts) {
		ep, err := a.cp.ProposeEgress(ctx, ident, mv, h, "MCP catalog: "+s.Name)
		if err != nil {
			log.Printf("mcp catalog: egress request for %s: %v", h, err)
			ep = EgressProposal{Host: h, State: "error"}
		}
		out.Egress = append(out.Egress, ep)
	}
	issuer := "issuer=none"
	if !c.NoOAuth {
		issuer = mcpcatalog.AuditIssuer(c.Issuer)
	}
	mode := "create"
	if adopt {
		mode = "adopt"
	}
	detail := "mode=" + mode + " id=" + row.ID + " version=" + s.Version + " index=" + strconv.Itoa(rem.Index) +
		" badge=" + string(shown.Badge) + " " + issuer
	if judged {
		detail += " verdictAt=" + c.VerdictAt
		if v.ReadAt != nil {
			detail += " readAt=" + v.ReadAt.UTC().Format(time.RFC3339)
		}
	}
	if confirm != nil {
		detail += " confirmed=" + confirm.Reason
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditBudget)
	defer cancel()
	if err := a.cp.Store().InsertAudit(actx, store.AuditLog{ID: store.NewID(), TenantID: row.TenantID,
		ActorKind: "user", ActorID: ident.ID, Action: "mcp.catalog.distribute", Target: s.Name, Detail: detail,
		HTTPStatus: http.StatusOK, At: store.NowTS()}); err != nil {
		log.Printf("mcp catalog: audit of the distribution of %s: %v", s.Name, err)
	}
	writeJSON(w, http.StatusOK, out)
}

// confirmationFor says whether a distribution of badge b needs the administrator's confirmation,
// and the reason it repeats. Official and Publisher's own domain need none; every other badge
// does, as does an issuer on another host than mcporigin observed (hostDiffers), which makes the
// entry a Warning whatever the verdict (ADR 0150 decision 5). The reason names the badge's facts
// and, with hostDiffers, the issuer the test selected, so a confirmation given for one state of
// the entry is not taken for another.
func confirmationFor(b mcpcatalog.BadgeInfo, v *mcpcatalog.Verdict, p agentProbeAnswer, hostDiffers bool) (bool, string) {
	var parts []string
	switch b.Badge {
	case mcpcatalog.BadgeOfficial, mcpcatalog.BadgePublisherOwnDomain:
	case mcpcatalog.BadgeWarning:
		facts := []string{}
		if v != nil {
			f := v.Facts
			if f.Lookalike.Failed() {
				facts = append(facts, "lookalike")
			}
			if f.Status.Failed() {
				facts = append(facts, "status")
			}
			if f.Issuer.Failed() {
				facts = append(facts, "issuer")
			}
		}
		if len(facts) == 0 {
			facts = append(facts, "url")
		}
		sort.Strings(facts)
		parts = append(parts, "warning:"+strings.Join(facts, ","))
	default:
		parts = append(parts, string(b.Badge))
	}
	if hostDiffers {
		parts = append(parts, "issuer-host:"+strings.ReplaceAll(mcpcatalog.AuditIssuer(p.Issuer), " ", ","))
	}
	return len(parts) > 0, strings.Join(parts, ";")
}
