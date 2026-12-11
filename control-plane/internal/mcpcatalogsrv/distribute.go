package mcpcatalogsrv

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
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
	// codeAdoptHeaders: an adoption names a definition that carries headers (internal/mcpsrv
	// answers the same code from the store's own check).
	codeAdoptHeaders = "mcp_catalog_adopt_headers"
)

const (
	// distributeFlights bounds the distributions running at once on this Control Plane. Each one
	// reads the Registry and mcporigin fresh and holds a connection test of up to 90 seconds that a
	// client going away does not cancel, so an unbounded number of requests, even ones that will
	// never be allowed to write, would be as many upstream reads and Agent calls. One past the
	// bound is refused before any of them, not queued.
	distributeFlights = 4
	// confirmTTL bounds how long a confirmation token stands.
	confirmTTL = 15 * time.Minute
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
	// Confirm is the token a 409 mcp_catalog_confirm answered, for an entry that needs one.
	Confirm string `json:"confirm,omitempty"`
}

// confirmWire is the confirmation an entry needs: its badge and the reason, for the administrator
// to read, and the token to send back. The token is the Control Plane's own signature over
// everything the confirmation was given for (confirmSubject), so it cannot be made without the
// 409, and a change to any of it between the answer and the repeated request asks again.
type confirmWire struct {
	Badge  string `json:"badge"`
	Reason string `json:"reason"`
	Token  string `json:"token"`
}

// confirmSubject is what one confirmation stands for: who, in which tenant, writes what, of which
// exact remote, judged how, and signing in where. Every field the administrator was shown or the
// write depends on is here; one that is not is not confirmed.
type confirmSubject struct {
	Tenant   string   `json:"tenant"`
	Admin    string   `json:"admin"`
	Mode     string   `json:"mode"`
	Target   string   `json:"target"`
	Revision int64    `json:"revision,omitempty"`
	Label    string   `json:"label,omitempty"`
	Targets  string   `json:"targets,omitempty"`
	Kinds    []string `json:"kinds,omitempty"`
	Registry string   `json:"registry"`
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	Index    int      `json:"index"`
	URL      string   `json:"url"`
	Badge    string   `json:"badge"`
	Reason   string   `json:"reason"`
	Reasons  []string `json:"reasons,omitempty"`
	// VerdictAt and ReadAt are the verdict's file and reading the badge was given from.
	VerdictAt string `json:"verdictAt,omitempty"`
	ReadAt    string `json:"readAt,omitempty"`
	Issuer    string `json:"issuer,omitempty"`
	NoOAuth   bool   `json:"noOAuth,omitempty"`
	// IssuerCheck is the comparison shown with the confirmation.
	IssuerCheck issuerCheckWire `json:"issuerCheck"`
	// PrevIssuer and PrevNoOAuth are an adopted definition's pin before the adoption.
	PrevIssuer  string `json:"prevIssuer,omitempty"`
	PrevNoOAuth bool   `json:"prevNoOAuth,omitempty"`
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

// issuerCheckWire is how the issuer the test selected compared with mcporigin's observation
// (ADR 0150 decision 5), as the Console shows it: the comparison (mcpcatalog.IssuerComparison),
// and the observation compared with, redacted as published, and when mcporigin read it. Both are
// empty when mcporigin observed no issuer.
type issuerCheckWire struct {
	Comparison     string `json:"comparison"`
	ObservedIssuer string `json:"observedIssuer,omitempty"`
	ObservedAt     string `json:"observedAt,omitempty"`
}

// distributeWire is the distribution's answer.
type distributeWire struct {
	Server      distributedServer `json:"server"`
	Probe       json.RawMessage   `json:"probe"`
	IssuerCheck issuerCheckWire   `json:"issuerCheck"`
	Badge       badgeWire         `json:"badge"`
	Adopted     bool              `json:"adopted,omitempty"`
	Egress      []EgressProposal  `json:"egress"`
}

// confirmAnswer is the 409 mcp_catalog_confirm body: the error envelope, the confirmation to
// repeat, and what it is about.
type confirmAnswer struct {
	Error   errorDetail `json:"error"`
	Confirm confirmWire `json:"confirm"`
	Badge   badgeWire   `json:"badge"`
	Issuer  string      `json:"issuer,omitempty"`
	// Target is the reference the confirmation writes, as read and tested for it: the Console
	// shows this, not what its list showed earlier. Pinned is an adopted definition's reference
	// now, so an issuer the adoption moves is shown from and to.
	Target      catalogRef      `json:"target"`
	Pinned      *catalogRef     `json:"pinned,omitempty"`
	IssuerCheck issuerCheckWire `json:"issuerCheck"`
	Probe       json.RawMessage `json:"probe,omitempty"`
}

// distribute is POST /api/admin/tenants/{slug}/mcp-catalog/distribute (ADR 0150 decisions 5, 6).
// In order, each step refusing before the next runs:
//
//  1. a tenant administrator, and with AdoptID a definition pinned to this Registry entry that
//     carries no headers;
//  2. the administrator's own membership in the tenant, with a workspace: the connection test runs
//     in it (Q4 of #6081);
//  3. a slot among distributeFlights, before anything is read upstream;
//  4. the exact version, read fresh: unreadable is 503, deleted or missing is refused;
//  5. the remote at that index: streamable-http, no URL template, and no declared headers, since a
//     tenant definition from the catalog cannot carry them yet (#6124);
//  6. mcporigin's entry, read fresh, joined and badged as at adding. The member policy does not
//     apply: an administrator may distribute any entry that is not deleted, Warning included;
//  7. the connection test in the administrator's workspace (the Agent's catalog probe, signed as
//     the administrator): the issuer it selects is what the definition records. An issuer on
//     another host than mcporigin observed makes the entry a Warning;
//  8. the administrator's role again, after a test that may have taken a minute and a half;
//  9. the confirmation: every badge but Official and Publisher's own domain, and a Warning from
//     step 7, needs one: the token a 409 answered for exactly this write, remote, judgement and
//     issuer (confirmSubject). Nothing is stored before;
//  10. the store: a new definition, or the adoption in place in one write;
//  11. a proposed allowlist row for each host the server dials, never an approved one, and the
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
	var headers bool
	var prev store.MCPServerCatalog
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
		revision, headers, prev = row.Revision, row.HeadersEnc != "" || row.UserSecret, row.Catalog
	}
	if headers {
		writeAPIErr(w, &APIError{http.StatusConflict, codeAdoptHeaders,
			"this server carries headers, which were given for its current address; remove them first, or add the version as a new server"})
		return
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
	select {
	case a.distSlots <- struct{}{}:
		defer func() { <-a.distSlots }()
	default:
		writeAPIErr(w, &APIError{http.StatusServiceUnavailable, codeBusy, "too many catalog distributions are running; try again shortly"})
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
		p, ok := probeAnswerOf(w, ans)
		if !ok {
			return
		}
		// The test can take a minute and a half: an administrator demoted meanwhile writes nothing.
		if !a.cp.IsTenantAdmin(ctx, ident, t.ID) {
			writeAPIErr(w, &APIError{http.StatusForbidden, "forbidden", "tenant admin required"})
			return
		}
		shown := b
		hostDiffers := p.IssuerCompared && !p.IssuerHostAgrees
		check := issuerCheckOf(v, p)
		if hostDiffers {
			shown = mcpcatalog.BadgeInfo{Badge: mcpcatalog.BadgeWarning}
		}
		bw := badgeOf(b, v)
		bw.Kind = string(shown.Badge)
		// An adoption that moves the pin's authorization server is the tenant issuer change of ADR
		// 0150 decision 5: confirmed whatever the badge, with the old and new issuers shown.
		// Compared exactly, as the pin is matched.
		moved := adopt && (prev.NoOAuth != p.NoOAuth || prev.Issuer != p.Issuer)
		if moved && !issuerMoveOpen {
			writeAPIErr(w, &APIError{http.StatusServiceUnavailable, codeIssuerConfirmClosed,
				"adopting a version that signs in at another authorization server is not available yet: it waits for the issuer cutover across workspaces"})
			return
		}
		need, reason := confirmationFor(b, v, p, hostDiffers, moved, prev)
		confirmed := ""
		if need {
			subj := confirmSubject{Tenant: t.ID, Admin: ident.ID, Mode: "create", Target: in.DefName, Label: in.Label,
				Kinds: in.Kinds, Registry: a.cat.Registry(), Name: s.Name, Version: s.Version, Index: rem.Index, URL: rem.URL,
				Badge: string(shown.Badge), Reason: reason, Issuer: p.Issuer, NoOAuth: p.NoOAuth, IssuerCheck: check}
			if adopt {
				subj.Mode, subj.Target, subj.Revision = "adopt", in.AdoptID, revision
				subj.PrevIssuer, subj.PrevNoOAuth = prev.Issuer, prev.NoOAuth
			} else {
				subj.Targets = targetsOf(in.Targets)
			}
			if v != nil {
				subj.Reasons = v.Reasons
				if v.ReadAt != nil {
					subj.ReadAt = v.ReadAt.UTC().Format(time.RFC3339Nano)
				}
			}
			if judged {
				subj.VerdictAt = info.GeneratedAt.UTC().Format(time.RFC3339Nano)
			}
			if !a.confirmValid(in.Confirm, subj) {
				writeJSON(w, http.StatusConflict, confirmAnswer{
					Error:   errorDetail{Code: codeConfirm, Message: "confirm distributing this server: send the token back"},
					Confirm: confirmWire{Badge: string(shown.Badge), Reason: reason, Token: a.confirmToken(subj, a.clock())},
					Badge:   bw, Issuer: p.Issuer, Probe: p.Probe, IssuerCheck: check,
					Target: catalogRef{Registry: a.cat.Registry(), Name: s.Name, Version: s.Version, RemoteIndex: rem.Index,
						URL: rem.URL, Issuer: p.Issuer, NoOAuth: p.NoOAuth}, Pinned: pinnedOf(adopt, prev)})
				return
			}
			confirmed = reason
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
		a.distributed(ctx, w, ident, mv, s, rem, shown, bw, v, judged, confirmed, adopt, row, p, check)
	})
}

// distributed files what a stored distribution leaves behind and answers it: a proposed allowlist
// row for each host the server dials, and the audit row. It records no member's add for the
// daily status check: a member's claim would watch a tenant definition only while that member's
// own listing kept it, which tenant definitions are left out of. confirmed is the reason the
// Control Plane computed and the administrator confirmed, "" when none was needed.
func (a api) distributed(ctx context.Context, w http.ResponseWriter, ident store.Identity, mv store.MembershipView,
	s mcpcatalog.RegistryServer, rem mcpcatalog.RegistryRemote, shown mcpcatalog.BadgeInfo, bw badgeWire, v *mcpcatalog.Verdict,
	judged bool, confirmed string, adopt bool, row store.MCPServerRow, p agentProbeAnswer, check issuerCheckWire) {
	c := row.Catalog
	out := distributeWire{Probe: p.Probe, IssuerCheck: check, Badge: bw, Adopted: adopt, Egress: []EgressProposal{},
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
	if confirmed != "" {
		detail += " confirmed=" + confirmed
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
// entry a Warning whatever the verdict, and an adoption that moves the pin's issuer (moved, from
// prev), which is a tenant issuer change (ADR 0150 decision 5). The reason names the badge's facts
// and the issuers involved, for the administrator to read; the token binds the rest.
func confirmationFor(b mcpcatalog.BadgeInfo, v *mcpcatalog.Verdict, p agentProbeAnswer, hostDiffers, moved bool,
	prev store.MCPServerCatalog) (bool, string) {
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
		parts = append(parts, "issuer-host:"+reasonIssuer(p.Issuer, p.NoOAuth))
	}
	if moved {
		parts = append(parts, "issuer-moved:"+reasonIssuer(prev.Issuer, prev.NoOAuth)+">"+reasonIssuer(p.Issuer, p.NoOAuth))
	}
	return len(parts) > 0, strings.Join(parts, ";")
}

func targetsOf(t *agentTargets) string {
	var out []string
	if t != nil && t.Assistant {
		out = append(out, "assistant")
	}
	if t != nil && t.Session {
		out = append(out, "session")
	}
	return strings.Join(out, ",")
}

// confirmToken signs subj as issued at: "v1.<unix seconds>.<base64url HMAC-SHA256>".
func (a api) confirmToken(subj confirmSubject, at time.Time) string {
	issued := strconv.FormatInt(at.Unix(), 10)
	return "v1." + issued + "." + base64.RawURLEncoding.EncodeToString(a.confirmMAC(issued, subj))
}

// confirmValid says whether token is one confirmToken made for exactly subj within confirmTTL.
func (a api) confirmValid(token string, subj confirmSubject) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return false
	}
	sec, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || parts[1] != strconv.FormatInt(sec, 10) {
		return false
	}
	age := a.clock().Sub(time.Unix(sec, 0))
	if age < -time.Minute || age > confirmTTL {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(parts[2])
	return err == nil && hmac.Equal(got, a.confirmMAC(parts[1], subj))
}

func (a api) confirmMAC(issued string, subj confirmSubject) []byte {
	body, err := json.Marshal(subj)
	if err != nil {
		// A struct of strings, ints and string slices always marshals.
		panic(err)
	}
	mac := hmac.New(sha256.New, a.cp.DistributeConfirmKey())
	mac.Write([]byte("mcp-catalog-distribute-confirm\n" + issued + "\n"))
	mac.Write(body)
	return mac.Sum(nil)
}

// reasonIssuer names an issuer in a confirmation's reason as the audit does (host and hash, never
// the path), "none" for no OAuth.
func reasonIssuer(issuer string, noOAuth bool) string {
	if noOAuth {
		return "none"
	}
	return strings.ReplaceAll(mcpcatalog.AuditIssuer(issuer), " ", ",")
}

func pinnedOf(adopt bool, c store.MCPServerCatalog) *catalogRef {
	if !adopt {
		return nil
	}
	return &catalogRef{Registry: c.Registry, Name: c.Name, Version: c.Version, RemoteIndex: c.RemoteIndex, URL: c.URL,
		Issuer: c.Issuer, NoOAuth: c.NoOAuth, VerdictAt: c.VerdictAt}
}

// issuerCheckOf is the Agent's comparison of the selected issuer with mcporigin's observation in v,
// with that observation. The Agent compared (internal/mcpreg); a host it said agrees is the same
// host, one it said does not is another, and none is not compared.
func issuerCheckOf(v *mcpcatalog.Verdict, p agentProbeAnswer) issuerCheckWire {
	c := issuerCheckWire{Comparison: string(mcpcatalog.IssuerNotCompared)}
	switch {
	case p.IssuerCompared && p.IssuerHostAgrees:
		c.Comparison = string(mcpcatalog.IssuerSameHost)
	case p.IssuerCompared:
		c.Comparison = string(mcpcatalog.IssuerDifferentHost)
	}
	if v != nil && v.Auth.Issuer != "" {
		c.ObservedIssuer = v.Auth.Issuer
		if v.ReadAt != nil {
			c.ObservedAt = v.ReadAt.UTC().Format(time.RFC3339)
		}
	}
	return c
}

// probeAnswerOf reads the Agent's answer to a catalog probe. Its refusal is the administrator's
// answer as it came (its code and test); an answer that cannot be read, or that settles neither an
// issuer nor no OAuth, is 502. ok is false when w has been answered.
func probeAnswerOf(w http.ResponseWriter, ans AgentAnswer) (agentProbeAnswer, bool) {
	if ans.Status < 200 || ans.Status > 299 {
		if !ans.Complete || !json.Valid(ans.Body) {
			writeAPIErr(w, &APIError{http.StatusBadGateway, "agent_unreachable", "the workspace's answer could not be read"})
			return agentProbeAnswer{}, false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(ans.Status)
		_, _ = w.Write(ans.Body)
		return agentProbeAnswer{}, false
	}
	var p agentProbeAnswer
	if !ans.Complete || json.Unmarshal(ans.Body, &p) != nil || (p.Issuer == "") != p.NoOAuth {
		writeAPIErr(w, &APIError{http.StatusBadGateway, "agent_unreachable", "the workspace's answer could not be read"})
		return agentProbeAnswer{}, false
	}
	return p, true
}
